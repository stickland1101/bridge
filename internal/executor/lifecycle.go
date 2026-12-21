package executor

// 生命周期状态/日志 schema（与 dash UI lane 的契约对齐面）：
//
//	状态 {provider,kind,updated_at,backends:[{name,state,health_ok,load,
//	mem_pct,sessions:{active,max},lease:{role,remaining_s,expires_at}|null,
//	balance:{amount,currency,runway_h}|null,region,size,instance_id}],
//	events:[{ts,event,backend,detail}]}
//	日志 {ts,level,provider,backend,kind,event,session_id?,msg}
//
// event 取值：onboard|register|health|drain|migrate|offboard|error|info。
// relay（internal/relay）与 sched（internal/sched）按同形字段发结构化
// 生命周期行（各自包内同形类型），dash 只按字段名解析，不依赖具体文案。
//
// 约定：
//   - lease：resident 恒 null（无租约）；leased 由调用方填租约视图时非 null；
//   - balance：当前无厂商余额数据源，恒 null（待 provider 余额源接入）；
//   - state 是生命周期状态（planned/onboarded/registered/draining/
//     deregistered），与 health_ok（探活布尔）正交；
//   - ts/updated_at 均为 Unix 秒 int64（与 dash 消费端 ProviderStatus/
//     ProviderEvent 的 int64、logparse 的 int ts 示例、colab-lab publish
//     的 int 秒一致；旧 RFC3339 string 会使 typed int64 消费端整体
//     unmarshal 失败而整份状态被跳过，故统一为 int 秒）。

import (
	"encoding/json"
	"strings"
	"time"
)

// 生命周期事件取值。
const (
	EventOnboard  = "onboard"
	EventRegister = "register"
	EventHealth   = "health"
	EventDrain    = "drain"
	EventMigrate  = "migrate"
	EventOffboard = "offboard"
	EventError    = "error"
	EventInfo     = "info"
)

// ValidLifecycleEvent 报告事件名是否在契约枚举内。
func ValidLifecycleEvent(event string) bool {
	switch event {
	case EventOnboard, EventRegister, EventHealth, EventDrain, EventMigrate, EventOffboard, EventError, EventInfo:
		return true
	}
	return false
}

// StatusSnapshot 是状态 schema 的顶层。
type StatusSnapshot struct {
	Provider  string          `json:"provider"`
	Kind      string          `json:"kind"`
	UpdatedAt int64           `json:"updated_at"`
	Backends  []BackendStatus `json:"backends"`
	Events    []StatusEvent   `json:"events,omitempty"`
}

// BackendStatus 是状态 schema 中一个后端的视图。
// Lease/Balance 无数据时为 null（不加 omitempty，保证键存在）。
type BackendStatus struct {
	Name       string         `json:"name"`
	State      string         `json:"state"`
	HealthOK   bool           `json:"health_ok"`
	Load       float64        `json:"load"`
	MemPct     float64        `json:"mem_pct"`
	Sessions   SessionStatus  `json:"sessions"`
	Lease      *LeaseStatus   `json:"lease"`
	Balance    *BalanceStatus `json:"balance"`
	Region     string         `json:"region"`
	Size       string         `json:"size"`
	InstanceID string         `json:"instance_id"`
}

// SessionStatus 是 sessions:{active,max}。
type SessionStatus struct {
	Active int64 `json:"active"`
	Max    int   `json:"max"`
}

// LeaseStatus 是 lease:{role,remaining_s,expires_at}（仅 leased）。
type LeaseStatus struct {
	Role       string `json:"role"`
	RemainingS int64  `json:"remaining_s"`
	ExpiresAt  int64  `json:"expires_at"`
}

// BalanceStatus 是 balance:{amount,currency,runway_h}（当前无数据源，恒 null）。
type BalanceStatus struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	RunwayH  float64 `json:"runway_h"`
}

// StatusEvent 是 events[] 的一条（ts 为 Unix 秒 int64）。
type StatusEvent struct {
	TS      int64  `json:"ts"`
	Event   string `json:"event"`
	Backend string `json:"backend"`
	Detail  string `json:"detail"`
}

// LifecycleLog 是日志 schema 的一行（onboard/offboard 输出与执行日志共用）。
// TS 为 Unix 秒 int64，与 relay/sched 同形类型一致。
type LifecycleLog struct {
	TS        int64  `json:"ts"`
	Level     string `json:"level"`
	Provider  string `json:"provider"`
	Backend   string `json:"backend"`
	Kind      string `json:"kind"`
	Event     string `json:"event"`
	SessionID string `json:"session_id,omitempty"`
	Msg       string `json:"msg"`
}

// LogLine 把一行日志 marshal 成单行 JSON（给日志通道逐行输出）。
func (l LifecycleLog) LogLine() string {
	raw, err := json.Marshal(l)
	if err != nil {
		return ""
	}
	return string(raw)
}

// NewLifecycleLog 按 schema 造一行日志（ts 由调用方时刻决定，保证计划可测）。
func (p Policy) NewLifecycleLog(ts time.Time, level, event, msg string) LifecycleLog {
	return LifecycleLog{
		TS: ts.Unix(), Level: level, Provider: p.Provider, Backend: p.Name,
		Kind: p.RuntimeCategory(), Event: event, Msg: msg,
	}
}

// NewStatusEvent 同上，造状态 events[] 的一条。
func (p Policy) NewStatusEvent(ts time.Time, event, detail string) StatusEvent {
	return StatusEvent{TS: ts.Unix(), Event: event, Backend: p.Name, Detail: detail}
}

// HealthView 是填状态快照所需的健康/租约视图（调用方从探活结果投影，
// 避免 executor 包依赖 client.Health 的字段细节）。
type HealthView struct {
	OK             bool
	Load1          float64
	MemTotalMB     int64
	MemAvailMB     int64
	Sessions       int64
	MaxSessions    int
	HasLease       bool
	LeaseRole      string
	LeaseRemainS   int64
	LeaseExpiresAt int64
}

// StatusSnapshotFor 按 schema 造本策略的状态快照：
//   - health 为 nil 时 health_ok=false、load/mem_pct=0、sessions 用策略声明；
//   - resident 的 Lease 恒 null，leased 仅在 health.HasLease 时填 Lease；
//   - Balance 当前恒 null（无厂商余额数据源）。
func (p Policy) StatusSnapshotFor(state string, health *HealthView, updatedAt time.Time, events []StatusEvent) StatusSnapshot {
	bs := BackendStatus{
		Name: p.Name, State: state,
		Region: p.Region, Size: p.Size,
		InstanceID: p.effectiveInstanceID(),
		Sessions:   SessionStatus{Max: p.Sessions.Max},
	}
	if bs.Sessions.Max == 0 {
		bs.Sessions.Max = p.MaxConcurrent
	}
	if health != nil {
		bs.HealthOK = health.OK
		bs.Load = health.Load1
		if health.MemTotalMB > 0 {
			used := health.MemTotalMB - health.MemAvailMB
			if used < 0 {
				used = 0
			}
			bs.MemPct = float64(used) * 100 / float64(health.MemTotalMB)
		}
		bs.Sessions.Active = health.Sessions
		if health.MaxSessions > 0 {
			bs.Sessions.Max = health.MaxSessions
		}
		if p.IsLeasedRuntime() && health.HasLease {
			bs.Lease = &LeaseStatus{Role: health.LeaseRole, RemainingS: health.LeaseRemainS, ExpiresAt: health.LeaseExpiresAt}
		}
	}
	if events == nil {
		events = []StatusEvent{}
	}
	return StatusSnapshot{
		Provider: p.Provider, Kind: p.RuntimeCategory(), UpdatedAt: updatedAt.Unix(),
		Backends: []BackendStatus{bs}, Events: events,
	}
}

func (p Policy) effectiveInstanceID() string {
	if p.Onboard.InstanceID != "" {
		return p.Onboard.InstanceID
	}
	return strings.TrimSpace(p.InstanceID)
}
