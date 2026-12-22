package branchdelete

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ManifestStore is the write surface used by the broker proposal endpoint.
type ManifestStore interface {
	SaveManifest(ctx context.Context, m Manifest) error
}

// ManifestRow is one active manifest row returned by the store.
type ManifestRow struct {
	ManifestID   string `json:"manifest_id"`
	Repo         string `json:"repo"`
	TargetRef    string `json:"target_ref"`
	TargetHead   string `json:"target_head"`
	Branch       string `json:"branch"`
	Ref          string `json:"ref"`
	ExpectedHead string `json:"expected_head"`
	LiveHead     string `json:"live_head"`
	Tier         string `json:"tier"`
	State        string `json:"state"`
	CreatedAtMS  int64  `json:"created_at_ms"`
	ExpiresAtMS  int64  `json:"expires_at_ms"`
}

// BranchEvent is one immutable branch incarnation observation.
type BranchEvent struct {
	EventID     int64     `json:"event_id,omitempty"`
	Repo        string    `json:"repo"`
	Branch      string    `json:"branch"`
	Ref         string    `json:"ref,omitempty"`
	Head        string    `json:"head,omitempty"`
	Kind        string    `json:"kind"`
	Source      string    `json:"source"`
	ExternalID  string    `json:"external_id,omitempty"`
	ObservedAt  time.Time `json:"observed_at"`
	PayloadJSON string    `json:"payload_json,omitempty"`
}

// EventRecord reports one RecordEvent result.
type EventRecord struct {
	Event                BranchEvent `json:"event"`
	Inserted             bool        `json:"inserted"`
	InvalidatedManifests int64       `json:"invalidated_manifests"`
}

// ShadowMetric is one dash metric row read back from metrics_samples.
type ShadowMetric struct {
	Subject      string  `json:"subject"`
	Metric       string  `json:"metric"`
	Value        float64 `json:"value"`
	ManifestID   string  `json:"manifest_id"`
	ObservedAtMS int64   `json:"observed_at_ms"`
	LabelsJSON   string  `json:"labels_json"`
}

// SQLStore persists shadow manifests, branch events and dash metrics in the
// bridge SQLite database. It has no delete/ref mutation methods.
type SQLStore struct {
	DB  *sql.DB
	Now func() time.Time
}

func NewSQLStore(db *sql.DB) *SQLStore { return &SQLStore{DB: db, Now: time.Now} }

func (s *SQLStore) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *SQLStore) validate() error {
	if s == nil || s.DB == nil {
		return errors.New("branchdelete: SQLStore has no database")
	}
	return nil
}

// SaveManifest persists every candidate row, a propose observation event per
// candidate, and the 12 dash metrics in one transaction. Replaying the same
// manifest is idempotent (insert-or-ignore on the manifest/event/metric keys).
func (s *SQLStore) SaveManifest(ctx context.Context, m Manifest) error {
	if err := s.validate(); err != nil {
		return err
	}
	if strings.TrimSpace(m.ManifestID) == "" {
		return errors.New("branchdelete: manifest_id is required")
	}
	if strings.TrimSpace(m.Repo) == "" {
		return errors.New("branchdelete: repo is required")
	}
	if len(m.Candidates) == 0 {
		return nil
	}
	created := m.CreatedAt
	if created.IsZero() {
		created = s.now()
	}
	expires := m.ExpiresAt
	if expires.IsZero() {
		expires = created.Add(DefaultTTL)
	}
	rawManifest, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("branchdelete: marshal manifest: %w", err)
	}
	labels := map[string]any{
		"manifest_id": m.ManifestID,
		"repo":        m.Repo,
		"target_ref":  m.TargetRef,
		"target_head": m.TargetHead,
		"shadow":      true,
	}
	labelsJSON, err := json.Marshal(labels)
	if err != nil {
		return err
	}
	payloadJSON := string(rawManifest)
	if len(payloadJSON) > 1048576 {
		return errors.New("branchdelete: manifest_json exceeds 1MiB")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, c := range m.Candidates {
		branch := normalizeBranch(c.Branch)
		ref := c.Ref
		if ref == "" {
			ref = "refs/heads/" + branch
		}
		if branch == "" || ref == "" {
			continue
		}
		deletable := 0
		if c.Deletable {
			deletable = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO branch_delete_manifests
			(manifest_id, repo, target_ref, target_head, branch, ref, expected_head, live_head,
			 tier, classification, deletable, ahead_by, behind_by, state, created_at_ms,
			 expires_at_ms, manifest_json)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			m.ManifestID, m.Repo, m.TargetRef, m.TargetHead, branch, ref,
			c.ExpectedHead, c.LiveHead, c.Tier, c.Classification, deletable,
			c.AheadBy, c.BehindBy, ManifestStateShadow,
			created.UnixMilli(), expires.UnixMilli(), payloadJSON); err != nil {
			return fmt.Errorf("branchdelete: insert manifest row %s: %w", branch, err)
		}
		ev := BranchEvent{
			Repo: m.Repo, Branch: branch, Ref: ref, Head: c.LiveHead,
			Kind: KindPropose, Source: SourceBroker, ExternalID: m.ManifestID,
			ObservedAt: created, PayloadJSON: fmt.Sprintf(`{"tier":%q,"expected_head":%q}`, c.Tier, c.ExpectedHead),
		}
		key := eventKey(ev, m.ManifestID)
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO branch_delete_events
			(repo, branch, ref, head, kind, source, external_id, idempotency_key,
			 observed_at_ms, payload_json, created_at_ms)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			ev.Repo, ev.Branch, ev.Ref, ev.Head, ev.Kind, ev.Source, ev.ExternalID,
			key, created.UnixMilli(), ev.PayloadJSON, s.now().UnixMilli()); err != nil {
			return fmt.Errorf("branchdelete: insert propose event %s: %w", branch, err)
		}
	}
	for _, kv := range shadowMetricValues(m) {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO metrics_samples
			(observed_at, source, subject, metric, value, unit, labels_json)
			VALUES (?,?,?,?,?,?,?)`,
			created.UnixMilli(), ShadowMetricSource, m.Repo, kv.metric, kv.value, "count", string(labelsJSON)); err != nil {
			return fmt.Errorf("branchdelete: insert metric %s: %w", kv.metric, err)
		}
	}
	return tx.Commit()
}

type metricKV struct {
	metric string
	value  float64
}

func shadowMetricValues(m Manifest) []metricKV {
	tiers := m.Tiers
	out := []metricKV{
		{"branch_delete_shadow_candidates", float64(m.Total)},
		{"branch_delete_shadow_deletable", float64(m.Deletable)},
		{"branch_delete_shadow_held", float64(m.Held)},
		{"branch_delete_shadow_unknown", float64(m.Unknown)},
	}
	for _, tier := range AllTiers {
		out = append(out, metricKV{
			metric: "branch_delete_shadow_tier_" + strings.ToLower(tier),
			value:  float64(tiers[tier]),
		})
	}
	return out
}

func eventKey(ev BranchEvent, salt string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\n%s\n%s\n%s\n%s\n%d\n",
		ev.Repo, normalizeBranch(ev.Branch), ev.Kind, ev.Head, ev.Source,
		ev.ExternalID, salt, ev.ObservedAt.UTC().UnixNano())
	return hex.EncodeToString(h.Sum(nil))
}

// RecordEvent appends one branch incarnation event. A create after a delete
// (or an explicit recreate) is normalized to recreate and invalidates every
// active manifest row for that branch in the same transaction.
func (s *SQLStore) RecordEvent(ctx context.Context, ev BranchEvent) (EventRecord, error) {
	if err := s.validate(); err != nil {
		return EventRecord{}, err
	}
	ev.Repo = strings.TrimSpace(ev.Repo)
	ev.Branch = normalizeBranch(ev.Branch)
	if ev.Ref == "" && ev.Branch != "" {
		ev.Ref = "refs/heads/" + ev.Branch
	}
	ev.Head = strings.TrimSpace(ev.Head)
	ev.Kind = strings.ToLower(strings.TrimSpace(ev.Kind))
	ev.Source = strings.ToLower(strings.TrimSpace(ev.Source))
	if ev.Repo == "" || ev.Branch == "" {
		return EventRecord{}, errors.New("branchdelete: event repo and branch are required")
	}
	switch ev.Kind {
	case KindCreate, KindDelete, KindRecreate:
	default:
		return EventRecord{}, fmt.Errorf("branchdelete: invalid event kind %q", ev.Kind)
	}
	switch ev.Source {
	case SourceWebhook, SourcePoll, SourceBroker:
	default:
		return EventRecord{}, fmt.Errorf("branchdelete: invalid event source %q", ev.Source)
	}
	if ev.ObservedAt.IsZero() {
		ev.ObservedAt = s.now()
	}
	ev.ObservedAt = ev.ObservedAt.UTC()
	if ev.PayloadJSON == "" {
		ev.PayloadJSON = "{}"
	}
	if len(ev.PayloadJSON) > 8192 {
		return EventRecord{}, errors.New("branchdelete: event payload exceeds 8192 bytes")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return EventRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()
	// Normalize create-after-delete to recreate.
	if ev.Kind == KindCreate {
		var lastKind string
		err := tx.QueryRowContext(ctx, `SELECT kind FROM branch_delete_events
			WHERE repo=? AND branch=? AND kind IN ('create','delete','recreate')
			ORDER BY event_id DESC LIMIT 1`, ev.Repo, ev.Branch).Scan(&lastKind)
		if err == nil && lastKind == KindDelete {
			ev.Kind = KindRecreate
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return EventRecord{}, err
		}
	}
	key := eventKey(ev, "")
	var existing int64
	err = tx.QueryRowContext(ctx, `SELECT event_id FROM branch_delete_events WHERE idempotency_key=?`, key).Scan(&existing)
	if err == nil {
		ev.EventID = existing
		if err := tx.Commit(); err != nil {
			return EventRecord{}, err
		}
		return EventRecord{Event: ev, Inserted: false}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return EventRecord{}, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO branch_delete_events
		(repo, branch, ref, head, kind, source, external_id, idempotency_key,
		 observed_at_ms, payload_json, created_at_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		ev.Repo, ev.Branch, ev.Ref, ev.Head, ev.Kind, ev.Source, ev.ExternalID,
		key, ev.ObservedAt.UnixMilli(), ev.PayloadJSON, s.now().UnixMilli())
	if err != nil {
		return EventRecord{}, err
	}
	id, _ := res.LastInsertId()
	ev.EventID = id
	invalidated := int64(0)
	if ev.Kind == KindRecreate {
		res, err := tx.ExecContext(ctx, `UPDATE branch_delete_manifests
			SET state=?, invalidated_at_ms=?, invalidated_reason=?
			WHERE repo=? AND branch=? AND state=?`,
			ManifestStateInvalid, ev.ObservedAt.UnixMilli(), KindRecreate,
			ev.Repo, ev.Branch, ManifestStateShadow)
		if err != nil {
			return EventRecord{}, err
		}
		invalidated, _ = res.RowsAffected()
	}
	if err := tx.Commit(); err != nil {
		return EventRecord{}, err
	}
	return EventRecord{Event: ev, Inserted: true, InvalidatedManifests: invalidated}, nil
}

// ActiveManifestRows returns non-expired shadow rows for repo/branch.
func (s *SQLStore) ActiveManifestRows(ctx context.Context, repo, branch string) ([]ManifestRow, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	nowMS := s.now().UnixMilli()
	rows, err := s.DB.QueryContext(ctx, `SELECT manifest_id, repo, target_ref, target_head,
		branch, ref, expected_head, live_head, tier, state, created_at_ms, expires_at_ms
		FROM branch_delete_manifests
		WHERE repo=? AND branch=? AND state=? AND expires_at_ms > ?
		ORDER BY created_at_ms DESC, manifest_id`, repo, normalizeBranch(branch), ManifestStateShadow, nowMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManifestRow
	for rows.Next() {
		var r ManifestRow
		if err := rows.Scan(&r.ManifestID, &r.Repo, &r.TargetRef, &r.TargetHead,
			&r.Branch, &r.Ref, &r.ExpectedHead, &r.LiveHead, &r.Tier, &r.State,
			&r.CreatedAtMS, &r.ExpiresAtMS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EventCount returns the number of persisted events for a repo.
func (s *SQLStore) EventCount(ctx context.Context, repo string) (int, error) {
	if err := s.validate(); err != nil {
		return 0, err
	}
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM branch_delete_events WHERE repo=?`, repo).Scan(&n)
	return n, err
}

// LatestEvents returns the latest incarnation event per branch for a repo.
func (s *SQLStore) LatestEvents(ctx context.Context, repo string) (map[string]EventState, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT branch, kind, head, observed_at_ms
		FROM branch_delete_events WHERE repo=? ORDER BY event_id`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]EventState{}
	for rows.Next() {
		var branch, kind, head string
		var observedMS int64
		if err := rows.Scan(&branch, &kind, &head, &observedMS); err != nil {
			return nil, err
		}
		out[branch] = EventState{
			LatestKind: kind, LatestHead: head,
			LatestAt: time.UnixMilli(observedMS).UTC(),
		}
	}
	return out, rows.Err()
}

// ExpireManifests marks all shadow manifests whose TTL elapsed by at.
func (s *SQLStore) ExpireManifests(ctx context.Context, at time.Time) (int64, error) {
	if err := s.validate(); err != nil {
		return 0, err
	}
	if at.IsZero() {
		at = s.now()
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE branch_delete_manifests
		SET state=?, invalidated_at_ms=?, invalidated_reason='ttl-expired'
		WHERE state=? AND expires_at_ms <= ?`,
		ManifestStateExpired, at.UTC().UnixMilli(), ManifestStateShadow, at.UTC().UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ReadShadowMetrics reads the 12 dashboard metrics persisted for one manifest.
func (s *SQLStore) ReadShadowMetrics(ctx context.Context, repo, manifestID string) ([]ShadowMetric, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT subject, metric, value, observed_at, labels_json
		FROM metrics_samples WHERE source=? AND subject=? ORDER BY metric, observed_at`,
		ShadowMetricSource, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShadowMetric
	for rows.Next() {
		var m ShadowMetric
		if err := rows.Scan(&m.Subject, &m.Metric, &m.Value, &m.ObservedAtMS, &m.LabelsJSON); err != nil {
			return nil, err
		}
		var labels struct {
			ManifestID string `json:"manifest_id"`
		}
		_ = json.Unmarshal([]byte(m.LabelsJSON), &labels)
		if manifestID != "" && labels.ManifestID != manifestID {
			continue
		}
		m.ManifestID = labels.ManifestID
		out = append(out, m)
	}
	return out, rows.Err()
}

// RecordShadowApplyMetrics persists the metrics of one shadow-apply plan. It
// writes only metrics_samples rows (source=branch-delete-shadow-apply): no ref
// is touched, no manifest row changes state and no branch event is appended.
// The labels carry the decision digest, so repeating the same decision is
// idempotent.
func (s *SQLStore) RecordShadowApplyMetrics(ctx context.Context, d ShadowApplyDecision) (int, error) {
	if err := s.validate(); err != nil {
		return 0, err
	}
	if strings.TrimSpace(d.ManifestID) == "" || strings.TrimSpace(d.Repo) == "" {
		return 0, errors.New("branchdelete: shadow-apply metrics require manifest_id and repo")
	}
	observed := d.ManifestCreatedAt
	if observed.IsZero() {
		observed = d.DecidedAt
	}
	if observed.IsZero() {
		observed = s.now()
	}
	observedMS := observed.UTC().UnixMilli()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted := 0
	for _, m := range ShadowApplyMetrics(d) {
		labels, err := json.Marshal(m.Labels)
		if err != nil {
			return 0, err
		}
		if len(labels) > 1024 {
			return 0, fmt.Errorf("branchdelete: metric %s labels exceed 1024 bytes", m.Metric)
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO metrics_samples
			(observed_at, source, subject, metric, value, unit, labels_json)
			VALUES (?,?,?,?,?,?,?)`,
			observedMS, ShadowApplyMetricSource, d.Repo, m.Metric, m.Value, "count", string(labels))
		if err != nil {
			return 0, fmt.Errorf("branchdelete: insert apply metric %s: %w", m.Metric, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return inserted, nil
}
