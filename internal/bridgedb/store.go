// Package bridgedb implements the prototype unified state/log database for
// bridge and colab-lab. It is intentionally a small, self-contained slice:
// idempotent standalone initialization, the shared schema, and the core
// state-machine operations that prove the JSON/JSONL replacement model.
//
// The package uses the same pure-Go SQLite driver as internal/lanequeue:
// modernc.org/sqlite, WAL, busy_timeout, one write connection per process, and
// BEGIN IMMEDIATE transactions for cross-process atomic claims.
package bridgedb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
	_ "modernc.org/sqlite"
)

const (
	// DefaultPathEnv overrides the unified database path.
	DefaultPathEnv = "BRIDGE_DB"
	// DefaultStateDirEnv mirrors lanequeue/tasklog: state lives under state dir.
	DefaultStateDirEnv = "BRIDGE_STATE_DIR"

	sqliteBusyTimeoutMS = 5000
	sqliteReadBusyTOMS  = 2000
	// CurrentSchemaVersion is the largest migration this binary understands.
	CurrentSchemaVersion = featureFlagRegistrySchemaVersion

	defaultLaneTTL       = 45 * time.Minute
	defaultGrantLease    = 2 * time.Minute
	defaultMaxAttempts   = 5
	maxLanePayloadBytes  = 1 << 20
	maxEventPayloadBytes = 16 << 10
)

var (
	ErrInvalid           = errors.New("bridgedb: invalid input")
	ErrNoTicket          = errors.New("bridgedb: no claimable lane ticket")
	ErrNotFound          = errors.New("bridgedb: not found")
	ErrConflict          = errors.New("bridgedb: state conflict")
	ErrInvalidTransition = errors.New("bridgedb: invalid lease transition")
	ErrSchemaTooNew      = errors.New("bridgedb: database schema is newer than this binary")
	ErrMigrationChanged  = errors.New("bridgedb: applied migration checksum changed")
	ErrSchemaIncomplete  = errors.New("bridgedb: applied schema is incomplete")
	ErrUnsupported       = errors.New("bridgedb: configuration not supported")
	// ErrStaleEpoch rejects lane writes from an old attempt after a newer claim
	// allocated a higher fencing epoch.
	ErrStaleEpoch = errors.New("bridgedb: stale attempt epoch")
)

// Source values shared by colab-lab and bridge components.
const (
	SourceBridge     = "bridge"
	SourceColabLab   = "colab-lab"
	SourceKaggle     = "kaggle"
	SourceModelScope = "modelscope"
	SourceExternal   = "external"
)

// Lease lifecycle states. History is kept in lease_transitions and events;
// leases holds current state only.
const (
	LeaseRequested = "requested"
	LeaseStarting  = "starting"
	LeaseActive    = "active"
	LeaseDraining  = "draining"
	LeaseLost      = "lost"
	LeaseStopped   = "stopped"
)

var validSources = map[string]bool{
	SourceBridge: true, SourceColabLab: true, SourceKaggle: true,
	SourceModelScope: true, SourceExternal: true,
}

var validLevels = map[string]bool{
	"debug": true, "info": true, "warn": true, "error": true, "critical": true,
}

var validLeaseKinds = map[string]bool{
	"colab": true, "kaggle": true, "modelscope": true, "leased": true, "resident": true,
}

var validLeaseStates = map[string]bool{
	LeaseRequested: true, LeaseStarting: true, LeaseActive: true,
	LeaseDraining: true, LeaseLost: true, LeaseStopped: true,
}

var leaseTransitions = map[string]map[string]bool{
	LeaseRequested: {LeaseStarting: true, LeaseStopped: true, LeaseLost: true},
	LeaseStarting:  {LeaseActive: true, LeaseStopped: true, LeaseLost: true},
	LeaseActive:    {LeaseDraining: true, LeaseStopped: true, LeaseLost: true},
	LeaseDraining:  {LeaseStopped: true, LeaseLost: true},
	LeaseLost:      {LeaseStopped: true},
	LeaseStopped:   {},
}

// Options configures Open. Zero values are safe for standalone use.
type Options struct {
	Path       string
	Role       string // dash, relay, laneq, colab-lab, kaggle, ...
	Source     string // bridge (default), colab-lab, kaggle, modelscope, external
	Version    string
	Now        func() time.Time
	Hostname   string
	PID        int
	NoRegister bool
	// ReadOnly opens an existing main DB without migrations or instance
	// registration. SQLite can still create or touch WAL/SHM sidecars; strict
	// observers must use an owner's read API instead.
	ReadOnly bool
	// ExclusiveWriter is for the owner service. Direct writers from this
	// release take a shared lock and cannot open while the owner is active.
	ExclusiveWriter bool
	// WriterLockTimeout bounds how long Open waits for the cooperative writer
	// lock. Zero keeps the historical fail-fast behavior; positive values let a
	// collector retry after a short-lived writer or an owner that just exited.
	WriterLockTimeout time.Duration
}

// Health is the non-fatal startup status returned by Health. A newer schema
// opens read-only in degraded mode instead of failing process startup.
type Health struct {
	Status              string `json:"status"`
	DegradedReason      string `json:"degraded_reason,omitempty"`
	SchemaVersion       int    `json:"schema_version"`
	BinarySchemaVersion int    `json:"binary_schema_version"`
	Path                string `json:"path"`
	InstanceID          string `json:"instance_id"`
	Role                string `json:"role"`
	Source              string `json:"source"`
}

// Store is a process-local handle to the unified SQLite database.
type Store struct {
	db                 *sql.DB
	path               string
	opts               Options
	instanceID         string
	degraded           string
	writerLock         *os.File
	preAuthoritySchema bool // read-only handle opened before lane_queue had authority
	closeOnce          sync.Once
	cleanup            func() // removes a private snapshot copy on Close
}

// DefaultPath returns BRIDGE_DB, or <state-dir>/bridge.db, defaulting to
// ~/.local/state/bridge/bridge.db (same root as lanequeue/tasklog).
func DefaultPath() string {
	if v := strings.TrimSpace(os.Getenv(DefaultPathEnv)); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv(DefaultStateDirEnv)); v != "" {
		return filepath.Join(v, "bridge.db")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "bridge", "bridge.db")
	}
	return "/tmp/bridge-state/bridge.db"
}

func normalizeOptions(o Options) Options {
	if o.Path == "" {
		o.Path = DefaultPath()
	}
	if strings.TrimSpace(o.Source) == "" {
		o.Source = SourceBridge
	}
	if strings.TrimSpace(o.Role) == "" {
		o.Role = "bridge"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Hostname == "" {
		o.Hostname, _ = os.Hostname()
	}
	if o.PID == 0 {
		o.PID = os.Getpid()
	}
	return o
}

// Open creates the database and applies pending migrations idempotently. It
// never requires a peer component (dash/relay/colab-lab) to be present. If the
// on-disk schema is newer than this binary, it opens read-only and reports a
// degraded Health instead of failing startup.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts = normalizeOptions(opts)
	if !validSources[opts.Source] {
		return nil, fmt.Errorf("%w: source %q", ErrInvalid, opts.Source)
	}
	abs, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: resolve path: %w", err)
	}
	opts.Path = abs
	if opts.ReadOnly {
		return openReadOnly(ctx, opts, abs)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("bridgedb: create state dir: %w", err)
	}
	var lock *os.File
	if opts.WriterLockTimeout > 0 {
		abs, lock, err = fslock.SQLiteWriterTimeout(abs, opts.ExclusiveWriter, opts.WriterLockTimeout)
	} else {
		abs, lock, err = fslock.SQLiteWriter(abs, opts.ExclusiveWriter)
	}
	if err != nil {
		return nil, fmt.Errorf("bridgedb: %w", err)
	}
	opts.Path = abs
	var keepLock bool
	defer func() {
		if !keepLock {
			_ = lock.Close()
		}
	}()
	db, err := sql.Open("sqlite", sqliteDSN(abs, false))
	if err != nil {
		return nil, fmt.Errorf("bridgedb: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: abs, opts: opts}
	if err := s.init(ctx); err != nil {
		_ = db.Close()
		if errors.Is(err, ErrSchemaTooNew) {
			ro, roErr := sql.Open("sqlite", sqliteDSN(abs, true))
			if roErr != nil {
				return nil, fmt.Errorf("bridgedb: open newer schema read-only: %w", roErr)
			}
			ro.SetMaxOpenConns(1)
			s.db = ro
			s.degraded = "schema_newer"
			s.instanceID = newUUID()
			return s, nil
		}
		return nil, err
	}
	_ = os.Chmod(abs, 0o600)
	_ = os.Chmod(abs+"-wal", 0o600)
	_ = os.Chmod(abs+"-shm", 0o600)
	if err := s.registerInstance(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	s.writerLock, keepLock = lock, true
	return s, nil
}

// OpenPassiveReadOnly opens an existing unified main DB with SQLite
// mode=ro&immutable=1 so strictly observe-only readers (dash DB-read shadow,
// keeper snapshot) never create or touch -wal/-shm sidecars in a live state
// tree. It runs no migrations and registers no instance; errors on missing or
// empty files (callers treat that as no_data/UNKNOWN, never zero).
func OpenPassiveReadOnly(ctx context.Context, path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("%w: passive read-only path empty", ErrNotFound)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: resolve passive read-only path: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() || fi.Size() == 0 {
		return nil, fmt.Errorf("%w: passive read-only db missing/empty", ErrNotFound)
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Set("mode", "ro")
	q.Set("immutable", "1")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("bridgedb: open passive sqlite read-only: %w", err)
	}
	db.SetMaxOpenConns(1)
	opts := Options{Path: abs, Role: "dash", ReadOnly: true, NoRegister: true}
	return &Store{db: db, path: abs, opts: opts, instanceID: newUUID()}, nil
}

// dbSnapshotSuffixes is the part of the SQLite WAL family a consistent
// inventory snapshot needs: the main file plus the WAL. -shm is only an index
// that SQLite rebuilds in the private copy, and it changes on every reader, so
// including it in the stability check would make a live snapshot retry
// forever.
var dbSnapshotSuffixes = [...]string{"", "-wal"}

// dbFileSig is the identity of one file in the SQLite family. Size + mtime +
// mode are enough to detect a checkpoint, WAL append/truncate or replace while
// a snapshot copy is in flight; a mismatch makes the copy retry instead of
// returning a torn inventory.
type dbFileSig struct {
	exists  bool
	size    int64
	mtimeNS int64
	mode    os.FileMode
}

func dbFamilySig(path string) ([len(dbSnapshotSuffixes)]dbFileSig, error) {
	var out [len(dbSnapshotSuffixes)]dbFileSig
	for i, suffix := range dbSnapshotSuffixes {
		st, err := os.Stat(path + suffix)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return out, err
		}
		out[i] = dbFileSig{exists: true, size: st.Size(),
			mtimeNS: st.ModTime().UnixNano(), mode: st.Mode()}
	}
	return out, nil
}

func copyDBFamilyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// OpenSnapshotReadOnly opens an existing unified main DB for an inventory
// read that must include committed WAL frames without touching the live state
// tree. immutable=1 deliberately ignores -wal, so a dry-run built on it can
// under-report rows that --apply would delete. Instead this copies the main DB
// and -wal into a private temp dir, verifies they did not change during the
// copy (retrying otherwise), and opens the copy with mode=ro so SQLite replays
// the WAL there and rebuilds -shm privately. The original DB/WAL/SHM are only
// stat'ed and read. Close removes the temp copy.
func OpenSnapshotReadOnly(ctx context.Context, path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("%w: snapshot read-only path empty", ErrNotFound)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: resolve snapshot read-only path: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() || fi.Size() == 0 {
		return nil, fmt.Errorf("%w: snapshot read-only db missing/empty", ErrNotFound)
	}
	const attempts = 5
	var dir string
	for attempt := 0; attempt < attempts; attempt++ {
		tmp, err := os.MkdirTemp("", "bridge-db-snapshot-")
		if err != nil {
			return nil, fmt.Errorf("bridgedb: snapshot temp dir: %w", err)
		}
		before, err := dbFamilySig(abs)
		if err != nil {
			_ = os.RemoveAll(tmp)
			return nil, fmt.Errorf("bridgedb: snapshot stat before copy: %w", err)
		}
		copied := true
		for _, suffix := range dbSnapshotSuffixes {
			err := copyDBFamilyFile(abs+suffix,
				filepath.Join(tmp, "bridge.db"+suffix))
			if err == nil {
				continue
			}
			if suffix != "" && os.IsNotExist(err) {
				// The sidecar vanished between stat and open; the
				// after-copy signature check decides whether to retry.
				continue
			}
			_ = os.RemoveAll(tmp)
			if suffix == "" {
				return nil, fmt.Errorf("bridgedb: snapshot copy main db: %w", err)
			}
			copied = false
			break
		}
		if !copied {
			if attempt == attempts-1 {
				return nil, fmt.Errorf("bridgedb: snapshot copy sidecars unstable")
			}
			continue
		}
		after, err := dbFamilySig(abs)
		if err != nil {
			_ = os.RemoveAll(tmp)
			return nil, fmt.Errorf("bridgedb: snapshot stat after copy: %w", err)
		}
		if before == after {
			dir = tmp
			break
		}
		_ = os.RemoveAll(tmp)
		if attempt == attempts-1 {
			return nil, fmt.Errorf("bridgedb: snapshot source changed during copy")
		}
	}
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(dir, "bridge.db"), true))
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("bridgedb: open snapshot sqlite read-only: %w", err)
	}
	db.SetMaxOpenConns(1)
	opts := Options{Path: abs, Role: "dash", ReadOnly: true, NoRegister: true}
	return &Store{db: db, path: abs, opts: opts, instanceID: newUUID(),
		cleanup: func() { _ = os.RemoveAll(dir) }}, nil
}

// openReadOnly opens an existing unified main DB without running migrations.
// WAL/SHM may still be touched. A newer schema is reported as
// degraded, which lets readers fall back to legacy JSON during a mixed-version
// rollout.
func openReadOnly(ctx context.Context, opts Options, abs string) (*Store, error) {
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("bridgedb: open read-only: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(abs, true))
	if err != nil {
		return nil, fmt.Errorf("bridgedb: open sqlite read-only: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: abs, opts: opts, instanceID: newUUID()}
	maxVersion, schemaNewer, preAuthority, err := readOnlyLedgerStatus(ctx, db, migrations)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("bridgedb: read schema version read-only: %w", err)
	}
	if err := verifySchema(ctx, db, int(maxVersion)); err != nil {
		_ = db.Close()
		return nil, err
	}
	if schemaNewer {
		s.degraded = "schema_newer"
	}
	s.preAuthoritySchema = preAuthority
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
		q.Add("_pragma", "cache_size(-4096)")
		q.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	return u.String()
}

func (s *Store) init(ctx context.Context) error {
	if err := validateMigrations(migrations); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, schemaMigrationsSQL); err != nil {
		return fmt.Errorf("bridgedb: init migration table: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("bridgedb: begin migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schemaMigrationsSQL); err != nil {
		return fmt.Errorf("bridgedb: init migration table in tx: %w", err)
	}
	// BEGIN IMMEDIATE serializes writers. The applied set is re-read inside
	// the transaction, so a process that waited on the lock cannot re-run a
	// migration another process just recorded.
	if err := s.applyMigrations(ctx, tx, migrations); err != nil {
		return err
	}
	var finalMax sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&finalMax); err != nil {
		return fmt.Errorf("bridgedb: read final schema version: %w", err)
	}
	finalVersion := 0
	if finalMax.Valid {
		finalVersion = int(finalMax.Int64)
	}
	if err := verifySchema(ctx, tx, finalVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("bridgedb: commit migration: %w", err)
	}
	return nil
}

func (s *Store) registerInstance(ctx context.Context) error {
	if s.opts.NoRegister {
		s.instanceID = newUUID()
		return nil
	}
	id := newUUID()
	now := s.nowMS()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO instances(instance_id,source,role,hostname,version,pid,started_at,last_seen_at,state)
		 VALUES(?,?,?,?,?,?,?,?,'active')`,
		id, s.opts.Source, s.opts.Role, s.opts.Hostname, s.opts.Version, s.opts.PID, now, now)
	if err != nil {
		return fmt.Errorf("bridgedb: register instance: %w", err)
	}
	s.instanceID = id
	return nil
}

// Close closes the underlying connection pool.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var err error
	s.closeOnce.Do(func() {
		err = s.db.Close()
		if s.writerLock != nil {
			err = errors.Join(err, s.writerLock.Close())
		}
		if s.cleanup != nil {
			s.cleanup()
		}
	})
	return err
}

// Path returns the resolved database path.
func (s *Store) Path() string { return s.path }

// InstanceID returns the UUID generated for this process, not a hostname/name.
func (s *Store) InstanceID() string { return s.instanceID }

// SQL exposes the unified DB handle to sibling domain stores (for example
// internal/mailbox) so they use the exact same file, pragmas, and migration
// history. Callers must not retain the handle after Close, and must use WithTx
// for writes so BEGIN IMMEDIATE/one-writer rules are preserved.
func (s *Store) SQL() *sql.DB { return s.db }

// WithTx runs fn in a single BEGIN IMMEDIATE transaction on the unified DB.
// A degraded (read-only/newer-schema) store rejects writes explicitly.
func (s *Store) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("bridgedb: begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("bridgedb: commit tx: %w", err)
	}
	return nil
}

// DegradedReason reports why the store is read-only/degraded, or "".
func (s *Store) DegradedReason() string { return s.degraded }

// NowMS returns the store's clock in Unix milliseconds.
func (s *Store) NowMS() int64 { return s.nowMS() }

func (s *Store) nowMS() int64 { return s.opts.Now().UTC().UnixMilli() }

// Health reports schema/degraded state without failing.
func (s *Store) Health(ctx context.Context) Health {
	h := Health{
		Status: "ok", SchemaVersion: CurrentSchemaVersion,
		BinarySchemaVersion: CurrentSchemaVersion, Path: s.path,
		InstanceID: s.instanceID, Role: s.opts.Role, Source: s.opts.Source,
	}
	if s.degraded != "" {
		h.Status = "degraded"
		h.DegradedReason = s.degraded
	}
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&v); err == nil && v.Valid {
		h.SchemaVersion = int(v.Int64)
	} else if err != nil && h.Status == "ok" {
		h.Status = "degraded"
		h.DegradedReason = "schema_unreadable"
	}
	return h
}

// HeartbeatInstance updates the registry row for this instance.
func (s *Store) HeartbeatInstance(ctx context.Context, state string) error {
	if s.degraded != "" {
		return nil
	}
	if state == "" {
		state = "active"
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE instances SET last_seen_at=?, state=? WHERE instance_id=?`,
		s.nowMS(), state, s.instanceID)
	if err != nil {
		return fmt.Errorf("bridgedb: heartbeat instance: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Event is one row from the append-only event log. History is never updated
// in place; retention deletes only old rows in bounded batches.
type Event struct {
	Seq         int64  `json:"seq"`
	EventID     string `json:"event_id"`
	OccurredAt  int64  `json:"occurred_at"`
	ReceivedAt  int64  `json:"received_at"`
	Source      string `json:"source"`
	InstanceID  string `json:"instance_id,omitempty"`
	Level       string `json:"level"`
	Kind        string `json:"kind"`
	Trace       string `json:"trace,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	LaneID      string `json:"lane_id,omitempty"`
	LeaseID     string `json:"lease_id,omitempty"`
	Backend     string `json:"backend,omitempty"`
	Message     string `json:"message,omitempty"`
	PayloadJSON string `json:"payload_json,omitempty"`
	DedupeKey   string `json:"dedupe_key,omitempty"`
}

// EventInput is the batch-ingest payload for POST /v1/events.
type EventInput struct {
	OccurredAt  int64
	Source      string
	InstanceID  string
	Level       string
	Kind        string
	Trace       string
	SessionID   string
	LaneID      string
	LeaseID     string
	Backend     string
	Message     string
	PayloadJSON string
	DedupeKey   string
}

// AppendEvent appends one event. A non-empty DedupeKey makes retries
// idempotent: the original row is returned instead of inserting a duplicate.
func (s *Store) AppendEvent(ctx context.Context, in EventInput) (Event, error) {
	if s.degraded != "" {
		return Event{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if in.Source == "" {
		in.Source = s.opts.Source
	}
	if in.InstanceID == "" {
		in.InstanceID = s.instanceID
	}
	if in.Level == "" {
		in.Level = "info"
	}
	in.Kind = strings.TrimSpace(in.Kind)
	if in.Kind == "" {
		return Event{}, fmt.Errorf("%w: event kind required", ErrInvalid)
	}
	if !validSources[in.Source] {
		return Event{}, fmt.Errorf("%w: source %q", ErrInvalid, in.Source)
	}
	if !validLevels[in.Level] {
		return Event{}, fmt.Errorf("%w: level %q", ErrInvalid, in.Level)
	}
	if len(in.Message) > 4096 {
		return Event{}, fmt.Errorf("%w: message too long", ErrInvalid)
	}
	payload, err := normalizeJSON(in.PayloadJSON, maxEventPayloadBytes)
	if err != nil {
		return Event{}, err
	}
	now := s.nowMS()
	if in.OccurredAt == 0 {
		in.OccurredAt = now
	}
	ev := Event{
		EventID: newUUID(), OccurredAt: in.OccurredAt, ReceivedAt: now,
		Source: in.Source, InstanceID: in.InstanceID, Level: in.Level,
		Kind: in.Kind, Trace: in.Trace, SessionID: in.SessionID, LaneID: in.LaneID,
		LeaseID: in.LeaseID, Backend: in.Backend, Message: in.Message,
		PayloadJSON: payload, DedupeKey: in.DedupeKey,
	}
	dedupe := sql.NullString{String: in.DedupeKey, Valid: in.DedupeKey != ""}
	q := `INSERT INTO events(event_id,occurred_at,received_at,source,instance_id,level,kind,trace,session_id,lane_id,lease_id,backend,message,payload_json,dedupe_key)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	if in.DedupeKey != "" {
		q += ` ON CONFLICT(dedupe_key) DO NOTHING`
	}
	res, err := s.db.ExecContext(ctx, q,
		ev.EventID, ev.OccurredAt, ev.ReceivedAt, ev.Source, ev.InstanceID,
		ev.Level, ev.Kind, ev.Trace, ev.SessionID, ev.LaneID, ev.LeaseID,
		ev.Backend, ev.Message, ev.PayloadJSON, dedupe)
	if err != nil {
		return Event{}, fmt.Errorf("bridgedb: append event: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		existing, err := s.eventByDedupe(ctx, in.DedupeKey)
		if err != nil {
			return Event{}, err
		}
		return existing, nil
	}
	seq, _ := res.LastInsertId()
	ev.Seq = seq
	return ev, nil
}

func (s *Store) eventByDedupe(ctx context.Context, key string) (Event, error) {
	row := s.db.QueryRowContext(ctx, `SELECT seq,event_id,occurred_at,received_at,source,instance_id,level,kind,trace,session_id,lane_id,lease_id,backend,message,payload_json,COALESCE(dedupe_key,'')
		FROM events WHERE dedupe_key=?`, key)
	return scanEvent(row)
}

func scanEvent(row interface{ Scan(...any) error }) (Event, error) {
	var ev Event
	err := row.Scan(&ev.Seq, &ev.EventID, &ev.OccurredAt, &ev.ReceivedAt,
		&ev.Source, &ev.InstanceID, &ev.Level, &ev.Kind, &ev.Trace,
		&ev.SessionID, &ev.LaneID, &ev.LeaseID, &ev.Backend, &ev.Message,
		&ev.PayloadJSON, &ev.DedupeKey)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	if err != nil {
		return Event{}, fmt.Errorf("bridgedb: scan event: %w", err)
	}
	return ev, nil
}

// EventQuery filters history reads. Seq ordering is ascending so callers can
// resume from the last seen sequence.
type EventQuery struct {
	AfterSeq int64
	Source   string
	Level    string
	Kind     string
	Trace    string
	LaneID   string
	LeaseID  string
	SinceMS  int64
	UntilMS  int64
	Limit    int
}

// QueryEvents returns append-only history in ascending sequence order.
func (s *Store) QueryEvents(ctx context.Context, q EventQuery) ([]Event, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	sqlText := `SELECT seq,event_id,occurred_at,received_at,source,instance_id,level,kind,trace,session_id,lane_id,lease_id,backend,message,payload_json,COALESCE(dedupe_key,'')
		FROM events WHERE seq > ?`
	args := []any{q.AfterSeq}
	if q.Source != "" {
		sqlText += ` AND source=?`
		args = append(args, q.Source)
	}
	if q.Level != "" {
		sqlText += ` AND level=?`
		args = append(args, q.Level)
	}
	if q.Kind != "" {
		sqlText += ` AND kind=?`
		args = append(args, q.Kind)
	}
	if q.Trace != "" {
		sqlText += ` AND trace=?`
		args = append(args, q.Trace)
	}
	if q.LaneID != "" {
		sqlText += ` AND lane_id=?`
		args = append(args, q.LaneID)
	}
	if q.LeaseID != "" {
		sqlText += ` AND lease_id=?`
		args = append(args, q.LeaseID)
	}
	if q.SinceMS > 0 {
		sqlText += ` AND occurred_at>=?`
		args = append(args, q.SinceMS)
	}
	if q.UntilMS > 0 {
		sqlText += ` AND occurred_at<=?`
		args = append(args, q.UntilMS)
	}
	sqlText += ` ORDER BY seq ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: query events: %w", err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate events: %w", err)
	}
	return out, nil
}

const (
	LaneAuthorityNative       = "native"
	LaneAuthorityLegacyMirror = "legacy_mirror"
	LaneAuthorityUnclassified = "unclassified"
)

// LaneTicket is one lane_queue row. Only tickets enqueued natively in this
// DB can be claimed here. Legacy mirrors and pre-v5 unclassified rows are
// views, not an alternate admission authority.
type LaneTicket struct {
	TicketID        string `json:"ticket_id"`
	DispatchID      string `json:"dispatch_id"`
	Authority       string `json:"authority"`
	LaneID          string `json:"lane_id,omitempty"`
	AgentType       string `json:"agent_type,omitempty"`
	WorkingDir      string `json:"working_dir,omitempty"`
	PromptRef       string `json:"prompt_ref,omitempty"`
	PayloadJSON     string `json:"payload_json,omitempty"`
	Priority        int    `json:"priority"`
	EstMB           int64  `json:"est_mb,omitempty"`
	State           string `json:"state"`
	Backend         string `json:"backend,omitempty"`
	OwnerInstanceID string `json:"owner_instance_id,omitempty"`
	ClaimToken      string `json:"claim_token,omitempty"`
	Attempts        int    `json:"attempts"`
	Epoch           int64  `json:"epoch,omitempty"`
	MaxAttempts     int    `json:"max_attempts"`
	EnqueuedAt      int64  `json:"enqueued_at"`
	UpdatedAt       int64  `json:"updated_at"`
	NotBeforeAt     int64  `json:"not_before_at,omitempty"`
	ExpiresAt       int64  `json:"expires_at,omitempty"`
	GrantedAt       int64  `json:"granted_at,omitempty"`
	LeaseExpiresAt  int64  `json:"lease_expires_at,omitempty"`
	DispatchedAt    int64  `json:"dispatched_at,omitempty"`
	FinishedAt      int64  `json:"finished_at,omitempty"`
	LastError       string `json:"last_error,omitempty"`
}

// LaneEnqueueInput is POST /v1/lane-queue/tickets.
type LaneEnqueueInput struct {
	DispatchID  string
	TicketID    string
	LaneID      string
	AgentType   string
	WorkingDir  string
	PromptRef   string
	PayloadJSON string
	Priority    int
	EstMB       int64
	MaxAttempts int
	TTL         time.Duration
	ExpiresAtMS int64
	NotBeforeMS int64
}

const laneTicketColsWithoutAuthority = `ticket_id,dispatch_id,lane_id,agent_type,working_dir,prompt_ref,payload_json,priority,est_mb,state,backend,owner_instance_id,claim_token_hash,attempts,epoch,max_attempts,enqueued_at,updated_at,not_before_at,expires_at,granted_at,lease_expires_at,dispatched_at,finished_at,last_error`
const laneTicketCols = laneTicketColsWithoutAuthority + `,authority`

// Readers opened before the v5 writer migration must not migrate the DB or
// assume provenance. Reopen the handle after migration to see recorded authority.
func (s *Store) laneAuthorityReadExpr() string {
	if s.preAuthoritySchema {
		return `'` + LaneAuthorityUnclassified + `'`
	}
	return `authority`
}

func (s *Store) laneTicketReadCols() string {
	return laneTicketColsWithoutAuthority + `,` + s.laneAuthorityReadExpr()
}

func scanLaneTicket(row interface{ Scan(...any) error }) (LaneTicket, error) {
	var t LaneTicket
	var claimHash string
	err := row.Scan(&t.TicketID, &t.DispatchID, &t.LaneID, &t.AgentType,
		&t.WorkingDir, &t.PromptRef, &t.PayloadJSON, &t.Priority, &t.EstMB,
		&t.State, &t.Backend, &t.OwnerInstanceID, &claimHash, &t.Attempts, &t.Epoch,
		&t.MaxAttempts, &t.EnqueuedAt, &t.UpdatedAt, &t.NotBeforeAt,
		&t.ExpiresAt, &t.GrantedAt, &t.LeaseExpiresAt, &t.DispatchedAt,
		&t.FinishedAt, &t.LastError, &t.Authority)
	if errors.Is(err, sql.ErrNoRows) {
		return LaneTicket{}, ErrNotFound
	}
	if err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: scan lane ticket: %w", err)
	}
	return t, nil
}

// EnqueueLane inserts a ticket. dispatch_id is the idempotency key: re-enqueue
// returns the original ticket and dedup=true.
func (s *Store) EnqueueLane(ctx context.Context, in LaneEnqueueInput) (ticket LaneTicket, dedup bool, err error) {
	if s.degraded != "" {
		return LaneTicket{}, false, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	in.DispatchID = strings.TrimSpace(in.DispatchID)
	if in.DispatchID == "" || len(in.DispatchID) > 128 {
		return LaneTicket{}, false, fmt.Errorf("%w: dispatch_id must be 1..128 bytes", ErrInvalid)
	}
	if in.EstMB < 0 {
		return LaneTicket{}, false, fmt.Errorf("%w: est_mb must be >= 0", ErrInvalid)
	}
	if in.MaxAttempts <= 0 {
		in.MaxAttempts = defaultMaxAttempts
	}
	payload, err := normalizeJSON(in.PayloadJSON, maxLanePayloadBytes)
	if err != nil {
		return LaneTicket{}, false, err
	}
	now := s.nowMS()
	expiresAt := in.ExpiresAtMS
	if expiresAt == 0 {
		ttl := in.TTL
		if ttl <= 0 {
			ttl = defaultLaneTTL
		}
		expiresAt = now + ttl.Milliseconds()
	}
	ticketID := strings.TrimSpace(in.TicketID)
	if ticketID == "" {
		ticketID = "lq-" + newUUID()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LaneTicket{}, false, fmt.Errorf("bridgedb: begin enqueue: %w", err)
	}
	defer tx.Rollback()
	existing, scanErr := scanLaneTicket(tx.QueryRowContext(ctx,
		`SELECT `+laneTicketCols+` FROM lane_queue WHERE dispatch_id=?`, in.DispatchID))
	if scanErr == nil {
		if existing.Authority != LaneAuthorityNative {
			return LaneTicket{}, false, fmt.Errorf("%w: dispatch_id is not native to this queue", ErrConflict)
		}
		if err := tx.Commit(); err != nil {
			return LaneTicket{}, false, err
		}
		return existing, true, nil
	}
	if !errors.Is(scanErr, ErrNotFound) {
		return LaneTicket{}, false, scanErr
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO lane_queue(ticket_id,dispatch_id,lane_id,agent_type,working_dir,prompt_ref,payload_json,priority,est_mb,state,max_attempts,enqueued_at,updated_at,not_before_at,expires_at,authority)
		 VALUES(?,?,?,?,?,?,?,?,?,'queued',?,?,?,?,?,?)`,
		ticketID, in.DispatchID, in.LaneID, in.AgentType, in.WorkingDir,
		in.PromptRef, payload, in.Priority, in.EstMB, in.MaxAttempts,
		now, now, in.NotBeforeMS, expiresAt, LaneAuthorityNative)
	if err != nil {
		return LaneTicket{}, false, fmt.Errorf("bridgedb: enqueue lane ticket: %w", err)
	}
	t, err := scanLaneTicket(tx.QueryRowContext(ctx,
		`SELECT `+laneTicketCols+` FROM lane_queue WHERE ticket_id=?`, ticketID))
	if err != nil {
		return LaneTicket{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return LaneTicket{}, false, fmt.Errorf("bridgedb: commit enqueue: %w", err)
	}
	return t, false, nil
}

// ClaimLane atomically grants the highest-priority claimable queued ticket.
func (s *Store) ClaimLane(ctx context.Context, ownerInstanceID string, leaseTTL time.Duration) (LaneTicket, error) {
	if s.degraded != "" {
		return LaneTicket{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ownerInstanceID == "" {
		ownerInstanceID = s.instanceID
	}
	if leaseTTL <= 0 {
		leaseTTL = defaultGrantLease
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: begin claim: %w", err)
	}
	defer tx.Rollback()
	now := s.nowMS()
	t, err := scanLaneTicket(tx.QueryRowContext(ctx,
		`SELECT `+laneTicketCols+` FROM lane_queue
		 WHERE authority=? AND state='queued' AND epoch<9223372036854775807
		 AND (not_before_at=0 OR not_before_at<=?) AND (expires_at=0 OR expires_at>?)
		 ORDER BY priority DESC, enqueued_at ASC, ticket_id ASC LIMIT 1`, LaneAuthorityNative, now, now))
	if errors.Is(err, ErrNotFound) {
		return LaneTicket{}, ErrNoTicket
	}
	if err != nil {
		return LaneTicket{}, err
	}
	// A claim secret is not an identity: do not use newUUID's time fallback.
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: generate claim token: %w", err)
	}
	token := hex.EncodeToString(secret[:])
	leaseExpires := now + leaseTTL.Milliseconds()
	res, err := tx.ExecContext(ctx,
		`UPDATE lane_queue SET state='granted',owner_instance_id=?,claim_token_hash=?,attempts=attempts+1,epoch=epoch+1,granted_at=?,lease_expires_at=?,updated_at=?
		 WHERE ticket_id=? AND authority=? AND state='queued' AND epoch=?`,
		ownerInstanceID, tokenHash(token), now, leaseExpires, now, t.TicketID, LaneAuthorityNative, t.Epoch)
	if err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: claim lane ticket: %w", err)
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return LaneTicket{}, ErrConflict
	}
	if err := tx.Commit(); err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: commit claim: %w", err)
	}
	t.State = "granted"
	t.OwnerInstanceID = ownerInstanceID
	t.ClaimToken = token
	t.Attempts++
	t.Epoch++
	t.GrantedAt = now
	t.LeaseExpiresAt = leaseExpires
	t.UpdatedAt = now
	return t, nil
}

// ValidateAttemptEpoch is the phase-1 resource-side fencing check for lane
// writes. An old attempt (or a missing/unknown epoch) is rejected once a newer
// claim has advanced the ticket epoch; warnings from a preempted spot lease
// cannot be relied on, so the stored epoch is the authority.
func ValidateAttemptEpoch(current, presented int64) error {
	if presented <= 0 || presented != current {
		return fmt.Errorf("%w: presented=%d current=%d", ErrStaleEpoch, presented, current)
	}
	return nil
}

func nativeLaneEpochTx(ctx context.Context, tx *sql.Tx, ticketID string) (int64, error) {
	var epoch int64
	err := tx.QueryRowContext(ctx, `SELECT epoch FROM lane_queue WHERE ticket_id=? AND authority=?`, ticketID, LaneAuthorityNative).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("bridgedb: read lane epoch: %w", err)
	}
	return epoch, nil
}

func (s *Store) currentLaneEpoch(ctx context.Context, ticketID string) (int64, error) {
	var epoch int64
	err := s.db.QueryRowContext(ctx, `SELECT epoch FROM lane_queue WHERE ticket_id=? AND authority=?`, ticketID, LaneAuthorityNative).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("bridgedb: read lane epoch: %w", err)
	}
	return epoch, nil
}

// HeartbeatLane extends the claim lease for a granted ticket. Legacy callers
// pass no epoch and use the currently observed epoch; workers should call
// HeartbeatLaneFenced with the epoch captured at claim time.
func (s *Store) HeartbeatLane(ctx context.Context, ticketID, claimToken string, ttl time.Duration) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	epoch, err := s.currentLaneEpoch(ctx, ticketID)
	if err != nil {
		return err
	}
	return s.HeartbeatLaneFenced(ctx, ticketID, claimToken, epoch, ttl)
}

// HeartbeatLaneFenced extends a claim lease only if epoch still matches the
// ticket's current fencing epoch.
func (s *Store) HeartbeatLaneFenced(ctx context.Context, ticketID, claimToken string, epoch int64, ttl time.Duration) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ttl <= 0 {
		ttl = defaultGrantLease
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("bridgedb: begin heartbeat lane ticket: %w", err)
	}
	defer tx.Rollback()
	// Test the deadline after acquiring the writer lock, not before waiting.
	now := s.nowMS()
	current, err := nativeLaneEpochTx(ctx, tx, ticketID)
	if err != nil {
		return err
	}
	if err := ValidateAttemptEpoch(current, epoch); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE lane_queue SET lease_expires_at=?, updated_at=?
		 WHERE ticket_id=? AND authority=? AND state='granted' AND claim_token_hash=? AND lease_expires_at>? AND epoch=?`,
		now+ttl.Milliseconds(), now, ticketID, LaneAuthorityNative, tokenHash(claimToken), now, epoch)
	if err != nil {
		return fmt.Errorf("bridgedb: heartbeat lane ticket: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrConflict
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("bridgedb: commit heartbeat lane ticket: %w", err)
	}
	return nil
}

// CompleteLane moves a granted/dispatched ticket to a terminal state. Legacy
// callers use the current epoch; workers should call CompleteLaneFenced with
// their captured claim epoch.
func (s *Store) CompleteLane(ctx context.Context, ticketID, claimToken, state, lastError string) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	epoch, err := s.currentLaneEpoch(ctx, ticketID)
	if err != nil {
		return err
	}
	return s.CompleteLaneFenced(ctx, ticketID, claimToken, epoch, state, lastError)
}

// CompleteLaneFenced completes/fails a ticket only if epoch still matches the
// ticket's current fencing epoch.
func (s *Store) CompleteLaneFenced(ctx context.Context, ticketID, claimToken string, epoch int64, state, lastError string) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if state != "completed" && state != "failed" && state != "cancelled" {
		return fmt.Errorf("%w: terminal state %q", ErrInvalid, state)
	}
	if len(lastError) > 2048 {
		return fmt.Errorf("%w: last_error too long", ErrInvalid)
	}
	now := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("bridgedb: begin complete lane ticket: %w", err)
	}
	defer tx.Rollback()
	current, err := nativeLaneEpochTx(ctx, tx, ticketID)
	if err != nil {
		return err
	}
	if err := ValidateAttemptEpoch(current, epoch); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE lane_queue SET state=?, finished_at=?, last_error=?, updated_at=?
		 WHERE ticket_id=? AND authority=? AND claim_token_hash=? AND state IN ('granted','dispatched') AND epoch=?`,
		state, now, lastError, now, ticketID, LaneAuthorityNative, tokenHash(claimToken), epoch)
	if err != nil {
		return fmt.Errorf("bridgedb: complete lane ticket: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrConflict
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("bridgedb: commit complete lane ticket: %w", err)
	}
	return nil
}

// LeaseRequest is a demand for a lease in lease_queue, before a concrete lease
// exists. Complete colab/kaggle lifecycle lives in leases.
type LeaseRequest struct {
	RequestID             string `json:"request_id"`
	Kind                  string `json:"kind"`
	Backend               string `json:"backend,omitempty"`
	Account               string `json:"account,omitempty"`
	Priority              int    `json:"priority"`
	State                 string `json:"state"`
	RequestedByInstanceID string `json:"requested_by_instance_id,omitempty"`
	RequestedAt           int64  `json:"requested_at"`
	UpdatedAt             int64  `json:"updated_at"`
	ExpiresAt             int64  `json:"expires_at,omitempty"`
	FulfilledLeaseID      string `json:"fulfilled_lease_id,omitempty"`
	Reason                string `json:"reason,omitempty"`
	PayloadJSON           string `json:"payload_json,omitempty"`
}

// LeaseRequestInput is POST /v1/lease-requests.
type LeaseRequestInput struct {
	RequestID             string
	Kind                  string
	Backend               string
	Account               string
	Priority              int
	RequestedByInstanceID string
	ExpiresAtMS           int64
	Reason                string
	PayloadJSON           string
}

// RequestLease queues a lease demand.
func (s *Store) RequestLease(ctx context.Context, in LeaseRequestInput) (LeaseRequest, error) {
	if s.degraded != "" {
		return LeaseRequest{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if !validLeaseKinds[in.Kind] {
		return LeaseRequest{}, fmt.Errorf("%w: lease kind %q", ErrInvalid, in.Kind)
	}
	payload, err := normalizeJSON(in.PayloadJSON, 16384)
	if err != nil {
		return LeaseRequest{}, err
	}
	now := s.nowMS()
	id := strings.TrimSpace(in.RequestID)
	if id == "" {
		id = "lr-" + newUUID()
	}
	by := in.RequestedByInstanceID
	if by == "" {
		by = s.instanceID
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO lease_queue(request_id,kind,backend,account,priority,state,requested_by_instance_id,requested_at,updated_at,expires_at,reason,payload_json)
		 VALUES(?,?,?,?,?,'queued',?,?,?,?,?,?)`,
		id, in.Kind, in.Backend, in.Account, in.Priority, by, now, now,
		in.ExpiresAtMS, in.Reason, payload)
	if err != nil {
		return LeaseRequest{}, fmt.Errorf("bridgedb: request lease: %w", err)
	}
	return LeaseRequest{
		RequestID: id, Kind: in.Kind, Backend: in.Backend, Account: in.Account,
		Priority: in.Priority, State: "queued", RequestedByInstanceID: by,
		RequestedAt: now, UpdatedAt: now, ExpiresAt: in.ExpiresAtMS,
		Reason: in.Reason, PayloadJSON: payload,
	}, nil
}

// Lease is the current row in leases. History lives in lease_transitions.
type Lease struct {
	LeaseID      string `json:"lease_id"`
	RequestID    string `json:"request_id,omitempty"`
	Kind         string `json:"kind"`
	Source       string `json:"source"`
	BackendID    string `json:"backend_id,omitempty"`
	Backend      string `json:"backend,omitempty"`
	Account      string `json:"account,omitempty"`
	InstanceID   string `json:"instance_id,omitempty"`
	Provider     string `json:"provider,omitempty"`
	Role         string `json:"role"`
	State        string `json:"state"`
	Generation   int64  `json:"generation"`
	RequestedAt  int64  `json:"requested_at"`
	StartingAt   int64  `json:"starting_at,omitempty"`
	ActiveAt     int64  `json:"active_at,omitempty"`
	DrainingAt   int64  `json:"draining_at,omitempty"`
	LostAt       int64  `json:"lost_at,omitempty"`
	StoppedAt    int64  `json:"stopped_at,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	HeartbeatAt  int64  `json:"heartbeat_at,omitempty"`
	UpdatedAt    int64  `json:"updated_at"`
	RelayGroup   string `json:"relay_group,omitempty"`
	Endpoint     string `json:"endpoint,omitempty"`
	Reason       string `json:"reason,omitempty"`
	MetadataJSON string `json:"metadata_json,omitempty"`
}

// LeaseInput is POST /v1/leases (initial state is always requested).
type LeaseInput struct {
	LeaseID      string
	RequestID    string
	Kind         string
	Source       string
	BackendID    string
	Backend      string
	Account      string
	InstanceID   string
	Provider     string
	Role         string
	Generation   int64
	ExpiresAtMS  int64
	RelayGroup   string
	Endpoint     string
	MetadataJSON string
}

// CreateLease inserts a lease in requested state.
func (s *Store) CreateLease(ctx context.Context, in LeaseInput) (Lease, error) {
	if s.degraded != "" {
		return Lease{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if !validLeaseKinds[in.Kind] {
		return Lease{}, fmt.Errorf("%w: lease kind %q", ErrInvalid, in.Kind)
	}
	if in.Source == "" {
		in.Source = s.opts.Source
	}
	if !validSources[in.Source] {
		return Lease{}, fmt.Errorf("%w: source %q", ErrInvalid, in.Source)
	}
	if in.Role == "" {
		in.Role = "active"
	}
	meta, err := normalizeJSON(in.MetadataJSON, 8192)
	if err != nil {
		return Lease{}, err
	}
	now := s.nowMS()
	id := strings.TrimSpace(in.LeaseID)
	if id == "" {
		id = "lease-" + newUUID()
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO leases(lease_id,request_id,kind,source,backend_id,backend,account,instance_id,provider,role,state,generation,requested_at,expires_at,updated_at,relay_group,endpoint,metadata_json)
		 VALUES(?,?,?,?,?,?,?,?,?,?,'requested',?,?,?,?,?,?,?)`,
		id, in.RequestID, in.Kind, in.Source, in.BackendID, in.Backend,
		in.Account, in.InstanceID, in.Provider, in.Role, in.Generation,
		now, in.ExpiresAtMS, now, in.RelayGroup, in.Endpoint, meta)
	if err != nil {
		return Lease{}, fmt.Errorf("bridgedb: create lease: %w", err)
	}
	return Lease{
		LeaseID: id, RequestID: in.RequestID, Kind: in.Kind, Source: in.Source,
		BackendID: in.BackendID, Backend: in.Backend, Account: in.Account,
		InstanceID: in.InstanceID, Provider: in.Provider, Role: in.Role,
		State: LeaseRequested, Generation: in.Generation, RequestedAt: now,
		ExpiresAt: in.ExpiresAtMS, UpdatedAt: now, RelayGroup: in.RelayGroup,
		Endpoint: in.Endpoint, MetadataJSON: meta,
	}, nil
}

// TransitionLease validates and records a lifecycle transition. It updates
// only the current-state row and appends history to lease_transitions.
func (s *Store) TransitionLease(ctx context.Context, leaseID, toState, reason, actorInstanceID string) (Lease, error) {
	if s.degraded != "" {
		return Lease{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if !validLeaseStates[toState] {
		return Lease{}, fmt.Errorf("%w: state %q", ErrInvalid, toState)
	}
	reason = strings.TrimSpace(reason)
	if len(reason) > 1024 {
		return Lease{}, fmt.Errorf("%w: reason too long", ErrInvalid)
	}
	if toState == LeaseDraining || toState == LeaseLost || toState == LeaseStopped {
		if reason == "" {
			return Lease{}, fmt.Errorf("%w: reason required for %s", ErrInvalid, toState)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Lease{}, fmt.Errorf("bridgedb: begin lease transition: %w", err)
	}
	defer tx.Rollback()
	row := tx.QueryRowContext(ctx, `SELECT state FROM leases WHERE lease_id=?`, leaseID)
	var from string
	if err := row.Scan(&from); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Lease{}, ErrNotFound
		}
		return Lease{}, fmt.Errorf("bridgedb: read lease state: %w", err)
	}
	if from == toState || !leaseTransitions[from][toState] {
		return Lease{}, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, toState)
	}
	now := s.nowMS()
	if actorInstanceID == "" {
		actorInstanceID = s.instanceID
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE leases SET state=?,
		 reason=CASE WHEN ?<>'' THEN ? ELSE reason END,
		 updated_at=?,
		 starting_at=CASE WHEN ?='starting' THEN ? ELSE starting_at END,
		 active_at=CASE WHEN ?='active' THEN ? ELSE active_at END,
		 draining_at=CASE WHEN ?='draining' THEN ? ELSE draining_at END,
		 lost_at=CASE WHEN ?='lost' THEN ? ELSE lost_at END,
		 stopped_at=CASE WHEN ?='stopped' THEN ? ELSE stopped_at END
		 WHERE lease_id=?`,
		toState, reason, reason, now,
		toState, now, toState, now, toState, now, toState, now, toState, now,
		leaseID)
	if err != nil {
		return Lease{}, fmt.Errorf("bridgedb: update lease state: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO lease_transitions(lease_id,from_state,to_state,at,reason,actor_instance_id) VALUES(?,?,?,?,?,?)`,
		leaseID, from, toState, now, reason, actorInstanceID); err != nil {
		return Lease{}, fmt.Errorf("bridgedb: record lease transition: %w", err)
	}
	lease, err := scanLease(tx.QueryRowContext(ctx,
		`SELECT lease_id,request_id,kind,source,backend_id,backend,account,instance_id,provider,role,state,generation,requested_at,starting_at,active_at,draining_at,lost_at,stopped_at,expires_at,heartbeat_at,updated_at,relay_group,endpoint,reason,metadata_json
		 FROM leases WHERE lease_id=?`, leaseID))
	if err != nil {
		return Lease{}, err
	}
	if err := tx.Commit(); err != nil {
		return Lease{}, fmt.Errorf("bridgedb: commit lease transition: %w", err)
	}
	return lease, nil
}

func scanLease(row interface{ Scan(...any) error }) (Lease, error) {
	var l Lease
	err := row.Scan(&l.LeaseID, &l.RequestID, &l.Kind, &l.Source,
		&l.BackendID, &l.Backend, &l.Account, &l.InstanceID, &l.Provider,
		&l.Role, &l.State, &l.Generation, &l.RequestedAt, &l.StartingAt,
		&l.ActiveAt, &l.DrainingAt, &l.LostAt, &l.StoppedAt, &l.ExpiresAt,
		&l.HeartbeatAt, &l.UpdatedAt, &l.RelayGroup, &l.Endpoint, &l.Reason,
		&l.MetadataJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return Lease{}, ErrNotFound
	}
	if err != nil {
		return Lease{}, fmt.Errorf("bridgedb: scan lease: %w", err)
	}
	return l, nil
}

// ProviderStatus is the current-state row in provider_status.
type ProviderStatus struct {
	Source         string  `json:"source"`
	Provider       string  `json:"provider"`
	Backend        string  `json:"backend"`
	Kind           string  `json:"kind"`
	State          string  `json:"state"`
	HealthOK       bool    `json:"health_ok"`
	Load           float64 `json:"load"`
	MemPct         float64 `json:"mem_pct"`
	SessionsActive int     `json:"sessions_active"`
	SessionsMax    int     `json:"sessions_max"`
	LeaseID        string  `json:"lease_id,omitempty"`
	InstanceID     string  `json:"instance_id,omitempty"`
	UpdatedAt      int64   `json:"updated_at"`
	PayloadJSON    string  `json:"payload_json,omitempty"`
}

// ProviderStatusInput is PUT /v1/provider-status/{provider}/{backend}.
type ProviderStatusInput struct {
	Source         string
	Provider       string
	Backend        string
	Kind           string
	State          string
	HealthOK       bool
	Load           float64
	MemPct         float64
	SessionsActive int
	SessionsMax    int
	LeaseID        string
	InstanceID     string
	PayloadJSON    string
	// UpdatedAt is an optional publisher timestamp in Unix milliseconds. When
	// zero the store clock is used; current + history rows share this value.
	UpdatedAt int64
}

// UpsertProviderStatus writes current state and appends one history row.
func (s *Store) UpsertProviderStatus(ctx context.Context, in ProviderStatusInput) (ProviderStatus, error) {
	if s.degraded != "" {
		return ProviderStatus{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if in.Source == "" {
		in.Source = s.opts.Source
	}
	if !validSources[in.Source] {
		return ProviderStatus{}, fmt.Errorf("%w: source %q", ErrInvalid, in.Source)
	}
	in.Provider = strings.TrimSpace(in.Provider)
	in.Backend = strings.TrimSpace(in.Backend)
	if in.Provider == "" || in.Backend == "" {
		return ProviderStatus{}, fmt.Errorf("%w: provider and backend required", ErrInvalid)
	}
	if in.Kind == "" {
		in.Kind = "unknown"
	}
	if in.State == "" {
		in.State = "unknown"
	}
	if in.InstanceID == "" {
		in.InstanceID = s.instanceID
	}
	payload, err := normalizeJSON(in.PayloadJSON, 16384)
	if err != nil {
		return ProviderStatus{}, err
	}
	now := s.nowMS()
	updatedAt := in.UpdatedAt
	if updatedAt <= 0 {
		updatedAt = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderStatus{}, fmt.Errorf("bridgedb: begin provider status: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx,
		`INSERT INTO provider_status(source,provider,backend,kind,state,health_ok,load,mem_pct,sessions_active,sessions_max,lease_id,instance_id,updated_at,payload_json)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(source,provider,backend) DO UPDATE SET
		   kind=excluded.kind, state=excluded.state, health_ok=excluded.health_ok,
		   load=excluded.load, mem_pct=excluded.mem_pct,
		   sessions_active=excluded.sessions_active, sessions_max=excluded.sessions_max,
		   lease_id=excluded.lease_id, instance_id=excluded.instance_id,
		   updated_at=excluded.updated_at, payload_json=excluded.payload_json`,
		in.Source, in.Provider, in.Backend, in.Kind, in.State, boolInt(in.HealthOK),
		in.Load, in.MemPct, in.SessionsActive, in.SessionsMax, in.LeaseID,
		in.InstanceID, updatedAt, payload)
	if err != nil {
		return ProviderStatus{}, fmt.Errorf("bridgedb: upsert provider status: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO provider_status_history(source,provider,backend,kind,state,health_ok,load,mem_pct,sessions_active,sessions_max,lease_id,instance_id,observed_at,payload_json)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Source, in.Provider, in.Backend, in.Kind, in.State, boolInt(in.HealthOK),
		in.Load, in.MemPct, in.SessionsActive, in.SessionsMax, in.LeaseID,
		in.InstanceID, updatedAt, payload); err != nil {
		return ProviderStatus{}, fmt.Errorf("bridgedb: append provider status history: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProviderStatus{}, fmt.Errorf("bridgedb: commit provider status: %w", err)
	}
	return ProviderStatus{
		Source: in.Source, Provider: in.Provider, Backend: in.Backend,
		Kind: in.Kind, State: in.State, HealthOK: in.HealthOK, Load: in.Load,
		MemPct: in.MemPct, SessionsActive: in.SessionsActive,
		SessionsMax: in.SessionsMax, LeaseID: in.LeaseID,
		InstanceID: in.InstanceID, UpdatedAt: updatedAt, PayloadJSON: payload,
	}, nil
}

// ListProviderStatus returns current state only (one row per provider/backend).
func (s *Store) ListProviderStatus(ctx context.Context, source string) ([]ProviderStatus, error) {
	q := `SELECT source,provider,backend,kind,state,health_ok,load,mem_pct,sessions_active,sessions_max,lease_id,instance_id,updated_at,payload_json FROM provider_status`
	args := []any{}
	if source != "" {
		q += ` WHERE source=?`
		args = append(args, source)
	}
	q += ` ORDER BY provider, backend`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list provider status: %w", err)
	}
	defer rows.Close()
	var out []ProviderStatus
	for rows.Next() {
		var p ProviderStatus
		var health int
		if err := rows.Scan(&p.Source, &p.Provider, &p.Backend, &p.Kind, &p.State,
			&health, &p.Load, &p.MemPct, &p.SessionsActive, &p.SessionsMax,
			&p.LeaseID, &p.InstanceID, &p.UpdatedAt, &p.PayloadJSON); err != nil {
			return nil, fmt.Errorf("bridgedb: scan provider status: %w", err)
		}
		p.HealthOK = health != 0
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate provider status: %w", err)
	}
	return out, nil
}

// CredAuditInput is metadata-only credential auditing. There is deliberately
// no token/token-hash/secret field: the keystore and token material remain in
// credbroker. Callers must sanitize free-text reason/metadata before submit.
type CredAuditInput struct {
	At           int64
	Actor        string
	Action       string
	Entry        string
	Kind         string
	CapabilityID string
	Trace        string
	SessionID    string
	LaneID       string
	LeaseID      string
	Backend      string
	Repo         string
	Decision     string
	Code         string
	Result       string
	Reason       string
	MetadataJSON string
}

// AppendCredAudit appends a metadata-only credential audit row.
func (s *Store) AppendCredAudit(ctx context.Context, in CredAuditInput) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	in.Action = strings.TrimSpace(in.Action)
	if in.Action == "" {
		return fmt.Errorf("%w: cred audit action required", ErrInvalid)
	}
	meta, err := normalizeJSON(in.MetadataJSON, 4096)
	if err != nil {
		return err
	}
	if len(in.Reason) > 1024 {
		return fmt.Errorf("%w: cred audit reason too long", ErrInvalid)
	}
	at := in.At
	if at == 0 {
		at = s.nowMS()
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO cred_audit(audit_id,at,actor,action,entry,kind,capability_id,trace,session_id,lane_id,lease_id,backend,repo,decision,code,result,reason,metadata_json)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		newUUID(), at, in.Actor, in.Action, in.Entry, in.Kind, in.CapabilityID,
		in.Trace, in.SessionID, in.LaneID, in.LeaseID, in.Backend, in.Repo,
		in.Decision, in.Code, in.Result, in.Reason, meta)
	if err != nil {
		return fmt.Errorf("bridgedb: append cred audit: %w", err)
	}
	return nil
}

func tokenHash(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func normalizeJSON(raw string, limit int) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "{}", nil
	}
	if len(raw) > limit {
		return "", fmt.Errorf("%w: JSON payload exceeds %d bytes", ErrInvalid, limit)
	}
	if !json.Valid([]byte(raw)) {
		return "", fmt.Errorf("%w: payload is not valid JSON", ErrInvalid)
	}
	return raw, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is unrecoverable for identity; fall back to a
		// time-based value only so the error path cannot panic in tests.
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (i % 8 * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst[:])
}
