// Package mergequeue implements the serial merge queue and the combined-tree
// gate for integration branches.
//
// It deliberately extends the existing lane queue's durable SQLite database
// (lanequeue.DefaultPath) with merge-specific additive tables instead of
// creating a second queue or bumping the unified bridge.db schema version
// (which would collide with the in-flight schema work). The queue, lease and
// run result live in one WAL database and are safe across processes.
package mergequeue

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

const (
	PriorityP0 = "P0"
	PriorityP1 = "P1"
	PriorityP2 = "P2"

	StateQueued    = "queued"
	StateRunning   = "running"
	StatePassed    = "passed"
	StateEjected   = "ejected"
	StateBlocked   = "blocked"
	StateMerged    = "merged"
	StateCancelled = "cancelled"

	DefaultBatchMax  = 5
	batchGreenStreak = 5
	sqliteBusyMS     = 5000
)

var (
	ErrSmokeMissing = errors.New("mergequeue: smoke registration missing")
	ErrInvalidEntry = errors.New("mergequeue: invalid entry")
	ErrLeaseHeld    = errors.New("mergequeue: merge lease held")
	ErrLeaseLost    = errors.New("mergequeue: merge lease lost")
	ErrEmptyQueue   = errors.New("mergequeue: no queued merge entries")
)

// DefaultPath is the queue database. It intentionally reuses the lane queue's
// single SQLite file; merge tables are additive and namespaced.
func DefaultPath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_MERGE_QUEUE_DB")); p != "" {
		return p
	}
	return lanequeue.DefaultPath()
}

// SmokeRegistration is the enqueue precondition. A merge entry may not enter
// the queue without a passing smoke record pinned to the same branch and head.
type SmokeRegistration struct {
	Branch  string `json:"branch"`
	Head    string `json:"head"`
	Command string `json:"command"`
	Result  string `json:"result"`
}

// Entry is one queued merge candidate (branch pinned at a head SHA).
type Entry struct {
	ID           int64  `json:"id"`
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	HeadSHA      string `json:"head_sha"`
	LaneID       string `json:"lane_id"`
	Priority     string `json:"priority"`
	SmokeRef     string `json:"smoke_ref"`
	State        string `json:"state"`
	EnqueuedAtMS int64  `json:"enqueued_at_ms"`
	UpdatedAtMS  int64  `json:"updated_at_ms"`
	BatchID      string `json:"batch_id,omitempty"`
	EjectReason  string `json:"eject_reason,omitempty"`
	EjectClass   string `json:"eject_class,omitempty"`
	ResultJSON   string `json:"result_json,omitempty"`
	Attempts     int    `json:"attempts"`
}

// Age is the queue age used for ordering after priority.
func (e Entry) Age(now time.Time) time.Duration {
	return now.Sub(time.UnixMilli(e.EnqueuedAtMS))
}

// Lease is the single-writer merge lock for one repository/integration target.
type Lease struct {
	Repo        string `json:"repo"`
	Owner       string `json:"owner"`
	AcquiredAt  int64  `json:"acquired_at_ms"`
	HeartbeatAt int64  `json:"heartbeat_at_ms"`
	ExpiresAt   int64  `json:"expires_at_ms"`
	PrevOwner   string `json:"prev_owner,omitempty"`
	TakenOver   bool   `json:"taken_over,omitempty"`
}

// Expired reports whether the lease may be taken over at now.
func (l Lease) Expired(now time.Time) bool { return l.ExpiresAt <= now.UnixMilli() }

// Store is a handle to the merge tables in the shared queue database.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens (and additively migrates) the merge tables.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("mergequeue: mkdir db dir: %w", err)
	}
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", sqliteBusyMS))
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Set("_txlock", "immediate")
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("mergequeue: open db: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path}
	if err := s.init(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// Path returns the database path (for reports/evidence).
func (s *Store) Path() string { return s.path }

const schemaSQL = `
CREATE TABLE IF NOT EXISTS merge_queue (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	repo TEXT NOT NULL,
	branch TEXT NOT NULL,
	head_sha TEXT NOT NULL,
	lane_id TEXT NOT NULL DEFAULT '',
	priority TEXT NOT NULL DEFAULT 'P1' CHECK (priority IN ('P0','P1','P2')),
	smoke_ref TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','passed','ejected','blocked','merged','cancelled')),
	enqueued_at_ms INTEGER NOT NULL,
	updated_at_ms INTEGER NOT NULL,
	batch_id TEXT NOT NULL DEFAULT '',
	eject_reason TEXT NOT NULL DEFAULT '',
	eject_class TEXT NOT NULL DEFAULT '',
	result_json TEXT NOT NULL DEFAULT '{}',
	attempts INTEGER NOT NULL DEFAULT 0,
	UNIQUE(repo, branch, head_sha)
);
CREATE INDEX IF NOT EXISTS idx_merge_queue_order
	ON merge_queue(repo, state, priority, enqueued_at_ms, id);
CREATE TABLE IF NOT EXISTS merge_leases (
	repo TEXT PRIMARY KEY,
	owner TEXT NOT NULL,
	acquired_at_ms INTEGER NOT NULL,
	heartbeat_at_ms INTEGER NOT NULL,
	expires_at_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS merge_lease_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	repo TEXT NOT NULL,
	at_ms INTEGER NOT NULL,
	kind TEXT NOT NULL,
	owner TEXT NOT NULL,
	prev_owner TEXT NOT NULL DEFAULT '',
	expires_at_ms INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS merge_runs (
	run_id TEXT PRIMARY KEY,
	repo TEXT NOT NULL,
	mode TEXT NOT NULL,
	base_sha TEXT NOT NULL,
	batch_json TEXT NOT NULL,
	result_json TEXT NOT NULL,
	gate_source TEXT NOT NULL DEFAULT '',
	started_at_ms INTEGER NOT NULL,
	finished_at_ms INTEGER NOT NULL,
	conclusion TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS merge_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

func (s *Store) init(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("mergequeue: init schema: %w", err)
	}
	return nil
}

// ParseEntry parses "branch@head". The head is required and must look like a
// git object id (7-40 hex); the branch is never resolved implicitly.
func ParseEntry(raw string) (branch, head string, err error) {
	raw = strings.TrimSpace(raw)
	at := strings.LastIndex(raw, "@")
	if at <= 0 || at == len(raw)-1 {
		return "", "", fmt.Errorf("%w: %q must be branch@head", ErrInvalidEntry, raw)
	}
	branch = strings.TrimSpace(raw[:at])
	head = strings.TrimSpace(raw[at+1:])
	if branch == "" || strings.ContainsAny(branch, " \t\r\n") || strings.HasPrefix(branch, "-") {
		return "", "", fmt.Errorf("%w: bad branch %q", ErrInvalidEntry, branch)
	}
	if !isHexObjectID(head) {
		return "", "", fmt.Errorf("%w: bad head %q (want 7-40 hex)", ErrInvalidEntry, head)
	}
	return branch, strings.ToLower(head), nil
}

func isHexObjectID(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func normalizePriority(p string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(p)) {
	case "", PriorityP1:
		return PriorityP1, nil
	case PriorityP0:
		return PriorityP0, nil
	case PriorityP2:
		return PriorityP2, nil
	default:
		return "", fmt.Errorf("%w: priority %q (want P0|P1|P2)", ErrInvalidEntry, p)
	}
}

// ReadSmokeRegistration loads the smoke record. It accepts a path or inline
// JSON. Missing/incomplete/wrong-head registrations are refused and the branch
// is named in the error.
func ReadSmokeRegistration(branch, head, ref string) (SmokeRegistration, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return SmokeRegistration{}, fmt.Errorf("%w for branch %s: no smoke registration (-smoke)", ErrSmokeMissing, branch)
	}
	var raw []byte
	if strings.HasPrefix(ref, "{") {
		raw = []byte(ref)
	} else {
		b, err := os.ReadFile(ref)
		if err != nil {
			return SmokeRegistration{}, fmt.Errorf("%w for branch %s: read %s: %v", ErrSmokeMissing, branch, ref, err)
		}
		raw = b
	}
	var reg SmokeRegistration
	if err := json.Unmarshal(raw, &reg); err != nil {
		return SmokeRegistration{}, fmt.Errorf("%w for branch %s: bad smoke JSON: %v", ErrSmokeMissing, branch, err)
	}
	if strings.TrimSpace(reg.Branch) != branch {
		return SmokeRegistration{}, fmt.Errorf("%w for branch %s: registration branch %q", ErrSmokeMissing, branch, reg.Branch)
	}
	if !strings.EqualFold(strings.TrimSpace(reg.Head), head) {
		return SmokeRegistration{}, fmt.Errorf("%w for branch %s: registration head %q != %q", ErrSmokeMissing, branch, reg.Head, head)
	}
	if !strings.EqualFold(strings.TrimSpace(reg.Result), "pass") {
		return SmokeRegistration{}, fmt.Errorf("%w for branch %s: registration result %q is not pass", ErrSmokeMissing, branch, reg.Result)
	}
	if strings.TrimSpace(reg.Command) == "" {
		return SmokeRegistration{}, fmt.Errorf("%w for branch %s: registration has no smoke command", ErrSmokeMissing, branch)
	}
	return reg, nil
}

// EnqueueRequest is one validated merge entry.
type EnqueueRequest struct {
	Repo     string
	Entry    string // branch@head
	LaneID   string
	Priority string
	Smoke    string // path or inline JSON registration
	Now      time.Time
}

// Enqueue validates and inserts (idempotently) one merge entry.
func (s *Store) Enqueue(ctx context.Context, req EnqueueRequest) (Entry, error) {
	repo := strings.TrimSpace(req.Repo)
	if repo == "" {
		return Entry{}, fmt.Errorf("%w: repo is required", ErrInvalidEntry)
	}
	branch, head, err := ParseEntry(req.Entry)
	if err != nil {
		return Entry{}, err
	}
	prio, err := normalizePriority(req.Priority)
	if err != nil {
		return Entry{}, err
	}
	if _, err := ReadSmokeRegistration(branch, head, req.Smoke); err != nil {
		return Entry{}, err
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMS := now.UnixMilli()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO merge_queue
			(repo, branch, head_sha, lane_id, priority, smoke_ref, state, enqueued_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, 'queued', ?, ?)
		ON CONFLICT(repo, branch, head_sha) DO UPDATE SET
			updated_at_ms = excluded.updated_at_ms`,
		repo, branch, head, strings.TrimSpace(req.LaneID), prio, req.Smoke, nowMS, nowMS)
	if err != nil {
		return Entry{}, fmt.Errorf("mergequeue: enqueue: %w", err)
	}
	return s.entryByKey(ctx, repo, branch, head)
}

const entryColumns = `id, repo, branch, head_sha, lane_id, priority, smoke_ref, state,
	enqueued_at_ms, updated_at_ms, batch_id, eject_reason, eject_class, result_json, attempts`

func scanEntry(sc interface{ Scan(...any) error }) (Entry, error) {
	var e Entry
	err := sc.Scan(&e.ID, &e.Repo, &e.Branch, &e.HeadSHA, &e.LaneID, &e.Priority,
		&e.SmokeRef, &e.State, &e.EnqueuedAtMS, &e.UpdatedAtMS, &e.BatchID,
		&e.EjectReason, &e.EjectClass, &e.ResultJSON, &e.Attempts)
	return e, err
}

func (s *Store) entryByKey(ctx context.Context, repo, branch, head string) (Entry, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+entryColumns+` FROM merge_queue
		WHERE repo = ? AND branch = ? AND head_sha = ?`, repo, branch, head)
	e, err := scanEntry(row)
	if err != nil {
		return Entry{}, fmt.Errorf("mergequeue: load entry: %w", err)
	}
	return e, nil
}

// List returns entries for a repo, optionally filtered by state, in queue
// order: P0 first, then age (FIFO), then id.
func (s *Store) List(ctx context.Context, repo, state string, limit int) ([]Entry, error) {
	q := `SELECT ` + entryColumns + ` FROM merge_queue WHERE repo = ?`
	args := []any{repo}
	if strings.TrimSpace(state) != "" {
		q += ` AND state = ?`
		args = append(args, state)
	}
	q += ` ORDER BY CASE priority WHEN 'P0' THEN 0 WHEN 'P1' THEN 1 ELSE 2 END ASC,
		enqueued_at_ms ASC, id ASC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("mergequeue: list: %w", err)
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetState updates one entry and optionally records the ejection/result.
func (s *Store) SetState(ctx context.Context, id int64, state, ejectClass, ejectReason, resultJSON string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE merge_queue
		SET state = ?, eject_class = ?, eject_reason = ?, result_json = ?,
		    updated_at_ms = ?, attempts = attempts + CASE WHEN ? = 'running' THEN 1 ELSE 0 END
		WHERE id = ?`,
		state, ejectClass, ejectReason, resultJSON, now.UnixMilli(), state, id)
	if err != nil {
		return fmt.Errorf("mergequeue: update entry %d: %w", id, err)
	}
	return nil
}

// SetBatch records the batch id for entries.
func (s *Store) SetBatch(ctx context.Context, ids []int64, batchID string, now time.Time) error {
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `UPDATE merge_queue SET batch_id = ?, updated_at_ms = ? WHERE id = ?`,
			batchID, now.UnixMilli(), id); err != nil {
			return err
		}
	}
	return nil
}

// AcquireLease takes the single-writer merge lease. An expired lease is taken
// over (previous owner is recorded). A live lease returns ErrLeaseHeld with the
// holder in Lease.
func (s *Store) AcquireLease(ctx context.Context, repo, owner string, ttl time.Duration, now time.Time) (Lease, error) {
	if strings.TrimSpace(owner) == "" {
		return Lease{}, fmt.Errorf("mergequeue: lease owner is required")
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Lease{}, err
	}
	defer tx.Rollback()
	nowMS := now.UnixMilli()
	var cur Lease
	err = tx.QueryRowContext(ctx, `SELECT repo, owner, acquired_at_ms, heartbeat_at_ms, expires_at_ms
		FROM merge_leases WHERE repo = ?`, repo).
		Scan(&cur.Repo, &cur.Owner, &cur.AcquiredAt, &cur.HeartbeatAt, &cur.ExpiresAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		cur = Lease{Repo: repo, Owner: owner, AcquiredAt: nowMS, HeartbeatAt: nowMS, ExpiresAt: nowMS + ttl.Milliseconds()}
		if _, err := tx.ExecContext(ctx, `INSERT INTO merge_leases
			(repo, owner, acquired_at_ms, heartbeat_at_ms, expires_at_ms) VALUES (?, ?, ?, ?, ?)`,
			repo, owner, cur.AcquiredAt, cur.HeartbeatAt, cur.ExpiresAt); err != nil {
			return Lease{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO merge_lease_events
			(repo, at_ms, kind, owner, expires_at_ms) VALUES (?, ?, 'acquired', ?, ?)`,
			repo, nowMS, owner, cur.ExpiresAt); err != nil {
			return Lease{}, err
		}
	case err != nil:
		return Lease{}, err
	case cur.ExpiresAt > nowMS && cur.Owner != owner:
		if err := tx.Commit(); err != nil {
			return Lease{}, err
		}
		return cur, fmt.Errorf("%w: owner=%s expires_at_ms=%d", ErrLeaseHeld, cur.Owner, cur.ExpiresAt)
	default:
		prev := cur.Owner
		taken := cur.ExpiresAt <= nowMS
		cur.Owner = owner
		cur.AcquiredAt = nowMS
		cur.HeartbeatAt = nowMS
		cur.ExpiresAt = nowMS + ttl.Milliseconds()
		cur.PrevOwner = prev
		cur.TakenOver = taken
		if _, err := tx.ExecContext(ctx, `UPDATE merge_leases SET owner = ?, acquired_at_ms = ?,
			heartbeat_at_ms = ?, expires_at_ms = ? WHERE repo = ?`,
			owner, cur.AcquiredAt, cur.HeartbeatAt, cur.ExpiresAt, repo); err != nil {
			return Lease{}, err
		}
		kind := "renewed"
		if taken {
			kind = "taken-over"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO merge_lease_events
			(repo, at_ms, kind, owner, prev_owner, expires_at_ms) VALUES (?, ?, ?, ?, ?, ?)`,
			repo, nowMS, kind, owner, prev, cur.ExpiresAt); err != nil {
			return Lease{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Lease{}, err
	}
	return cur, nil
}

// RenewLease extends a lease owned by owner.
func (s *Store) RenewLease(ctx context.Context, repo, owner string, ttl time.Duration, now time.Time) (Lease, error) {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	res, err := s.db.ExecContext(ctx, `UPDATE merge_leases SET heartbeat_at_ms = ?, expires_at_ms = ?
		WHERE repo = ? AND owner = ?`, now.UnixMilli(), now.Add(ttl).UnixMilli(), repo, owner)
	if err != nil {
		return Lease{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return Lease{}, ErrLeaseLost
	}
	return s.Lease(ctx, repo)
}

// ReleaseLease drops the lease when owned by owner. Releasing an expired lease
// owned by someone else is a no-op (never steals).
func (s *Store) ReleaseLease(ctx context.Context, repo, owner string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM merge_leases WHERE repo = ? AND owner = ?`, repo, owner)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		_, err = s.db.ExecContext(ctx, `INSERT INTO merge_lease_events
			(repo, at_ms, kind, owner) VALUES (?, ?, 'released', ?)`, repo, now.UnixMilli(), owner)
	}
	return err
}

// Lease returns the current lease or sql.ErrNoRows.
func (s *Store) Lease(ctx context.Context, repo string) (Lease, error) {
	var l Lease
	err := s.db.QueryRowContext(ctx, `SELECT repo, owner, acquired_at_ms, heartbeat_at_ms, expires_at_ms
		FROM merge_leases WHERE repo = ?`, repo).
		Scan(&l.Repo, &l.Owner, &l.AcquiredAt, &l.HeartbeatAt, &l.ExpiresAt)
	return l, err
}

type batchState struct {
	Size        int `json:"size"`
	GreenStreak int `json:"green_streak"`
}

func metaKey(repo string) string { return "batch:" + repo }

func (s *Store) loadBatchState(ctx context.Context, repo string, max int) (batchState, error) {
	st := batchState{Size: max}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM merge_meta WHERE key = ?`, metaKey(repo)).Scan(&raw)
	switch {
	case err == nil:
		_ = json.Unmarshal([]byte(raw), &st)
	case errors.Is(err, sql.ErrNoRows):
	default:
		return st, err
	}
	if st.Size < 1 {
		st.Size = 1
	}
	if st.Size > max {
		st.Size = max
	}
	return st, nil
}

// EffectiveBatchSize returns the current batch size (initial 5, halved after a
// red batch, +1 after five consecutive green batches, floor 1).
func (s *Store) EffectiveBatchSize(ctx context.Context, repo string, max int) (int, string, error) {
	if max <= 0 || max > DefaultBatchMax {
		max = DefaultBatchMax
	}
	st, err := s.loadBatchState(ctx, repo, max)
	if err != nil {
		return 0, "", err
	}
	return st.Size, fmt.Sprintf("base<=%d red=halve green_streak=%d/5=+1", max, st.GreenStreak), nil
}

// RecordBatchOutcome persists the failure-rate adjustment and returns the next
// batch size. This is a deterministic policy, not an estimated cap.
func (s *Store) RecordBatchOutcome(ctx context.Context, repo string, green bool, max int) (int, error) {
	if max <= 0 || max > DefaultBatchMax {
		max = DefaultBatchMax
	}
	st, err := s.loadBatchState(ctx, repo, max)
	if err != nil {
		return 0, err
	}
	if green {
		st.GreenStreak++
		if st.GreenStreak >= batchGreenStreak && st.Size < max {
			st.Size++
			st.GreenStreak = 0
		}
	} else {
		st.GreenStreak = 0
		st.Size /= 2
		if st.Size < 1 {
			st.Size = 1
		}
	}
	raw, _ := json.Marshal(st)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO merge_meta(key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaKey(repo), string(raw)); err != nil {
		return 0, err
	}
	return st.Size, nil
}

// Pause/Resume are used when the integration baseline itself is red.
func (s *Store) SetPaused(ctx context.Context, repo, reason string, paused bool) error {
	v := ""
	if paused {
		v = reason
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO merge_meta(key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, "paused:"+repo, v)
	return err
}

// Paused returns the pause reason (empty when running).
func (s *Store) Paused(ctx context.Context, repo string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM merge_meta WHERE key = ?`, "paused:"+repo).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// RecordRun stores a run result for dashboards/check-DB ingest.
func (s *Store) RecordRun(ctx context.Context, runID, repo, mode, baseSHA, batchJSON, resultJSON, gateSource string,
	started, finished time.Time, conclusion string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO merge_runs
		(run_id, repo, mode, base_sha, batch_json, result_json, gate_source, started_at_ms, finished_at_ms, conclusion)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		runID, repo, mode, baseSHA, batchJSON, resultJSON, gateSource,
		started.UnixMilli(), finished.UnixMilli(), conclusion)
	return err
}

// NewID returns a short random identifier with a prefix.
func NewID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

// DefaultOwner names this process for the lease.
func DefaultOwner() string {
	h, _ := os.Hostname()
	return fmt.Sprintf("%s:%d", h, os.Getpid())
}
