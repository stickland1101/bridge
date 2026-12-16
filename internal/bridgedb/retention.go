package bridgedb

import (
	"context"
	"fmt"
	"time"
)

// Generic events retention (the unified log_events surface).
//
// The events table is append-only history: nothing updates or deletes a row in
// place except this explicit maintenance path. The policy mirrors the
// cred_events dual-limit pattern (age first, then row cap) and follows the
// design's level tiers: debug/info are hot for 30 days while
// warn/error/critical are kept for 90 days. A zero dimension disables that
// limit at this layer; the CLI resolves the defaults before calling.
// Pruning is explicit-only: Open/AppendEvent never delete history.

// EventRetentionPolicy is the dual-limit retention policy for events.
type EventRetentionPolicy struct {
	// MaxAgeMS applies to debug/info rows (0 disables this tier).
	MaxAgeMS int64 `json:"max_age_ms"`
	// MaxSevereAgeMS applies to warn/error/critical rows (0 disables).
	MaxSevereAgeMS int64 `json:"max_severe_age_ms"`
	// MaxRows keeps at most this many newest rows across all levels.
	MaxRows int64 `json:"max_rows"`
	DryRun  bool  `json:"dry_run,omitempty"`
}

const (
	// DefaultEventRetentionMaxAgeMS: keep debug/info events for 30 days.
	DefaultEventRetentionMaxAgeMS = int64(30 * 24 * time.Hour / time.Millisecond)
	// DefaultEventRetentionMaxSevereAgeMS: keep warn/error/critical for 90 days.
	DefaultEventRetentionMaxSevereAgeMS = int64(90 * 24 * time.Hour / time.Millisecond)
	// DefaultEventRetentionMaxRows: keep at most 1,000,000 newest events.
	DefaultEventRetentionMaxRows = int64(1_000_000)
)

// EventPruneResult reports what a PruneEvents call did (or, in dry-run mode,
// would do).
type EventPruneResult struct {
	DeletedByAge       int64 `json:"deleted_by_age"`
	DeletedBySevereAge int64 `json:"deleted_by_severe_age"`
	DeletedByCap       int64 `json:"deleted_by_cap"`
	DeletedTotal       int64 `json:"deleted_total"`
	Remaining          int64 `json:"remaining"`
	CutoffMS           int64 `json:"cutoff_ms,omitempty"`
	SevereCutoffMS     int64 `json:"severe_cutoff_ms,omitempty"`
	MaxRows            int64 `json:"max_rows"`
	MaxAgeMS           int64 `json:"max_age_ms"`
	MaxSevereAgeMS     int64 `json:"max_severe_age_ms"`
	DryRun             bool  `json:"dry_run,omitempty"`
}

// PruneEvents applies the dual-limit retention policy in one transaction.
// Age tiers are deleted first (debug/info then warn/error/critical), then the
// row cap removes the oldest excess by (occurred_at, seq). Other tables in the
// shared bridge.db are never touched.
func (s *Store) PruneEvents(ctx context.Context, p EventRetentionPolicy) (EventPruneResult, error) {
	res := EventPruneResult{
		MaxRows: p.MaxRows, MaxAgeMS: p.MaxAgeMS,
		MaxSevereAgeMS: p.MaxSevereAgeMS, DryRun: p.DryRun,
	}
	if s == nil || s.db == nil {
		return res, fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if p.MaxAgeMS < 0 || p.MaxSevereAgeMS < 0 || p.MaxRows < 0 {
		return res, fmt.Errorf("%w: retention limits must be >= 0", ErrInvalid)
	}
	if s.degraded != "" {
		return res, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&total); err != nil {
		return res, fmt.Errorf("bridgedb: count events: %w", err)
	}
	now := s.nowMS()
	byAge, bySevere := int64(0), int64(0)
	if p.MaxAgeMS > 0 {
		res.CutoffMS = now - p.MaxAgeMS
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM events WHERE occurred_at < ? AND level IN ('debug','info')`,
			res.CutoffMS).Scan(&byAge); err != nil {
			return res, fmt.Errorf("bridgedb: count expired events: %w", err)
		}
	}
	if p.MaxSevereAgeMS > 0 {
		res.SevereCutoffMS = now - p.MaxSevereAgeMS
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM events WHERE occurred_at < ? AND level IN ('warn','error','critical')`,
			res.SevereCutoffMS).Scan(&bySevere); err != nil {
			return res, fmt.Errorf("bridgedb: count expired severe events: %w", err)
		}
	}
	remainingAfterAge := total - byAge - bySevere
	byCap := int64(0)
	if p.MaxRows > 0 && remainingAfterAge > p.MaxRows {
		byCap = remainingAfterAge - p.MaxRows
	}
	res.DeletedByAge = byAge
	res.DeletedBySevereAge = bySevere
	res.DeletedByCap = byCap
	res.DeletedTotal = byAge + bySevere + byCap
	res.Remaining = remainingAfterAge - byCap
	if p.DryRun || res.DeletedTotal == 0 {
		return res, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("bridgedb: prune events begin: %w", err)
	}
	defer tx.Rollback()
	if p.MaxAgeMS > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM events WHERE occurred_at < ? AND level IN ('debug','info')`,
			res.CutoffMS); err != nil {
			return EventPruneResult{}, fmt.Errorf("bridgedb: prune events by age: %w", err)
		}
	}
	if p.MaxSevereAgeMS > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM events WHERE occurred_at < ? AND level IN ('warn','error','critical')`,
			res.SevereCutoffMS); err != nil {
			return EventPruneResult{}, fmt.Errorf("bridgedb: prune severe events by age: %w", err)
		}
	}
	if byCap > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM events WHERE seq IN (SELECT seq FROM events ORDER BY occurred_at ASC, seq ASC LIMIT ?)`,
			byCap); err != nil {
			return EventPruneResult{}, fmt.Errorf("bridgedb: prune events by cap: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return EventPruneResult{}, fmt.Errorf("bridgedb: prune events commit: %w", err)
	}
	// Re-count so Remaining is the stored truth, not arithmetic optimism.
	var after int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&after); err == nil {
		res.Remaining = after
		res.DeletedTotal = total - after
	}
	return res, nil
}
