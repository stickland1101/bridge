package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/stickland1101/bridge/internal/telemetry"
)

// ExecutorTelemetryRecord is one persisted executor memory telemetry
// observation. Snapshot keeps nullable measured values distinct from zero and
// carries source/synthetic metadata explicitly.
type ExecutorTelemetryRecord struct {
	Snapshot     telemetry.Snapshot `json:"snapshot"`
	ObservedAtMS int64              `json:"observed_at_ms"`
	HistoryID    int64              `json:"history_id,omitempty"`
}

var validTelemetrySources = map[string]bool{
	telemetry.SourceMeasured:       true,
	telemetry.SourceSynthetic:      true,
	telemetry.SourceLegacy:         true,
	telemetry.SourceProviderStatus: true,
	telemetry.SourceMissing:        true,
}

// UpsertExecutorTelemetry updates current state and appends one history row.
// observedAtMS is the control-plane receive time and must be > 0; capturedAt
// is the executor timestamp and remains nullable for missing/stale detection.
func (s *Store) UpsertExecutorTelemetry(ctx context.Context, snap telemetry.Snapshot, observedAtMS int64) (ExecutorTelemetryRecord, error) {
	if s.degraded != "" {
		return ExecutorTelemetryRecord{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	snap = telemetry.Normalize(snap)
	snap.Backend = strings.TrimSpace(snap.Backend)
	if snap.Backend == "" || len(snap.Backend) > 256 {
		return ExecutorTelemetryRecord{}, fmt.Errorf("%w: telemetry backend required", ErrInvalid)
	}
	if !validTelemetrySources[snap.Source] {
		return ExecutorTelemetryRecord{}, fmt.Errorf("%w: telemetry source %q", ErrInvalid, snap.Source)
	}
	now := s.nowMS()
	if observedAtMS <= 0 {
		observedAtMS = now
	}
	syn := boolInt(snap.Synthetic)
	source := snap.Source
	args := []any{
		snap.Backend, observedAtMS,
		nullableInt64(snap.CapturedAtMS), source, syn,
		nullableInt64(snap.MemTotalMB), nullableInt64(snap.MemAvailMB),
		nullableFloat64(snap.Load1), nullableInt64(snap.ACPSessions),
		nullableInt64(snap.EstimatedMemMB),
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ExecutorTelemetryRecord{}, fmt.Errorf("bridgedb: begin executor telemetry: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO executor_telemetry_current(backend,observed_at_ms,captured_at_ms,source,synthetic,mem_total_mb,mem_avail_mb,load1,acp_sessions,estimated_mem_mb)
		 VALUES(?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(backend) DO UPDATE SET
		   observed_at_ms=excluded.observed_at_ms,
		   captured_at_ms=excluded.captured_at_ms,
		   source=excluded.source,
		   synthetic=excluded.synthetic,
		   mem_total_mb=excluded.mem_total_mb,
		   mem_avail_mb=excluded.mem_avail_mb,
		   load1=excluded.load1,
		   acp_sessions=excluded.acp_sessions,
		   estimated_mem_mb=excluded.estimated_mem_mb`,
		args...); err != nil {
		return ExecutorTelemetryRecord{}, fmt.Errorf("bridgedb: upsert executor telemetry: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO executor_telemetry_history(backend,observed_at_ms,captured_at_ms,source,synthetic,mem_total_mb,mem_avail_mb,load1,acp_sessions,estimated_mem_mb)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`, args...)
	if err != nil {
		return ExecutorTelemetryRecord{}, fmt.Errorf("bridgedb: append executor telemetry history: %w", err)
	}
	historyID, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return ExecutorTelemetryRecord{}, fmt.Errorf("bridgedb: commit executor telemetry: %w", err)
	}
	return ExecutorTelemetryRecord{Snapshot: snap, ObservedAtMS: observedAtMS, HistoryID: historyID}, nil
}

// GetExecutorTelemetry returns the current row for one backend. Missing rows
// return ErrNotFound rather than a fabricated zero-valued snapshot.
func (s *Store) GetExecutorTelemetry(ctx context.Context, backend string) (ExecutorTelemetryRecord, error) {
	backend = strings.TrimSpace(backend)
	if backend == "" {
		return ExecutorTelemetryRecord{}, fmt.Errorf("%w: telemetry backend required", ErrInvalid)
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT backend,observed_at_ms,captured_at_ms,source,synthetic,mem_total_mb,mem_avail_mb,load1,acp_sessions,estimated_mem_mb
		 FROM executor_telemetry_current WHERE backend=?`, backend)
	rec, err := scanExecutorTelemetry(row, false)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutorTelemetryRecord{}, ErrNotFound
	}
	return rec, err
}

// ListExecutorTelemetry returns all current executor telemetry rows.
func (s *Store) ListExecutorTelemetry(ctx context.Context) ([]ExecutorTelemetryRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT backend,observed_at_ms,captured_at_ms,source,synthetic,mem_total_mb,mem_avail_mb,load1,acp_sessions,estimated_mem_mb
		 FROM executor_telemetry_current ORDER BY backend`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list executor telemetry: %w", err)
	}
	defer rows.Close()
	var out []ExecutorTelemetryRecord
	for rows.Next() {
		rec, err := scanExecutorTelemetry(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate executor telemetry: %w", err)
	}
	return out, nil
}

// ListExecutorTelemetryHistory returns newest-first history rows for backend.
// limit <= 0 uses a default of 100.
func (s *Store) ListExecutorTelemetryHistory(ctx context.Context, backend string, limit int) ([]ExecutorTelemetryRecord, error) {
	backend = strings.TrimSpace(backend)
	if backend == "" {
		return nil, fmt.Errorf("%w: telemetry backend required", ErrInvalid)
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT backend,observed_at_ms,captured_at_ms,source,synthetic,mem_total_mb,mem_avail_mb,load1,acp_sessions,estimated_mem_mb,history_id
		 FROM executor_telemetry_history WHERE backend=? ORDER BY history_id DESC LIMIT ?`, backend, limit)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list executor telemetry history: %w", err)
	}
	defer rows.Close()
	var out []ExecutorTelemetryRecord
	for rows.Next() {
		rec, err := scanExecutorTelemetry(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate executor telemetry history: %w", err)
	}
	return out, nil
}

func scanExecutorTelemetry(row interface{ Scan(...any) error }, withHistory bool) (ExecutorTelemetryRecord, error) {
	var (
		rec       ExecutorTelemetryRecord
		backend   string
		captured  sql.NullInt64
		source    string
		synthetic int
		memTotal  sql.NullInt64
		memAvail  sql.NullInt64
		load1     sql.NullFloat64
		sessions  sql.NullInt64
		estimated sql.NullInt64
		historyID sql.NullInt64
	)
	dest := []any{&backend, &rec.ObservedAtMS, &captured, &source, &synthetic,
		&memTotal, &memAvail, &load1, &sessions, &estimated}
	if withHistory {
		dest = append(dest, &historyID)
	}
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ExecutorTelemetryRecord{}, err
		}
		return ExecutorTelemetryRecord{}, fmt.Errorf("bridgedb: scan executor telemetry: %w", err)
	}
	rec.Snapshot = telemetry.Snapshot{
		Backend: backend, CapturedAtMS: int64Ptr(captured), Source: source,
		Synthetic: synthetic != 0, MemTotalMB: int64Ptr(memTotal),
		MemAvailMB: int64Ptr(memAvail), Load1: float64Ptr(load1),
		ACPSessions: int64Ptr(sessions), EstimatedMemMB: int64Ptr(estimated),
	}
	if withHistory {
		rec.HistoryID = historyID.Int64
	}
	return rec, nil
}

func nullableInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableFloat64(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func int64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func float64Ptr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	f := v.Float64
	return &f
}
