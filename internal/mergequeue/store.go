// Package mergequeue implements the serial merge queue and the combined-tree
// gate for integration branches.
//
// Merge state lives in the unified bridge.db using additive merge_* tables
// installed by a timestamped bridgedb migration. There is no second queue
// database: lane-queue.db is refused before touching the filesystem.
package mergequeue

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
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
)

var (
	ErrSmokeMissing = errors.New("mergequeue: smoke registration missing")
	ErrInvalidEntry = errors.New("mergequeue: invalid entry")
	ErrLeaseHeld    = errors.New("mergequeue: merge lease held")
	ErrLeaseLost    = errors.New("mergequeue: merge lease lost")
	ErrEmptyQueue   = errors.New("mergequeue: no queued merge entries")
	ErrLegacyDBPath = errors.New("mergequeue: legacy lane-queue.db path is rejected")
)

// DefaultPath is the unified bridge.db (BRIDGE_DB / BRIDGE_STATE_DIR). The
// legacy BRIDGE_LANE_QUEUE and BRIDGE_MERGE_QUEUE_DB variables no longer
// influence merge queue state; tests/CLI may still pass an explicit bridge.db
// path, and Open refuses it if the basename is lane-queue.db.
func DefaultPath() string {
	return bridgedb.DefaultPath()
}

func isLegacyLaneQueueDBPath(path string) bool {
	return strings.EqualFold(filepath.Base(filepath.Clean(path)), "lane-queue.db")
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

// Store is a handle to the merge tables in the unified bridge.db.
type Store struct {
	db      *sql.DB
	path    string
	unified *bridgedb.Store
}

// Open opens the unified bridge.db (applying pending migrations) and binds the
// merge tables through the shared handle. A legacy lane-queue.db path is
// refused before any filesystem access or directory creation.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultPath()
	}
	if isLegacyLaneQueueDBPath(path) {
		return nil, fmt.Errorf("%w: %s (use BRIDGE_DB/bridge.db)", ErrLegacyDBPath, path)
	}
	unified, err := bridgedb.Open(context.Background(), bridgedb.Options{
		Path:       path,
		Role:       "mergequeue",
		Source:     bridgedb.SourceBridge,
		NoRegister: true,
	})
	if err != nil {
		return nil, fmt.Errorf("mergequeue: open unified bridge.db: %w", err)
	}
	return &Store{db: unified.SQL(), path: unified.Path(), unified: unified}, nil
}

// Close releases the unified database handle.
func (s *Store) Close() error {
	if s == nil || s.unified == nil {
		return nil
	}
	return s.unified.Close()
}

// Path returns the unified database path (for reports/evidence).
func (s *Store) Path() string { return s.path }

func (s *Store) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if s.unified == nil {
		return fmt.Errorf("mergequeue: store is not opened on bridge.db")
	}
	return s.unified.WithTx(ctx, fn)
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
	var out Entry
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO merge_queue
				(repo, branch, head_sha, lane_id, priority, smoke_ref, state, enqueued_at_ms, updated_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, 'queued', ?, ?)
			ON CONFLICT(repo, branch, head_sha) DO UPDATE SET
				updated_at_ms = excluded.updated_at_ms`,
			repo, branch, head, strings.TrimSpace(req.LaneID), prio, req.Smoke, nowMS, nowMS); err != nil {
			return fmt.Errorf("mergequeue: enqueue: %w", err)
		}
		e, err := entryByKey(ctx, tx, repo, branch, head)
		if err != nil {
			return err
		}
		out = e
		return nil
	})
	if err != nil {
		return Entry{}, err
	}
	return out, nil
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

type rowQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func entryByKey(ctx context.Context, q rowQueryer, repo, branch, head string) (Entry, error) {
	row := q.QueryRowContext(ctx, `SELECT `+entryColumns+` FROM merge_queue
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
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE merge_queue
			SET state = ?, eject_class = ?, eject_reason = ?, result_json = ?,
			    updated_at_ms = ?, attempts = attempts + CASE WHEN ? = 'running' THEN 1 ELSE 0 END
			WHERE id = ?`,
			state, ejectClass, ejectReason, resultJSON, now.UnixMilli(), state, id); err != nil {
			return fmt.Errorf("mergequeue: update entry %d: %w", id, err)
		}
		return nil
	})
}

// SetBatch records the batch id for entries.
func (s *Store) SetBatch(ctx context.Context, ids []int64, batchID string, now time.Time) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE merge_queue SET batch_id = ?, updated_at_ms = ? WHERE id = ?`,
				batchID, now.UnixMilli(), id); err != nil {
				return err
			}
		}
		return nil
	})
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
	var out Lease
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		nowMS := now.UnixMilli()
		var cur Lease
		err := tx.QueryRowContext(ctx, `SELECT repo, owner, acquired_at_ms, heartbeat_at_ms, expires_at_ms
			FROM merge_leases WHERE repo = ?`, repo).
			Scan(&cur.Repo, &cur.Owner, &cur.AcquiredAt, &cur.HeartbeatAt, &cur.ExpiresAt)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			cur = Lease{Repo: repo, Owner: owner, AcquiredAt: nowMS, HeartbeatAt: nowMS, ExpiresAt: nowMS + ttl.Milliseconds()}
			if _, err := tx.ExecContext(ctx, `INSERT INTO merge_leases
				(repo, owner, acquired_at_ms, heartbeat_at_ms, expires_at_ms) VALUES (?, ?, ?, ?, ?)`,
				repo, owner, cur.AcquiredAt, cur.HeartbeatAt, cur.ExpiresAt); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO merge_lease_events
				(repo, at_ms, kind, owner, expires_at_ms) VALUES (?, ?, 'acquired', ?, ?)`,
				repo, nowMS, owner, cur.ExpiresAt); err != nil {
				return err
			}
			out = cur
		case err != nil:
			return err
		case cur.ExpiresAt > nowMS && cur.Owner != owner:
			out = cur
			return fmt.Errorf("%w: owner=%s expires_at_ms=%d", ErrLeaseHeld, cur.Owner, cur.ExpiresAt)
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
				return err
			}
			kind := "renewed"
			if taken {
				kind = "taken-over"
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO merge_lease_events
				(repo, at_ms, kind, owner, prev_owner, expires_at_ms) VALUES (?, ?, ?, ?, ?, ?)`,
				repo, nowMS, kind, owner, prev, cur.ExpiresAt); err != nil {
				return err
			}
			out = cur
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrLeaseHeld) {
			return out, err
		}
		return Lease{}, err
	}
	return out, nil
}

// RenewLease extends a lease owned by owner.
func (s *Store) RenewLease(ctx context.Context, repo, owner string, ttl time.Duration, now time.Time) (Lease, error) {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	var out Lease
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE merge_leases SET heartbeat_at_ms = ?, expires_at_ms = ?
			WHERE repo = ? AND owner = ?`, now.UnixMilli(), now.Add(ttl).UnixMilli(), repo, owner)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrLeaseLost
		}
		l, err := scanLease(tx.QueryRowContext(ctx, `SELECT repo, owner, acquired_at_ms, heartbeat_at_ms, expires_at_ms
			FROM merge_leases WHERE repo = ?`, repo))
		if err != nil {
			return err
		}
		out = l
		return nil
	})
	if err != nil {
		return Lease{}, err
	}
	return out, nil
}

func scanLease(sc interface{ Scan(...any) error }) (Lease, error) {
	var l Lease
	err := sc.Scan(&l.Repo, &l.Owner, &l.AcquiredAt, &l.HeartbeatAt, &l.ExpiresAt)
	return l, err
}

// ReleaseLease drops the lease when owned by owner. Releasing an expired lease
// owned by someone else is a no-op (never steals).
func (s *Store) ReleaseLease(ctx context.Context, repo, owner string, now time.Time) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM merge_leases WHERE repo = ? AND owner = ?`, repo, owner)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO merge_lease_events
				(repo, at_ms, kind, owner) VALUES (?, ?, 'released', ?)`, repo, now.UnixMilli(), owner); err != nil {
				return err
			}
		}
		return nil
	})
}

// Lease returns the current lease or sql.ErrNoRows.
func (s *Store) Lease(ctx context.Context, repo string) (Lease, error) {
	return scanLease(s.db.QueryRowContext(ctx, `SELECT repo, owner, acquired_at_ms, heartbeat_at_ms, expires_at_ms
		FROM merge_leases WHERE repo = ?`, repo))
}

type batchState struct {
	Size        int `json:"size"`
	GreenStreak int `json:"green_streak"`
}

func metaKey(repo string) string { return "batch:" + repo }

func loadBatchState(ctx context.Context, q rowQueryer, repo string, max int) (batchState, error) {
	st := batchState{Size: max}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM merge_meta WHERE key = ?`, metaKey(repo)).Scan(&raw)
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
	st, err := loadBatchState(ctx, s.db, repo, max)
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
	next := 0
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		st, err := loadBatchState(ctx, tx, repo, max)
		if err != nil {
			return err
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
		if _, err := tx.ExecContext(ctx, `INSERT INTO merge_meta(key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaKey(repo), string(raw)); err != nil {
			return err
		}
		next = st.Size
		return nil
	})
	if err != nil {
		return 0, err
	}
	return next, nil
}

// Pause/Resume are used when the integration baseline itself is red.
func (s *Store) SetPaused(ctx context.Context, repo, reason string, paused bool) error {
	v := ""
	if paused {
		v = reason
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO merge_meta(key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, "paused:"+repo, v)
		return err
	})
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
	return s.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO merge_runs
			(run_id, repo, mode, base_sha, batch_json, result_json, gate_source, started_at_ms, finished_at_ms, conclusion)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			runID, repo, mode, baseSHA, batchJSON, resultJSON, gateSource,
			started.UnixMilli(), finished.UnixMilli(), conclusion)
		return err
	})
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
