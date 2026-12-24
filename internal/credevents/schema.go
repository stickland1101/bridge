// Package credevents stores credential-plane events and current capability
// metadata in the unified bridge SQLite database (bridge.db).
//
// It is deliberately a domain package: it owns only the cred_events and
// cred_capabilities tables and never duplicates the core bridgedb registry /
// queue schema. The database file is shared (SQLite WAL, modernc pure Go), a
// single writer connection per process uses BEGIN IMMEDIATE, and Open creates
// the file/tables/migration idempotently so a component can start standalone
// with no peer present (missing DB is simply empty state).
//
// Security: no plaintext token, token hash, password or private key is ever
// stored here. Events carry allow/deny coordinates and sanitized reason
// codes; capabilities carry public metadata only (id, kind, entries, ops,
// ref_allow, repo binding, issue/expiry/revoke/renew counters); cred_secrets
// holds only AEAD ciphertext/nonce/encryption metadata (the master key never
// enters SQLite or any DB backup).
package credevents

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
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
	_ "modernc.org/sqlite"
)

const (
	// DefaultPathEnv overrides the unified database path (same as bridgedb).
	DefaultPathEnv = "BRIDGE_DB"
	// DefaultStateDirEnv mirrors lanequeue/bridgedb state root.
	DefaultStateDirEnv = "BRIDGE_STATE_DIR"

	// CredSchemaVersion is the domain schema revision applied by this package.
	// Core bridgedb owns the file-wide PRAGMA user_version; credential tables
	// track their own applied migrations in cred_schema_migrations so two
	// independent domain packages can migrate the same physical file without
	// fighting over one integer.
	CredSchemaVersion = 5

	sqliteBusyTimeoutMS = 5000
	sqliteReadBusyTOMS  = 2000

	maxDetailBytes   = 2048
	maxReasonBytes   = 1024
	maxMetadataBytes = 4096
	maxFieldBytes    = 512
)

var (
	ErrInvalid  = errors.New("credevents: invalid input")
	ErrNotFound = errors.New("credevents: not found")
	ErrDegraded = errors.New("credevents: database degraded")
)

// Event is one append-only credential audit row. It mirrors credbroker's audit
// JSONL event shape plus the explicit repo/ref coordinates needed for dash
// denial distribution queries. Never put a token or secret in any field.
type Event struct {
	ID           int64  `json:"id,omitempty"`
	EventID      string `json:"event_id,omitempty"`
	TS           int64  `json:"ts_ms"`
	Actor        string `json:"actor,omitempty"`
	Event        string `json:"event"`
	Entry        string `json:"entry,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Capability   string `json:"capability_id,omitempty"`
	Trace        string `json:"trace,omitempty"`
	Session      string `json:"session,omitempty"`
	Lane         string `json:"lane,omitempty"`
	Lease        string `json:"lease,omitempty"`
	Backend      string `json:"backend,omitempty"`
	Repo         string `json:"repo,omitempty"`
	Ref          string `json:"ref,omitempty"`
	Op           string `json:"op,omitempty"`
	Scope        string `json:"scope,omitempty"`
	GrantType    string `json:"grant_type,omitempty"`
	TargetRef    string `json:"target_ref,omitempty"`
	Decision     string `json:"decision,omitempty"`
	Code         string `json:"code,omitempty"`
	Result       string `json:"result,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Detail       string `json:"detail,omitempty"`
	MetadataJSON string `json:"metadata_json,omitempty"`
	// BytesIn/BytesOut account for lane-facing git HTTP body bytes. They
	// stay zero on authorization rows and are filled on traffic rows.
	BytesIn  int64 `json:"bytes_in,omitempty"`
	BytesOut int64 `json:"bytes_out,omitempty"`
}

// CapabilityRecord is the current public metadata of one issued capability.
// The token (and even its full SHA-256) is intentionally absent.
type CapabilityRecord struct {
	ID             string   `json:"capability_id"`
	Kind           string   `json:"kind,omitempty"`
	Status         string   `json:"status,omitempty"`
	Entries        []string `json:"entries,omitempty"`
	Ops            []string `json:"ops,omitempty"`
	RefAllow       []string `json:"ref_allow,omitempty"`
	RefDeny        []string `json:"ref_deny,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Trace          string   `json:"trace,omitempty"`
	Session        string   `json:"session,omitempty"`
	Lane           string   `json:"lane,omitempty"`
	Lease          string   `json:"lease,omitempty"`
	Backend        string   `json:"backend,omitempty"`
	DerivedFrom    string   `json:"derived_from,omitempty"`
	IssuedAtMS     int64    `json:"issued_at_ms"`
	ExpiresAtMS    int64    `json:"expires_at_ms"`
	MaxExpiresAtMS int64    `json:"max_expires_at_ms,omitempty"`
	RevokedAtMS    int64    `json:"revoked_at_ms,omitempty"`
	RevokeReason   string   `json:"revoke_reason,omitempty"`
	RenewCount     int      `json:"renew_count"`
	LastRenewAtMS  int64    `json:"last_renew_at_ms,omitempty"`
	RenewIntervalS int      `json:"renew_interval_s,omitempty"`
	MaxRenews      int      `json:"max_renews,omitempty"`
	UpdatedAtMS    int64    `json:"updated_at_ms"`
}

// Options configures Open. Zero values are standalone-safe.
type Options struct {
	Path  string
	Now   func() time.Time
	Role  string
	Spool string
}

// DefaultPath returns BRIDGE_DB, or <state-dir>/bridge.db, defaulting to
// ~/.local/state/bridge/bridge.db (same path as internal/bridgedb).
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
	if strings.TrimSpace(o.Path) == "" {
		o.Path = DefaultPath()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if strings.TrimSpace(o.Role) == "" {
		o.Role = "cred"
	}
	return o
}

// Store is a process-local handle to the cred tables in bridge.db.
type Store struct {
	db         *sql.DB
	path       string
	opts       Options
	degraded   string
	writerLock *os.File
	closeOnce  sync.Once
	nowMu      sync.RWMutex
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
		q.Add("_pragma", "mmap_size(0)")
		q.Add("_pragma", "auto_vacuum(INCREMENTAL)")
		q.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	return u.String()
}

// Open creates the database/tables and applies migrations idempotently. A
// missing file is an empty DB, not an error. A newer schema opens read-only in
// degraded mode instead of failing startup.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts = normalizeOptions(opts)
	abs, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("credevents: resolve path: %w", err)
	}
	opts.Path = abs
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("credevents: create state dir: %w", err)
	}
	abs, lock, err := fslock.SQLiteWriter(abs, false)
	if err != nil {
		return nil, fmt.Errorf("credevents: %w", err)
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
		return nil, fmt.Errorf("credevents: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: abs, opts: opts}
	if err := s.init(ctx); err != nil {
		_ = db.Close()
		if errors.Is(err, ErrSchemaTooNew) {
			ro, roErr := sql.Open("sqlite", sqliteDSN(abs, true))
			if roErr != nil {
				return nil, fmt.Errorf("credevents: open newer schema read-only: %w", roErr)
			}
			ro.SetMaxOpenConns(1)
			s.db = ro
			s.degraded = "schema_newer"
			return s, nil
		}
		return nil, err
	}
	_ = os.Chmod(abs, 0o600)
	_ = os.Chmod(abs+"-wal", 0o600)
	_ = os.Chmod(abs+"-shm", 0o600)
	s.writerLock, keepLock = lock, true
	return s, nil
}

const credMigrationsSQL = `
CREATE TABLE IF NOT EXISTS cred_schema_migrations (
	version INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	checksum TEXT NOT NULL,
	applied_at INTEGER NOT NULL,
	applied_by TEXT NOT NULL DEFAULT ''
);`

type migration struct {
	Version int
	Name    string
	SQL     string
}

var migrations = []migration{
	{
		Version: 1,
		Name:    "cred_events_and_capabilities",
		SQL: `
CREATE TABLE IF NOT EXISTS cred_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	event_id TEXT NOT NULL UNIQUE,
	ts INTEGER NOT NULL,
	actor TEXT NOT NULL DEFAULT '',
	event TEXT NOT NULL,
	entry TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '',
	capability_id TEXT NOT NULL DEFAULT '',
	trace TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	lane_id TEXT NOT NULL DEFAULT '',
	lease_id TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	repo TEXT NOT NULL DEFAULT '',
	ref TEXT NOT NULL DEFAULT '',
	op TEXT NOT NULL DEFAULT '',
	scope TEXT NOT NULL DEFAULT '',
	grant_type TEXT NOT NULL DEFAULT '',
	target_ref TEXT NOT NULL DEFAULT '',
	decision TEXT NOT NULL DEFAULT '',
	code TEXT NOT NULL DEFAULT '',
	result TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(entry) <= 512),
	CHECK (length(trace) <= 512),
	CHECK (length(lane_id) <= 512),
	CHECK (length(lease_id) <= 512),
	CHECK (length(repo) <= 512),
	CHECK (length(ref) <= 512),
	CHECK (length(reason) <= 1024),
	CHECK (length(detail) <= 2048),
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_cred_events_ts ON cred_events(ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_decision_code ON cred_events(decision, code, ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_trace ON cred_events(trace, ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_lane ON cred_events(lane_id, ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_repo ON cred_events(repo, ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_cap ON cred_events(capability_id, ts);

CREATE TABLE IF NOT EXISTS cred_capabilities (
	capability_id TEXT PRIMARY KEY,
	kind TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'active',
	entries_json TEXT NOT NULL DEFAULT '[]',
	ops_json TEXT NOT NULL DEFAULT '[]',
	ref_allow_json TEXT NOT NULL DEFAULT '[]',
	ref_deny_json TEXT NOT NULL DEFAULT '[]',
	repo TEXT NOT NULL DEFAULT '',
	trace TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	lane_id TEXT NOT NULL DEFAULT '',
	lease_id TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	derived_from TEXT NOT NULL DEFAULT '',
	issued_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	max_expires_at INTEGER NOT NULL DEFAULT 0,
	revoked_at INTEGER NOT NULL DEFAULT 0,
	revoke_reason TEXT NOT NULL DEFAULT '',
	renew_count INTEGER NOT NULL DEFAULT 0,
	last_renew_at INTEGER NOT NULL DEFAULT 0,
	renew_interval_s INTEGER NOT NULL DEFAULT 0,
	max_renews INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	CHECK (length(repo) <= 512),
	CHECK (length(trace) <= 512),
	CHECK (length(lane_id) <= 512),
	CHECK (length(lease_id) <= 512),
	CHECK (length(revoke_reason) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_cred_cap_status_expires ON cred_capabilities(status, expires_at);
CREATE INDEX IF NOT EXISTS idx_cred_cap_lease ON cred_capabilities(lease_id, status);
CREATE INDEX IF NOT EXISTS idx_cred_cap_lane ON cred_capabilities(lane_id, status);
`,
	},
	{
		// v2: query surface indexes for the lane/repo/ref denial-distribution
		// reads served to dash (impl3). Index-only; no column changes, safe on
		// existing files (IF NOT EXISTS, applied idempotently in init).
		Version: 2,
		Name:    "cred_events_ref_indexes",
		SQL: `
CREATE INDEX IF NOT EXISTS idx_cred_events_ref ON cred_events(ref, ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_repo_ref ON cred_events(repo, ref, ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_lane_decision ON cred_events(lane_id, decision, ts);
`,
	},
	{
		// v3: encrypted credential store in the unified DB. Only ciphertext,
		// nonce, encryption version and non-secret metadata live here; the
		// master key stays in its separate 0600 file and never enters SQLite.
		Version: 3,
		Name:    "cred_secrets_table",
		SQL: `
CREATE TABLE IF NOT EXISTS cred_secrets (
	name TEXT PRIMARY KEY,
	kind TEXT NOT NULL DEFAULT '',
	cipher TEXT NOT NULL DEFAULT 'aes-256-gcm',
	enc_version INTEGER NOT NULL DEFAULT 1,
	nonce TEXT NOT NULL DEFAULT '',
	ciphertext TEXT NOT NULL DEFAULT '',
	version INTEGER NOT NULL DEFAULT 1,
	fingerprint TEXT NOT NULL DEFAULT '',
	username TEXT NOT NULL DEFAULT '',
	upstream TEXT NOT NULL DEFAULT '',
	policy_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	expires_at INTEGER NOT NULL DEFAULT 0,
	rotate_after_days INTEGER NOT NULL DEFAULT 0,
	last_used_at INTEGER NOT NULL DEFAULT 0,
	use_count INTEGER NOT NULL DEFAULT 0,
	CHECK (length(name) BETWEEN 1 AND 128),
	CHECK (length(kind) <= 32),
	CHECK (length(cipher) <= 64),
	CHECK (length(enc_version) >= 1),
	CHECK (length(nonce) <= 128),
	CHECK (length(ciphertext) <= 65536),
	CHECK (length(fingerprint) <= 128),
	CHECK (length(username) <= 512),
	CHECK (length(upstream) <= 2048),
	CHECK (length(policy_json) <= 8192)
);
CREATE INDEX IF NOT EXISTS idx_cred_secrets_kind ON cred_secrets(kind);
CREATE INDEX IF NOT EXISTS idx_cred_secrets_updated ON cred_secrets(updated_at);
`,
	},
	{
		// v4: byte accounting for git fetch/push traffic measured at the
		// relay's single HTTP choke point, plus the aggregation indexes for
		// per-repo/per-lane rollups. Additive columns keep old rows at 0.
		Version: 4,
		Name:    "cred_events_traffic_bytes",
		SQL: `
ALTER TABLE cred_events ADD COLUMN bytes_in INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cred_events ADD COLUMN bytes_out INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_cred_events_event_repo ON cred_events(event, repo, ts);
CREATE INDEX IF NOT EXISTS idx_cred_events_event_lane ON cred_events(event, lane_id, ts);
`,
	},
	{
		// v5: drop prefix-redundant indexes. idx_cred_events_repo is covered by
		// idx_cred_events_repo_ref (repo, ref, ts); idx_cred_events_lane is covered
		// by idx_cred_events_lane_decision (lane_id, decision, ts).
		Version: 5,
		Name:    "cred_events_drop_redundant_indexes",
		SQL: `
DROP INDEX IF EXISTS idx_cred_events_repo;
DROP INDEX IF EXISTS idx_cred_events_lane;
`,
	},
}

// init applies forward-only domain migrations inside BEGIN IMMEDIATE. The
// unified file can be owned/migrated by bridgedb at the same time, so domain
// state is authoritative in cred_schema_migrations; PRAGMA user_version is only
// seeded when still unset (0) and never overwrites another package's value.
func (s *Store) init(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, credMigrationsSQL); err != nil {
		return fmt.Errorf("credevents: init migration table: %w", err)
	}
	var max sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM cred_schema_migrations`).Scan(&max); err != nil {
		return fmt.Errorf("credevents: read schema version: %w", err)
	}
	if max.Valid && max.Int64 > int64(CredSchemaVersion) {
		return ErrSchemaTooNew
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("credevents: begin migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, credMigrationsSQL); err != nil {
		return fmt.Errorf("credevents: init migration table in tx: %w", err)
	}
	var maxTx sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(version) FROM cred_schema_migrations`).Scan(&maxTx); err != nil {
		return fmt.Errorf("credevents: read schema version in tx: %w", err)
	}
	if maxTx.Valid && maxTx.Int64 > int64(CredSchemaVersion) {
		return ErrSchemaTooNew
	}
	for _, m := range migrations {
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT checksum FROM cred_schema_migrations WHERE version=?`, m.Version).Scan(&existing)
		if err == nil {
			if existing != sum {
				return fmt.Errorf("%w: version %d checksum changed", ErrInvalid, m.Version)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("credevents: check migration %d: %w", m.Version, err)
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			return fmt.Errorf("credevents: apply migration %d (%s): %w", m.Version, m.Name, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO cred_schema_migrations(version,name,checksum,applied_at,applied_by) VALUES(?,?,?,?,?)`,
			m.Version, m.Name, sum, s.nowMS(), s.opts.Role); err != nil {
			return fmt.Errorf("credevents: record migration %d: %w", m.Version, err)
		}
	}
	// Track the domain revision in SQLite's user_version too, but only when the
	// shared file has no file-wide version yet: core bridgedb or another domain
	// package may own the PRAGMA on the same physical bridge.db. Applied
	// migrations/checksums stay authoritative in cred_schema_migrations.
	var userVersion int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&userVersion); err == nil && userVersion == 0 {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, CredSchemaVersion)); err != nil {
			return fmt.Errorf("credevents: set user_version: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("credevents: commit migration: %w", err)
	}
	return nil
}

var ErrSchemaTooNew = errors.New("credevents: credential schema is newer than this binary")

// Close closes the DB handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	var err error
	s.closeOnce.Do(func() {
		err = s.db.Close()
		if s.writerLock != nil {
			err = errors.Join(err, s.writerLock.Close())
		}
	})
	return err
}

// Path returns the resolved database path.
func (s *Store) Path() string { return s.path }

// DegradedReason is non-empty when the store opened read-only because the
// credential schema was newer than this binary.
func (s *Store) DegradedReason() string { return s.degraded }

// Health reports a tiny JSON-friendly status for dash/broker logs.
func (s *Store) Health(ctx context.Context) map[string]any {
	out := map[string]any{"ok": s != nil && s.degraded == "", "path": "", "schema_version": CredSchemaVersion}
	if s == nil {
		out["ok"] = false
		return out
	}
	out["path"] = s.path
	if s.degraded != "" {
		out["degraded_reason"] = s.degraded
	}
	var userVersion int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&userVersion); err == nil {
		out["db_user_version"] = userVersion
	}
	var credVersion sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM cred_schema_migrations`).Scan(&credVersion); err == nil && credVersion.Valid {
		out["cred_schema_version"] = credVersion.Int64
	}
	return out
}

func (s *Store) nowMS() int64 {
	s.nowMu.RLock()
	f := s.opts.Now
	s.nowMu.RUnlock()
	if f == nil {
		return time.Now().UTC().UnixMilli()
	}
	return f().UTC().UnixMilli()
}

// SetClock is for tests only.
func (s *Store) SetClock(f func() time.Time) {
	s.nowMu.Lock()
	s.opts.Now = f
	s.nowMu.Unlock()
}

var (
	tokenPattern     = regexp.MustCompile(`(cbt|cbk|cba|cnb)_[A-Za-z0-9_-]{8,}`)
	secretishPattern = regexp.MustCompile(`(?i)(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9]{16,}|x-access-token:[^ @]+|://[^/@\s]+:[^/@\s]+@)`)
)

// Sanitize removes credential-looking literals and URL userinfo from a field.
// The broker's AuditLog applies its exact-secret scrub first; this is the
// second line of defense at the storage boundary.
func Sanitize(s string) string {
	if s == "" {
		return s
	}
	s = tokenPattern.ReplaceAllString(s, "${1}_[redacted]")
	s = secretishPattern.ReplaceAllString(s, "[redacted]")
	return s
}

func cleanEvent(e *Event) error {
	clean := func(s string) string { return strings.TrimSpace(Sanitize(s)) }
	e.Event = clean(e.Event)
	if e.Event == "" {
		return fmt.Errorf("%w: event required", ErrInvalid)
	}
	e.Actor = clean(e.Actor)
	if e.Actor == "" {
		e.Actor = "lane"
	}
	e.Entry = clean(e.Entry)
	e.Kind = clean(e.Kind)
	e.Capability = clean(e.Capability)
	e.Trace = clean(e.Trace)
	e.Session = clean(e.Session)
	e.Lane = clean(e.Lane)
	e.Lease = clean(e.Lease)
	e.Backend = clean(e.Backend)
	e.Repo = clean(e.Repo)
	e.Ref = clean(e.Ref)
	e.Op = clean(e.Op)
	e.Scope = clean(e.Scope)
	e.GrantType = clean(e.GrantType)
	e.TargetRef = clean(e.TargetRef)
	e.Decision = clean(e.Decision)
	e.Code = clean(e.Code)
	e.Result = clean(e.Result)
	e.Reason = clean(e.Reason)
	e.Detail = clean(e.Detail)
	if e.MetadataJSON != "" {
		e.MetadataJSON = Sanitize(e.MetadataJSON)
		if !json.Valid([]byte(e.MetadataJSON)) {
			return fmt.Errorf("%w: metadata_json invalid", ErrInvalid)
		}
	}
	if len(e.Detail) > maxDetailBytes {
		e.Detail = e.Detail[:maxDetailBytes]
	}
	if len(e.Reason) > maxReasonBytes {
		e.Reason = e.Reason[:maxReasonBytes]
	}
	if len(e.MetadataJSON) > maxMetadataBytes {
		return fmt.Errorf("%w: metadata_json exceeds %d bytes", ErrInvalid, maxMetadataBytes)
	}
	if e.BytesIn < 0 || e.BytesOut < 0 {
		return fmt.Errorf("%w: bytes_in/bytes_out must be >= 0", ErrInvalid)
	}
	for name, v := range map[string]string{
		"entry": e.Entry, "kind": e.Kind, "capability": e.Capability, "trace": e.Trace,
		"lane": e.Lane, "lease": e.Lease, "repo": e.Repo, "ref": e.Ref,
	} {
		if len(v) > maxFieldBytes {
			return fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalid, name, maxFieldBytes)
		}
	}
	return nil
}

// AppendEvent inserts one append-only credential event. If EventID is empty a
// UUID is generated; replaying the same EventID is idempotent (no duplicate).
func (s *Store) AppendEvent(ctx context.Context, e Event) (Event, error) {
	if s.degraded != "" {
		return Event{}, fmt.Errorf("%w: %s", ErrDegraded, s.degraded)
	}
	if e.TS == 0 {
		e.TS = s.nowMS()
	}
	if e.EventID == "" {
		e.EventID = newID()
	}
	if e.MetadataJSON == "" {
		e.MetadataJSON = "{}"
	}
	if err := cleanEvent(&e); err != nil {
		return Event{}, err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO cred_events(event_id,ts,actor,event,entry,kind,capability_id,trace,session_id,lane_id,lease_id,backend,repo,ref,op,scope,grant_type,target_ref,decision,code,result,reason,detail,metadata_json,bytes_in,bytes_out)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(event_id) DO NOTHING`,
		e.EventID, e.TS, e.Actor, e.Event, e.Entry, e.Kind, e.Capability,
		e.Trace, e.Session, e.Lane, e.Lease, e.Backend, e.Repo, e.Ref,
		e.Op, e.Scope, e.GrantType, e.TargetRef, e.Decision, e.Code,
		e.Result, e.Reason, e.Detail, e.MetadataJSON, e.BytesIn, e.BytesOut)
	if err != nil {
		return Event{}, fmt.Errorf("credevents: append event: %w", err)
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM cred_events WHERE event_id=?`, e.EventID).Scan(&id); err != nil {
		return Event{}, fmt.Errorf("credevents: read appended event: %w", err)
	}
	e.ID = id
	return e, nil
}

// EventQuery filters append-only credential events.
type EventQuery struct {
	SinceMS    int64
	UntilMS    int64
	Decision   string
	Code       string
	Event      string
	Entry      string
	Trace      string
	Lane       string
	Lease      string
	Repo       string
	Ref        string
	Capability string
	Limit      int
}

func (s *Store) QueryEvents(ctx context.Context, q EventQuery) ([]Event, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if q.SinceMS > 0 && q.UntilMS > 0 && q.UntilMS < q.SinceMS {
		return nil, fmt.Errorf("%w: until_ms < since_ms", ErrInvalid)
	}
	var b strings.Builder
	b.WriteString(`SELECT id,event_id,ts,actor,event,entry,kind,capability_id,trace,session_id,lane_id,lease_id,backend,repo,ref,op,scope,grant_type,target_ref,decision,code,result,reason,detail,metadata_json,bytes_in,bytes_out FROM cred_events WHERE 1=1`)
	args := make([]any, 0, 12)
	add := func(clause string, v any) {
		b.WriteString(clause)
		args = append(args, v)
	}
	if q.SinceMS > 0 {
		add(` AND ts >= ?`, q.SinceMS)
	}
	if q.UntilMS > 0 {
		add(` AND ts <= ?`, q.UntilMS)
	}
	if v := strings.TrimSpace(q.Decision); v != "" {
		add(` AND decision = ?`, v)
	}
	if v := strings.TrimSpace(q.Code); v != "" {
		add(` AND code = ?`, v)
	}
	if v := strings.TrimSpace(q.Event); v != "" {
		add(` AND event = ?`, v)
	}
	if v := strings.TrimSpace(q.Entry); v != "" {
		add(` AND entry = ?`, v)
	}
	if v := strings.TrimSpace(q.Trace); v != "" {
		add(` AND trace = ?`, v)
	}
	if v := strings.TrimSpace(q.Lane); v != "" {
		add(` AND lane_id = ?`, v)
	}
	if v := strings.TrimSpace(q.Lease); v != "" {
		add(` AND lease_id = ?`, v)
	}
	if v := strings.TrimSpace(q.Repo); v != "" {
		add(` AND repo = ?`, v)
	}
	if v := strings.TrimSpace(q.Ref); v != "" {
		add(` AND ref = ?`, v)
	}
	if v := strings.TrimSpace(q.Capability); v != "" {
		add(` AND capability_id = ?`, v)
	}
	limit := q.Limit
	if limit <= 0 || limit > 2000 {
		limit = 200
	}
	add(` ORDER BY id DESC LIMIT ?`, limit)
	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("credevents: query events: %w", err)
	}
	defer rows.Close()
	out := make([]Event, 0, limit)
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.EventID, &e.TS, &e.Actor, &e.Event, &e.Entry, &e.Kind,
			&e.Capability, &e.Trace, &e.Session, &e.Lane, &e.Lease, &e.Backend, &e.Repo,
			&e.Ref, &e.Op, &e.Scope, &e.GrantType, &e.TargetRef, &e.Decision, &e.Code,
			&e.Result, &e.Reason, &e.Detail, &e.MetadataJSON, &e.BytesIn, &e.BytesOut); err != nil {
			return nil, fmt.Errorf("credevents: scan event: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("credevents: iterate events: %w", err)
	}
	return out, nil
}

// UpsertCapability writes/updates the public current-state metadata row.
func (s *Store) UpsertCapability(ctx context.Context, c CapabilityRecord) error {
	if s.degraded != "" {
		return fmt.Errorf("%w: %s", ErrDegraded, s.degraded)
	}
	c.ID = strings.TrimSpace(Sanitize(c.ID))
	if c.ID == "" {
		return fmt.Errorf("%w: capability_id required", ErrInvalid)
	}
	c.Kind = Sanitize(c.Kind)
	if c.Kind == "" {
		c.Kind = "git"
	}
	c.Status = Sanitize(c.Status)
	if c.Status == "" {
		c.Status = "active"
	}
	c.Repo = Sanitize(c.Repo)
	c.Trace = Sanitize(c.Trace)
	c.Session = Sanitize(c.Session)
	c.Lane = Sanitize(c.Lane)
	c.Lease = Sanitize(c.Lease)
	c.Backend = Sanitize(c.Backend)
	c.DerivedFrom = Sanitize(c.DerivedFrom)
	c.RevokeReason = Sanitize(c.RevokeReason)
	if c.UpdatedAtMS == 0 {
		c.UpdatedAtMS = s.nowMS()
	}
	entries, err := jsonArray(c.Entries)
	if err != nil {
		return err
	}
	ops, err := jsonArray(c.Ops)
	if err != nil {
		return err
	}
	refAllow, err := jsonArray(c.RefAllow)
	if err != nil {
		return err
	}
	refDeny, err := jsonArray(c.RefDeny)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO cred_capabilities(capability_id,kind,status,entries_json,ops_json,ref_allow_json,ref_deny_json,repo,trace,session_id,lane_id,lease_id,backend,derived_from,issued_at,expires_at,max_expires_at,revoked_at,revoke_reason,renew_count,last_renew_at,renew_interval_s,max_renews,updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(capability_id) DO UPDATE SET
		   kind=excluded.kind, status=excluded.status,
		   entries_json=excluded.entries_json, ops_json=excluded.ops_json,
		   ref_allow_json=excluded.ref_allow_json, ref_deny_json=excluded.ref_deny_json,
		   repo=excluded.repo, trace=excluded.trace, session_id=excluded.session_id,
		   lane_id=excluded.lane_id, lease_id=excluded.lease_id, backend=excluded.backend,
		   derived_from=excluded.derived_from, issued_at=excluded.issued_at,
		   expires_at=excluded.expires_at, max_expires_at=excluded.max_expires_at,
		   revoked_at=excluded.revoked_at, revoke_reason=excluded.revoke_reason,
		   renew_count=excluded.renew_count, last_renew_at=excluded.last_renew_at,
		   renew_interval_s=excluded.renew_interval_s, max_renews=excluded.max_renews,
		   updated_at=excluded.updated_at`,
		c.ID, c.Kind, c.Status, entries, ops, refAllow, refDeny, c.Repo,
		c.Trace, c.Session, c.Lane, c.Lease, c.Backend, c.DerivedFrom,
		c.IssuedAtMS, c.ExpiresAtMS, c.MaxExpiresAtMS, c.RevokedAtMS,
		c.RevokeReason, c.RenewCount, c.LastRenewAtMS, c.RenewIntervalS,
		c.MaxRenews, c.UpdatedAtMS)
	if err != nil {
		return fmt.Errorf("credevents: upsert capability: %w", err)
	}
	return nil
}

func jsonArray(v []string) (string, error) {
	if len(v) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("credevents: encode array: %w", err)
	}
	if len(b) > maxMetadataBytes {
		return "", fmt.Errorf("%w: metadata array too large", ErrInvalid)
	}
	return string(b), nil
}

// GetCapability returns one capability metadata row.
func (s *Store) GetCapability(ctx context.Context, id string) (CapabilityRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT capability_id,kind,status,entries_json,ops_json,ref_allow_json,ref_deny_json,repo,trace,session_id,lane_id,lease_id,backend,derived_from,issued_at,expires_at,max_expires_at,revoked_at,revoke_reason,renew_count,last_renew_at,renew_interval_s,max_renews,updated_at FROM cred_capabilities WHERE capability_id=?`, strings.TrimSpace(id))
	c, err := scanCapability(row)
	if errors.Is(err, sql.ErrNoRows) {
		return CapabilityRecord{}, ErrNotFound
	}
	return c, err
}

// CapabilityQuery filters current capability metadata.
type CapabilityQuery struct {
	Status string
	Kind   string
	Lane   string
	Lease  string
	Repo   string
	Limit  int
}

func (s *Store) QueryCapabilities(ctx context.Context, q CapabilityQuery) ([]CapabilityRecord, error) {
	var b strings.Builder
	b.WriteString(`SELECT capability_id,kind,status,entries_json,ops_json,ref_allow_json,ref_deny_json,repo,trace,session_id,lane_id,lease_id,backend,derived_from,issued_at,expires_at,max_expires_at,revoked_at,revoke_reason,renew_count,last_renew_at,renew_interval_s,max_renews,updated_at FROM cred_capabilities WHERE 1=1`)
	args := make([]any, 0, 6)
	add := func(clause string, v any) {
		b.WriteString(clause)
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Status); v != "" {
		add(` AND status = ?`, v)
	}
	if v := strings.TrimSpace(q.Kind); v != "" {
		add(` AND kind = ?`, v)
	}
	if v := strings.TrimSpace(q.Lane); v != "" {
		add(` AND lane_id = ?`, v)
	}
	if v := strings.TrimSpace(q.Lease); v != "" {
		add(` AND lease_id = ?`, v)
	}
	if v := strings.TrimSpace(q.Repo); v != "" {
		add(` AND repo = ?`, v)
	}
	limit := q.Limit
	if limit <= 0 || limit > 2000 {
		limit = 200
	}
	add(` ORDER BY issued_at DESC LIMIT ?`, limit)
	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("credevents: query capabilities: %w", err)
	}
	defer rows.Close()
	out := make([]CapabilityRecord, 0, 16)
	for rows.Next() {
		c, err := scanCapability(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("credevents: iterate capabilities: %w", err)
	}
	return out, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanCapability(row scanner) (CapabilityRecord, error) {
	var c CapabilityRecord
	var entries, ops, refAllow, refDeny string
	err := row.Scan(&c.ID, &c.Kind, &c.Status, &entries, &ops, &refAllow, &refDeny,
		&c.Repo, &c.Trace, &c.Session, &c.Lane, &c.Lease, &c.Backend, &c.DerivedFrom,
		&c.IssuedAtMS, &c.ExpiresAtMS, &c.MaxExpiresAtMS, &c.RevokedAtMS, &c.RevokeReason,
		&c.RenewCount, &c.LastRenewAtMS, &c.RenewIntervalS, &c.MaxRenews, &c.UpdatedAtMS)
	if err != nil {
		return CapabilityRecord{}, err
	}
	_ = json.Unmarshal([]byte(entries), &c.Entries)
	_ = json.Unmarshal([]byte(ops), &c.Ops)
	_ = json.Unmarshal([]byte(refAllow), &c.RefAllow)
	_ = json.Unmarshal([]byte(refDeny), &c.RefDeny)
	return c, nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (i % 8 * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}
