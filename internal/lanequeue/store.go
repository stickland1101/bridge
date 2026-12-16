// Package lanequeue implements the persistent lane dispatch queue.
//
// Tickets live in SQLite (modernc.org/sqlite, pure Go) so the control-plane
// dispatcher can survive restarts and enforce depth/TTL/idempotency across
// processes. The queue only stores task specifications; conversations are
// created at dispatch time by the Dispatcher implementation.
package lanequeue

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/envsep"
)

// Ticket states.
const (
	StateQueued     = "queued"
	StateGranted    = "granted"
	StateDispatched = "dispatched"
	StateCompleted  = "completed"
	StateCancelled  = "cancelled"
	StateExpired    = "expired"
	StateFailed     = "failed"
	StateUnknown    = "unknown"
)

// Defaults from the internal lane-queue investigation (docs/lane-queue-internal-20261216.md).
const (
	DefaultMaxDepth     = 26
	DefaultHardMaxDepth = 512
	// Backtest tickets have their own queue quota so a pile of backtests can
	// never consume the production lane queue depth.
	DefaultMaxBacktestDepth     = 4
	DefaultHardMaxBacktestDepth = 64
	DefaultTTL                  = 45 * time.Minute
	DefaultGrantLease           = 2 * time.Minute
	// DefaultProgressHeartbeatTTL is the lane-progress window. Expiry of the
	// progress heartbeat releases the claim; lease/liveness expiry alone does
	// not. Kept separate from DefaultGrantLease on purpose.
	DefaultProgressHeartbeatTTL = 2 * time.Minute
	// DefaultDispatchedTTL bounds how long a ticket may sit in dispatched
	// without a completion receipt before it is marked unknown for manual
	// verification. It is deliberately not an automatic retry window.
	DefaultDispatchedTTL = 45 * time.Minute
	DefaultRetryBackoff  = 5 * time.Second
	DefaultMaxAttempts   = 5
	DefaultRetryAfter    = 5 * time.Second
	maxPromptBytes       = 1 << 20 // 1 MiB safety bound; prompts belong in taskbooks
	maxDispatchIDBytes   = 128
	maxTaskClassBytes    = 128
	maxDependsOn         = 128
	maxErrorDetailBytes  = 2048
	sqliteBusyTimeoutMS  = 5000
	sqliteReadBusyTOMS   = 2000
)

var (
	ErrQueueFull        = errors.New("lanequeue: queue full")
	ErrNotFound         = errors.New("lanequeue: ticket not found")
	ErrNotCancellable   = errors.New("lanequeue: ticket is not cancellable")
	ErrNotCompletable   = errors.New("lanequeue: ticket is not completable")
	ErrInvalid          = errors.New("lanequeue: invalid request")
	ErrDispatchConflict = errors.New("lanequeue: dispatch_id already has an unfinished dispatch in ledger")
	// ErrStaleEpoch rejects a write from an older attempt after a newer claim
	// fenced the ticket (spot/preempted lease has no warning; resource-side
	// epoch validation is the authority).
	ErrStaleEpoch = errors.New("lanequeue: stale attempt epoch")
	// ErrClaimConflict means the claim token/epoch no longer match an active
	// claim (expired, released, completed, or superseded).
	ErrClaimConflict   = errors.New("lanequeue: claim conflict")
	ErrDependencyCycle = errors.New("lanequeue: dependency cycle")
)

// QueueFullError carries backpressure details (429 semantics at the CLI/API edge).
type QueueFullError struct {
	Depth      int
	MaxDepth   int
	Tier       string
	RetryAfter time.Duration
}

func (e *QueueFullError) Error() string {
	retry := e.RetryAfter
	if retry <= 0 {
		retry = DefaultRetryAfter
	}
	tier := e.Tier
	if tier == "" {
		tier = string(envsep.TierProd)
	}
	return fmt.Sprintf("queue full (429): tier=%s depth=%d max_depth=%d retry_after=%s", tier, e.Depth, e.MaxDepth, retry)
}

func (e *QueueFullError) Unwrap() error { return ErrQueueFull }

// Options configures a Store. Zero values take safe defaults.
type Options struct {
	Path             string
	MaxDepth         int
	HardMaxDepth     int
	MaxBacktestDepth int
	DefaultTTL       time.Duration
	LedgerPath       string
	EnvPolicy        envsep.Policy
	Now              func() time.Time
	// UnifiedPath enables a best-effort shadow mirror into the unified DB.
	// Empty keeps phase-1 behavior unchanged; legacy SQLite stays authoritative.
	UnifiedPath string
	// Logf reports non-fatal unified-mirror open/write failures.
	Logf func(format string, args ...any)
}

// DefaultPath returns BRIDGE_LANE_QUEUE or ~/.local/state/bridge/lane-queue.db.
func DefaultPath() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_LANE_QUEUE")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_STATE_DIR")); v != "" {
		return filepath.Join(v, "lane-queue.db")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "bridge", "lane-queue.db")
	}
	return "/tmp/bridge-state/lane-queue.db"
}

func normalizeOptions(o Options) Options {
	if o.Path == "" {
		o.Path = DefaultPath()
	}
	if o.HardMaxDepth <= 0 {
		o.HardMaxDepth = DefaultHardMaxDepth
	}
	if o.MaxDepth <= 0 {
		o.MaxDepth = DefaultMaxDepth
	}
	if o.MaxBacktestDepth <= 0 {
		o.MaxBacktestDepth = DefaultMaxBacktestDepth
	}
	o.EnvPolicy = o.EnvPolicy.Normalize()
	if o.DefaultTTL <= 0 {
		o.DefaultTTL = DefaultTTL
	}
	if o.LedgerPath == "" {
		o.LedgerPath = dispatch.DefaultLedgerPath()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Ticket is one persisted lane task. It never stores credentials.
type Ticket struct {
	TicketID         string   `json:"ticket_id"`
	DispatchID       string   `json:"dispatch_id"`
	AgentType        string   `json:"agent_type"`
	EnvTier          string   `json:"env_tier"`
	LaneID           string   `json:"lane_id,omitempty"`
	WorkingDir       string   `json:"working_dir"`
	SessionTmp       string   `json:"session_tmp,omitempty"`
	MaxMemMB         int64    `json:"max_mem_mb,omitempty"`
	MaxCPUPct        int      `json:"max_cpu_pct,omitempty"`
	MaxDiskMB        int64    `json:"max_disk_mb,omitempty"`
	MaxRuntimeS      int      `json:"max_runtime_s,omitempty"`
	PromptRef        string   `json:"prompt_ref,omitempty"`
	Prompt           string   `json:"prompt,omitempty"`
	Model            string   `json:"model,omitempty"`
	TaskClass        string   `json:"task_class,omitempty"`
	DependsOn        []string `json:"depends_on,omitempty"`
	Priority         int      `json:"priority"`
	EstMB            int64    `json:"est_mb,omitempty"`
	RequestedBackend string   `json:"requested_backend,omitempty"`
	State            string   `json:"state"`
	Backend          string   `json:"backend,omitempty"`
	ExternalID       string   `json:"external_id,omitempty"`
	Attempts         int      `json:"attempts"`
	Epoch            int64    `json:"epoch,omitempty"`
	// ClaimToken is returned once at claim time and is never persisted raw;
	// the database stores only its SHA-256 hash.
	ClaimToken            string              `json:"claim_token,omitempty"`
	LeaseHeartbeatAtMS    LeaseHeartbeatMS    `json:"lease_heartbeat_at_ms,omitempty"`
	LeaseExpiresAtMS      int64               `json:"lease_expires_at_ms,omitempty"`
	ProgressHeartbeatAtMS ProgressHeartbeatMS `json:"progress_heartbeat_at_ms,omitempty"`
	ProgressExpiresAtMS   int64               `json:"progress_expires_at_ms,omitempty"`
	EnqueuedAtMS          int64               `json:"enqueued_at_ms"`
	DeadlineMS            int64               `json:"deadline_ms"`
	GrantedAtMS           int64               `json:"granted_at_ms,omitempty"`
	DispatchedAtMS        int64               `json:"dispatched_at_ms,omitempty"`
	FinishedAtMS          int64               `json:"finished_at_ms,omitempty"`
	NextAttemptAtMS       int64               `json:"next_attempt_at_ms,omitempty"`
	LastError             string              `json:"last_error,omitempty"`
	UpdatedAtMS           int64               `json:"updated_at_ms"`
}

// LeaseHeartbeatMS is a lease/liveness heartbeat timestamp. Distinct from
// ProgressHeartbeatMS so the two heartbeat domains cannot be mixed silently.
type LeaseHeartbeatMS int64

// ProgressHeartbeatMS is a lane-progress heartbeat timestamp.
type ProgressHeartbeatMS int64

// Event is an append-only audit row in the queue DB.
type Event struct {
	ID         int64  `json:"id"`
	TicketID   string `json:"ticket_id"`
	DispatchID string `json:"dispatch_id"`
	Kind       string `json:"kind"`
	TSMS       int64  `json:"ts_ms"`
	Detail     string `json:"detail,omitempty"`
}

// Stats summarizes queue state for list/stats/dash.
type Stats struct {
	Total            int   `json:"total"`
	Queued           int   `json:"queued"`
	Granted          int   `json:"granted"`
	Dispatched       int   `json:"dispatched"`
	Completed        int   `json:"completed"`
	Cancelled        int   `json:"cancelled"`
	Expired          int   `json:"expired"`
	Failed           int   `json:"failed"`
	Unknown          int   `json:"unknown"`
	Depth            int   `json:"depth"`
	MaxDepth         int   `json:"max_depth"`
	BacktestQueued   int   `json:"backtest_queued"`
	BacktestDepth    int   `json:"backtest_depth"`
	MaxBacktestDepth int   `json:"max_backtest_depth"`
	OldestQueuedMS   int64 `json:"oldest_queued_ms,omitempty"`
}

// EnqueueRequest describes a task to enqueue.
type EnqueueRequest struct {
	DispatchID       string
	TicketID         string
	AgentType        string
	EnvTier          string
	LaneID           string
	WorkingDir       string
	PromptRef        string
	Prompt           string
	Model            string
	Priority         int
	EstMB            int64
	RequestedBackend string
	TTL              time.Duration
	DeadlineMS       int64
	// TaskClass is forwarded metadata for the dispatcher. DependsOn is a
	// join: references (ticket_id or dispatch_id) must all reach
	// StateCompleted before this ticket is ready to dispatch; unknown
	// references count as complete and cycles are rejected at enqueue.
	TaskClass string
	DependsOn []string
}

// EnqueueResult returns the ticket plus idempotency/backpressure metadata.
type EnqueueResult struct {
	Ticket   Ticket `json:"ticket"`
	Dedup    bool   `json:"dedup"`
	Position int    `json:"position"`
	Depth    int    `json:"depth"`
}

// Store is a SQLite-backed lane queue.
type Store struct {
	db        *sql.DB
	opts      Options
	path      string
	closeOne  sync.Once
	unified   *bridgedb.Store
	mirrorMu  sync.Mutex
	mirrorErr error
}

// Open opens (and initializes) the queue database. Mutations use BEGIN
// IMMEDIATE (via _txlock=immediate) so depth checks and claims are atomic
// across processes.
func Open(opts Options) (*Store, error) {
	opts = normalizeOptions(opts)
	if opts.MaxDepth > opts.HardMaxDepth {
		return nil, fmt.Errorf("%w: max_depth %d exceeds hard limit %d", ErrInvalid, opts.MaxDepth, opts.HardMaxDepth)
	}
	if opts.MaxBacktestDepth > DefaultHardMaxBacktestDepth {
		return nil, fmt.Errorf("%w: max_backtest_depth %d exceeds hard limit %d",
			ErrInvalid, opts.MaxBacktestDepth, DefaultHardMaxBacktestDepth)
	}
	abs, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: resolve path: %w", err)
	}
	opts.Path = abs
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("lanequeue: create state dir: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(abs, false))
	if err != nil {
		return nil, fmt.Errorf("lanequeue: open sqlite: %w", err)
	}
	// One connection per process keeps in-process transactions serialized;
	// SQLite + busy_timeout handles cross-process contention.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, opts: opts, path: abs}
	if err := s.initWithRetry(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(abs, 0o600)
	_ = os.Chmod(abs+"-wal", 0o600)
	_ = os.Chmod(abs+"-shm", 0o600)
	if opts.UnifiedPath != "" {
		u, uerr := bridgedb.Open(context.Background(), bridgedb.Options{
			Path: opts.UnifiedPath, Role: "laneq",
		})
		if uerr != nil {
			opts.logf("lanequeue: unified mirror disabled: %v", uerr)
		} else if h := u.Health(context.Background()); h.Status != "ok" {
			opts.logf("lanequeue: unified mirror disabled: %s", h.DegradedReason)
			_ = u.Close()
		} else {
			s.unified = u
		}
	}
	return s, nil
}

func sqliteDSN(path string, readOnly bool) string {
	q := url.Values{}
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", sqliteReadBusyTOMS))
	} else {
		q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", sqliteBusyTimeoutMS))
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(NORMAL)")
		q.Add("_pragma", "foreign_keys(1)")
		q.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	return u.String()
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS tickets (
	ticket_id TEXT PRIMARY KEY,
	dispatch_id TEXT NOT NULL UNIQUE,
	agent_type TEXT NOT NULL,
	working_dir TEXT NOT NULL,
	prompt_ref TEXT NOT NULL DEFAULT '',
	prompt TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	priority INTEGER NOT NULL DEFAULT 0,
	est_mb INTEGER NOT NULL DEFAULT 0,
	requested_backend TEXT NOT NULL DEFAULT '',
	task_class TEXT NOT NULL DEFAULT '',
	depends_on TEXT NOT NULL DEFAULT '[]',
	state TEXT NOT NULL,
	backend TEXT NOT NULL DEFAULT '',
	external_id TEXT NOT NULL DEFAULT '',
	attempts INTEGER NOT NULL DEFAULT 0,
	epoch INTEGER NOT NULL DEFAULT 0,
	enqueued_at_ms INTEGER NOT NULL,
	deadline_ms INTEGER NOT NULL,
	granted_at_ms INTEGER NOT NULL DEFAULT 0,
	claim_token_hash TEXT NOT NULL DEFAULT '',
	lease_heartbeat_at_ms INTEGER NOT NULL DEFAULT 0,
	lease_expires_at_ms INTEGER NOT NULL DEFAULT 0,
	progress_heartbeat_at_ms INTEGER NOT NULL DEFAULT 0,
	progress_expires_at_ms INTEGER NOT NULL DEFAULT 0,
	dispatched_at_ms INTEGER NOT NULL DEFAULT 0,
	finished_at_ms INTEGER NOT NULL DEFAULT 0,
	next_attempt_at_ms INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	updated_at_ms INTEGER NOT NULL,
	env_tier TEXT NOT NULL DEFAULT 'prod',
	lane_id TEXT NOT NULL DEFAULT '',
	session_tmp TEXT NOT NULL DEFAULT '',
	max_mem_mb INTEGER NOT NULL DEFAULT 0,
	max_cpu_pct INTEGER NOT NULL DEFAULT 0,
	max_disk_mb INTEGER NOT NULL DEFAULT 0,
	max_runtime_s INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_lane_tickets_state_order
	ON tickets(state, priority DESC, enqueued_at_ms ASC, ticket_id ASC);
CREATE TABLE IF NOT EXISTS ticket_deps (
	ticket_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	depends_on TEXT NOT NULL,
	PRIMARY KEY (ticket_id, seq),
	UNIQUE (ticket_id, depends_on)
);
CREATE INDEX IF NOT EXISTS idx_lane_ticket_deps_depends_on ON ticket_deps(depends_on);
CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ticket_id TEXT NOT NULL,
	dispatch_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	ts_ms INTEGER NOT NULL,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_lane_events_ticket ON events(ticket_id, id);
CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

func (s *Store) init(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("lanequeue: init schema: %w", err)
	}
	// Additive migrations: v1 -> v2 adds task_class/depends_on
	// (backtest check/gate/post), v1/v2 -> v3 adds env-tier/lane-isolation
	// columns (backtest env separation). Both are additive and idempotent;
	// neither recreates or loses tickets.
	if err := ensureTicketColumn(ctx, s.db, "task_class", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureTicketColumn(ctx, s.db, "depends_on", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.migrateTicketColumns(ctx); err != nil {
		return err
	}
	// Schema version 3 adds the env-tier/lane-isolation columns. The
	// reference branch fix/backtest-check-gate-post-20261216 owns the
	// independent v2 task_class/depends_on migration; both migrations are
	// additive, and this upsert never downgrades a newer version.
	// The fencing epoch column is added by the same additive
	// migrateTicketColumns step (existing rows keep epoch=0 until their next
	// claim allocates a fresh fencing epoch), so it must not overwrite the
	// env-tier or other beta columns.
	// Backfill ticket_deps from the JSON depends_on column so rows written
	// by subitem1-only binaries (metadata model, no ticket_deps rows) gain
	// correct readiness gating and cycle detection after upgrade. New
	// writes in this build keep both storages in sync in one transaction.
	if err := s.backfillTicketDeps(ctx); err != nil {
		return err
	}
	// Schema version 3 is the merged superset of the v2 task-metadata and
	// v3 env-tier migrations; the upsert below never downgrades a newer
	// version (nor does this INSERT OR REPLACE touch schema_version).
	if _, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key,value) VALUES
		('max_depth',?),
		('default_ttl_ms',?)`,
		fmt.Sprint(s.opts.MaxDepth), fmt.Sprint(s.opts.DefaultTTL.Milliseconds())); err != nil {
		return fmt.Errorf("lanequeue: init meta: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO meta(key,value) VALUES
		('slot_target','13'),
		('slot_hard_max','18'),
		('slot_min','8'),
		('slot_desired','13'),
		('queue_paused','0'),
		('pause_reason',''),
		('pause_at_ms','0'),
		('refill_pending','0'),
		('refill_requested_at_ms','0'),
		('last_refill_at_ms','0'),
		('refill_deferred_req','')`); err != nil {
		return fmt.Errorf("lanequeue: init guardrail meta: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES('schema_version','3')
		ON CONFLICT(key) DO UPDATE SET value=CASE
			WHEN CAST(meta.value AS INTEGER) < 3 THEN excluded.value
			ELSE meta.value END`); err != nil {
		return fmt.Errorf("lanequeue: init schema_version: %w", err)
	}
	return nil
}

// backfillTicketDeps copies any JSON-column depends_on references that
// are missing from ticket_deps (INSERT OR IGNORE keeps it idempotent).
func (s *Store) backfillTicketDeps(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT ticket_id, depends_on FROM tickets WHERE depends_on NOT IN ('','[]')`)
	if err != nil {
		return fmt.Errorf("lanequeue: backfill deps scan: %w", err)
	}
	type row struct {
		ticketID string
		deps     []string
	}
	var pending []row
	for rows.Next() {
		var ticketID, raw string
		if err := rows.Scan(&ticketID, &raw); err != nil {
			rows.Close()
			return fmt.Errorf("lanequeue: backfill deps scan: %w", err)
		}
		if deps := parseDependsOn(raw); len(deps) > 0 {
			pending = append(pending, row{ticketID: ticketID, deps: deps})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("lanequeue: backfill deps scan: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("lanequeue: backfill deps scan: %w", err)
	}
	for _, r := range pending {
		for seq, dep := range r.deps {
			if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO ticket_deps(ticket_id, seq, depends_on) VALUES(?,?,?)`, r.ticketID, seq, dep); err != nil {
				return fmt.Errorf("lanequeue: backfill deps insert: %w", err)
			}
		}
	}
	return nil
}

// initWithRetry serializes first-use schema creation when several laneq
// processes discover the same missing database at once. SQLite returns
// SQLITE_BUSY/LOCKED for the WAL/schema lock even with busy_timeout, so retry
// the idempotent init with a short bounded backoff instead of failing startup.
func (s *Store) initWithRetry(ctx context.Context) error {
	const maxAttempts = 8
	delay := 10 * time.Millisecond
	for attempt := 1; ; attempt++ {
		err := s.init(ctx)
		if err == nil {
			return nil
		}
		if !isSQLiteBusy(err) || attempt >= maxAttempts {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if delay < 500*time.Millisecond {
			delay *= 2
		}
	}
}

func isSQLiteBusy(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code() & 0xff {
	case 5, 6: // SQLITE_BUSY, SQLITE_LOCKED
		return true
	default:
		return false
	}
}

// migrateTicketColumns upgrades pre-tier (schema v1) and task-metadata
// (reference v2) databases in place without touching existing columns.
func (s *Store) migrateTicketColumns(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(tickets)`)
	if err != nil {
		return fmt.Errorf("lanequeue: inspect tickets schema: %w", err)
	}
	have := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return fmt.Errorf("lanequeue: scan tickets schema: %w", err)
		}
		have[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	cols := []struct{ name, ddl string }{
		{"env_tier", `ALTER TABLE tickets ADD COLUMN env_tier TEXT NOT NULL DEFAULT 'prod'`},
		{"lane_id", `ALTER TABLE tickets ADD COLUMN lane_id TEXT NOT NULL DEFAULT ''`},
		{"session_tmp", `ALTER TABLE tickets ADD COLUMN session_tmp TEXT NOT NULL DEFAULT ''`},
		{"max_mem_mb", `ALTER TABLE tickets ADD COLUMN max_mem_mb INTEGER NOT NULL DEFAULT 0`},
		{"max_cpu_pct", `ALTER TABLE tickets ADD COLUMN max_cpu_pct INTEGER NOT NULL DEFAULT 0`},
		{"max_disk_mb", `ALTER TABLE tickets ADD COLUMN max_disk_mb INTEGER NOT NULL DEFAULT 0`},
		{"max_runtime_s", `ALTER TABLE tickets ADD COLUMN max_runtime_s INTEGER NOT NULL DEFAULT 0`},
		// Fencing epoch (attempt-epoch-fencing): additive; old rows keep 0
		// until their next claim allocates epoch=1. Kept in this shared list
		// so beta columns (env_tier etc.) and future heartbeat columns are
		// never overwritten by the fencing migration.
		{"epoch", `ALTER TABLE tickets ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0`},
		// Double-heartbeat separation: claim token hash plus independent
		// liveness and progress deadlines. Additive; old rows keep 0/''.
		{"claim_token_hash", `ALTER TABLE tickets ADD COLUMN claim_token_hash TEXT NOT NULL DEFAULT ''`},
		{"lease_heartbeat_at_ms", `ALTER TABLE tickets ADD COLUMN lease_heartbeat_at_ms INTEGER NOT NULL DEFAULT 0`},
		{"lease_expires_at_ms", `ALTER TABLE tickets ADD COLUMN lease_expires_at_ms INTEGER NOT NULL DEFAULT 0`},
		{"progress_heartbeat_at_ms", `ALTER TABLE tickets ADD COLUMN progress_heartbeat_at_ms INTEGER NOT NULL DEFAULT 0`},
		{"progress_expires_at_ms", `ALTER TABLE tickets ADD COLUMN progress_expires_at_ms INTEGER NOT NULL DEFAULT 0`},
	}
	for _, c := range cols {
		if have[c.name] {
			continue
		}
		if _, err := s.db.ExecContext(ctx, c.ddl); err != nil {
			return fmt.Errorf("lanequeue: migrate column %s: %w", c.name, err)
		}
	}
	return nil
}

// Close closes the underlying database.
func (s *Store) Close() error {
	var err error
	s.closeOne.Do(func() {
		err = s.db.Close()
		if s.unified != nil {
			if uerr := s.unified.Close(); err == nil {
				err = uerr
			}
		}
	})
	return err
}

// Path returns the resolved database path.
func (s *Store) Path() string { return s.path }

// MaxDepth returns the configured depth cap.
func (s *Store) MaxDepth() int { return s.opts.MaxDepth }

func (s *Store) nowMS() int64 { return s.opts.Now().UnixMilli() }

func (o Options) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

func newTicketID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("lq-%d", time.Now().UnixNano())
	}
	return "lq-" + time.Now().UTC().Format("20060102") + "-" + hex.EncodeToString(b[:])
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

const taskClassPattern = `^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`

var taskClassRE = regexp.MustCompile(taskClassPattern)

func normalizeTaskClass(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > maxTaskClassBytes || !taskClassRE.MatchString(s) {
		return "", fmt.Errorf("%w: task_class %q must match %s and be <= %d bytes", ErrInvalid, raw, taskClassPattern, maxTaskClassBytes)
	}
	return s, nil
}

// normalizeDependsOn is the merged validator for both depends_on models
// (subitem1 task_class JSON metadata and subitem2 ticket_deps join): it
// trims/validates references (ErrInvalid), caps the entry count, silently
// dedups repeats preserving first-seen order (subitem2 semantics), and
// rejects a self-reference by dispatch_id as both ErrInvalid and
// ErrDependencyCycle (the cycle check in the enqueue transaction also
// catches self-reference by ticket_id). Forward/unknown references are
// allowed here; readiness gating lives in readyDependencyClause.
func normalizeDependsOn(selfDispatchID string, raw []string) ([]string, error) {
	if len(raw) > maxDependsOn {
		return nil, fmt.Errorf("%w: depends_on exceeds %d entries", ErrInvalid, maxDependsOn)
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		dep := strings.TrimSpace(r)
		if dep == "" {
			return nil, fmt.Errorf("%w: depends_on contains an empty reference", ErrInvalid)
		}
		if len(dep) > maxDispatchIDBytes || strings.ContainsAny(dep, "\r\n\t ") {
			return nil, fmt.Errorf("%w: depends_on reference %q is invalid", ErrInvalid, dep)
		}
		if dep == selfDispatchID {
			return nil, fmt.Errorf("%w: %w: dispatch_id cannot depend on itself", ErrInvalid, ErrDependencyCycle)
		}
		if seen[dep] {
			continue // dedup: first occurrence wins (subitem2 semantics)
		}
		seen[dep] = true
		out = append(out, dep)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func dependsOnJSON(deps []string) string {
	if len(deps) == 0 {
		return "[]"
	}
	b, err := json.Marshal(deps)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func parseDependsOn(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var deps []string
	if err := json.Unmarshal([]byte(raw), &deps); err != nil || len(deps) == 0 {
		return nil
	}
	return deps
}

func tableHasColumn(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, fmt.Errorf("lanequeue: inspect %s schema: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return false, fmt.Errorf("lanequeue: scan %s schema: %w", table, err)
		}
		if name == column {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("lanequeue: %s schema rows: %w", table, err)
	}
	return false, nil
}

func ensureTicketColumn(ctx context.Context, db *sql.DB, column, ddl string) error {
	has, err := tableHasColumn(ctx, db, "tickets", column)
	if err != nil {
		return err
	}
	if has {
		return nil
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE tickets ADD COLUMN `+column+` `+ddl); err != nil {
		return fmt.Errorf("lanequeue: add tickets.%s: %w", column, err)
	}
	return nil
}

func validateEnqueue(req EnqueueRequest) error {
	req.DispatchID = strings.TrimSpace(req.DispatchID)
	req.AgentType = strings.TrimSpace(req.AgentType)
	req.WorkingDir = strings.TrimSpace(req.WorkingDir)
	if req.DispatchID == "" || len(req.DispatchID) > maxDispatchIDBytes {
		return fmt.Errorf("%w: dispatch_id must be 1..%d bytes", ErrInvalid, maxDispatchIDBytes)
	}
	if strings.ContainsAny(req.DispatchID, "\r\n\t ") {
		return fmt.Errorf("%w: dispatch_id must not contain whitespace", ErrInvalid)
	}
	if req.AgentType == "" {
		return fmt.Errorf("%w: agent_type is required", ErrInvalid)
	}
	if req.WorkingDir == "" {
		return fmt.Errorf("%w: working_dir is required", ErrInvalid)
	}
	if len(req.Prompt) > maxPromptBytes {
		return fmt.Errorf("%w: prompt exceeds %d bytes (use prompt_ref/taskbook)", ErrInvalid, maxPromptBytes)
	}
	if req.EstMB < 0 {
		return fmt.Errorf("%w: est_mb must be >= 0", ErrInvalid)
	}
	return nil
}

// normalizeDependsOn trims, validates and deduplicates dependency references
// while preserving the caller's order.

// depQueryer is implemented by both *sql.DB and *sql.Tx so dependency loading
// works inside write transactions and on read-only connections.
type depQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func isNoSuchTableError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}

// loadDeps tolerates an old queue DB that predates the ticket_deps table so
// ReadView can still render it; writes run init() first and always have it.
func loadDeps(ctx context.Context, q depQueryer, ticketID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT depends_on FROM ticket_deps WHERE ticket_id=? ORDER BY seq ASC`, ticketID)
	if err != nil {
		if isNoSuchTableError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("lanequeue: load dependencies: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			return nil, fmt.Errorf("lanequeue: scan dependency: %w", err)
		}
		out = append(out, dep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lanequeue: dependencies rows: %w", err)
	}
	return out, nil
}

func loadAllDeps(ctx context.Context, q depQueryer) (map[string][]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT ticket_id, depends_on FROM ticket_deps ORDER BY ticket_id ASC, seq ASC`)
	if err != nil {
		if isNoSuchTableError(err) {
			return map[string][]string{}, nil
		}
		return nil, fmt.Errorf("lanequeue: load all dependencies: %w", err)
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var id, dep string
		if err := rows.Scan(&id, &dep); err != nil {
			return nil, fmt.Errorf("lanequeue: scan all dependencies: %w", err)
		}
		out[id] = append(out[id], dep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lanequeue: all dependencies rows: %w", err)
	}
	return out, nil
}

// readyDependencyClause returns a SQLite predicate that is true when every
// dependency of the aliased ticket is completed. References may match either
// ticket_id or dispatch_id; unknown/forward references keep the ticket blocked.
func readyDependencyClause(ticketAlias string) string {
	return `NOT EXISTS (
		SELECT 1 FROM ticket_deps d
		WHERE d.ticket_id = ` + ticketAlias + `.ticket_id
		AND NOT EXISTS (
			SELECT 1 FROM tickets dep
			WHERE dep.state = ?
			AND (dep.ticket_id = d.depends_on OR dep.dispatch_id = d.depends_on)
		)
	)`
}

// checkDependencyCycleTx rejects any cycle in the full dependency graph after
// adding the prospective ticket. Both ticket_id and dispatch_id resolve as
// references, so forward references are checked when their target arrives.
func checkDependencyCycleTx(ctx context.Context, tx *sql.Tx, ticketID, dispatchID string, deps []string) error {
	type depNode struct {
		id      string
		aliases []string
		deps    []string
	}
	rows, err := tx.QueryContext(ctx, `SELECT ticket_id, dispatch_id FROM tickets ORDER BY ticket_id ASC`)
	if err != nil {
		return fmt.Errorf("lanequeue: list dependency nodes: %w", err)
	}
	nodes := make(map[string]*depNode)
	order := make([]string, 0)
	for rows.Next() {
		var id, did string
		if err := rows.Scan(&id, &did); err != nil {
			rows.Close()
			return fmt.Errorf("lanequeue: scan dependency node: %w", err)
		}
		nodes[id] = &depNode{id: id, aliases: []string{id, did}}
		order = append(order, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("lanequeue: dependency nodes rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("lanequeue: close dependency nodes: %w", err)
	}
	allDeps, err := loadAllDeps(ctx, tx)
	if err != nil {
		return err
	}
	for id, n := range nodes {
		n.deps = allDeps[id]
	}
	nodes[ticketID] = &depNode{
		id: ticketID, aliases: []string{ticketID, dispatchID},
		deps: append([]string(nil), deps...),
	}
	order = append(order, ticketID)
	sort.Strings(order)

	byAlias := make(map[string][]string)
	for _, id := range order {
		n := nodes[id]
		seen := make(map[string]struct{}, len(n.aliases))
		for _, alias := range n.aliases {
			if alias == "" {
				continue
			}
			if _, ok := seen[alias]; ok {
				continue
			}
			seen[alias] = struct{}{}
			byAlias[alias] = append(byAlias[alias], id)
		}
	}

	const (
		unvisited uint8 = iota
		visiting
		visited
	)
	state := make(map[string]uint8, len(nodes))
	var stack []string
	var visit func(string) error
	visit = func(id string) error {
		state[id] = visiting
		stack = append(stack, id)
		for _, ref := range nodes[id].deps {
			for _, target := range byAlias[ref] {
				switch state[target] {
				case unvisited:
					if err := visit(target); err != nil {
						return err
					}
				case visiting:
					start := 0
					for i, v := range stack {
						if v == target {
							start = i
							break
						}
					}
					cycle := append(append([]string{}, stack[start:]...), target)
					return fmt.Errorf("%w: %s", ErrDependencyCycle, strings.Join(cycle, " -> "))
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[id] = visited
		return nil
	}
	for _, id := range order {
		if state[id] == unvisited {
			if err := visit(id); err != nil {
				return err
			}
		}
	}
	return nil
}

func ticketDeadline(req EnqueueRequest, opts Options, now time.Time) (int64, error) {
	if req.DeadlineMS > 0 {
		if req.DeadlineMS <= now.UnixMilli() {
			return 0, fmt.Errorf("%w: deadline_ms is already in the past", ErrInvalid)
		}
		return req.DeadlineMS, nil
	}
	ttl := req.TTL
	if ttl <= 0 {
		ttl = opts.DefaultTTL
	}
	if ttl <= 0 {
		return 0, fmt.Errorf("%w: ttl must be positive", ErrInvalid)
	}
	return now.Add(ttl).UnixMilli(), nil
}

// Enqueue inserts a ticket. dispatch_id is the idempotency key: re-enqueueing
// an existing dispatch_id returns the original ticket with Dedup=true.
func (s *Store) Enqueue(ctx context.Context, req EnqueueRequest) (EnqueueResult, error) {
	// Normalize before validation so the stored identifiers are exactly the
	// ones the uniqueness/idempotency checks and dispatch headers use.
	req.DispatchID = strings.TrimSpace(req.DispatchID)
	req.AgentType = strings.TrimSpace(req.AgentType)
	req.WorkingDir = strings.TrimSpace(req.WorkingDir)
	req.PromptRef = strings.TrimSpace(req.PromptRef)
	req.Model = strings.TrimSpace(req.Model)
	req.RequestedBackend = strings.TrimSpace(req.RequestedBackend)
	taskClass, err := normalizeTaskClass(req.TaskClass)
	if err != nil {
		return EnqueueResult{}, err
	}
	req.TaskClass = taskClass
	deps, err := normalizeDependsOn(req.DispatchID, req.DependsOn)
	if err != nil {
		return EnqueueResult{}, err
	}
	req.DependsOn = deps
	req.LaneID = strings.TrimSpace(req.LaneID)
	tier, err := envsep.ParseTier(req.EnvTier)
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	req.EnvTier = string(tier)
	if err := validateEnqueue(req); err != nil {
		return EnqueueResult{}, err
	}
	if err := s.opts.EnvPolicy.ValidateWorkspace(tier, req.WorkingDir, req.LaneID); err != nil {
		return EnqueueResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	var limits envsep.Limits
	var sessionTmp string
	if tier == envsep.TierBacktest {
		if req.EstMB > 0 && req.EstMB > s.opts.EnvPolicy.BacktestMaxMemMB {
			return EnqueueResult{}, fmt.Errorf("%w: est_mb=%d exceeds backtest cap %d",
				ErrInvalid, req.EstMB, s.opts.EnvPolicy.BacktestMaxMemMB)
		}
		limits, err = s.opts.EnvPolicy.LimitsFor(tier, envsep.Limits{})
		if err != nil {
			return EnqueueResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		sessionTmp, err = s.opts.EnvPolicy.SessionTmpDir(tier, req.LaneID)
		if err != nil {
			return EnqueueResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	now := s.opts.Now()
	deadline, err := ticketDeadline(req, s.opts, now)
	if err != nil {
		return EnqueueResult{}, err
	}
	ticketID := strings.TrimSpace(req.TicketID)
	if ticketID == "" {
		ticketID = newTicketID()
	}
	if len(ticketID) > maxDispatchIDBytes || strings.ContainsAny(ticketID, "\r\n\t ") {
		return EnqueueResult{}, fmt.Errorf("%w: invalid ticket_id", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("lanequeue: begin enqueue: %w", err)
	}
	defer tx.Rollback()

	var existingID string
	err = tx.QueryRowContext(ctx, `SELECT ticket_id FROM tickets WHERE dispatch_id=?`, req.DispatchID).Scan(&existingID)
	if err == nil {
		t, err := getTicketTx(ctx, tx, existingID)
		if err != nil {
			return EnqueueResult{}, err
		}
		pos, depth, err := positionTx(ctx, tx, t)
		if err != nil {
			return EnqueueResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return EnqueueResult{}, fmt.Errorf("lanequeue: commit dedup: %w", err)
		}
		s.mirrorTicket(ctx, t)
		return EnqueueResult{Ticket: t, Dedup: true, Position: pos, Depth: depth}, nil
	}
	if err != sql.ErrNoRows {
		return EnqueueResult{}, fmt.Errorf("lanequeue: lookup dispatch_id: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT ticket_id FROM tickets WHERE ticket_id=?`, ticketID).Scan(&existingID); err == nil {
		return EnqueueResult{}, fmt.Errorf("%w: ticket_id %q already exists", ErrInvalid, ticketID)
	} else if err != sql.ErrNoRows {
		return EnqueueResult{}, fmt.Errorf("lanequeue: lookup ticket_id: %w", err)
	}
	if err := checkDependencyCycleTx(ctx, tx, ticketID, req.DispatchID, req.DependsOn); err != nil {
		return EnqueueResult{}, err
	}
	if err := s.CheckLedgerConflict(req.DispatchID); err != nil {
		return EnqueueResult{}, err
	}
	depth, err := queuedDepthTx(ctx, tx, req.EnvTier)
	if err != nil {
		return EnqueueResult{}, err
	}
	maxDepth := s.opts.MaxDepth
	if tier == envsep.TierBacktest {
		maxDepth = s.opts.MaxBacktestDepth
	}
	if depth >= maxDepth {
		return EnqueueResult{}, &QueueFullError{Depth: depth, MaxDepth: maxDepth, Tier: req.EnvTier, RetryAfter: DefaultRetryAfter}
	}
	nowMS := now.UnixMilli()
	_, err = tx.ExecContext(ctx, `INSERT INTO tickets(
		ticket_id, dispatch_id, agent_type, env_tier, lane_id, working_dir, session_tmp,
		max_mem_mb, max_cpu_pct, max_disk_mb, max_runtime_s,
		prompt_ref, prompt, model,
		priority, est_mb, requested_backend, task_class, depends_on,
		state, enqueued_at_ms, deadline_ms, updated_at_ms
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ticketID, req.DispatchID, req.AgentType, req.EnvTier, req.LaneID, req.WorkingDir, sessionTmp,
		limits.MaxMemMB, limits.MaxCPUPct, limits.MaxDiskMB, limits.MaxRuntimeS,
		req.PromptRef, req.Prompt,
		req.Model, req.Priority, req.EstMB, req.RequestedBackend,
		req.TaskClass, dependsOnJSON(req.DependsOn), StateQueued,
		nowMS, deadline, nowMS)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return EnqueueResult{}, fmt.Errorf("%w: ticket_id %q already exists", ErrInvalid, ticketID)
		}
		return EnqueueResult{}, fmt.Errorf("lanequeue: insert ticket: %w", err)
	}
	for seq, dep := range req.DependsOn {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ticket_deps(ticket_id, seq, depends_on) VALUES(?,?,?)`,
			ticketID, seq, dep); err != nil {
			return EnqueueResult{}, fmt.Errorf("lanequeue: insert dependency: %w", err)
		}
	}
	detail := fmt.Sprintf("agent=%s priority=%d ttl_deadline_ms=%d task_class=%s depends_on=%s",
		req.AgentType, req.Priority, deadline, req.TaskClass, strings.Join(req.DependsOn, ","))
	if err := insertEventTx(ctx, tx, ticketID, req.DispatchID, "enqueued", nowMS, detail); err != nil {
		return EnqueueResult{}, err
	}
	t, err := getTicketTx(ctx, tx, ticketID)
	if err != nil {
		return EnqueueResult{}, err
	}
	pos, newDepth, err := positionTx(ctx, tx, t)
	if err != nil {
		return EnqueueResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return EnqueueResult{}, fmt.Errorf("lanequeue: commit enqueue: %w", err)
	}
	s.mirrorTicket(ctx, t)
	return EnqueueResult{Ticket: t, Dedup: false, Position: pos, Depth: newDepth}, nil
}

// CheckLedgerConflict returns ErrDispatchConflict if the dispatch ledger
// already holds an unfinished started row for dispatchID. Ledger read errors
// are fail-open (nil) to match internal/dispatch semantics.
func (s *Store) CheckLedgerConflict(dispatchID string) error {
	ev, err := dispatch.UnfinishedStarted(s.opts.LedgerPath, dispatchID)
	if err != nil {
		return nil
	}
	if ev != nil {
		return fmt.Errorf("%w: dispatch_id=%s seq=%d trace=%s", ErrDispatchConflict, dispatchID, ev.Seq, ev.Trace)
	}
	return nil
}

const ticketCols = `ticket_id, dispatch_id, agent_type, env_tier, lane_id, working_dir,
	session_tmp, max_mem_mb, max_cpu_pct, max_disk_mb, max_runtime_s,
	prompt_ref, prompt, model,
	priority, est_mb, requested_backend, state, backend, external_id, attempts, epoch,
	enqueued_at_ms, deadline_ms, granted_at_ms, claim_token_hash, lease_heartbeat_at_ms, lease_expires_at_ms, progress_heartbeat_at_ms, progress_expires_at_ms, dispatched_at_ms, finished_at_ms,
	next_attempt_at_ms, last_error, updated_at_ms, task_class, depends_on`

// ticketColsCompat is the pre-v2/v3 (v1) column shape: base ticket columns
// plus constant expressions, in exactly ticketCols/scanTicket order, for
// read-only views of unmigrated databases.
const ticketColsCompat = `ticket_id, dispatch_id, agent_type, 'prod' AS env_tier, '' AS lane_id,
	working_dir, '' AS session_tmp, 0 AS max_mem_mb, 0 AS max_cpu_pct, 0 AS max_disk_mb,
	0 AS max_runtime_s, prompt_ref, prompt, model,
	priority, est_mb, requested_backend, state, backend, external_id, attempts,
	enqueued_at_ms, deadline_ms, granted_at_ms, '' AS claim_token_hash, 0 AS lease_heartbeat_at_ms, 0 AS lease_expires_at_ms, 0 AS progress_heartbeat_at_ms, 0 AS progress_expires_at_ms, dispatched_at_ms, finished_at_ms,
	next_attempt_at_ms, last_error, updated_at_ms, '' AS task_class, '[]' AS depends_on`

// ticketReadCols returns the SELECT column list in ticketCols order for a
// read-only view of a possibly unmigrated tickets table: each optional
// v2/v3 column that is absent is replaced by its default constant (keeping
// scanTicket positions), present columns keep their real values. This
// tolerates v1 (neither group), reference-v2 (task columns only) and
// env-v3 (env columns only) databases without mutating them.
func ticketReadCols(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(tickets)`)
	if err != nil {
		return "", fmt.Errorf("lanequeue: inspect tickets schema: %w", err)
	}
	have := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return "", fmt.Errorf("lanequeue: scan tickets schema: %w", err)
		}
		have[name] = true
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	opt := func(col, constant string) string {
		if have[col] {
			return col
		}
		return constant
	}
	cols := []string{
		"ticket_id", "dispatch_id", "agent_type",
		opt("env_tier", "'prod' AS env_tier"),
		opt("lane_id", "'' AS lane_id"),
		"working_dir",
		opt("session_tmp", "'' AS session_tmp"),
		opt("max_mem_mb", "0 AS max_mem_mb"),
		opt("max_cpu_pct", "0 AS max_cpu_pct"),
		opt("max_disk_mb", "0 AS max_disk_mb"),
		opt("max_runtime_s", "0 AS max_runtime_s"),
		"prompt_ref", "prompt", "model", "priority", "est_mb", "requested_backend",
		"state", "backend", "external_id", "attempts", opt("epoch", "0 AS epoch"), "enqueued_at_ms", "deadline_ms",
		"granted_at_ms",
		opt("claim_token_hash", "'' AS claim_token_hash"),
		opt("lease_heartbeat_at_ms", "0 AS lease_heartbeat_at_ms"),
		opt("lease_expires_at_ms", "0 AS lease_expires_at_ms"),
		opt("progress_heartbeat_at_ms", "0 AS progress_heartbeat_at_ms"),
		opt("progress_expires_at_ms", "0 AS progress_expires_at_ms"),
		"dispatched_at_ms", "finished_at_ms", "next_attempt_at_ms",
		"last_error", "updated_at_ms",
		opt("task_class", "'' AS task_class"),
		opt("depends_on", "'[]' AS depends_on"),
	}
	return strings.Join(cols, ", "), nil
}

// ticketColumns lets read-only dash open older databases before their owner
// migrates them: missing fencing/heartbeat columns are projected as zero
// values instead of failing the query.
func ticketColumns(hasEpoch, hasHeartbeat bool) string {
	cols := ticketCols
	if !hasEpoch {
		cols = strings.Replace(cols, "attempts, epoch,", "attempts, 0 AS epoch,", 1)
	}
	if !hasHeartbeat {
		cols = strings.Replace(cols,
			"claim_token_hash, lease_heartbeat_at_ms, lease_expires_at_ms, progress_heartbeat_at_ms, progress_expires_at_ms,",
			"'' AS claim_token_hash, 0 AS lease_heartbeat_at_ms, 0 AS lease_expires_at_ms, 0 AS progress_heartbeat_at_ms, 0 AS progress_expires_at_ms,", 1)
	}
	return cols
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTicket(sc rowScanner) (Ticket, error) {
	var t Ticket
	var claimHash, dependsRaw string
	err := sc.Scan(
		&t.TicketID, &t.DispatchID, &t.AgentType, &t.EnvTier, &t.LaneID, &t.WorkingDir,
		&t.SessionTmp, &t.MaxMemMB, &t.MaxCPUPct, &t.MaxDiskMB, &t.MaxRuntimeS,
		&t.PromptRef, &t.Prompt, &t.Model, &t.Priority, &t.EstMB, &t.RequestedBackend,
		&t.State, &t.Backend, &t.ExternalID, &t.Attempts, &t.Epoch, &t.EnqueuedAtMS, &t.DeadlineMS,
		&t.GrantedAtMS, &claimHash, &t.LeaseHeartbeatAtMS, &t.LeaseExpiresAtMS,
		&t.ProgressHeartbeatAtMS, &t.ProgressExpiresAtMS, &t.DispatchedAtMS,
		&t.FinishedAtMS, &t.NextAttemptAtMS, &t.LastError, &t.UpdatedAtMS,
		&t.TaskClass, &dependsRaw,
	)
	if err != nil {
		return t, err
	}
	t.DependsOn = parseDependsOn(dependsRaw)
	return t, nil
}

func claimTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func normalizeHeartbeatTTLs(leaseTTL, progressTTL time.Duration) (time.Duration, time.Duration) {
	if leaseTTL <= 0 {
		leaseTTL = DefaultGrantLease
	}
	if progressTTL <= 0 {
		progressTTL = DefaultProgressHeartbeatTTL
	}
	return leaseTTL, progressTTL
}

func getTicketTx(ctx context.Context, tx *sql.Tx, ticketID string) (Ticket, error) {
	t, err := scanTicket(tx.QueryRowContext(ctx, `SELECT `+ticketCols+` FROM tickets WHERE ticket_id=?`, ticketID))
	if err == sql.ErrNoRows {
		return Ticket{}, ErrNotFound
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: get ticket: %w", err)
	}
	deps, err := loadDeps(ctx, tx, ticketID)
	if err != nil {
		return Ticket{}, err
	}
	// ticket_deps is authoritative when present; fall back to the JSON
	// column scanned above for pre-join (subitem1-only) rows.
	if len(deps) > 0 {
		t.DependsOn = deps
	}
	return t, nil
}

func queuedDepthTx(ctx context.Context, tx *sql.Tx, tier string) (int, error) {
	var depth int
	var err error
	if tier == string(envsep.TierBacktest) {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE state=? AND env_tier=?`,
			StateQueued, string(envsep.TierBacktest)).Scan(&depth)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE state=? AND env_tier<>?`,
			StateQueued, string(envsep.TierBacktest)).Scan(&depth)
	}
	if err != nil {
		return 0, fmt.Errorf("lanequeue: count depth: %w", err)
	}
	return depth, nil
}

func positionTx(ctx context.Context, tx *sql.Tx, t Ticket) (int, int, error) {
	depth, err := queuedDepthTx(ctx, tx, t.EnvTier)
	if err != nil {
		return 0, 0, err
	}
	if t.State != StateQueued {
		return 0, depth, nil
	}
	var ahead int
	if t.EnvTier == string(envsep.TierBacktest) {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE state=? AND env_tier=? AND (
			priority > ? OR (priority = ? AND (enqueued_at_ms < ? OR (enqueued_at_ms = ? AND ticket_id < ?))))`,
			StateQueued, t.EnvTier, t.Priority, t.Priority, t.EnqueuedAtMS, t.EnqueuedAtMS, t.TicketID).Scan(&ahead)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE state=? AND env_tier<>? AND (
			priority > ? OR (priority = ? AND (enqueued_at_ms < ? OR (enqueued_at_ms = ? AND ticket_id < ?))))`,
			StateQueued, string(envsep.TierBacktest), t.Priority, t.Priority, t.EnqueuedAtMS, t.EnqueuedAtMS, t.TicketID).Scan(&ahead)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("lanequeue: compute position: %w", err)
	}
	return ahead + 1, depth, nil
}

func insertEventTx(ctx context.Context, tx *sql.Tx, ticketID, dispatchID, kind string, ts int64, detail string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO events(ticket_id, dispatch_id, kind, ts_ms, detail) VALUES(?,?,?,?,?)`,
		ticketID, dispatchID, kind, ts, clip(detail, maxErrorDetailBytes))
	if err != nil {
		return fmt.Errorf("lanequeue: insert event: %w", err)
	}
	return nil
}

// Get looks up a ticket by ticket_id or dispatch_id.
func (s *Store) Get(ctx context.Context, ref string) (Ticket, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Ticket{}, fmt.Errorf("%w: empty ticket reference", ErrInvalid)
	}
	t, err := scanTicket(s.db.QueryRowContext(ctx,
		`SELECT `+ticketCols+` FROM tickets WHERE ticket_id=? OR dispatch_id=? ORDER BY CASE WHEN ticket_id=? THEN 0 ELSE 1 END LIMIT 1`,
		ref, ref, ref))
	if err == sql.ErrNoRows {
		return Ticket{}, ErrNotFound
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: get: %w", err)
	}
	deps, err := loadDeps(ctx, s.db, t.TicketID)
	if err != nil {
		return Ticket{}, err
	}
	if len(deps) > 0 {
		t.DependsOn = deps
	}
	return t, nil
}

// List returns tickets ordered active-first then priority/enqueue order.
func (s *Store) List(ctx context.Context, state string, limit int) ([]Ticket, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT ` + ticketCols + ` FROM tickets`
	args := []any{}
	if state != "" {
		q += ` WHERE state=?`
		args = append(args, state)
	}
	q += ` ORDER BY CASE state
		WHEN 'queued' THEN 0 WHEN 'granted' THEN 1 WHEN 'dispatched' THEN 2
		WHEN 'unknown' THEN 3 ELSE 4 END,
		priority DESC, enqueued_at_ms ASC, ticket_id ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: list: %w", err)
	}
	out := make([]Ticket, 0)
	for rows.Next() {
		t, err := scanTicket(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("lanequeue: scan list: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("lanequeue: list rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("lanequeue: close list rows: %w", err)
	}
	deps, err := loadAllDeps(ctx, s.db)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if len(deps[out[i].TicketID]) > 0 {
			out[i].DependsOn = deps[out[i].TicketID]
		}
	}
	return out, nil
}

// Stats returns per-state counts and configured max depth.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	st := Stats{MaxDepth: s.opts.MaxDepth, MaxBacktestDepth: s.opts.MaxBacktestDepth}
	rows, err := s.db.QueryContext(ctx, `SELECT state, COUNT(*),
		COALESCE(SUM(CASE WHEN env_tier=? THEN 1 ELSE 0 END),0)
		FROM tickets GROUP BY state`, string(envsep.TierBacktest))
	if err != nil {
		return st, fmt.Errorf("lanequeue: stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n, bt int
		if err := rows.Scan(&state, &n, &bt); err != nil {
			return st, fmt.Errorf("lanequeue: scan stats: %w", err)
		}
		st.Total += n
		switch state {
		case StateQueued:
			st.Queued = n
			st.BacktestQueued = bt
		case StateGranted:
			st.Granted = n
		case StateDispatched:
			st.Dispatched = n
		case StateCompleted:
			st.Completed = n
		case StateCancelled:
			st.Cancelled = n
		case StateExpired:
			st.Expired = n
		case StateFailed:
			st.Failed = n
		case StateUnknown:
			st.Unknown = n
		}
	}
	if err := rows.Err(); err != nil {
		return st, fmt.Errorf("lanequeue: stats rows: %w", err)
	}
	st.BacktestDepth = st.BacktestQueued
	st.Depth = st.Queued - st.BacktestQueued
	var oldest sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(enqueued_at_ms) FROM tickets WHERE state=?`, StateQueued).Scan(&oldest); err != nil && err != sql.ErrNoRows {
		return st, fmt.Errorf("lanequeue: stats oldest: %w", err)
	}
	if oldest.Valid {
		st.OldestQueuedMS = oldest.Int64
	}
	return st, nil
}

// Events returns the audit trail for a ticket.
func (s *Store) Events(ctx context.Context, ticketID string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, ticket_id, dispatch_id, kind, ts_ms, detail FROM events WHERE ticket_id=? ORDER BY id ASC`, ticketID)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: events: %w", err)
	}
	defer rows.Close()
	out := make([]Event, 0)
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.TicketID, &e.DispatchID, &e.Kind, &e.TSMS, &e.Detail); err != nil {
			return nil, fmt.Errorf("lanequeue: scan event: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lanequeue: event rows: %w", err)
	}
	return out, nil
}

// PeekNext returns the next eligible queued ticket without claiming it.
func (s *Store) PeekNext(ctx context.Context) (*Ticket, error) {
	now := s.nowMS()
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT t.ticket_id FROM tickets t
		WHERE t.state=? AND t.deadline_ms > ? AND (t.next_attempt_at_ms = 0 OR t.next_attempt_at_ms <= ?)
		AND `+readyDependencyClause("t")+`
		ORDER BY t.priority DESC, t.enqueued_at_ms ASC, t.ticket_id ASC LIMIT 1`,
		StateQueued, now, now, StateCompleted).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lanequeue: peek next: %w", err)
	}
	t, err := scanTicket(s.db.QueryRowContext(ctx, `SELECT `+ticketCols+` FROM tickets WHERE ticket_id=?`, id))
	if err != nil {
		return nil, fmt.Errorf("lanequeue: peek ticket: %w", err)
	}
	deps, err := loadDeps(ctx, s.db, t.TicketID)
	if err != nil {
		return nil, err
	}
	if len(deps) > 0 {
		t.DependsOn = deps
	}
	return &t, nil
}

// PeekNextExcluding returns the next eligible queued ticket whose env_tier is
// not in excluded. The engine uses it to skip a tier with no capacity without
// blocking tickets from other tiers behind it.
func (s *Store) PeekNextExcluding(ctx context.Context, excluded map[string]bool) (*Ticket, error) {
	now := s.nowMS()
	// Merged with the depends_on join: a dependency-blocked ticket is not
	// eligible in any tier, so the engine (which peeks via this method)
	// never probes capacity for it either.
	q := `SELECT t.ticket_id FROM tickets t
		WHERE t.state=? AND t.deadline_ms > ? AND (t.next_attempt_at_ms = 0 OR t.next_attempt_at_ms <= ?)
		AND ` + readyDependencyClause("t")
	args := []any{StateQueued, now, now, StateCompleted}
	if len(excluded) > 0 {
		placeholders := make([]string, 0, len(excluded))
		for tier := range excluded {
			placeholders = append(placeholders, "?")
			args = append(args, tier)
		}
		q += ` AND t.env_tier NOT IN (` + strings.Join(placeholders, ",") + `)`
	}
	q += ` ORDER BY t.priority DESC, t.enqueued_at_ms ASC, t.ticket_id ASC LIMIT 1`
	var id string
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lanequeue: peek next: %w", err)
	}
	t, err := scanTicket(s.db.QueryRowContext(ctx, `SELECT `+ticketCols+` FROM tickets WHERE ticket_id=?`, id))
	if err != nil {
		return nil, fmt.Errorf("lanequeue: peek ticket: %w", err)
	}
	deps, err := loadDeps(ctx, s.db, t.TicketID)
	if err != nil {
		return nil, err
	}
	if len(deps) > 0 {
		t.DependsOn = deps
	}
	return &t, nil
}

// ClaimNext atomically moves the next eligible queued ticket to granted.
// Returns (nil, nil) when the queue has no eligible ticket.
func (s *Store) ClaimNext(ctx context.Context) (*Ticket, error) {
	return s.ClaimNextWithTTLs(ctx, DefaultGrantLease, DefaultProgressHeartbeatTTL)
}

// ClaimNextWithTTLs claims the next eligible ticket with independent
// lease/liveness and progress deadlines.
func (s *Store) ClaimNextWithTTLs(ctx context.Context, leaseTTL, progressTTL time.Duration) (*Ticket, error) {
	leaseTTL, progressTTL = normalizeHeartbeatTTLs(leaseTTL, progressTTL)
	now := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: begin claim: %w", err)
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT t.ticket_id FROM tickets t
		WHERE t.state=? AND t.deadline_ms > ? AND (t.next_attempt_at_ms = 0 OR t.next_attempt_at_ms <= ?)
		AND `+readyDependencyClause("t")+`
		ORDER BY t.priority DESC, t.enqueued_at_ms ASC, t.ticket_id ASC LIMIT 1`,
		StateQueued, now, now, StateCompleted).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lanequeue: select next: %w", err)
	}
	token := randomToken()
	if _, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, granted_at_ms=?, next_attempt_at_ms=0,
		attempts=attempts+1, epoch=epoch+1, claim_token_hash=?,
		lease_heartbeat_at_ms=?, lease_expires_at_ms=?,
		progress_heartbeat_at_ms=?, progress_expires_at_ms=?,
		updated_at_ms=?, last_error='' WHERE ticket_id=? AND state=?`,
		StateGranted, now, claimTokenHash(token), now, now+leaseTTL.Milliseconds(),
		now, now+progressTTL.Milliseconds(), now, id, StateQueued); err != nil {
		return nil, fmt.Errorf("lanequeue: grant: %w", err)
	}
	t, err := getTicketTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	t.ClaimToken = token
	if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "granted", now,
		fmt.Sprintf("attempt=%d epoch=%d", t.Attempts, t.Epoch)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("lanequeue: commit claim: %w", err)
	}
	return &t, nil
}

// ClaimTicket atomically moves one specific eligible queued ticket to
// granted. It is the exact-ticket counterpart to ClaimNext: the engine peeks
// a ticket, probes capacity for that ticket's full shape, then claims by ID so
// a concurrent claimer cannot substitute a different agent/EstMB/WorkingDir.
// Returns (nil, nil) when the ticket is no longer eligible.
func (s *Store) ClaimTicket(ctx context.Context, ticketID string) (*Ticket, error) {
	return s.ClaimTicketWithTTLs(ctx, ticketID, DefaultGrantLease, DefaultProgressHeartbeatTTL)
}

// ClaimTicketWithTTLs is ClaimTicket with independent lease/liveness and
// progress deadlines.
func (s *Store) ClaimTicketWithTTLs(ctx context.Context, ticketID string, leaseTTL, progressTTL time.Duration) (*Ticket, error) {
	ticketID = strings.TrimSpace(ticketID)
	if ticketID == "" {
		return nil, nil
	}
	leaseTTL, progressTTL = normalizeHeartbeatTTLs(leaseTTL, progressTTL)
	now := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: begin claim ticket: %w", err)
	}
	defer tx.Rollback()
	token := randomToken()
	res, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, granted_at_ms=?, next_attempt_at_ms=0,
		attempts=attempts+1, epoch=epoch+1, claim_token_hash=?,
		lease_heartbeat_at_ms=?, lease_expires_at_ms=?,
		progress_heartbeat_at_ms=?, progress_expires_at_ms=?,
		updated_at_ms=?, last_error='' WHERE ticket_id=? AND state=? AND deadline_ms > ?
		AND (next_attempt_at_ms = 0 OR next_attempt_at_ms <= ?)
		AND `+readyDependencyClause("tickets"),
		StateGranted, now, claimTokenHash(token), now, now+leaseTTL.Milliseconds(),
		now, now+progressTTL.Milliseconds(), now, ticketID, StateQueued, now, now, StateCompleted)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: grant ticket: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("lanequeue: grant ticket rows: %w", err)
	}
	if n == 0 {
		return nil, nil
	}
	t, err := getTicketTx(ctx, tx, ticketID)
	if err != nil {
		return nil, err
	}
	t.ClaimToken = token
	if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "granted", now,
		fmt.Sprintf("attempt=%d epoch=%d exact", t.Attempts, t.Epoch)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("lanequeue: commit claim ticket: %w", err)
	}
	return &t, nil
}

// HeartbeatLease records a lease/liveness heartbeat for an active claim. It
// extends only the lease deadline, and only while progress is still fresh:
// a lapsed lease must not be revived after the claim is gone.
func (s *Store) HeartbeatLease(ctx context.Context, ticketID, claimToken string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = DefaultGrantLease
	}
	now := s.nowMS()
	res, err := s.db.ExecContext(ctx, `UPDATE tickets SET lease_heartbeat_at_ms=?,
		lease_expires_at_ms=?, updated_at_ms=?
		WHERE ticket_id=? AND claim_token_hash=? AND state IN (?,?)
		  AND (progress_expires_at_ms=0 OR progress_expires_at_ms>?)`,
		now, now+ttl.Milliseconds(), now, ticketID, claimTokenHash(claimToken),
		StateGranted, StateDispatched, now)
	if err != nil {
		return fmt.Errorf("lanequeue: heartbeat lease: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrClaimConflict
	}
	if t, err := s.Get(ctx, ticketID); err == nil {
		s.mirrorTicket(ctx, t)
	}
	return nil
}

// HeartbeatProgress records a lane progress heartbeat for an active claim and
// extends only the progress deadline. It works even when the lease/liveness
// deadline has lapsed, because progress is the authority for holding a claim.
func (s *Store) HeartbeatProgress(ctx context.Context, ticketID, claimToken string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = DefaultProgressHeartbeatTTL
	}
	now := s.nowMS()
	res, err := s.db.ExecContext(ctx, `UPDATE tickets SET progress_heartbeat_at_ms=?,
		progress_expires_at_ms=?, updated_at_ms=?
		WHERE ticket_id=? AND claim_token_hash=? AND state IN (?,?)
		  AND (progress_expires_at_ms=0 OR progress_expires_at_ms>?)`,
		now, now+ttl.Milliseconds(), now, ticketID, claimTokenHash(claimToken),
		StateGranted, StateDispatched, now)
	if err != nil {
		return fmt.Errorf("lanequeue: heartbeat progress: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrClaimConflict
	}
	if t, err := s.Get(ctx, ticketID); err == nil {
		s.mirrorTicket(ctx, t)
	}
	return nil
}

// ValidateAttemptEpoch is the phase-1 resource-side fencing check. A write
// must present the epoch allocated by the current claim; older (and unknown
// future) epochs are rejected instead of silently mutating a fenced ticket.
func ValidateAttemptEpoch(current, presented int64) error {
	if presented <= 0 || presented != current {
		return fmt.Errorf("%w: presented=%d current=%d", ErrStaleEpoch, presented, current)
	}
	return nil
}

// MarkDispatched records a successful external dispatch for a granted ticket.
// It reads the current epoch and delegates to MarkDispatchedFenced; workers
// that captured a claim should call MarkDispatchedFenced directly.
func (s *Store) MarkDispatched(ctx context.Context, ticketID, backend, externalID, detail string) (Ticket, error) {
	t, err := s.Get(ctx, ticketID)
	if err != nil {
		return Ticket{}, err
	}
	return s.MarkDispatchedFenced(ctx, t.TicketID, t.Epoch, backend, externalID, detail)
}

// MarkDispatchedFenced records dispatch only if epoch still matches the
// ticket's current fencing epoch.
func (s *Store) MarkDispatchedFenced(ctx context.Context, ticketID string, epoch int64, backend, externalID, detail string) (Ticket, error) {
	now := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: begin dispatched: %w", err)
	}
	defer tx.Rollback()
	t, err := getTicketTx(ctx, tx, ticketID)
	if err != nil {
		return Ticket{}, err
	}
	if t.State != StateGranted {
		return Ticket{}, fmt.Errorf("%w: ticket %s state=%s", ErrInvalid, ticketID, t.State)
	}
	if err := ValidateAttemptEpoch(t.Epoch, epoch); err != nil {
		return Ticket{}, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, backend=?, external_id=?,
		dispatched_at_ms=?, updated_at_ms=?, last_error='' WHERE ticket_id=? AND state=? AND epoch=?`,
		StateDispatched, backend, externalID, now, now, ticketID, StateGranted, epoch)
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: mark dispatched: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Ticket{}, fmt.Errorf("%w: ticket=%s epoch=%d", ErrStaleEpoch, ticketID, epoch)
	}
	if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "dispatched", now,
		fmt.Sprintf("epoch=%d backend=%s external_id=%s %s", epoch, backend, externalID, detail)); err != nil {
		return Ticket{}, err
	}
	t, err = getTicketTx(ctx, tx, ticketID)
	if err != nil {
		return Ticket{}, err
	}
	if err := tx.Commit(); err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: commit dispatched: %w", err)
	}
	s.mirrorTicket(ctx, t)
	return t, nil
}

// Requeue releases a granted ticket after a dispatch failure. permanent marks
// it failed instead of queued. backoff delays the next claim attempt. Like
// MarkDispatched, this legacy form delegates to RequeueFenced using the
// currently observed epoch; callers holding a claim must pass their captured
// epoch to RequeueFenced so a stale attempt cannot requeue/fail a newer one.
func (s *Store) Requeue(ctx context.Context, ticketID, reason string, backoff time.Duration, permanent bool) (Ticket, error) {
	t, err := s.Get(ctx, ticketID)
	if err != nil {
		return Ticket{}, err
	}
	return s.RequeueFenced(ctx, t.TicketID, t.Epoch, reason, backoff, permanent)
}

// RequeueFenced requeues or fails a ticket only when epoch matches the
// current fencing epoch.
func (s *Store) RequeueFenced(ctx context.Context, ticketID string, epoch int64, reason string, backoff time.Duration, permanent bool) (Ticket, error) {
	now := s.opts.Now()
	nowMS := now.UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: begin requeue: %w", err)
	}
	defer tx.Rollback()
	t, err := getTicketTx(ctx, tx, ticketID)
	if err != nil {
		return Ticket{}, err
	}
	if t.State != StateGranted && t.State != StateDispatched {
		return Ticket{}, fmt.Errorf("%w: ticket %s state=%s", ErrInvalid, ticketID, t.State)
	}
	if err := ValidateAttemptEpoch(t.Epoch, epoch); err != nil {
		return Ticket{}, err
	}
	reason = clip(reason, maxErrorDetailBytes)
	if permanent {
		state := StateFailed
		lower := strings.ToLower(reason)
		if strings.Contains(lower, "unknown") || strings.Contains(lower, "outcome") {
			state = StateUnknown
		}
		res, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, granted_at_ms=0, finished_at_ms=?,
			claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
			progress_heartbeat_at_ms=0, progress_expires_at_ms=0,
			updated_at_ms=?, last_error=? WHERE ticket_id=? AND epoch=?`, state, nowMS, nowMS, reason, ticketID, epoch)
		if err != nil {
			return Ticket{}, fmt.Errorf("lanequeue: mark failed: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Ticket{}, fmt.Errorf("%w: ticket=%s epoch=%d", ErrStaleEpoch, ticketID, epoch)
		}
		if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, state, nowMS,
			fmt.Sprintf("epoch=%d %s", epoch, reason)); err != nil {
			return Ticket{}, err
		}
	} else {
		if backoff < 0 {
			backoff = 0
		}
		next := now.Add(backoff).UnixMilli()
		res, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, granted_at_ms=0,
			claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
			progress_heartbeat_at_ms=0, progress_expires_at_ms=0,
			next_attempt_at_ms=?, updated_at_ms=?, last_error=? WHERE ticket_id=? AND epoch=?`,
			StateQueued, next, nowMS, reason, ticketID, epoch)
		if err != nil {
			return Ticket{}, fmt.Errorf("lanequeue: requeue: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Ticket{}, fmt.Errorf("%w: ticket=%s epoch=%d", ErrStaleEpoch, ticketID, epoch)
		}
		if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "requeued", nowMS,
			fmt.Sprintf("epoch=%d backoff_ms=%d %s", epoch, backoff.Milliseconds(), reason)); err != nil {
			return Ticket{}, err
		}
	}
	t, err = getTicketTx(ctx, tx, ticketID)
	if err != nil {
		return Ticket{}, err
	}
	if err := tx.Commit(); err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: commit requeue: %w", err)
	}
	s.mirrorTicket(ctx, t)
	return t, nil
}

// Complete marks a dispatched (or granted) ticket completed. Legacy callers
// without a captured epoch delegate to CompleteFenced at the current epoch;
// workers must use CompleteFenced with the epoch from their claim.
func (s *Store) Complete(ctx context.Context, ref, detail string) (Ticket, error) {
	t, err := s.Get(ctx, ref)
	if err != nil {
		return Ticket{}, err
	}
	return s.CompleteFenced(ctx, t.TicketID, t.Epoch, detail)
}

// CompleteFenced completes a ticket only when epoch still matches the
// current fencing epoch.
func (s *Store) CompleteFenced(ctx context.Context, ref string, epoch int64, detail string) (Ticket, error) {
	nowMS := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: begin complete: %w", err)
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT ticket_id FROM tickets WHERE ticket_id=? OR dispatch_id=? ORDER BY CASE WHEN ticket_id=? THEN 0 ELSE 1 END LIMIT 1`,
		ref, ref, ref).Scan(&id)
	if err == sql.ErrNoRows {
		return Ticket{}, ErrNotFound
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: lookup complete: %w", err)
	}
	t, err := getTicketTx(ctx, tx, id)
	if err != nil {
		return Ticket{}, err
	}
	if t.State != StateDispatched && t.State != StateGranted {
		return Ticket{}, fmt.Errorf("%w: ticket %s state=%s", ErrNotCompletable, id, t.State)
	}
	if err := ValidateAttemptEpoch(t.Epoch, epoch); err != nil {
		return Ticket{}, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, finished_at_ms=?, updated_at_ms=?,
		claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
		progress_heartbeat_at_ms=0, progress_expires_at_ms=0 WHERE ticket_id=? AND epoch=?`,
		StateCompleted, nowMS, nowMS, id, epoch)
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: complete: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Ticket{}, fmt.Errorf("%w: ticket=%s epoch=%d", ErrStaleEpoch, id, epoch)
	}
	if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "completed", nowMS,
		fmt.Sprintf("epoch=%d %s", epoch, detail)); err != nil {
		return Ticket{}, err
	}
	// Completion is the done event that asks the dispatcher to backfill the
	// freed slot. Queue the trigger atomically with the state transition; the
	// Engine applies the 30s refill rate guard when consuming it.
	if err := markRefillPendingTx(ctx, tx, nowMS); err != nil {
		return Ticket{}, err
	}
	if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "done", nowMS, "refill trigger queued"); err != nil {
		return Ticket{}, err
	}
	t, err = getTicketTx(ctx, tx, id)
	if err != nil {
		return Ticket{}, err
	}
	if err := tx.Commit(); err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: commit complete: %w", err)
	}
	s.mirrorTicket(ctx, t)
	return t, nil
}

// Cancel removes a queued or granted ticket and writes abandoned to the
// dispatch ledger when there is an unfinished started row.
func (s *Store) Cancel(ctx context.Context, ref, reason string) (Ticket, error) {
	nowMS := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: begin cancel: %w", err)
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT ticket_id FROM tickets WHERE ticket_id=? OR dispatch_id=? ORDER BY CASE WHEN ticket_id=? THEN 0 ELSE 1 END LIMIT 1`,
		ref, ref, ref).Scan(&id)
	if err == sql.ErrNoRows {
		return Ticket{}, ErrNotFound
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: lookup cancel: %w", err)
	}
	t, err := getTicketTx(ctx, tx, id)
	if err != nil {
		return Ticket{}, err
	}
	if t.State != StateQueued && t.State != StateGranted {
		return Ticket{}, fmt.Errorf("%w: ticket %s state=%s", ErrNotCancellable, id, t.State)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, finished_at_ms=?, updated_at_ms=?,
		claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
		progress_heartbeat_at_ms=0, progress_expires_at_ms=0,
		last_error=? WHERE ticket_id=?`, StateCancelled, nowMS, nowMS, clip(reason, maxErrorDetailBytes), id); err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: cancel: %w", err)
	}
	if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "cancelled", nowMS, reason); err != nil {
		return Ticket{}, err
	}
	t, err = getTicketTx(ctx, tx, id)
	if err != nil {
		return Ticket{}, err
	}
	if err := tx.Commit(); err != nil {
		return Ticket{}, fmt.Errorf("lanequeue: commit cancel: %w", err)
	}
	s.abandonLedger(t.DispatchID, "cancelled: "+reason)
	s.mirrorTicket(ctx, t)
	return t, nil
}

// Expire moves queued/granted tickets past deadline_ms to expired.
func (s *Store) Expire(ctx context.Context) ([]Ticket, error) {
	nowMS := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: begin expire: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT ticket_id FROM tickets WHERE state IN (?,?) AND deadline_ms <= ? ORDER BY enqueued_at_ms ASC`,
		StateQueued, StateGranted, nowMS)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: select expired: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("lanequeue: scan expired: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lanequeue: expired rows: %w", err)
	}
	out := make([]Ticket, 0, len(ids))
	for _, id := range ids {
		t, err := getTicketTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, finished_at_ms=?, updated_at_ms=?,
			claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
			progress_heartbeat_at_ms=0, progress_expires_at_ms=0,
			last_error='ttl expired' WHERE ticket_id=?`, StateExpired, nowMS, nowMS, id); err != nil {
			return nil, fmt.Errorf("lanequeue: expire ticket: %w", err)
		}
		if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "expired", nowMS, "ttl expired"); err != nil {
			return nil, err
		}
		t.State = StateExpired
		t.FinishedAtMS = nowMS
		t.UpdatedAtMS = nowMS
		t.LastError = "ttl expired"
		out = append(out, t)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("lanequeue: commit expire: %w", err)
	}
	for _, t := range out {
		s.abandonLedger(t.DispatchID, "expired: ttl")
		s.mirrorTicket(ctx, t)
	}
	return out, nil
}

// RecoverStale handles granted tickets whose dispatcher grant lease expired.
// If the ledger has a started row for the dispatch (regardless of PID), the
// outcome is unknown and the ticket is marked unknown rather than re-dispatched.
// Otherwise the ticket returns to queued.
// StaleClaimsResult separates progress-expiry claim releases from tickets
// whose liveness heartbeat alone lapsed while progress remained fresh.
type StaleClaimsResult struct {
	Released            int `json:"released"`
	LivenessExpiredOnly int `json:"liveness_expired_only"`
}

// RecoverStale keeps the legacy single-window signature: it treats lease as
// the progress heartbeat window (progress expiry releases the claim).
func (s *Store) RecoverStale(ctx context.Context, lease time.Duration) (int, error) {
	r, err := s.RecoverStaleClaims(ctx, lease, lease)
	return r.Released, err
}

// RecoverStaleClaims enforces double-heartbeat expiry semantics:
//   - progress heartbeat expired -> release the claim (requeue, or unknown if
//     the ledger already has a started row; unknown is never auto-retried)
//   - lease/liveness heartbeat expired while progress is still fresh -> do
//     not release the claim; only count it in LivenessExpiredOnly
//
// The argument order matches Claim*WithTTLs: leaseTTL (liveness) first, then
// progressTTL.
func (s *Store) RecoverStaleClaims(ctx context.Context, leaseTTL, progressTTL time.Duration) (StaleClaimsResult, error) {
	var result StaleClaimsResult
	if progressTTL <= 0 {
		progressTTL = DefaultProgressHeartbeatTTL
	}
	if leaseTTL <= 0 {
		leaseTTL = DefaultGrantLease
	}
	nowMS := s.nowMS()
	progressCutoff := nowMS - progressTTL.Milliseconds()
	leaseCutoff := nowMS - leaseTTL.Milliseconds()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, fmt.Errorf("lanequeue: begin recover: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT ticket_id, dispatch_id, granted_at_ms,
		lease_heartbeat_at_ms, progress_heartbeat_at_ms
		FROM tickets WHERE state=? AND granted_at_ms > 0 ORDER BY granted_at_ms ASC, ticket_id ASC`,
		StateGranted)
	if err != nil {
		return result, fmt.Errorf("lanequeue: select stale claims: %w", err)
	}
	type candidate struct {
		id, dispatchID                 string
		grantedAt, leaseHB, progressHB int64
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.dispatchID, &c.grantedAt, &c.leaseHB, &c.progressHB); err != nil {
			rows.Close()
			return result, fmt.Errorf("lanequeue: scan stale claim: %w", err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("lanequeue: stale claim rows: %w", err)
	}
	for _, c := range candidates {
		progressTS := c.progressHB
		if progressTS <= 0 {
			progressTS = c.grantedAt
		}
		leaseTS := c.leaseHB
		if leaseTS <= 0 {
			leaseTS = c.grantedAt
		}
		progressExpired := progressTS <= progressCutoff
		livenessExpired := leaseTS <= leaseCutoff
		if !progressExpired {
			if livenessExpired {
				result.LivenessExpiredOnly++
			}
			continue
		}
		t, err := getTicketTx(ctx, tx, c.id)
		if err != nil {
			return result, err
		}
		if ledgerHasStarted(s.opts.LedgerPath, t.DispatchID) {
			if _, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, finished_at_ms=?, updated_at_ms=?,
				claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
				progress_heartbeat_at_ms=0, progress_expires_at_ms=0,
				last_error=? WHERE ticket_id=? AND state=?`,
				StateUnknown, nowMS, nowMS,
				"unknown: progress heartbeat expired with started ledger row; verify before retry",
				c.id, StateGranted); err != nil {
				return result, fmt.Errorf("lanequeue: mark unknown: %w", err)
			}
			if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "unknown", nowMS,
				"progress heartbeat expired with unfinished ledger started"); err != nil {
				return result, err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, granted_at_ms=0, updated_at_ms=?,
				claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
				progress_heartbeat_at_ms=0, progress_expires_at_ms=0,
				last_error=? WHERE ticket_id=? AND state=?`,
				StateQueued, nowMS, "progress heartbeat expired; claim released", c.id, StateGranted); err != nil {
				return result, fmt.Errorf("lanequeue: release stale claim: %w", err)
			}
			if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "requeued", nowMS,
				"progress heartbeat expired; claim released"); err != nil {
				return result, err
			}
		}
		result.Released++
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("lanequeue: commit recover: %w", err)
	}
	return result, nil
}

// RecoverStaleDispatched marks dispatched tickets whose dispatch receipt has
// not arrived within ttl as unknown. It never requeues them automatically: a
// dispatched ticket may still be running, so the safe terminal state is
// "verify before retry". A matching unfinished ledger row gets an unknown
// event after the DB commit (best-effort, never blocks the queue update).
func (s *Store) RecoverStaleDispatched(ctx context.Context, ttl time.Duration) ([]Ticket, error) {
	if ttl <= 0 {
		ttl = DefaultDispatchedTTL
	}
	nowMS := s.nowMS()
	cutoff := nowMS - ttl.Milliseconds()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: begin recover dispatched: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT ticket_id FROM tickets
		WHERE state=? AND dispatched_at_ms > 0 AND dispatched_at_ms <= ?
		ORDER BY dispatched_at_ms ASC`, StateDispatched, cutoff)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: select stale dispatched: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("lanequeue: scan stale dispatched: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lanequeue: stale dispatched rows: %w", err)
	}
	out := make([]Ticket, 0, len(ids))
	reason := fmt.Sprintf("unknown: dispatched receipt missing after %s; verify before retry", ttl)
	for _, id := range ids {
		t, err := getTicketTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		res, err := tx.ExecContext(ctx, `UPDATE tickets SET state=?, finished_at_ms=?, updated_at_ms=?,
			claim_token_hash='', lease_heartbeat_at_ms=0, lease_expires_at_ms=0,
			progress_heartbeat_at_ms=0, progress_expires_at_ms=0,
			last_error=? WHERE ticket_id=? AND state=?`,
			StateUnknown, nowMS, nowMS, reason, id, StateDispatched)
		if err != nil {
			return nil, fmt.Errorf("lanequeue: mark stale dispatched unknown: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("lanequeue: mark stale dispatched rows: %w", err)
		}
		if n == 0 {
			continue
		}
		if err := insertEventTx(ctx, tx, t.TicketID, t.DispatchID, "unknown", nowMS, reason); err != nil {
			return nil, err
		}
		t.State = StateUnknown
		t.FinishedAtMS = nowMS
		t.UpdatedAtMS = nowMS
		t.LastError = reason
		out = append(out, t)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("lanequeue: commit recover dispatched: %w", err)
	}
	for _, t := range out {
		s.noteDispatchUnknown(t.DispatchID, reason)
		s.mirrorTicket(ctx, t)
	}
	return out, nil
}

// ledgerHasStarted checks events without PID liveness so a crashed dispatcher
// still yields unknown instead of a blind retry.
func ledgerHasStarted(ledgerPath, dispatchID string) bool {
	events, err := dispatch.ReadEvents(ledgerPath, dispatchID)
	if err != nil {
		return false
	}
	lastStarted, lastAbandon := -1, -1
	for i, e := range events {
		switch e.Kind {
		case dispatch.KindReceipt:
			return false
		case dispatch.KindStarted:
			lastStarted = i
		case dispatch.KindAbandoned:
			lastAbandon = i
		}
	}
	return lastStarted > lastAbandon
}

func (s *Store) abandonLedger(dispatchID, reason string) {
	ev, err := dispatch.UnfinishedStarted(s.opts.LedgerPath, dispatchID)
	if err != nil || ev == nil {
		return
	}
	_, _ = dispatch.AppendEvent(s.opts.LedgerPath, dispatch.Event{
		DispatchID: dispatchID, Kind: dispatch.KindAbandoned,
		Trace: ev.Trace, Agent: ev.Agent, WorkingDir: ev.WorkingDir,
		Backend: ev.Backend, Detail: clip("lanequeue: "+reason, maxErrorDetailBytes),
	})
}

// noteDispatchUnknown appends an audit unknown row for an ambiguous
// dispatched ledger; it never changes a receipt and never requeues.
func (s *Store) noteDispatchUnknown(dispatchID, reason string) {
	ev, err := dispatch.UnfinishedStarted(s.opts.LedgerPath, dispatchID)
	if err != nil || ev == nil {
		return
	}
	_, _ = dispatch.AppendEvent(s.opts.LedgerPath, dispatch.Event{
		DispatchID: dispatchID, Kind: dispatch.KindUnknown,
		Trace: ev.Trace, Agent: ev.Agent, WorkingDir: ev.WorkingDir,
		Backend: ev.Backend, Detail: clip("lanequeue: "+reason, maxErrorDetailBytes),
	})
}

// AbandonDispatch appends abandoned to an unfinished dispatch ledger row
// (used when a dispatch request definitely failed or was rejected).
func (s *Store) AbandonDispatch(dispatchID, reason string) {
	s.abandonLedger(dispatchID, reason)
}

// LedgerPath returns the dispatch ledger path used for integration.
func (s *Store) LedgerPath() string { return s.opts.LedgerPath }

// View is the read-only snapshot exposed to dash and list UIs.
type View struct {
	Path        string   `json:"path,omitempty"`
	Stats       Stats    `json:"stats"`
	Tickets     []Ticket `json:"tickets"`
	Events      []Event  `json:"events,omitempty"`
	GeneratedMS int64    `json:"generated_ms"`
	// Missing marks a queue file that does not exist yet. Dash renders this as
	// "not initialized" instead of a read error; ReadView never creates it.
	Missing bool `json:"missing,omitempty"`
}

// ReadView opens the DB read-only (dash never mutates queue state). A missing
// database file is an ordinary uninitialized state, not a read error: it
// returns an empty View with Missing=true. Corrupt or unreadable files still
// return an error so the panel can distinguish "not initialized" from
// "broken".
func ReadView(path string, limit int) (*View, error) {
	if path == "" {
		path = DefaultPath()
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &View{
				Path:        abs,
				Tickets:     []Ticket{},
				GeneratedMS: time.Now().UnixMilli(),
				Missing:     true,
			}, nil
		}
		return nil, fmt.Errorf("stat lane queue: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(abs, true))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	v := &View{Path: abs, Tickets: []Ticket{}, GeneratedMS: time.Now().UnixMilli()}
	if err := db.QueryRow(`SELECT COUNT(*) FROM tickets WHERE state=?`, StateQueued).Scan(&v.Stats.Depth); err != nil {
		return nil, fmt.Errorf("read lane queue: %w", err)
	}
	if err := db.QueryRow(`SELECT CAST(value AS INTEGER) FROM meta WHERE key='max_depth'`).Scan(&v.Stats.MaxDepth); err != nil {
		v.Stats.MaxDepth = DefaultMaxDepth
	}
	rows, err := db.Query(`SELECT state, COUNT(*) FROM tickets GROUP BY state`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			rows.Close()
			return nil, err
		}
		v.Stats.Total += n
		switch state {
		case StateQueued:
			v.Stats.Queued = n
		case StateGranted:
			v.Stats.Granted = n
		case StateDispatched:
			v.Stats.Dispatched = n
		case StateCompleted:
			v.Stats.Completed = n
		case StateCancelled:
			v.Stats.Cancelled = n
		case StateExpired:
			v.Stats.Expired = n
		case StateFailed:
			v.Stats.Failed = n
		case StateUnknown:
			v.Stats.Unknown = n
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var oldest sql.NullInt64
	if err := db.QueryRow(`SELECT MIN(enqueued_at_ms) FROM tickets WHERE state=?`, StateQueued).Scan(&oldest); err != nil {
		return nil, err
	}
	if oldest.Valid {
		v.Stats.OldestQueuedMS = oldest.Int64
	}
	if limit <= 0 {
		limit = 100
	}
	readCols, err := ticketReadCols(context.Background(), db)
	if err != nil {
		return nil, err
	}
	trows, err := db.Query(`SELECT `+readCols+` FROM tickets ORDER BY CASE state
		WHEN 'queued' THEN 0 WHEN 'granted' THEN 1 WHEN 'dispatched' THEN 2
		WHEN 'unknown' THEN 3 ELSE 4 END, priority DESC, enqueued_at_ms ASC, ticket_id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		t, err := scanTicket(trows)
		if err != nil {
			trows.Close()
			return nil, err
		}
		v.Tickets = append(v.Tickets, t)
	}
	if err := trows.Err(); err != nil {
		trows.Close()
		return nil, err
	}
	if err := trows.Close(); err != nil {
		return nil, err
	}
	deps, err := loadAllDeps(context.Background(), db)
	if err != nil {
		return nil, err
	}
	for i := range v.Tickets {
		if len(deps[v.Tickets[i].TicketID]) > 0 {
			v.Tickets[i].DependsOn = deps[v.Tickets[i].TicketID]
		}
	}
	return v, nil
}

// MarshalJSON is used by CLI -json output; kept as a helper for consistency.
func (v *View) MarshalJSON() ([]byte, error) {
	type alias View
	return json.Marshal((*alias)(v))
}
