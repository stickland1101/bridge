// Package lanelledger implements the realtime lane ledger on top of the
// unified bridge DB. It records dispatch/lifecycle state, derives transcript
// heartbeats without depending on the keeper, ingests lane-inbox events,
// settles completed lanes from transcript + branch/marker evidence, and
// evaluates settled lanes (delivery/efficiency/quality/failure class).
package lanelledger

import (
	"strings"
	"time"
)

// Canonical ledger states.
const (
	StateQueued      = "queued"
	StateDispatching = "dispatching"
	StateRunning     = "running"
	StateStalled     = "stalled"
	StateBlocked     = "blocked"
	StateSettled     = "settled"
	StateMerged      = "merged"
	StateDeployed    = "deployed"
	StateAbandoned   = "abandoned"
)

var stateLabels = map[string]string{
	StateQueued:      "排队中",
	StateDispatching: "派发中",
	StateRunning:     "运行中",
	StateStalled:     "停滞",
	StateBlocked:     "阻塞",
	StateSettled:     "已结算",
	StateMerged:      "已合入",
	StateDeployed:    "已部署回测",
	StateAbandoned:   "废弃",
}

var stateAliases = map[string]string{
	"排队": StateQueued, "排队中": StateQueued, "queued": StateQueued,
	"派发": StateDispatching, "派发中": StateDispatching, "dispatching": StateDispatching,
	"运行": StateRunning, "运行中": StateRunning, "running": StateRunning, "active": StateRunning,
	"停长": StateStalled, "停滞": StateStalled, "stalled": StateStalled, "hung": StateStalled,
	"阻塞": StateBlocked, "blocked": StateBlocked,
	"已结算": StateSettled, "结算": StateSettled, "settled": StateSettled, "completed": StateSettled,
	"已合入": StateMerged, "合入": StateMerged, "merged": StateMerged,
	"已部署": StateDeployed, "已部署回测": StateDeployed, "部署回测": StateDeployed, "deployed": StateDeployed, "backtested": StateDeployed,
	"废弃": StateAbandoned, "abandoned": StateAbandoned, "cancelled": StateAbandoned, "failed": StateAbandoned,
}

// CanonicalState maps Chinese/alias state spellings to a canonical ledger state.
func CanonicalState(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if v, ok := stateAliases[s]; ok {
		return v
	}
	return s
}

// StateLabel returns the Chinese display label.
func StateLabel(s string) string {
	if v, ok := stateLabels[CanonicalState(s)]; ok {
		return v
	}
	return s
}

var transitions = map[string]map[string]bool{
	StateQueued:      {StateDispatching: true, StateRunning: true, StateSettled: true, StateBlocked: true, StateAbandoned: true},
	StateDispatching: {StateRunning: true, StateStalled: true, StateBlocked: true, StateSettled: true, StateAbandoned: true},
	StateRunning:     {StateStalled: true, StateBlocked: true, StateSettled: true, StateAbandoned: true},
	StateStalled:     {StateRunning: true, StateBlocked: true, StateSettled: true, StateAbandoned: true},
	StateBlocked:     {StateRunning: true, StateSettled: true, StateMerged: true, StateDeployed: true, StateAbandoned: true},
	StateSettled:     {StateMerged: true, StateDeployed: true, StateAbandoned: true},
	StateMerged:      {StateDeployed: true},
	StateDeployed:    {},
	StateAbandoned:   {},
	// Legacy rows from schema v1-v4.
	"active":    {StateDispatching: true, StateRunning: true, StateStalled: true, StateBlocked: true, StateSettled: true, StateAbandoned: true},
	"draining":  {StateSettled: true, StateAbandoned: true},
	"completed": {StateSettled: true, StateMerged: true, StateDeployed: true},
	"failed":    {StateBlocked: true, StateAbandoned: true},
	"cancelled": {StateAbandoned: true},
	"unknown":   {StateRunning: true, StateStalled: true, StateBlocked: true, StateAbandoned: true},
}

// CanTransition reports whether from -> to is allowed. Same-state is a no-op.
func CanTransition(from, to string) bool {
	from, to = CanonicalState(from), CanonicalState(to)
	if from == to {
		return true
	}
	if m, ok := transitions[from]; ok && m[to] {
		return true
	}
	return false
}

// Lane is one ledger row. Legacy columns (external_id/source/metadata) are
// preserved; the remaining columns are additive ledger fields.
type Lane struct {
	LaneID          string         `json:"lane_id"`
	State           string         `json:"state"`
	StateLabel      string         `json:"state_label,omitempty"`
	ExternalID      string         `json:"external_id,omitempty"`
	Source          string         `json:"source,omitempty"`
	Branch          string         `json:"branch,omitempty"`
	Marker          string         `json:"marker,omitempty"`
	Repo            string         `json:"repo,omitempty"`
	Folder          string         `json:"folder,omitempty"`
	Model           string         `json:"model,omitempty"`
	TaskClass       string         `json:"task_class,omitempty"`
	TicketID        string         `json:"ticket_id,omitempty"`
	DispatchID      string         `json:"dispatch_id,omitempty"`
	SessionID       string         `json:"session_id,omitempty"`
	TranscriptPath  string         `json:"transcript_path,omitempty"`
	CreatedAt       int64          `json:"created_at"`
	UpdatedAt       int64          `json:"updated_at"`
	QueuedAt        int64          `json:"queued_at,omitempty"`
	DispatchedAt    int64          `json:"dispatched_at,omitempty"`
	FinishedAt      int64          `json:"finished_at,omitempty"`
	SettledAt       int64          `json:"settled_at,omitempty"`
	EvaluatedAt     int64          `json:"evaluated_at,omitempty"`
	LeaseExpiresAt  int64          `json:"lease_expires_at,omitempty"`
	HeartbeatBytes  int64          `json:"heartbeat_bytes"`
	HeartbeatMtime  int64          `json:"heartbeat_mtime"`
	HeartbeatAt     int64          `json:"heartbeat_at,omitempty"`
	HeartbeatLive   bool           `json:"heartbeat_live"`
	LastProgressAt  int64          `json:"last_progress_at,omitempty"`
	ContextPeak     int            `json:"context_peak"`
	CheckpointCount int            `json:"checkpoint_count"`
	Head            string         `json:"head,omitempty"`
	FailureClass    string         `json:"failure_class,omitempty"`
	LastError       string         `json:"last_error,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	Evidence        map[string]any `json:"evidence,omitempty"`
}

// RegisterInput registers or enriches a lane. Empty fields never clobber
// existing values; timestamps never move backwards.
type RegisterInput struct {
	LaneID          string
	State           string
	ExternalID      string
	Source          string
	Branch          string
	Marker          string
	Repo            string
	Folder          string
	Model           string
	TaskClass       string
	TicketID        string
	DispatchID      string
	SessionID       string
	TranscriptPath  string
	Head            string
	FailureClass    string
	LastError       string
	ContextPeak     int
	CheckpointCount int
	QueuedAt        int64
	DispatchedAt    int64
	FinishedAt      int64
	SettledAt       int64
	LeaseExpiresAt  int64
	Metadata        map[string]any
	Evidence        map[string]any
	CreatedAt       int64
	UpdatedAt       int64
}

// QueueEntry is the ledger-facing subset of a lane-queue ticket. Keeping this
// local avoids coupling the ledger package to lanequeue internals.
type QueueEntry struct {
	TicketID       string
	DispatchID     string
	LaneID         string
	AgentType      string
	TaskClass      string
	Model          string
	Title          string
	PromptRef      string
	Priority       int
	WorkingDir     string
	State          string
	Backend        string
	ExternalID     string
	LastError      string
	EnqueuedAt     int64
	GrantedAt      int64
	DispatchedAt   int64
	FinishedAt     int64
	LeaseExpiresAt int64
	UpdatedAt      int64
}

// LaneFilter filters List.
type LaneFilter struct {
	State     string
	Model     string
	TaskClass string
	Limit     int
}

// SyncResult summarizes one queue mirror pass.
type SyncResult struct {
	Scanned   int `json:"scanned"`
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Errors    int `json:"errors,omitempty"`
}

// Text / JSON types for API and CLI.

// DeliveryEval scores delivery evidence.
type DeliveryEval struct {
	Score          int      `json:"score"`
	MaxScore       int      `json:"max_score"`
	BranchPresent  bool     `json:"branch_present"`
	MarkerPresent  bool     `json:"marker_present"`
	MarkerVerified bool     `json:"marker_verified"`
	HeadPresent    bool     `json:"head_present"`
	TestsPresent   bool     `json:"tests_present"`
	TestEvidence   []string `json:"test_evidence,omitempty"`
}

// EfficiencyEval scores duration/transcript size/context/checkpoints.
type EfficiencyEval struct {
	Score           int     `json:"score"`
	MaxScore        int     `json:"max_score"`
	DurationMS      int64   `json:"duration_ms"`
	TranscriptBytes int64   `json:"transcript_bytes"`
	TranscriptMB    float64 `json:"transcript_mb"`
	ContextPeak     int     `json:"context_peak"`
	CheckpointCount int     `json:"checkpoint_count"`
}

// QualityEval records quality signals.
type QualityEval struct {
	Score        int    `json:"score"`
	MaxScore     int    `json:"max_score"`
	Healthy      bool   `json:"healthy"`
	TestsPassed  bool   `json:"tests_passed"`
	BacktestOK   bool   `json:"backtest_ok"`
	Regression   bool   `json:"regression"`
	Superseded   bool   `json:"superseded"`
	FailureClass string `json:"failure_class"`
}

// SettleEvidence records why a lane settled.
type SettleEvidence struct {
	TranscriptPath   string `json:"transcript_path,omitempty"`
	TranscriptExists bool   `json:"transcript_exists"`
	LastKind         string `json:"last_kind,omitempty"`
	LastStop         string `json:"last_stop,omitempty"`
	TurnEnd          bool   `json:"turn_end"`
	UsageOnly        bool   `json:"usage_only"`
	MarkerChecked    bool   `json:"marker_checked"`
	MarkerVerified   bool   `json:"marker_verified"`
	HeadVerified     bool   `json:"head_verified"`
	RemoteVerified   bool   `json:"remote_verified"`
	RemoteHead       string `json:"remote_head,omitempty"`
	BranchPushed     bool   `json:"branch_pushed"`
	BranchPushKnown  bool   `json:"branch_push_known"`
	InboxDone        bool   `json:"inbox_done"`
	InboxBlocked     bool   `json:"inbox_blocked"`
	InboxMarker      string `json:"inbox_marker,omitempty"`
	InboxCommit      string `json:"inbox_commit,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// Evaluation is the automatic assessment for one settled lane.
type Evaluation struct {
	LaneID          string         `json:"lane_id"`
	Branch          string         `json:"branch,omitempty"`
	Marker          string         `json:"marker,omitempty"`
	Head            string         `json:"head,omitempty"`
	Model           string         `json:"model,omitempty"`
	TaskClass       string         `json:"task_class,omitempty"`
	Verdict         string         `json:"verdict"`
	Score           int            `json:"score"`
	DurationMS      int64          `json:"duration_ms"`
	TranscriptBytes int64          `json:"transcript_bytes"`
	TranscriptMB    float64        `json:"transcript_mb"`
	ContextPeak     int            `json:"context_peak"`
	CheckpointCount int            `json:"checkpoint_count"`
	TestEvidence    []string       `json:"test_evidence,omitempty"`
	Delivery        DeliveryEval   `json:"delivery"`
	Efficiency      EfficiencyEval `json:"efficiency"`
	Quality         QualityEval    `json:"quality"`
	FailureClass    string         `json:"failure_class"`
	FailureDetail   string         `json:"failure_detail,omitempty"`
	Conclusion      string         `json:"conclusion"`
	SettleEvidence  SettleEvidence `json:"settle_evidence"`
	EvaluatedAt     int64          `json:"evaluated_at"`
	UpdatedAt       int64          `json:"updated_at"`
}

// AggregateRow is one model/task_class rollup.
type AggregateRow struct {
	Group           string         `json:"group"`
	Model           string         `json:"model,omitempty"`
	TaskClass       string         `json:"task_class,omitempty"`
	Count           int            `json:"count"`
	Pass            int            `json:"pass"`
	Warn            int            `json:"warn"`
	Fail            int            `json:"fail"`
	AvgScore        float64        `json:"avg_score"`
	AvgDurationMS   float64        `json:"avg_duration_ms"`
	AvgTranscriptMB float64        `json:"avg_transcript_mb"`
	AvgContextPeak  float64        `json:"avg_context_peak"`
	FailureClasses  map[string]int `json:"failure_classes,omitempty"`
}

// DispositionLatency summarizes how long interrupted lanes waited for a
// persisted stopped-SLA disposition. Non-stopped interruption classes have no
// disposition timestamp and contribute a zero latency to the count.
type DispositionLatency struct {
	Count int   `json:"count"`
	P50   int64 `json:"p50"`
	P95   int64 `json:"p95"`
	Max   int64 `json:"max"`
}

// InterruptReconciliation is the dash read-model section derived from the same
// reconciled lane evidence as lane-ledger reconcile-lanes.
type InterruptReconciliation struct {
	Candidates           int                `json:"candidates"`
	Live                 int                `json:"live"`
	Interrupted          int                `json:"interrupted"`
	InterruptRate        float64            `json:"interrupt_rate"`
	DispositionLatencyMS DispositionLatency `json:"disposition_latency_ms"`
	Reconciled           bool               `json:"reconciled"`
}

// Snapshot is the keeper/API/dash read model.
type Snapshot struct {
	GeneratedAt             int64                   `json:"generated_at"`
	Path                    string                  `json:"path,omitempty"`
	Lanes                   []Lane                  `json:"lanes"`
	Evaluations             []Evaluation            `json:"evaluations"`
	ByModel                 []AggregateRow          `json:"by_model"`
	ByTaskClass             []AggregateRow          `json:"by_task_class"`
	Counts                  map[string]int          `json:"counts"`
	InterruptReconciliation InterruptReconciliation `json:"interrupt_reconciliation"`
	SpawnCanary             SpawnCanary             `json:"spawn_canary"`
	Empty                   bool                    `json:"empty,omitempty"`
}

// DefaultStallAfter is the quiet period after which a running lane is marked
// stalled when its transcript bytes stop growing.
const DefaultStallAfter = 10 * time.Minute

// normalizeFailureClass keeps failure classes within the agreed vocabulary.
func normalizeFailureClass(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, " ", "_")
	switch s {
	case "", "none", "ok", "success":
		return ""
	case "task_too_large", "toobig", "too_large", "工具过大", "任务过大":
		return "task_too_large"
	case "model", "模型":
		return "model"
	case "transport", "通路", "network", "relay":
		return "transport"
	case "lease", "租约":
		return "lease"
	case "env", "environment", "环境":
		return "env"
	case "blocked":
		return "blocked"
	default:
		return s
	}
}
