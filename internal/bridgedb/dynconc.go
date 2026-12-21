package bridgedb

// Dynamic-concurrency shadow controller persistence.
//
// The controller itself is pure logic in internal/dynconc; this file only owns
// the bridge.db rows: the hot-reloadable policy, the AIMD/breaker state, and
// the per-tick decision log with its four metric groups. Every write goes
// through bridgedb's single writer, never a second SQLite connection.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// DynconcPolicyRecord is the single persisted policy row.
type DynconcPolicyRecord struct {
	Revision    int    `json:"revision"`
	UpdatedAtMS int64  `json:"updated_at_ms"`
	PolicyJSON  string `json:"policy_json"`
}

// DynconcStateRecord is the controller's cross-tick state. Nullable last
// signal fields stay nil when the signal was never observed.
type DynconcStateRecord struct {
	Target         int      `json:"target"`
	BreakerUntilMS int64    `json:"breaker_until_ms"`
	BreakerLevel   int      `json:"breaker_level"`
	LastSpawnOK    *float64 `json:"last_spawn_success,omitempty"`
	LastLongStop   *float64 `json:"last_long_stop,omitempty"`
	Last429        *int     `json:"last_429,omitempty"`
	UpdatedAtMS    int64    `json:"updated_at_ms"`
}

// DynconcTickRecord is one decision-log row. Desired is the unclamped metric
// result; Clamped is after the user frame and hard limits.
type DynconcTickRecord struct {
	TickID         string `json:"tick_id"`
	AtMS           int64  `json:"at_ms"`
	Mode           string `json:"mode"`
	OldTarget      int    `json:"old_target"`
	Desired        int    `json:"desired"`
	Clamped        int    `json:"clamped"`
	ReasonCodes    string `json:"reason_codes"`
	BreakerState   string `json:"breaker_state"`
	BreakerUntilMS int64  `json:"breaker_until_ms"`
	InputSummary   string `json:"input_summary"`
	PolicyRevision int    `json:"policy_revision"`
	MetricsJSON    string `json:"metrics_json"`
	CreatedAtMS    int64  `json:"created_at_ms"`
}

// DynconcMetricRecord is one of the four metric groups for a tick.
type DynconcMetricRecord struct {
	TickID       string `json:"tick_id"`
	Group        string `json:"group"`
	Known        bool   `json:"known"`
	Source       string `json:"source"`
	ObservedAtMS int64  `json:"observed_at_ms"`
	PayloadJSON  string `json:"payload_json"`
}

// LoadDynconcPolicy returns the policy row or ErrNotFound when the controller
// has never written one (callers then use their built-in defaults).
func (s *Store) LoadDynconcPolicy(ctx context.Context) (DynconcPolicyRecord, error) {
	var rec DynconcPolicyRecord
	err := s.db.QueryRowContext(ctx,
		`SELECT revision,updated_at_ms,policy_json FROM dynconc_policy WHERE id=1`).
		Scan(&rec.Revision, &rec.UpdatedAtMS, &rec.PolicyJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return DynconcPolicyRecord{}, ErrNotFound
	}
	if err != nil {
		return DynconcPolicyRecord{}, fmt.Errorf("bridgedb: load dynconc policy: %w", err)
	}
	return rec, nil
}

// SaveDynconcPolicy upserts the single policy row. The caller owns revision
// increments so a hot-reload reader can detect a change.
func (s *Store) SaveDynconcPolicy(ctx context.Context, rec DynconcPolicyRecord) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if rec.Revision < 0 || rec.UpdatedAtMS <= 0 || strings.TrimSpace(rec.PolicyJSON) == "" {
		return fmt.Errorf("%w: dynconc policy revision/updated_at/json required", ErrInvalid)
	}
	if len(rec.PolicyJSON) > 65536 {
		return fmt.Errorf("%w: dynconc policy json too large", ErrInvalid)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO dynconc_policy(id,revision,updated_at_ms,policy_json)
		VALUES(1,?,?,?) ON CONFLICT(id) DO UPDATE SET
		revision=excluded.revision,updated_at_ms=excluded.updated_at_ms,
		policy_json=excluded.policy_json`,
		rec.Revision, rec.UpdatedAtMS, rec.PolicyJSON)
	if err != nil {
		return fmt.Errorf("bridgedb: save dynconc policy: %w", err)
	}
	return nil
}

// LoadDynconcState returns the AIMD/breaker state, or a zero record when the
// controller has not ticked yet (Target=0 means "use policy baseline").
func (s *Store) LoadDynconcState(ctx context.Context) (DynconcStateRecord, error) {
	var rec DynconcStateRecord
	var spawn, longStop sql.NullFloat64
	var n429 sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT target,breaker_until_ms,breaker_level,last_spawn_success,last_long_stop,last_429,updated_at_ms
		 FROM dynconc_state WHERE id=1`).
		Scan(&rec.Target, &rec.BreakerUntilMS, &rec.BreakerLevel, &spawn, &longStop, &n429, &rec.UpdatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return DynconcStateRecord{}, nil
	}
	if err != nil {
		return DynconcStateRecord{}, fmt.Errorf("bridgedb: load dynconc state: %w", err)
	}
	if spawn.Valid {
		v := spawn.Float64
		rec.LastSpawnOK = &v
	}
	if longStop.Valid {
		v := longStop.Float64
		rec.LastLongStop = &v
	}
	if n429.Valid {
		v := int(n429.Int64)
		rec.Last429 = &v
	}
	return rec, nil
}

// SaveDynconcState upserts the controller state row.
func (s *Store) SaveDynconcState(ctx context.Context, rec DynconcStateRecord) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if rec.Target < 0 || rec.BreakerUntilMS < 0 || rec.BreakerLevel < 0 {
		return fmt.Errorf("%w: dynconc state values must be non-negative", ErrInvalid)
	}
	if rec.UpdatedAtMS <= 0 {
		rec.UpdatedAtMS = s.nowMS()
	}
	var spawn, longStop any
	if rec.LastSpawnOK != nil {
		spawn = *rec.LastSpawnOK
	}
	if rec.LastLongStop != nil {
		longStop = *rec.LastLongStop
	}
	var n429 any
	if rec.Last429 != nil {
		n429 = *rec.Last429
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO dynconc_state
		(id,target,breaker_until_ms,breaker_level,last_spawn_success,last_long_stop,last_429,updated_at_ms)
		VALUES(1,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
		target=excluded.target,breaker_until_ms=excluded.breaker_until_ms,
		breaker_level=excluded.breaker_level,last_spawn_success=excluded.last_spawn_success,
		last_long_stop=excluded.last_long_stop,last_429=excluded.last_429,
		updated_at_ms=excluded.updated_at_ms`,
		rec.Target, rec.BreakerUntilMS, rec.BreakerLevel, spawn, longStop, n429, rec.UpdatedAtMS)
	if err != nil {
		return fmt.Errorf("bridgedb: save dynconc state: %w", err)
	}
	return nil
}

// AppendDynconcTick writes one decision row plus its metric groups in a single
// transaction and prunes ticks older than keep (keep<=0 keeps 5000).
func (s *Store) AppendDynconcTick(ctx context.Context, tick DynconcTickRecord, metrics []DynconcMetricRecord, keep int) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if strings.TrimSpace(tick.TickID) == "" || tick.AtMS <= 0 {
		return fmt.Errorf("%w: dynconc tick id/at_ms required", ErrInvalid)
	}
	if tick.Mode != "shadow" && tick.Mode != "enforce" {
		return fmt.Errorf("%w: dynconc mode %q", ErrInvalid, tick.Mode)
	}
	if tick.CreatedAtMS <= 0 {
		tick.CreatedAtMS = s.nowMS()
	}
	if keep <= 0 {
		keep = 5000
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO dynconc_ticks
			(tick_id,at_ms,mode,old_target,desired,clamped,reason_codes,breaker_state,
			 breaker_until_ms,input_summary,policy_revision,metrics_json,created_at_ms)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(tick_id) DO NOTHING`,
			tick.TickID, tick.AtMS, tick.Mode, tick.OldTarget, tick.Desired, tick.Clamped,
			tick.ReasonCodes, tick.BreakerState, tick.BreakerUntilMS, tick.InputSummary,
			tick.PolicyRevision, tick.MetricsJSON, tick.CreatedAtMS); err != nil {
			return fmt.Errorf("bridgedb: append dynconc tick: %w", err)
		}
		for _, m := range metrics {
			if m.TickID == "" {
				m.TickID = tick.TickID
			}
			known := 0
			if m.Known {
				known = 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO dynconc_metrics
				(tick_id,group_name,known,source,observed_at_ms,payload_json)
				VALUES(?,?,?,?,?,?) ON CONFLICT(tick_id,group_name) DO UPDATE SET
				known=excluded.known,source=excluded.source,
				observed_at_ms=excluded.observed_at_ms,payload_json=excluded.payload_json`,
				m.TickID, m.Group, known, m.Source, m.ObservedAtMS, m.PayloadJSON); err != nil {
				return fmt.Errorf("bridgedb: append dynconc metric %s: %w", m.Group, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM dynconc_metrics WHERE tick_id IN (
			SELECT tick_id FROM dynconc_ticks ORDER BY at_ms DESC LIMIT -1 OFFSET ?)`, keep); err != nil {
			return fmt.Errorf("bridgedb: prune dynconc metrics: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM dynconc_ticks WHERE tick_id IN (
			SELECT tick_id FROM dynconc_ticks ORDER BY at_ms DESC LIMIT -1 OFFSET ?)`, keep); err != nil {
			return fmt.Errorf("bridgedb: prune dynconc ticks: %w", err)
		}
		return nil
	})
}

// LatestDynconcTick returns the newest decision row, or ErrNotFound.
func (s *Store) LatestDynconcTick(ctx context.Context) (DynconcTickRecord, error) {
	var t DynconcTickRecord
	err := s.db.QueryRowContext(ctx, `SELECT tick_id,at_ms,mode,old_target,desired,clamped,
		reason_codes,breaker_state,breaker_until_ms,input_summary,policy_revision,metrics_json,created_at_ms
		FROM dynconc_ticks ORDER BY at_ms DESC, tick_id DESC LIMIT 1`).
		Scan(&t.TickID, &t.AtMS, &t.Mode, &t.OldTarget, &t.Desired, &t.Clamped,
			&t.ReasonCodes, &t.BreakerState, &t.BreakerUntilMS, &t.InputSummary,
			&t.PolicyRevision, &t.MetricsJSON, &t.CreatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return DynconcTickRecord{}, ErrNotFound
	}
	if err != nil {
		return DynconcTickRecord{}, fmt.Errorf("bridgedb: latest dynconc tick: %w", err)
	}
	return t, nil
}

// ListDynconcTicks returns newest-first decision rows (limit<=0 means 20).
func (s *Store) ListDynconcTicks(ctx context.Context, limit int) ([]DynconcTickRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `SELECT tick_id,at_ms,mode,old_target,desired,clamped,
		reason_codes,breaker_state,breaker_until_ms,input_summary,policy_revision,metrics_json,created_at_ms
		FROM dynconc_ticks ORDER BY at_ms DESC, tick_id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list dynconc ticks: %w", err)
	}
	defer rows.Close()
	var out []DynconcTickRecord
	for rows.Next() {
		var t DynconcTickRecord
		if err := rows.Scan(&t.TickID, &t.AtMS, &t.Mode, &t.OldTarget, &t.Desired, &t.Clamped,
			&t.ReasonCodes, &t.BreakerState, &t.BreakerUntilMS, &t.InputSummary,
			&t.PolicyRevision, &t.MetricsJSON, &t.CreatedAtMS); err != nil {
			return nil, fmt.Errorf("bridgedb: scan dynconc tick: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate dynconc ticks: %w", err)
	}
	return out, nil
}

// ReadDynconcMetrics returns the four metric groups for one tick.
func (s *Store) ReadDynconcMetrics(ctx context.Context, tickID string) ([]DynconcMetricRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tick_id,group_name,known,source,observed_at_ms,payload_json
		FROM dynconc_metrics WHERE tick_id=? ORDER BY group_name`, tickID)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: read dynconc metrics: %w", err)
	}
	defer rows.Close()
	var out []DynconcMetricRecord
	for rows.Next() {
		var m DynconcMetricRecord
		var known int
		if err := rows.Scan(&m.TickID, &m.Group, &known, &m.Source, &m.ObservedAtMS, &m.PayloadJSON); err != nil {
			return nil, fmt.Errorf("bridgedb: scan dynconc metric: %w", err)
		}
		m.Known = known != 0
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate dynconc metrics: %w", err)
	}
	return out, nil
}
