// Package dynconc is the dynamic-concurrency shadow controller for lane
// dispatch.
//
// It brings supply, demand, in-flight work and control-plane pressure into one
// observation, then computes a desired concurrency with AIMD (fast decrease,
// slow increase) and a circuit breaker. In shadow mode the decision is only
// recorded: it never dispatches a lane, never kills a lane, and never changes
// the queue's enforced slot limit. A human/operator decides whether to apply a
// target above an explicitly configured measured hard limit.
//
// Missing data is never zero. Every number carries Known plus a Source and an
// observation time; stale or absent sources become UNKNOWN and cannot justify
// raising concurrency.
package dynconc

import "github.com/stickland1101/bridge/internal/execmodel"

// Source labels. They are deliberately short so they fit a reason code.
const (
	SourceHeartbeat = "heartbeat"
	SourceTelemetry = "telemetry"
	SourceRelay     = "relay"
	SourceSessions  = "sessions"
	SourceQueue     = "queue"
	SourceLanes     = "lanes"
	SourcePlan      = "plan"
	SourceLedger    = "ledger"
	SourceKeeper    = "keeper"
	SourceEvents    = "events"
	SourceProc      = "proc"
	SourceUnknown   = string(execmodel.SourceUnknown)
)

// Executor states come from the shared heartbeat model (execmodel); dynconc
// does not define a second state vocabulary. An executor without a fresh frame
// is UNKNOWN, never HEALTHY by default.
const (
	ExecutorHealthy = string(execmodel.StateHealthy)
	ExecutorSuspect = string(execmodel.StateSuspect)
	ExecutorDead    = string(execmodel.StateDead)
	ExecutorUnknown = string(execmodel.StateUnknown)
)

// Metric status values.
const (
	StatusOK      = "ok"
	StatusPartial = "partial"
	StatusStale   = "stale"
	StatusUnknown = "unknown"
)

// Freshness is the common provenance of one measurement.
type Freshness struct {
	Source       string `json:"source"`
	ObservedAtMS int64  `json:"observed_at_ms,omitempty"`
	AgeS         *int64 `json:"age_s,omitempty"`
	Fresh        bool   `json:"fresh"`
	Stale        bool   `json:"stale,omitempty"`
	Detail       string `json:"detail,omitempty"`
}

// ExecutorSupply is a metric projection, not a second executor model: it only
// decodes fields already produced by the heartbeat state machine (execmodel /
// executor_heartbeat_state), executor telemetry, or relay sessions. Pointer
// fields are nil when the source did not measure them; a stale frame keeps
// last-known numbers but clears Fresh so the controller cannot use them as
// headroom.
type ExecutorSupply struct {
	Name             string   `json:"name"`
	Source           string   `json:"source"` // resident|colab|kaggle|modelscope|leased|unknown
	State            string   `json:"state"`  // HEALTHY|SUSPECT|DEAD|UNKNOWN
	LeaseKind        string   `json:"lease_kind,omitempty"`
	LeaseID          string   `json:"lease_id,omitempty"`
	LeaseStatus      string   `json:"lease_status,omitempty"`
	LeaseExpiresAtMS *int64   `json:"lease_expires_at_ms,omitempty"`
	LeaseRemainingS  *int64   `json:"lease_remaining_s,omitempty"`
	Stable           bool     `json:"stable"`
	Connected        bool     `json:"connected"`
	CPUCores         *int     `json:"cpu_cores,omitempty"`
	MemTotalMB       *int64   `json:"mem_total_mb,omitempty"`
	MemAvailMB       *int64   `json:"mem_avail_mb,omitempty"`
	Load1            *float64 `json:"load1,omitempty"`
	Running          *int64   `json:"running,omitempty"`
	Freshness        `json:"freshness"`
	UnknownReason    string `json:"unknown_reason,omitempty"`
}

// SupplyMetrics aggregates the executor supply table.
type SupplyMetrics struct {
	Status           string           `json:"status"`
	Known            bool             `json:"known"`
	HeadroomKnown    bool             `json:"headroom_known"`
	Executors        []ExecutorSupply `json:"executors"`
	TotalCPUCores    *int             `json:"total_cpu_cores,omitempty"`
	TotalMemTotalMB  *int64           `json:"total_mem_total_mb,omitempty"`
	TotalMemAvailMB  *int64           `json:"total_mem_avail_mb,omitempty"`
	AvgLoad1         *float64         `json:"avg_load1,omitempty"`
	Running          *int64           `json:"running,omitempty"`
	ResidentCount    int              `json:"resident_count"`
	LeasedCount      int              `json:"leased_count"`
	HealthyCount     int              `json:"healthy_count"`
	UnknownCount     int              `json:"unknown_count"`
	EarliestLeaseEnd *int64           `json:"earliest_lease_end_ms,omitempty"`
	ObservedAtMS     int64            `json:"observed_at_ms,omitempty"`
	MissingSources   []string         `json:"missing_sources,omitempty"`
}

// DemandSource is one ready-depth candidate. Empty queue databases are not
// trusted as zero during the shadow transition; they are marked Available but
// not Fresh/Authoritative and fall through to the next source.
type DemandSource struct {
	Name          string         `json:"name"`
	Available     bool           `json:"available"`
	Fresh         bool           `json:"fresh"`
	Authoritative bool           `json:"authoritative"`
	Ready         int            `json:"ready"`
	P0            int            `json:"p0"`
	PriorityMax   int            `json:"priority_max"`
	WeightedReady float64        `json:"weighted_ready"`
	WeightSources map[string]int `json:"weight_sources,omitempty"`
	HeadWaitS     *float64       `json:"head_wait_s,omitempty"`
	P95WaitS      *float64       `json:"p95_wait_s,omitempty"`
	ObservedAtMS  int64          `json:"observed_at_ms,omitempty"`
	AgeS          *int64         `json:"age_s,omitempty"`
	Detail        string         `json:"detail,omitempty"`
}

// DemandMetrics is the ready-depth / priority / weight / wait view.
type DemandMetrics struct {
	Status         string         `json:"status"`
	Known          bool           `json:"known"`
	Ready          *int           `json:"ready,omitempty"`
	P0             *int           `json:"p0,omitempty"`
	PriorityMax    *int           `json:"priority_max,omitempty"`
	WeightedReady  *float64       `json:"weighted_ready,omitempty"`
	HeadWaitS      *float64       `json:"head_wait_s,omitempty"`
	P95WaitS       *float64       `json:"p95_wait_s,omitempty"`
	Source         string         `json:"source"`
	Transition     string         `json:"transition"`
	Sources        []DemandSource `json:"sources"`
	MissingSources []string       `json:"missing_sources,omitempty"`
	WeightSources  map[string]int `json:"weight_sources,omitempty"`
	ObservedAtMS   int64          `json:"observed_at_ms,omitempty"`
}

// InflightMetrics is strictly-live work plus spawn/long-stop/model-channel
// health. A nil rate means the denominator was zero or the source was absent.
type InflightMetrics struct {
	Status           string         `json:"status"`
	Known            bool           `json:"known"`
	Live             *int           `json:"live,omitempty"`
	LongStopped      *int           `json:"long_stopped,omitempty"`
	LongStopRate     *float64       `json:"long_stop_rate,omitempty"`
	SpawnAttempts    *int           `json:"spawn_attempts,omitempty"`
	SpawnSuccessRate *float64       `json:"spawn_success_rate,omitempty"`
	SpawnLatencyMS   *float64       `json:"spawn_latency_ms,omitempty"`
	ModelInflight    map[string]int `json:"model_inflight,omitempty"`
	Model429         *int           `json:"model_429,omitempty"`
	Source           string         `json:"source"`
	ObservedAtMS     int64          `json:"observed_at_ms,omitempty"`
	MissingSources   []string       `json:"missing_sources,omitempty"`
}

// ControlMetrics is the control-plane pressure group.
type ControlMetrics struct {
	Status         string   `json:"status"`
	MemAvailableMB *int64   `json:"mem_available_mb,omitempty"`
	DFFreeBytes    *int64   `json:"df_free_bytes,omitempty"`
	Load1          *float64 `json:"load1,omitempty"`
	Source         string   `json:"source"`
	ObservedAtMS   int64    `json:"observed_at_ms,omitempty"`
}

// Signals are explicit alarm edges separate from resource levels.
type Signals struct {
	OOM        bool   `json:"oom"`
	OOMSource  string `json:"oom_source,omitempty"`
	RelayEmpty bool   `json:"relay_empty"`
}

// Observation is one tick's four metric groups plus signals.
type Observation struct {
	AtMS     int64           `json:"at_ms"`
	Supply   SupplyMetrics   `json:"supply"`
	Demand   DemandMetrics   `json:"demand"`
	Inflight InflightMetrics `json:"inflight"`
	Control  ControlMetrics  `json:"control"`
	Signals  Signals         `json:"signals"`
}

// BreakerState is the persisted circuit breaker.
type BreakerState struct {
	State   string `json:"state"` // closed|open|half_open
	Level   int    `json:"level"`
	UntilMS int64  `json:"until_ms,omitempty"`
}

// ModelSuggestion is advice only: the controller never dispatches a model.
type ModelSuggestion struct {
	Channel  string `json:"channel"`
	Limit    int    `json:"limit"`
	Inflight int    `json:"inflight"`
	Free     int    `json:"free"`
	Action   string `json:"action"` // accept|hold|overflow_to_fill
	Reason   string `json:"reason,omitempty"`
}

// Decision is one recorded tick. Desired is the raw metric result; Clamped is
// after the configured measured hard limits only (0 caps = unlimited). Both
// are recorded so the two can be reconciled. Shadow mode leaves the enforced
// target untouched.
type Decision struct {
	TickID         string            `json:"tick_id"`
	AtMS           int64             `json:"at_ms"`
	Mode           string            `json:"mode"`
	OldTarget      int               `json:"old_target"`
	Desired        int               `json:"desired"`
	Clamped        int               `json:"clamped"`
	Applied        bool              `json:"applied"`
	Action         string            `json:"action"`
	ReasonCodes    []string          `json:"reason_codes"`
	Breaker        BreakerState      `json:"breaker"`
	InputSummary   string            `json:"input_summary"`
	LaneSlots      int               `json:"lane_slots"`
	BacktestSlots  int               `json:"backtest_slots"`
	CanaryReserved int               `json:"canary_reserved"`
	ModelPlan      []ModelSuggestion `json:"model_plan,omitempty"`
	NeedsUserOrder bool              `json:"needs_user_order,omitempty"`
	DispatchHold   bool              `json:"dispatch_hold,omitempty"`
	PolicyRevision int               `json:"policy_revision,omitempty"`
}

// State is the controller's cross-tick memory.
type State struct {
	Target       int          `json:"target"`
	Breaker      BreakerState `json:"breaker"`
	LastSpawnOK  *float64     `json:"last_spawn_success,omitempty"`
	LastLongStop *float64     `json:"last_long_stop,omitempty"`
	Last429      *int         `json:"last_429,omitempty"`
	UpdatedAtMS  int64        `json:"updated_at_ms"`
}
