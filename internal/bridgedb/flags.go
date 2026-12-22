package bridgedb

// Trunk feature flag registry.
//
// The registry is the single source of truth for flag identity, type, owner,
// status, expiry and cleanup pointer. Every mutation writes an immutable row
// into flag_events in the same SQLite transaction, so a state change without
// an audit event is not representable. Deployment snapshots live in the
// deployments table together with the content-addressed flag snapshot version.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	FlagTypeRelease    = "release"
	FlagTypeOps        = "ops"
	FlagTypeExperiment = "experiment"
	FlagTypePermission = "permission"

	FlagStatusOff     = "off"
	FlagStatusShadow  = "shadow"
	FlagStatusCanary  = "canary"
	FlagStatusOn      = "on"
	FlagStatusCleanup = "cleanup"
	FlagStatusRemoved = "removed"
)

var (
	// ErrFlagExpiryRequired rejects new declarations without an expiry date.
	ErrFlagExpiryRequired = errors.New("bridgedb: flag expiry is required")
	// ErrInvalidFlagTransition rejects off->on, removed->*, and other skips.
	ErrInvalidFlagTransition = errors.New("bridgedb: invalid flag transition")
	// ErrFlagUntrustedActor makes the kill-switch fail closed for anonymous or
	// unauthenticated identities.
	ErrFlagUntrustedActor = errors.New("bridgedb: flag actor is not trusted")
	// ErrFlagAuditRequired rejects a mutation that lacks actor/reason audit
	// metadata before it can touch state.
	ErrFlagAuditRequired = errors.New("bridgedb: flag mutation requires actor and reason")
)

// FlagTypes is the closed set accepted by the registry.
var FlagTypes = []string{FlagTypeRelease, FlagTypeOps, FlagTypeExperiment, FlagTypePermission}

// FlagStatuses is the closed state machine vocabulary.
var FlagStatuses = []string{FlagStatusOff, FlagStatusShadow, FlagStatusCanary, FlagStatusOn, FlagStatusCleanup, FlagStatusRemoved}

// flagTransitions is intentionally explicit: skips such as off->on are not
// allowed, and removed is terminal. on->off is the emergency kill-switch edge;
// all other active states can also be killed to off.
var flagTransitions = map[string]map[string]bool{
	FlagStatusOff:     {FlagStatusShadow: true, FlagStatusRemoved: true},
	FlagStatusShadow:  {FlagStatusOff: true, FlagStatusCanary: true, FlagStatusCleanup: true, FlagStatusRemoved: true},
	FlagStatusCanary:  {FlagStatusShadow: true, FlagStatusOn: true, FlagStatusOff: true, FlagStatusCleanup: true, FlagStatusRemoved: true},
	FlagStatusOn:      {FlagStatusCanary: true, FlagStatusOff: true, FlagStatusCleanup: true, FlagStatusRemoved: true},
	FlagStatusCleanup: {FlagStatusRemoved: true},
	FlagStatusRemoved: {},
}

// ValidFlagType reports whether t is a registry type.
func ValidFlagType(t string) bool {
	for _, v := range FlagTypes {
		if v == t {
			return true
		}
	}
	return false
}

// ValidFlagStatus reports whether s is a registry status.
func ValidFlagStatus(s string) bool {
	for _, v := range FlagStatuses {
		if v == s {
			return true
		}
	}
	return false
}

// CanTransitionFlag reports whether from->to follows the registry state machine.
func CanTransitionFlag(from, to string) bool {
	return flagTransitions[from][to]
}

// ValidateFlagKey enforces a stable, shell-safe identity.
func ValidateFlagKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" || len(key) > 160 {
		return fmt.Errorf("%w: flag key must be 1..160 bytes", ErrInvalid)
	}
	for _, r := range key {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == ':' {
			continue
		}
		return fmt.Errorf("%w: flag key %q contains %q (want lowercase [a-z0-9._:-])", ErrInvalid, key, r)
	}
	return nil
}

// Flag is one registry row.
type Flag struct {
	Key            string `json:"key"`
	Type           string `json:"type"`
	Owner          string `json:"owner"`
	DefaultValue   string `json:"default_value"`
	Status         string `json:"status"`
	ExpiresAtMS    int64  `json:"expires_at_ms"`
	CleanupLane    string `json:"cleanup_lane"`
	CleanupPointer string `json:"cleanup_pointer"`
	Description    string `json:"description"`
	CreatedAtMS    int64  `json:"created_at_ms"`
	UpdatedAtMS    int64  `json:"updated_at_ms"`
	MetadataJSON   string `json:"metadata_json"`
}

// ExpiresAt returns the expiry as RFC3339 UTC ("" when unset).
func (f Flag) ExpiresAt() string {
	if f.ExpiresAtMS <= 0 {
		return ""
	}
	return unixMilliRFC3339(f.ExpiresAtMS)
}

// FlagEvent is one immutable audit row.
type FlagEvent struct {
	EventID     int64  `json:"event_id"`
	FlagKey     string `json:"flag_key"`
	Kind        string `json:"kind"`
	FromStatus  string `json:"from_status"`
	ToStatus    string `json:"to_status"`
	Actor       string `json:"actor"`
	Reason      string `json:"reason"`
	PayloadJSON string `json:"payload_json"`
	CreatedAtMS int64  `json:"created_at_ms"`
}

// FlagRegisterInput declares a flag. Registration always starts at off; the
// state machine then walks shadow -> canary -> on, with cleanup/removed as the
// exit path.
type FlagRegisterInput struct {
	Key            string
	Type           string
	Owner          string
	DefaultValue   string
	ExpiresAtMS    int64
	CleanupLane    string
	CleanupPointer string
	Description    string
	MetadataJSON   string
	Actor          string
	Reason         string
}

// FlagTransitionInput moves one flag through the state machine.
type FlagTransitionInput struct {
	Key          string
	To           string
	Actor        string
	Reason       string
	MetadataJSON string
}

// FlagKillSwitchInput is the trusted-identity emergency path.
type FlagKillSwitchInput struct {
	Key          string
	Actor        string
	Reason       string
	Trusted      bool
	MetadataJSON string
}

// Deployment is one injected flag snapshot from a deploying repository.
type Deployment struct {
	DeploymentID        string `json:"deployment_id"`
	Repo                string `json:"repo"`
	Environment         string `json:"environment"`
	CommitSHA           string `json:"commit_sha"`
	FlagSnapshotVersion string `json:"flag_snapshot_version"`
	FlagSnapshotJSON    string `json:"flag_snapshot_json"`
	DeployedAtMS        int64  `json:"deployed_at_ms"`
	AppliedBy           string `json:"applied_by"`
	MetadataJSON        string `json:"metadata_json"`
}

// FlagMetrics is the inventory projection consumed by dash.
type FlagMetrics struct {
	NowMS          int64          `json:"now_ms"`
	Total          int            `json:"total"`
	Live           int            `json:"live"`
	Active         int            `json:"active"`
	Expired        int            `json:"expired"`
	CleanupPending int            `json:"cleanup_pending"`
	ByStatus       map[string]int `json:"by_status"`
	ByType         map[string]int `json:"by_type"`
}

// CanonicalJSONDigest returns the hex SHA-256 of canonical JSON. Map keys are
// sorted by encoding/json, so callers can hash an equivalent document without
// depending on whitespace or input key order.
func CanonicalJSONDigest(raw string) (string, error) {
	var v any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", fmt.Errorf("%w: canonical JSON: %v", ErrInvalid, err)
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return "", fmt.Errorf("%w: canonical JSON has trailing data", ErrInvalid)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("%w: canonical JSON: %v", ErrInvalid, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func unixMilliRFC3339(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

func scanFlag(row interface{ Scan(...any) error }) (Flag, error) {
	var f Flag
	err := row.Scan(&f.Key, &f.Type, &f.Owner, &f.DefaultValue, &f.Status, &f.ExpiresAtMS,
		&f.CleanupLane, &f.CleanupPointer, &f.Description, &f.CreatedAtMS, &f.UpdatedAtMS, &f.MetadataJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return Flag{}, ErrNotFound
	}
	if err != nil {
		return Flag{}, err
	}
	return f, nil
}

const flagColumns = `flag_key, flag_type, owner, default_value, status, expires_at_ms,
	cleanup_lane, cleanup_pointer, description, created_at_ms, updated_at_ms, metadata_json`

func scanFlagEvent(row interface{ Scan(...any) error }) (FlagEvent, error) {
	var e FlagEvent
	err := row.Scan(&e.EventID, &e.FlagKey, &e.Kind, &e.FromStatus, &e.ToStatus,
		&e.Actor, &e.Reason, &e.PayloadJSON, &e.CreatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return FlagEvent{}, ErrNotFound
	}
	if err != nil {
		return FlagEvent{}, err
	}
	return e, nil
}

const flagEventColumns = `event_id, flag_key, kind, from_status, to_status, actor, reason, payload_json, created_at_ms`

func appendFlagEventTx(tx *sql.Tx, key, kind, from, to, actor, reason, payload string, nowMS int64) (FlagEvent, error) {
	payload, err := normalizeJSON(payload, 8192)
	if err != nil {
		return FlagEvent{}, err
	}
	res, err := tx.Exec(`INSERT INTO flag_events
		(flag_key, kind, from_status, to_status, actor, reason, payload_json, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		key, kind, from, to, actor, reason, payload, nowMS)
	if err != nil {
		return FlagEvent{}, fmt.Errorf("append flag event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return FlagEvent{}, err
	}
	return FlagEvent{EventID: id, FlagKey: key, Kind: kind, FromStatus: from, ToStatus: to,
		Actor: actor, Reason: reason, PayloadJSON: payload, CreatedAtMS: nowMS}, nil
}

// RegisterFlag inserts one declaration and its audit event atomically.
func (s *Store) RegisterFlag(ctx context.Context, in FlagRegisterInput) (Flag, FlagEvent, error) {
	in.Key = strings.TrimSpace(in.Key)
	in.Type = strings.TrimSpace(in.Type)
	in.Owner = strings.TrimSpace(in.Owner)
	in.DefaultValue = strings.TrimSpace(in.DefaultValue)
	in.CleanupLane = strings.TrimSpace(in.CleanupLane)
	in.CleanupPointer = strings.TrimSpace(in.CleanupPointer)
	in.Actor = strings.TrimSpace(in.Actor)
	in.Reason = strings.TrimSpace(in.Reason)
	if err := ValidateFlagKey(in.Key); err != nil {
		return Flag{}, FlagEvent{}, err
	}
	if !ValidFlagType(in.Type) {
		return Flag{}, FlagEvent{}, fmt.Errorf("%w: flag type %q", ErrInvalid, in.Type)
	}
	if in.Owner == "" {
		return Flag{}, FlagEvent{}, fmt.Errorf("%w: flag owner is required", ErrInvalid)
	}
	if in.ExpiresAtMS <= 0 {
		return Flag{}, FlagEvent{}, ErrFlagExpiryRequired
	}
	if in.DefaultValue == "" {
		in.DefaultValue = "off"
	}
	if in.CleanupLane == "" {
		in.CleanupLane = "flag-cleanup"
	}
	if in.Actor == "" {
		in.Actor = "registry"
	}
	if in.Reason == "" {
		in.Reason = "register flag"
	}
	meta, err := normalizeJSON(in.MetadataJSON, 4096)
	if err != nil {
		return Flag{}, FlagEvent{}, err
	}
	var out Flag
	var event FlagEvent
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := scanFlag(tx.QueryRow(`SELECT `+flagColumns+` FROM flags WHERE flag_key = ?`, in.Key)); err == nil {
			return fmt.Errorf("%w: flag %q already registered", ErrConflict, in.Key)
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		now := s.nowMS()
		_, err := tx.Exec(`INSERT INTO flags
			(flag_key, flag_type, owner, default_value, status, expires_at_ms, cleanup_lane,
			 cleanup_pointer, description, created_at_ms, updated_at_ms, metadata_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.Key, in.Type, in.Owner, in.DefaultValue, FlagStatusOff, in.ExpiresAtMS,
			in.CleanupLane, in.CleanupPointer, in.Description, now, now, meta)
		if err != nil {
			return fmt.Errorf("insert flag: %w", err)
		}
		event, err = appendFlagEventTx(tx, in.Key, "register", "", FlagStatusOff, in.Actor, in.Reason,
			fmt.Sprintf(`{"expires_at_ms":%d,"cleanup_pointer":%q}`, in.ExpiresAtMS, in.CleanupPointer), now)
		if err != nil {
			return err
		}
		out, err = scanFlag(tx.QueryRow(`SELECT `+flagColumns+` FROM flags WHERE flag_key = ?`, in.Key))
		return err
	})
	if err != nil {
		return Flag{}, FlagEvent{}, err
	}
	return out, event, nil
}

// GetFlag reads one registry row.
func (s *Store) GetFlag(ctx context.Context, key string) (Flag, error) {
	if err := ValidateFlagKey(key); err != nil {
		return Flag{}, err
	}
	return scanFlag(s.db.QueryRowContext(ctx, `SELECT `+flagColumns+` FROM flags WHERE flag_key = ?`, strings.TrimSpace(key)))
}

// ListFlags returns registry rows ordered by key, optionally filtered by status.
func (s *Store) ListFlags(ctx context.Context, status string) ([]Flag, error) {
	status = strings.TrimSpace(status)
	if status != "" && !ValidFlagStatus(status) {
		return nil, fmt.Errorf("%w: flag status %q", ErrInvalid, status)
	}
	q := `SELECT ` + flagColumns + ` FROM flags`
	args := []any{}
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY flag_key`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Flag{}
	for rows.Next() {
		f, err := scanFlag(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// TransitionFlag applies one legal state-machine edge and appends its audit
// event in the same transaction.
func (s *Store) TransitionFlag(ctx context.Context, in FlagTransitionInput) (Flag, FlagEvent, error) {
	in.Key = strings.TrimSpace(in.Key)
	in.To = strings.TrimSpace(in.To)
	in.Actor = strings.TrimSpace(in.Actor)
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Actor == "" || in.Reason == "" {
		return Flag{}, FlagEvent{}, ErrFlagAuditRequired
	}
	if !ValidFlagStatus(in.To) {
		return Flag{}, FlagEvent{}, fmt.Errorf("%w: target status %q", ErrInvalid, in.To)
	}
	meta, err := normalizeJSON(in.MetadataJSON, 8192)
	if err != nil {
		return Flag{}, FlagEvent{}, err
	}
	var out Flag
	var event FlagEvent
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanFlag(tx.QueryRow(`SELECT `+flagColumns+` FROM flags WHERE flag_key = ?`, in.Key))
		if err != nil {
			return err
		}
		if !CanTransitionFlag(cur.Status, in.To) {
			return fmt.Errorf("%w: %s -> %s", ErrInvalidFlagTransition, cur.Status, in.To)
		}
		if cur.ExpiresAtMS <= 0 {
			return ErrFlagExpiryRequired
		}
		if in.To == FlagStatusShadow || in.To == FlagStatusCanary || in.To == FlagStatusOn {
			if cur.ExpiresAtMS <= s.nowMS() {
				return fmt.Errorf("%w: flag %q expired at %s", ErrFlagExpiryRequired, cur.Key, cur.ExpiresAt())
			}
			if cur.CleanupPointer == "" {
				return fmt.Errorf("%w: flag %q has no cleanup pointer", ErrInvalid, cur.Key)
			}
		}
		now := s.nowMS()
		if _, err := tx.Exec(`UPDATE flags SET status = ?, updated_at_ms = ? WHERE flag_key = ? AND status = ?`,
			in.To, now, cur.Key, cur.Status); err != nil {
			return err
		}
		event, err = appendFlagEventTx(tx, cur.Key, "transition", cur.Status, in.To, in.Actor, in.Reason, meta, now)
		if err != nil {
			return err
		}
		out, err = scanFlag(tx.QueryRow(`SELECT `+flagColumns+` FROM flags WHERE flag_key = ?`, cur.Key))
		return err
	})
	if err != nil {
		return Flag{}, FlagEvent{}, err
	}
	return out, event, nil
}

// KillSwitchFlag is the emergency off edge. It requires a trusted identity and
// non-empty reason, and writes the audit event in the same transaction: if the
// event insert fails, the status change rolls back.
func (s *Store) KillSwitchFlag(ctx context.Context, in FlagKillSwitchInput) (Flag, FlagEvent, error) {
	in.Key = strings.TrimSpace(in.Key)
	in.Actor = strings.TrimSpace(in.Actor)
	in.Reason = strings.TrimSpace(in.Reason)
	if !in.Trusted || in.Actor == "" {
		return Flag{}, FlagEvent{}, ErrFlagUntrustedActor
	}
	if in.Reason == "" {
		return Flag{}, FlagEvent{}, ErrFlagAuditRequired
	}
	meta, err := normalizeJSON(in.MetadataJSON, 8192)
	if err != nil {
		return Flag{}, FlagEvent{}, err
	}
	var out Flag
	var event FlagEvent
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanFlag(tx.QueryRow(`SELECT `+flagColumns+` FROM flags WHERE flag_key = ?`, in.Key))
		if err != nil {
			return err
		}
		if cur.Status == FlagStatusRemoved {
			return fmt.Errorf("%w: flag %q is removed", ErrConflict, cur.Key)
		}
		now := s.nowMS()
		if _, err := tx.Exec(`UPDATE flags SET status = ?, updated_at_ms = ? WHERE flag_key = ?`,
			FlagStatusOff, now, cur.Key); err != nil {
			return err
		}
		event, err = appendFlagEventTx(tx, cur.Key, "kill_switch", cur.Status, FlagStatusOff,
			in.Actor, in.Reason, meta, now)
		if err != nil {
			return err
		}
		out, err = scanFlag(tx.QueryRow(`SELECT `+flagColumns+` FROM flags WHERE flag_key = ?`, cur.Key))
		return err
	})
	if err != nil {
		return Flag{}, FlagEvent{}, err
	}
	return out, event, nil
}

// ListFlagEvents returns audit rows for one flag (or all when key is empty),
// newest first.
func (s *Store) ListFlagEvents(ctx context.Context, key string, limit int) ([]FlagEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT ` + flagEventColumns + ` FROM flag_events`
	args := []any{}
	if strings.TrimSpace(key) != "" {
		q += ` WHERE flag_key = ?`
		args = append(args, strings.TrimSpace(key))
	}
	q += ` ORDER BY event_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FlagEvent{}
	for rows.Next() {
		e, err := scanFlagEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// FlagEventVersion is the cache-invalidation watermark: the largest event id.
func (s *Store) FlagEventVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(event_id), 0) FROM flag_events`).Scan(&v)
	return v, err
}

// RecordDeployment injects a flag snapshot from another repository into the
// deployments table. The snapshot version is content-addressed over the
// snapshot document; a mismatch is rejected rather than recorded as a lie.
func (s *Store) RecordDeployment(ctx context.Context, in Deployment) (Deployment, error) {
	in.DeploymentID = strings.TrimSpace(in.DeploymentID)
	in.Repo = strings.TrimSpace(in.Repo)
	in.Environment = strings.TrimSpace(in.Environment)
	in.FlagSnapshotVersion = strings.TrimSpace(in.FlagSnapshotVersion)
	in.AppliedBy = strings.TrimSpace(in.AppliedBy)
	if in.DeploymentID == "" {
		return Deployment{}, fmt.Errorf("%w: deployment_id is required", ErrInvalid)
	}
	if in.FlagSnapshotVersion == "" {
		return Deployment{}, fmt.Errorf("%w: flag_snapshot_version is required", ErrInvalid)
	}
	snap, err := normalizeJSON(in.FlagSnapshotJSON, 1<<20)
	if err != nil {
		return Deployment{}, err
	}
	digest, err := CanonicalJSONDigest(snap)
	if err != nil {
		return Deployment{}, err
	}
	if digest != in.FlagSnapshotVersion {
		return Deployment{}, fmt.Errorf("%w: flag snapshot version %q != content digest %q",
			ErrConflict, in.FlagSnapshotVersion, digest)
	}
	meta, err := normalizeJSON(in.MetadataJSON, 4096)
	if err != nil {
		return Deployment{}, err
	}
	if in.DeployedAtMS <= 0 {
		in.DeployedAtMS = s.nowMS()
	}
	if in.AppliedBy == "" {
		in.AppliedBy = "deploy"
	}
	in.FlagSnapshotJSON = snap
	in.MetadataJSON = meta
	_, err = s.db.ExecContext(ctx, `INSERT INTO deployments
		(deployment_id, repo, environment, commit_sha, flag_snapshot_version,
		 flag_snapshot_json, deployed_at_ms, applied_by, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.DeploymentID, in.Repo, in.Environment, in.CommitSHA,
		in.FlagSnapshotVersion, in.FlagSnapshotJSON, in.DeployedAtMS, in.AppliedBy, in.MetadataJSON)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return Deployment{}, fmt.Errorf("%w: deployment %q", ErrConflict, in.DeploymentID)
		}
		return Deployment{}, err
	}
	return in, nil
}

// LatestDeployment returns the newest snapshot for a repo/environment.
func (s *Store) LatestDeployment(ctx context.Context, repo, environment string) (Deployment, error) {
	q := `SELECT deployment_id, repo, environment, commit_sha, flag_snapshot_version,
		flag_snapshot_json, deployed_at_ms, applied_by, metadata_json FROM deployments`
	args := []any{}
	where := []string{}
	if strings.TrimSpace(repo) != "" {
		where = append(where, "repo = ?")
		args = append(args, strings.TrimSpace(repo))
	}
	if strings.TrimSpace(environment) != "" {
		where = append(where, "environment = ?")
		args = append(args, strings.TrimSpace(environment))
	}
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY deployed_at_ms DESC, deployment_id DESC LIMIT 1"
	var d Deployment
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&d.DeploymentID, &d.Repo, &d.Environment,
		&d.CommitSHA, &d.FlagSnapshotVersion, &d.FlagSnapshotJSON, &d.DeployedAtMS, &d.AppliedBy, &d.MetadataJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return Deployment{}, ErrNotFound
	}
	return d, err
}

// FlagMetrics computes live/active/expired inventory counts at nowMS.
func (s *Store) FlagMetrics(ctx context.Context, nowMS int64) (FlagMetrics, error) {
	if nowMS <= 0 {
		nowMS = s.nowMS()
	}
	out := FlagMetrics{NowMS: nowMS, ByStatus: map[string]int{}, ByType: map[string]int{}}
	rows, err := s.db.QueryContext(ctx, `SELECT flag_type, status, expires_at_ms FROM flags`)
	if err != nil {
		return FlagMetrics{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var typ, status string
		var expires int64
		if err := rows.Scan(&typ, &status, &expires); err != nil {
			return FlagMetrics{}, err
		}
		out.Total++
		out.ByStatus[status]++
		out.ByType[typ]++
		if status != FlagStatusRemoved {
			out.Live++
		}
		if status == FlagStatusShadow || status == FlagStatusCanary || status == FlagStatusOn {
			out.Active++
		}
		if status == FlagStatusCleanup {
			out.CleanupPending++
		}
		if expires > 0 && expires <= nowMS && status != FlagStatusCleanup && status != FlagStatusRemoved {
			out.Expired++
		}
	}
	return out, rows.Err()
}

// RecordFlagMetrics writes the inventory into the shared metrics_samples table
// (the same table used by branch/dash metrics). It is idempotent for one nowMS.
func (s *Store) RecordFlagMetrics(ctx context.Context, nowMS int64) (FlagMetrics, error) {
	m, err := s.FlagMetrics(ctx, nowMS)
	if err != nil {
		return FlagMetrics{}, err
	}
	rows := []struct {
		metric string
		value  float64
		labels string
	}{
		{"flags_total", float64(m.Total), "{}"},
		{"flags_live", float64(m.Live), "{}"},
		{"flags_active", float64(m.Active), "{}"},
		{"flags_expired", float64(m.Expired), "{}"},
		{"flags_cleanup_pending", float64(m.CleanupPending), "{}"},
	}
	statuses := make([]string, 0, len(m.ByStatus))
	for k := range m.ByStatus {
		statuses = append(statuses, k)
	}
	sort.Strings(statuses)
	for _, st := range statuses {
		rows = append(rows, struct {
			metric string
			value  float64
			labels string
		}{"flags_status", float64(m.ByStatus[st]), fmt.Sprintf(`{"status":%q}`, st)})
	}
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO metrics_samples
				(observed_at, source, subject, metric, value, labels_json)
				VALUES (?, 'flags', 'registry', ?, ?, ?)`, m.NowMS, r.metric, r.value, r.labels); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return FlagMetrics{}, err
	}
	return m, nil
}

// FlagSnapshotPayload is the canonical content hashed into a snapshot version.
// It deliberately excludes generated_at so the same inventory has one version.
type FlagSnapshotPayload struct {
	Schema string `json:"schema"`
	Flags  []Flag `json:"flags"`
}

// MarshalFlagSnapshotPayload returns the canonical snapshot payload: flags
// sorted by key and fixed schema. Deployment rows store exactly these bytes.
func MarshalFlagSnapshotPayload(flags []Flag) ([]byte, error) {
	flags = append([]Flag(nil), flags...)
	sort.Slice(flags, func(i, j int) bool { return flags[i].Key < flags[j].Key })
	return json.Marshal(FlagSnapshotPayload{Schema: "bridge.flags/v1", Flags: flags})
}

// SnapshotVersion hashes the canonical payload for flags.
func SnapshotVersion(flags []Flag) (string, error) {
	b, err := MarshalFlagSnapshotPayload(flags)
	if err != nil {
		return "", err
	}
	return CanonicalJSONDigest(string(b))
}
