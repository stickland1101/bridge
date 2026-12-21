package bridgedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/stickland1101/bridge/internal/execmodel"
)

// ExecutorHeartbeatRecord is one persisted executor heartbeat verdict plus
// the latest descriptor. It is the shared executor model (execmodel.Descriptor)
// with the state machine record attached, so routing and telemetry readers
// never need a second copy of the field definitions.
type ExecutorHeartbeatRecord struct {
	Descriptor         execmodel.Descriptor `json:"descriptor"`
	State              execmodel.State      `json:"state"`
	Reason             string               `json:"reason"`
	LastSeq            uint64               `json:"last_seq"`
	LastFrameAtMS      int64                `json:"last_frame_at_ms,omitempty"`
	ConsecutiveHealthy int                  `json:"consecutive_healthy"`
	HealthySinceMS     int64                `json:"healthy_since_ms,omitempty"`
	UpdatedAtMS        int64                `json:"updated_at_ms"`
}

// UpsertExecutorHeartbeat writes one current-state row. The store is the only
// writer for this table (the ingest command holds the writer lock); the upsert
// keeps the operation idempotent for retries of the same frame.
func (s *Store) UpsertExecutorHeartbeat(ctx context.Context, rec ExecutorHeartbeatRecord) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	d := rec.Descriptor.Normalize()
	if d.Name == "" || len(d.Name) > 256 {
		return fmt.Errorf("%w: executor name required (<=256)", ErrInvalid)
	}
	if !execmodel.ValidState(rec.State) {
		return fmt.Errorf("%w: heartbeat state %q", ErrInvalid, rec.State)
	}
	caps, err := json.Marshal(d.Capabilities)
	if err != nil {
		return fmt.Errorf("bridgedb: marshal capabilities: %w", err)
	}
	if rec.UpdatedAtMS <= 0 {
		rec.UpdatedAtMS = s.nowMS()
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO executor_heartbeat_state(
			executor,state,reason,source,lease_kind,lease_id,lease_status,lease_expires_at_ms,
			accelerator,host,os,version,uptime_s,cpu_cores,mem_total_mb,mem_avail_mb,load1,
			sessions,capabilities,last_seq,last_frame_at_ms,consecutive_healthy,
			healthy_since_ms,updated_at_ms)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(executor) DO UPDATE SET
		   state=excluded.state, reason=excluded.reason, source=excluded.source,
		   lease_kind=excluded.lease_kind, lease_id=excluded.lease_id,
		   lease_status=excluded.lease_status, lease_expires_at_ms=excluded.lease_expires_at_ms,
		   accelerator=excluded.accelerator, host=excluded.host, os=excluded.os,
		   version=excluded.version, uptime_s=excluded.uptime_s, cpu_cores=excluded.cpu_cores,
		   mem_total_mb=excluded.mem_total_mb, mem_avail_mb=excluded.mem_avail_mb,
		   load1=excluded.load1, sessions=excluded.sessions,
		   capabilities=excluded.capabilities, last_seq=excluded.last_seq,
		   last_frame_at_ms=excluded.last_frame_at_ms,
		   consecutive_healthy=excluded.consecutive_healthy,
		   healthy_since_ms=excluded.healthy_since_ms, updated_at_ms=excluded.updated_at_ms`,
		d.Name, string(rec.State), rec.Reason, string(d.Source),
		d.Lease.Kind, d.Lease.ID, d.Lease.Status, nullablePositive(d.Lease.ExpiresAtMS),
		d.Lease.Accelerator, d.Host, d.OS, d.Version,
		nullableInt64(d.UptimeS), nullableInt(d.CPUCores),
		nullableInt64(d.MemTotalMB), nullableInt64(d.MemAvailMB), nullableFloat64(d.Load1),
		nullableInt64(d.Sessions), string(caps),
		int64(rec.LastSeq), nullablePositive(rec.LastFrameAtMS), rec.ConsecutiveHealthy,
		nullablePositive(rec.HealthySinceMS), rec.UpdatedAtMS)
	if err != nil {
		return fmt.Errorf("bridgedb: upsert executor heartbeat: %w", err)
	}
	return nil
}

// GetExecutorHeartbeat returns one executor row. Missing rows return
// ErrNotFound: an absent executor is empty state, never a fabricated UNKNOWN
// or a zero-valued descriptor.
func (s *Store) GetExecutorHeartbeat(ctx context.Context, executor string) (ExecutorHeartbeatRecord, error) {
	executor = strings.TrimSpace(executor)
	if executor == "" {
		return ExecutorHeartbeatRecord{}, fmt.Errorf("%w: executor required", ErrInvalid)
	}
	row := s.db.QueryRowContext(ctx, executorHeartbeatSelect+` WHERE executor=?`, executor)
	rec, err := scanExecutorHeartbeat(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutorHeartbeatRecord{}, ErrNotFound
	}
	return rec, err
}

// ListExecutorHeartbeats returns all current rows ordered by executor name.
func (s *Store) ListExecutorHeartbeats(ctx context.Context) ([]ExecutorHeartbeatRecord, error) {
	rows, err := s.db.QueryContext(ctx, executorHeartbeatSelect+` ORDER BY executor`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list executor heartbeats: %w", err)
	}
	defer rows.Close()
	var out []ExecutorHeartbeatRecord
	for rows.Next() {
		rec, err := scanExecutorHeartbeat(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate executor heartbeats: %w", err)
	}
	return out, nil
}

const executorHeartbeatSelect = `SELECT executor,state,reason,source,lease_kind,lease_id,lease_status,
	lease_expires_at_ms,accelerator,host,os,version,uptime_s,cpu_cores,mem_total_mb,
	mem_avail_mb,load1,sessions,capabilities,last_seq,last_frame_at_ms,
	consecutive_healthy,healthy_since_ms,updated_at_ms
	FROM executor_heartbeat_state`

func scanExecutorHeartbeat(row interface{ Scan(...any) error }) (ExecutorHeartbeatRecord, error) {
	var (
		rec       ExecutorHeartbeatRecord
		name      string
		state     string
		source    string
		expires   sql.NullInt64
		uptime    sql.NullInt64
		cores     sql.NullInt64
		memTotal  sql.NullInt64
		memAvail  sql.NullInt64
		load1     sql.NullFloat64
		sessions  sql.NullInt64
		caps      string
		lastSeq   int64
		lastFrame sql.NullInt64
		healthyAt sql.NullInt64
	)
	if err := row.Scan(&name, &state, &rec.Reason, &source, &rec.Descriptor.Lease.Kind,
		&rec.Descriptor.Lease.ID, &rec.Descriptor.Lease.Status, &expires,
		&rec.Descriptor.Lease.Accelerator, &rec.Descriptor.Host, &rec.Descriptor.OS,
		&rec.Descriptor.Version, &uptime, &cores, &memTotal, &memAvail, &load1,
		&sessions, &caps, &lastSeq, &lastFrame, &rec.ConsecutiveHealthy, &healthyAt,
		&rec.UpdatedAtMS); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ExecutorHeartbeatRecord{}, err
		}
		return ExecutorHeartbeatRecord{}, fmt.Errorf("bridgedb: scan executor heartbeat: %w", err)
	}
	rec.Descriptor.Name = name
	rec.Descriptor.Source = execmodel.NormalizeSource(execmodel.Source(source))
	rec.Descriptor.Lease.ExpiresAtMS = expires.Int64
	rec.Descriptor.UptimeS = int64Ptr(uptime)
	if cores.Valid {
		n := int(cores.Int64)
		rec.Descriptor.CPUCores = &n
	}
	rec.Descriptor.MemTotalMB = int64Ptr(memTotal)
	rec.Descriptor.MemAvailMB = int64Ptr(memAvail)
	rec.Descriptor.Load1 = float64Ptr(load1)
	rec.Descriptor.Sessions = int64Ptr(sessions)
	if strings.TrimSpace(caps) != "" {
		if err := json.Unmarshal([]byte(caps), &rec.Descriptor.Capabilities); err != nil {
			return ExecutorHeartbeatRecord{}, fmt.Errorf("bridgedb: decode capabilities for %s: %w", name, err)
		}
	}
	rec.State = execmodel.State(state)
	if !execmodel.ValidState(rec.State) {
		return ExecutorHeartbeatRecord{}, fmt.Errorf("bridgedb: invalid persisted heartbeat state %q", state)
	}
	if lastSeq < 0 {
		return ExecutorHeartbeatRecord{}, fmt.Errorf("bridgedb: invalid persisted last_seq %d", lastSeq)
	}
	rec.LastSeq = uint64(lastSeq)
	rec.LastFrameAtMS = lastFrame.Int64
	rec.HealthySinceMS = healthyAt.Int64
	return rec, nil
}

func nullableInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullablePositive(v int64) any {
	if v <= 0 {
		return nil
	}
	return v
}
