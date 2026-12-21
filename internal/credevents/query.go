package credevents

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Read-only query-surface helpers for dash / CLI consumption (impl3).
//
// Missing-DB contract: a bridge.db that does not exist yet is empty state,
// not an error. Query callers use OpenForQuery, which reports existed=false
// and does NOT create the file (unlike Open, used by writers). Dash/CLI then
// render an empty result with missing_db=true (fail-open). An existing but
// unreadable/corrupt DB still errors so operators notice.

// DBExists reports whether the resolved DB file is present.
func DBExists(path string) bool {
	p := normalizeOptions(Options{Path: path}).Path
	_, err := os.Stat(p)
	return err == nil
}

// OpenForQuery opens an existing DB with SQLite mode=ro, never migrating,
// registering, or using the write DSN. A missing file returns (nil, false,
// nil). An existing DB without the credential schema is not a valid zero.
func OpenForQuery(ctx context.Context, opts Options) (*Store, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts = normalizeOptions(opts)
	abs, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, false, err
	}
	if _, err := os.Stat(abs); err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("credevents: stat db: %w", err)
	}
	opts.Path = abs
	db, err := sql.Open("sqlite", sqliteDSN(abs, true))
	if err != nil {
		return nil, true, err
	}
	db.SetMaxOpenConns(1)
	var version sql.NullInt64
	if err = db.QueryRowContext(ctx, `SELECT MAX(version) FROM cred_schema_migrations`).Scan(&version); err == nil {
		switch {
		case !version.Valid || version.Int64 <= 0:
			err = fmt.Errorf("credential schema has not been initialized")
		case version.Int64 > CredSchemaVersion:
			err = ErrSchemaTooNew
		}
	}
	if err != nil {
		_ = db.Close()
		return nil, true, fmt.Errorf("credevents: read credential schema: %w", err)
	}
	return &Store{db: db, path: abs, opts: opts}, true, nil
}

// EmptyDenialStats is the fail-open empty-state payload for a missing DB:
// zero totals and non-nil empty buckets so JSON renders [] not null.
func EmptyDenialStats(sinceMS, untilMS int64) DenialStats {
	return DenialStats{
		SinceMS: sinceMS, UntilMS: untilMS,
		ByCode: []Bucket{}, ByReason: []Bucket{}, ByEntry: []Bucket{},
		ByLane: []Bucket{}, ByRepo: []Bucket{}, ByRef: []Bucket{},
		Recent: []Event{},
	}
}

// RetentionPolicy is the dual-limit retention policy for cred_events:
// rows older than MaxAgeMS (relative to the store clock) are pruned first,
// then any excess beyond MaxRows newest rows. A zero dimension disables
// that limit at this layer; the CLI resolves DefaultRetention* values
// before calling. Negative values are invalid. DryRun counts without
// deleting. Pruning is explicit-only: Open/AppendEvent never prune, so a
// writer can never surprise-delete audit history.
type RetentionPolicy struct {
	MaxAgeMS int64 `json:"max_age_ms"`
	MaxRows  int64 `json:"max_rows"`
	DryRun   bool  `json:"dry_run,omitempty"`
}

const (
	// DefaultRetentionMaxAgeMS: keep cred_events for 90 days.
	DefaultRetentionMaxAgeMS = int64(90 * 24 * time.Hour / time.Millisecond)
	// DefaultRetentionMaxRows: keep at most 1,000,000 newest cred_events.
	DefaultRetentionMaxRows = int64(1_000_000)
)

// PruneResult reports what a PruneEvents call did (or, dry-run, would do).
type PruneResult struct {
	DeletedByAge int64 `json:"deleted_by_age"`
	DeletedByCap int64 `json:"deleted_by_cap"`
	DeletedTotal int64 `json:"deleted_total"`
	Remaining    int64 `json:"remaining"`
	CutoffMS     int64 `json:"cutoff_ms,omitempty"`
	MaxRows      int64 `json:"max_rows"`
	MaxAgeMS     int64 `json:"max_age_ms"`
	DryRun       bool  `json:"dry_run,omitempty"`
}

// PruneEvents applies the dual-limit retention policy in one transaction.
// Order matters: age first (deterministic), then cap deletes the oldest
// excess by (ts, id). Capabilities (current state) are never pruned here.
func (s *Store) PruneEvents(ctx context.Context, p RetentionPolicy) (PruneResult, error) {
	res := PruneResult{MaxRows: p.MaxRows, MaxAgeMS: p.MaxAgeMS, DryRun: p.DryRun}
	if s == nil || s.db == nil {
		return res, fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if p.MaxAgeMS < 0 || p.MaxRows < 0 {
		return res, fmt.Errorf("%w: retention limits must be >= 0", ErrInvalid)
	}
	if s.degraded != "" {
		return res, fmt.Errorf("%w: %s", ErrDegraded, s.degraded)
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cred_events`).Scan(&total); err != nil {
		return res, fmt.Errorf("credevents: count events: %w", err)
	}
	var cutoff int64
	if p.MaxAgeMS > 0 {
		cutoff = s.nowMS() - p.MaxAgeMS
		res.CutoffMS = cutoff
	}
	byAge := int64(0)
	if cutoff > 0 {
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cred_events WHERE ts < ?`, cutoff).Scan(&byAge); err != nil {
			return res, fmt.Errorf("credevents: count expired events: %w", err)
		}
	}
	remainingAfterAge := total - byAge
	byCap := int64(0)
	if p.MaxRows > 0 && remainingAfterAge > p.MaxRows {
		byCap = remainingAfterAge - p.MaxRows
	}
	res.DeletedByAge = byAge
	res.DeletedByCap = byCap
	res.DeletedTotal = byAge + byCap
	res.Remaining = remainingAfterAge - byCap
	if p.DryRun || res.DeletedTotal == 0 {
		return res, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("credevents: prune begin: %w", err)
	}
	defer tx.Rollback()
	if cutoff > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM cred_events WHERE ts < ?`, cutoff); err != nil {
			return PruneResult{}, fmt.Errorf("credevents: prune by age: %w", err)
		}
	}
	if byCap > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM cred_events WHERE id IN (SELECT id FROM cred_events ORDER BY ts ASC, id ASC LIMIT ?)`, byCap); err != nil {
			return PruneResult{}, fmt.Errorf("credevents: prune by cap: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return PruneResult{}, fmt.Errorf("credevents: prune commit: %w", err)
	}
	// Re-count so Remaining is the stored truth, not arithmetic optimism.
	var after int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cred_events`).Scan(&after); err == nil {
		res.Remaining = after
		res.DeletedTotal = total - after
	}
	return res, nil
}
