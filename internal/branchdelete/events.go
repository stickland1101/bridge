package branchdelete

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Branch event sources. webhook and poll are observations; broker records the
// shadow proposal itself. None of them can delete a ref.
const (
	SourceWebhook = "webhook"
	SourcePoll    = "poll"
	SourceBroker  = "broker"
)

// Event kinds. create and delete are raw observations; a create that follows
// a delete for the same branch name is normalized to recreate.
const (
	KindCreate   = "create"
	KindDelete   = "delete"
	KindRecreate = "recreate"
	KindPropose  = "propose"
)

// BranchEvent is one branch-incarnation observation.
type BranchEvent struct {
	Repo           string    `json:"repo"`
	Branch         string    `json:"branch"`
	Ref            string    `json:"ref"`
	Head           string    `json:"head,omitempty"`
	Kind           string    `json:"kind"`
	Source         string    `json:"source"`
	ExternalID     string    `json:"external_id,omitempty"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	ObservedAt     time.Time `json:"observed_at"`
	PayloadJSON    string    `json:"payload_json,omitempty"`
}

// EventRecord is the write outcome. Inserted=false is a duplicate, not an
// error.
type EventRecord struct {
	EventID              int64       `json:"event_id"`
	Inserted             bool        `json:"inserted"`
	InvalidatedManifests int64       `json:"invalidated_manifests"`
	Event                BranchEvent `json:"event"`
}

// EventKey is the exactly-once identity of an observation. external_id (for
// example a webhook delivery id) is included when present so a provider retry
// with a new observed_at still dedupes.
func EventKey(e BranchEvent) string {
	parts := []string{
		strings.TrimSpace(e.Repo), BranchRef(e.Branch), strings.TrimSpace(e.Kind),
		strings.ToLower(strings.TrimSpace(e.Head)), strings.TrimSpace(e.Source),
		strings.TrimSpace(e.ExternalID),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func validEventKind(k string) bool {
	switch k {
	case KindCreate, KindDelete, KindRecreate, KindPropose:
		return true
	}
	return false
}

func validEventSource(s string) bool {
	switch s {
	case SourceWebhook, SourcePoll, SourceBroker:
		return true
	}
	return false
}

// RecordEvent writes one observation in a transaction. A same-name recreate
// invalidates every active manifest for that repo/branch, because those
// manifests describe the previous branch incarnation.
func (s *SQLStore) RecordEvent(ctx context.Context, e BranchEvent) (EventRecord, error) {
	if s == nil || s.DB == nil {
		return EventRecord{}, fmt.Errorf("event store: database is unavailable")
	}
	e.Repo = strings.TrimSpace(e.Repo)
	e.Branch = strings.TrimSpace(e.Branch)
	e.Ref = BranchRef(e.Ref)
	if e.Ref == "" && e.Branch != "" {
		e.Ref = BranchRef(e.Branch)
	}
	if e.Branch == "" && strings.HasPrefix(e.Ref, "refs/heads/") {
		e.Branch = ShortBranch(e.Ref)
	}
	e.Kind = strings.ToLower(strings.TrimSpace(e.Kind))
	e.Source = strings.ToLower(strings.TrimSpace(e.Source))
	e.Head = strings.ToLower(strings.TrimSpace(e.Head))
	if e.Repo == "" || e.Branch == "" {
		return EventRecord{}, fmt.Errorf("event store: repo and branch are required")
	}
	if !validEventKind(e.Kind) {
		return EventRecord{}, fmt.Errorf("event store: invalid kind %q", e.Kind)
	}
	if !validEventSource(e.Source) {
		return EventRecord{}, fmt.Errorf("event store: invalid source %q", e.Source)
	}
	if e.ObservedAt.IsZero() {
		e.ObservedAt = s.now().UTC()
	} else {
		e.ObservedAt = e.ObservedAt.UTC()
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return EventRecord{}, fmt.Errorf("event store: begin: %w", err)
	}
	defer tx.Rollback()

	var latestKind, latestHead string
	err = tx.QueryRowContext(ctx,
		`SELECT kind, head FROM branch_events WHERE repo = ? AND branch = ? ORDER BY event_id DESC LIMIT 1`,
		e.Repo, e.Branch).Scan(&latestKind, &latestHead)
	switch {
	case err == sql.ErrNoRows:
	case err != nil:
		return EventRecord{}, fmt.Errorf("event store: latest %s %s: %w", e.Repo, e.Branch, err)
	}
	if e.Kind == KindCreate {
		switch latestKind {
		case KindDelete:
			e.Kind = KindRecreate
		case KindCreate, KindRecreate:
			// A retry of the same observation must not create a second row.
			if strings.EqualFold(latestHead, e.Head) {
				e.Kind = latestKind
			}
		}
	}
	// The same incarnation seen by another source is one observation, not
	// two: dedupe on (kind, head) before the source-specific key.
	if (e.Kind == KindCreate || e.Kind == KindRecreate) && e.Kind == latestKind && strings.EqualFold(latestHead, e.Head) {
		if err := tx.Commit(); err != nil {
			return EventRecord{}, fmt.Errorf("event store: commit duplicate: %w", err)
		}
		return EventRecord{Event: e}, nil
	}
	if e.IdempotencyKey == "" {
		e.IdempotencyKey = EventKey(e)
	}
	payload := strings.TrimSpace(e.PayloadJSON)
	if payload == "" {
		payload = "{}"
	}
	now := s.now().UTC()
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO branch_events
		 (repo, branch, ref, head, kind, source, external_id, idempotency_key,
		  observed_at_ms, payload_json, created_at_ms)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		e.Repo, e.Branch, e.Ref, e.Head, e.Kind, e.Source, e.ExternalID,
		e.IdempotencyKey, e.ObservedAt.UnixMilli(), payload, now.UnixMilli())
	if err != nil {
		return EventRecord{}, fmt.Errorf("event store: insert: %w", err)
	}
	n, _ := res.RowsAffected()
	rec := EventRecord{Inserted: n > 0, Event: e}
	if n == 0 {
		if err := tx.Commit(); err != nil {
			return EventRecord{}, fmt.Errorf("event store: commit duplicate: %w", err)
		}
		return rec, nil
	}
	if id, err := res.LastInsertId(); err == nil {
		rec.EventID = id
	}
	if e.Kind == KindRecreate {
		inv, err := tx.ExecContext(ctx,
			`UPDATE branch_delete_manifests
			    SET state = 'invalid', invalidated_at_ms = ?, invalidated_reason = 'branch-recreated'
			  WHERE repo = ? AND branch = ? AND state = 'shadow'`,
			now.UnixMilli(), e.Repo, e.Branch)
		if err != nil {
			return EventRecord{}, fmt.Errorf("event store: invalidate manifests: %w", err)
		}
		rec.InvalidatedManifests, _ = inv.RowsAffected()
	}
	if err := tx.Commit(); err != nil {
		return EventRecord{}, fmt.Errorf("event store: commit: %w", err)
	}
	return rec, nil
}

// LatestEvents returns the newest event per branch for one repo.
func (s *SQLStore) LatestEvents(ctx context.Context, repo string) (map[string]EventState, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("event store: database is unavailable")
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT branch, kind, head, observed_at_ms FROM branch_events WHERE repo = ? ORDER BY event_id ASC`,
		repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]EventState{}
	for rows.Next() {
		var branch, kind, head string
		var at int64
		if err := rows.Scan(&branch, &kind, &head, &at); err != nil {
			return nil, err
		}
		out[branch] = EventState{LatestKind: kind, LatestHead: head, LatestAt: time.UnixMilli(at).UTC()}
	}
	return out, rows.Err()
}

// EventCount is the row count for one repo (all sources).
func (s *SQLStore) EventCount(ctx context.Context, repo string) (int64, error) {
	if s == nil || s.DB == nil {
		return 0, fmt.Errorf("event store: database is unavailable")
	}
	var n int64
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM branch_events WHERE repo = ?`, repo).Scan(&n)
	return n, err
}

// Events returns one repo's rows in insertion order (used by the CLI and tests).
func (s *SQLStore) Events(ctx context.Context, repo string) ([]BranchEvent, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("event store: database is unavailable")
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT repo, branch, ref, head, kind, source, external_id, idempotency_key, observed_at_ms
		   FROM branch_events WHERE repo = ? ORDER BY event_id ASC`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BranchEvent
	for rows.Next() {
		var e BranchEvent
		var at int64
		if err := rows.Scan(&e.Repo, &e.Branch, &e.Ref, &e.Head, &e.Kind, &e.Source,
			&e.ExternalID, &e.IdempotencyKey, &at); err != nil {
			return nil, err
		}
		e.ObservedAt = time.UnixMilli(at).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// DiffLiveHeads turns one live ls-remote snapshot plus the latest known event
// per branch into poll observations. It is pure so the CLI's git read and the
// event semantics stay separately testable.
func DiffLiveHeads(repo string, live map[string]string, latest map[string]EventState, now time.Time) []BranchEvent {
	repo = strings.TrimSpace(repo)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var branches []string
	for ref := range live {
		branches = append(branches, ShortBranch(ref))
	}
	for branch := range latest {
		if _, ok := live[BranchRef(branch)]; !ok {
			branches = append(branches, branch)
		}
	}
	sortStrings(branches)
	seen := map[string]bool{}
	var out []BranchEvent
	for _, branch := range branches {
		if branch == "" || seen[branch] {
			continue
		}
		seen[branch] = true
		ref := BranchRef(branch)
		head := strings.ToLower(strings.TrimSpace(live[ref]))
		ev, known := latest[branch]
		switch {
		case head != "" && known && ev.LatestKind == KindDelete:
			// Any live head after a delete is a new incarnation, even if the
			// commit id happens to be reused.
			out = append(out, BranchEvent{Repo: repo, Branch: branch, Ref: ref, Head: head, Kind: KindRecreate, Source: SourcePoll, ObservedAt: now})
		case head != "" && !known:
			out = append(out, BranchEvent{Repo: repo, Branch: branch, Ref: ref, Head: head, Kind: KindCreate, Source: SourcePoll, ObservedAt: now})
		case head != "" && known && !strings.EqualFold(ev.LatestHead, head):
			out = append(out, BranchEvent{Repo: repo, Branch: branch, Ref: ref, Head: head, Kind: KindCreate, Source: SourcePoll, ObservedAt: now})
		case head == "" && known && ev.LatestKind != KindDelete:
			out = append(out, BranchEvent{Repo: repo, Branch: branch, Ref: ref, Head: ev.LatestHead, Kind: KindDelete, Source: SourcePoll, ObservedAt: now})
		}
	}
	return out
}

func sortStrings(v []string) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// marshalPayload is a small helper for callers that want structured payloads.
func marshalPayload(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}
