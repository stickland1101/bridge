package bridgedb

// Scheduler phase-0 telemetry: lease lifecycle/censoring snapshots and
// replenish end-to-end observations. These are observation-only ledgers: they
// never decide placement or admission, and no credential/token material is
// accepted or stored here.

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
)

// SchedTelemetryInput is one collected scheduler telemetry snapshot.
type SchedTelemetryInput struct {
	LeaseSourcesComplete  bool                        `json:"lease_sources_complete,omitempty"`
	LeaseLifecycle        []SchedLeaseLifecycle       `json:"lease_lifecycle,omitempty"`
	ReplenishObservations []SchedReplenishObservation `json:"replenish_observations,omitempty"`
}

// SchedLeaseLifecycle is one lease's alive/dead + censoring record.
type SchedLeaseLifecycle struct {
	LeaseID       string `json:"lease_id"`
	Kind          string `json:"kind"`
	Source        string `json:"source"`
	Backend       string `json:"backend,omitempty"`
	Role          string `json:"role,omitempty"`
	State         string `json:"state"`
	LifeState     string `json:"life_state"`
	BornAtMS      int64  `json:"born_at_ms"`
	DiedAtMS      int64  `json:"died_at_ms,omitempty"`
	DeathReason   string `json:"death_reason,omitempty"`
	Censored      bool   `json:"censored"`
	CensorReason  string `json:"censor_reason,omitempty"`
	Generation    int64  `json:"generation,omitempty"`
	FirstSeenAtMS int64  `json:"first_seen_at_ms,omitempty"`
	LastSeenAtMS  int64  `json:"last_seen_at_ms,omitempty"`
}

// SchedReplenishObservation is one drain/death -> replacement-ready sample.
// DurationMS is nil for right-censored (in-progress) rows.
type SchedReplenishObservation struct {
	ObservationKey     string `json:"observation_key"`
	Kind               string `json:"kind"`
	Source             string `json:"source"`
	LeaseID            string `json:"lease_id,omitempty"`
	TriggerKind        string `json:"trigger_kind"`
	TriggerAtMS        int64  `json:"trigger_at_ms"`
	ReadyAtMS          int64  `json:"ready_at_ms,omitempty"`
	DurationMS         *int64 `json:"duration_ms"`
	Status             string `json:"status"`
	CensorReason       string `json:"censor_reason,omitempty"`
	ReplacementLeaseID string `json:"replacement_lease_id,omitempty"`
	FirstSeenAtMS      int64  `json:"first_seen_at_ms,omitempty"`
	LastSeenAtMS       int64  `json:"last_seen_at_ms,omitempty"`
	UpdatedAtMS        int64  `json:"updated_at_ms,omitempty"`
}

// SchedTelemetrySync reports rows committed by one telemetry sync.
type SchedTelemetrySync struct {
	LeaseLifecycleRows int `json:"lease_lifecycle_rows"`
	ReplenishRows      int `json:"replenish_rows"`
}

// SchedTelemetryData is the read view for bridge db sched-telemetry.
type SchedTelemetryData struct {
	SchemaVersion         int                         `json:"schema_version"`
	LeaseLifecycle        []SchedLeaseLifecycle       `json:"lease_lifecycle"`
	ReplenishObservations []SchedReplenishObservation `json:"replenish_observations"`
}

type schedTelemetryBatch struct {
	input    SchedTelemetryInput
	complete bool
	keep     map[string]bool
}

func validSchedKind(kind string) bool {
	switch kind {
	case "colab", "kaggle", "modelscope", "leased", "resident":
		return true
	}
	return false
}

func validSchedSource(source string) bool {
	return validSources[source]
}

func (s *Store) prepareSchedTelemetry(in SchedTelemetryInput, observedAtMS int64) (schedTelemetryBatch, error) {
	if observedAtMS <= 0 {
		observedAtMS = s.nowMS()
	}
	out := SchedTelemetryInput{LeaseSourcesComplete: in.LeaseSourcesComplete}
	keep := make(map[string]bool, len(in.LeaseLifecycle))
	seenLease := make(map[string]bool, len(in.LeaseLifecycle))
	for _, r := range in.LeaseLifecycle {
		r.LeaseID = strings.TrimSpace(r.LeaseID)
		if r.LeaseID == "" || len(r.LeaseID) > 256 {
			return schedTelemetryBatch{}, fmt.Errorf("%w: scheduler lease_id must be 1..256 bytes", ErrInvalid)
		}
		if seenLease[r.LeaseID] {
			return schedTelemetryBatch{}, fmt.Errorf("%w: duplicate scheduler lease_id %q", ErrInvalid, r.LeaseID)
		}
		seenLease[r.LeaseID] = true
		keep[r.LeaseID] = true
		r.Kind = strings.TrimSpace(r.Kind)
		if r.Kind == "" {
			r.Kind = "leased"
		}
		if !validSchedKind(r.Kind) {
			return schedTelemetryBatch{}, fmt.Errorf("%w: scheduler lease kind %q", ErrInvalid, r.Kind)
		}
		r.Source = strings.TrimSpace(r.Source)
		if r.Source == "" {
			r.Source = SourceBridge
		}
		if !validSchedSource(r.Source) {
			return schedTelemetryBatch{}, fmt.Errorf("%w: scheduler lease source %q", ErrInvalid, r.Source)
		}
		r.Backend = strings.TrimSpace(r.Backend)
		r.Role = strings.TrimSpace(r.Role)
		r.State = strings.TrimSpace(r.State)
		if r.State == "" {
			r.State = "active"
		}
		if len(r.Backend) > 256 || len(r.Role) > 64 || len(r.State) > 64 {
			return schedTelemetryBatch{}, fmt.Errorf("%w: scheduler lease field too long", ErrInvalid)
		}
		if r.BornAtMS <= 0 {
			r.BornAtMS = observedAtMS
		}
		switch r.LifeState {
		case "alive":
			r.DiedAtMS = 0
			r.DeathReason = ""
			r.Censored = true
			r.CensorReason = strings.TrimSpace(r.CensorReason)
			if r.CensorReason == "" {
				r.CensorReason = "right_censored_alive_at_collect"
			}
		case "dead":
			if r.DiedAtMS <= 0 {
				r.DiedAtMS = observedAtMS
			}
			r.DeathReason = strings.TrimSpace(r.DeathReason)
			if r.DeathReason == "" {
				r.DeathReason = "unknown_death"
			}
			r.Censored = false
			r.CensorReason = ""
		default:
			return schedTelemetryBatch{}, fmt.Errorf("%w: scheduler lease life_state %q", ErrInvalid, r.LifeState)
		}
		if len(r.DeathReason) > 1024 || len(r.CensorReason) > 1024 {
			return schedTelemetryBatch{}, fmt.Errorf("%w: scheduler lease reason too long", ErrInvalid)
		}
		r.FirstSeenAtMS = observedAtMS
		r.LastSeenAtMS = observedAtMS
		out.LeaseLifecycle = append(out.LeaseLifecycle, r)
	}
	slices.SortFunc(out.LeaseLifecycle, func(a, b SchedLeaseLifecycle) int {
		return strings.Compare(a.LeaseID, b.LeaseID)
	})

	seenObs := make(map[string]bool, len(in.ReplenishObservations))
	for _, r := range in.ReplenishObservations {
		r.ObservationKey = strings.TrimSpace(r.ObservationKey)
		if r.ObservationKey == "" || len(r.ObservationKey) > 256 {
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish observation_key must be 1..256 bytes", ErrInvalid)
		}
		if seenObs[r.ObservationKey] {
			return schedTelemetryBatch{}, fmt.Errorf("%w: duplicate observation_key %q", ErrInvalid, r.ObservationKey)
		}
		seenObs[r.ObservationKey] = true
		r.Kind = strings.TrimSpace(r.Kind)
		if r.Kind == "" {
			r.Kind = "colab"
		}
		if !validSchedKind(r.Kind) {
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish kind %q", ErrInvalid, r.Kind)
		}
		r.Source = strings.TrimSpace(r.Source)
		if r.Source == "" {
			r.Source = SourceBridge
		}
		if !validSchedSource(r.Source) {
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish source %q", ErrInvalid, r.Source)
		}
		r.LeaseID = strings.TrimSpace(r.LeaseID)
		r.ReplacementLeaseID = strings.TrimSpace(r.ReplacementLeaseID)
		if len(r.LeaseID) > 256 || len(r.ReplacementLeaseID) > 256 {
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish lease id too long", ErrInvalid)
		}
		r.TriggerKind = strings.TrimSpace(r.TriggerKind)
		if r.TriggerKind != "drain" && r.TriggerKind != "death" {
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish trigger_kind %q", ErrInvalid, r.TriggerKind)
		}
		if r.TriggerAtMS <= 0 {
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish trigger_at_ms must be positive", ErrInvalid)
		}
		r.Status = strings.TrimSpace(r.Status)
		if r.Status == "" {
			if r.ReadyAtMS > 0 {
				r.Status = "completed"
			} else {
				r.Status = "in_progress"
			}
		}
		switch r.Status {
		case "completed":
			if r.ReadyAtMS <= 0 && r.DurationMS != nil && *r.DurationMS >= 0 {
				r.ReadyAtMS = r.TriggerAtMS + *r.DurationMS
			}
			if r.ReadyAtMS <= 0 || r.ReadyAtMS < r.TriggerAtMS {
				return schedTelemetryBatch{}, fmt.Errorf("%w: completed replenish needs ready_at_ms >= trigger_at_ms", ErrInvalid)
			}
			d := r.ReadyAtMS - r.TriggerAtMS
			r.DurationMS = &d
			r.CensorReason = ""
		case "in_progress", "censored":
			r.ReadyAtMS = 0
			r.DurationMS = nil
			r.CensorReason = strings.TrimSpace(r.CensorReason)
			if r.CensorReason == "" {
				r.CensorReason = "right_censored_in_progress"
			}
		default:
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish status %q", ErrInvalid, r.Status)
		}
		if len(r.CensorReason) > 1024 {
			return schedTelemetryBatch{}, fmt.Errorf("%w: replenish censor_reason too long", ErrInvalid)
		}
		r.FirstSeenAtMS = observedAtMS
		r.LastSeenAtMS = observedAtMS
		r.UpdatedAtMS = observedAtMS
		out.ReplenishObservations = append(out.ReplenishObservations, r)
	}
	slices.SortFunc(out.ReplenishObservations, func(a, b SchedReplenishObservation) int {
		return strings.Compare(a.ObservationKey, b.ObservationKey)
	})
	return schedTelemetryBatch{input: out, complete: in.LeaseSourcesComplete, keep: keep}, nil
}

func (s *Store) writeSchedTelemetryTx(ctx context.Context, tx *sql.Tx, b schedTelemetryBatch, observedAtMS int64) (SchedTelemetrySync, error) {
	if observedAtMS <= 0 {
		observedAtMS = s.nowMS()
	}
	var out SchedTelemetrySync
	for _, r := range b.input.LeaseLifecycle {
		censored := 0
		if r.Censored {
			censored = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sched_lease_lifecycle(lease_id,kind,source,backend,role,state,
				life_state,born_at_ms,first_seen_at_ms,last_seen_at_ms,died_at_ms,
				death_reason,censored,censor_reason,generation)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(lease_id) DO UPDATE SET kind=excluded.kind,source=excluded.source,
				backend=excluded.backend,role=excluded.role,state=excluded.state,
				life_state=excluded.life_state,born_at_ms=excluded.born_at_ms,
				last_seen_at_ms=excluded.last_seen_at_ms,died_at_ms=excluded.died_at_ms,
				death_reason=excluded.death_reason,censored=excluded.censored,
				censor_reason=excluded.censor_reason,generation=excluded.generation`,
			r.LeaseID, r.Kind, r.Source, r.Backend, r.Role, r.State,
			r.LifeState, r.BornAtMS, observedAtMS, observedAtMS, r.DiedAtMS,
			r.DeathReason, censored, r.CensorReason, r.Generation); err != nil {
			return SchedTelemetrySync{}, fmt.Errorf("bridgedb: upsert sched lease lifecycle %q: %w", r.LeaseID, err)
		}
		out.LeaseLifecycleRows++
	}
	if b.complete {
		rows, err := tx.QueryContext(ctx, `SELECT lease_id FROM sched_lease_lifecycle WHERE life_state='alive'`)
		if err != nil {
			return SchedTelemetrySync{}, fmt.Errorf("bridgedb: list alive sched leases: %w", err)
		}
		var disappeared []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return SchedTelemetrySync{}, err
			}
			if !b.keep[id] {
				disappeared = append(disappeared, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return SchedTelemetrySync{}, err
		}
		if err := rows.Close(); err != nil {
			return SchedTelemetrySync{}, err
		}
		for _, id := range disappeared {
			if _, err := tx.ExecContext(ctx, `
				UPDATE sched_lease_lifecycle SET life_state='dead', died_at_ms=?,
					death_reason='disappeared_from_source', censored=0, censor_reason='',
					state=CASE WHEN state IN ('active','draining','starting','requested')
						THEN 'stopped' ELSE state END
				WHERE lease_id=? AND life_state='alive'`, observedAtMS, id); err != nil {
				return SchedTelemetrySync{}, fmt.Errorf("bridgedb: censor missing sched lease %q: %w", id, err)
			}
		}
	}
	for _, r := range b.input.ReplenishObservations {
		var dur any
		if r.DurationMS != nil {
			dur = *r.DurationMS
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sched_replenish_observations(observation_key,kind,source,lease_id,
				trigger_kind,trigger_at_ms,ready_at_ms,duration_ms,status,censor_reason,
				replacement_lease_id,first_seen_at_ms,last_seen_at_ms,updated_at_ms)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(observation_key) DO UPDATE SET
				kind=excluded.kind,
				source=excluded.source,
				lease_id=CASE WHEN status='completed' THEN lease_id ELSE excluded.lease_id END,
				trigger_kind=CASE WHEN status='completed' THEN trigger_kind ELSE excluded.trigger_kind END,
				trigger_at_ms=CASE WHEN status='completed' THEN trigger_at_ms ELSE excluded.trigger_at_ms END,
				ready_at_ms=CASE WHEN status='completed' THEN ready_at_ms ELSE excluded.ready_at_ms END,
				duration_ms=CASE WHEN status='completed' THEN duration_ms ELSE excluded.duration_ms END,
				status=CASE WHEN status='completed' THEN status ELSE excluded.status END,
				censor_reason=CASE WHEN status='completed' THEN censor_reason ELSE excluded.censor_reason END,
				replacement_lease_id=CASE WHEN status='completed' THEN replacement_lease_id ELSE excluded.replacement_lease_id END,
				last_seen_at_ms=excluded.last_seen_at_ms,
				updated_at_ms=excluded.updated_at_ms`,
			r.ObservationKey, r.Kind, r.Source, r.LeaseID, r.TriggerKind,
			r.TriggerAtMS, r.ReadyAtMS, dur, r.Status, r.CensorReason,
			r.ReplacementLeaseID, observedAtMS, observedAtMS, observedAtMS); err != nil {
			return SchedTelemetrySync{}, fmt.Errorf("bridgedb: upsert sched replenish %q: %w", r.ObservationKey, err)
		}
		out.ReplenishRows++
	}
	return out, nil
}

// SyncSchedTelemetry commits one observation-only scheduler telemetry sample.
func (s *Store) SyncSchedTelemetry(ctx context.Context, in SchedTelemetryInput, observedAtMS int64) (SchedTelemetrySync, error) {
	if s.degraded != "" {
		return SchedTelemetrySync{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if observedAtMS <= 0 {
		observedAtMS = s.nowMS()
	}
	b, err := s.prepareSchedTelemetry(in, observedAtMS)
	if err != nil {
		return SchedTelemetrySync{}, err
	}
	var out SchedTelemetrySync
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = s.writeSchedTelemetryTx(ctx, tx, b, observedAtMS)
		return err
	})
	return out, err
}

// ReadSchedTelemetry returns current lifecycle and replenish rows.
func (s *Store) ReadSchedTelemetry(ctx context.Context) (SchedTelemetryData, error) {
	if s.degraded != "" {
		return SchedTelemetryData{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := SchedTelemetryData{
		LeaseLifecycle:        make([]SchedLeaseLifecycle, 0),
		ReplenishObservations: make([]SchedReplenishObservation, 0),
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&out.SchemaVersion); err != nil {
		return SchedTelemetryData{}, fmt.Errorf("bridgedb: scheduler telemetry schema version: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT lease_id,kind,source,backend,role,state,
		life_state,born_at_ms,died_at_ms,death_reason,censored,censor_reason,generation,
		first_seen_at_ms,last_seen_at_ms FROM sched_lease_lifecycle ORDER BY lease_id ASC`)
	if err != nil {
		return SchedTelemetryData{}, fmt.Errorf("bridgedb: list sched lease lifecycle: %w", err)
	}
	for rows.Next() {
		var r SchedLeaseLifecycle
		var censored int
		if err := rows.Scan(&r.LeaseID, &r.Kind, &r.Source, &r.Backend, &r.Role,
			&r.State, &r.LifeState, &r.BornAtMS, &r.DiedAtMS, &r.DeathReason,
			&censored, &r.CensorReason, &r.Generation, &r.FirstSeenAtMS, &r.LastSeenAtMS); err != nil {
			rows.Close()
			return SchedTelemetryData{}, err
		}
		r.Censored = censored != 0
		out.LeaseLifecycle = append(out.LeaseLifecycle, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return SchedTelemetryData{}, err
	}
	if err := rows.Close(); err != nil {
		return SchedTelemetryData{}, err
	}
	orows, err := s.db.QueryContext(ctx, `SELECT observation_key,kind,source,lease_id,
		trigger_kind,trigger_at_ms,ready_at_ms,duration_ms,status,censor_reason,
		replacement_lease_id,first_seen_at_ms,last_seen_at_ms,updated_at_ms
		FROM sched_replenish_observations ORDER BY observation_key ASC`)
	if err != nil {
		return SchedTelemetryData{}, fmt.Errorf("bridgedb: list sched replenish observations: %w", err)
	}
	defer orows.Close()
	for orows.Next() {
		var r SchedReplenishObservation
		var dur sql.NullInt64
		if err := orows.Scan(&r.ObservationKey, &r.Kind, &r.Source, &r.LeaseID,
			&r.TriggerKind, &r.TriggerAtMS, &r.ReadyAtMS, &dur, &r.Status,
			&r.CensorReason, &r.ReplacementLeaseID, &r.FirstSeenAtMS,
			&r.LastSeenAtMS, &r.UpdatedAtMS); err != nil {
			return SchedTelemetryData{}, err
		}
		if dur.Valid {
			d := dur.Int64
			r.DurationMS = &d
		}
		out.ReplenishObservations = append(out.ReplenishObservations, r)
	}
	if err := orows.Err(); err != nil {
		return SchedTelemetryData{}, err
	}
	return out, nil
}
