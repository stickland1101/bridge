// Package session 实现会话生命周期的纯逻辑：状态机、断线重放缓冲、
// full-jitter 退避与会话注册表。刻意与网络/进程解耦，便于完整单测。
//
// 设计依据见 docs/session-lifecycle-design.md §3/§6/§7/§8。
package session

import "fmt"

// State 是会话生命周期状态。
type State string

const (
	StateNew       State = "NEW"       // 新建，尚未获得槽位
	StateActive    State = "ACTIVE"    // 有 client 附件、进程在跑
	StateSuspended State = "SUSPENDED" // client 断开，进程保活等待重连（R1）
	StateQueued    State = "QUEUED"    // 超容量挂起排队
	StateFallback  State = "FALLBACK"  // 宽限期未连通，转本地会话
	StateDestroyed State = "DESTROYED" // 终态：正常退出/TTL/手动清理
)

// 合法的转换边。终态 DESTROYED 无出边。
//
//	NEW ──create──> ACTIVE ──detach──> SUSPENDED
//	                  ▲                  │
//	                  │ resume       requeue / grace-expire
//	                  │                  ▼
//	                  └──── QUEUED ── / ──> FALLBACK
//	任意非终态 ──destroy──> DESTROYED
var allowedTransitions = map[State]map[State]bool{
	StateNew:       {StateActive: true, StateDestroyed: true},
	StateActive:    {StateSuspended: true, StateQueued: true, StateDestroyed: true},
	StateSuspended: {StateActive: true, StateQueued: true, StateFallback: true, StateDestroyed: true},
	StateQueued:    {StateActive: true, StateFallback: true, StateDestroyed: true},
	StateFallback:  {StateActive: true, StateDestroyed: true}, // 网络恢复可切回远端
	StateDestroyed: {},
}

// CanTransition 判断 from -> to 是否合法。
func CanTransition(from, to State) bool {
	if m, ok := allowedTransitions[from]; ok {
		return m[to]
	}
	return false
}

// NextStates 返回某状态的全部合法后继（用于测试与 UI 展示）。
func NextStates(s State) []State {
	m := allowedTransitions[s]
	out := make([]State, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ErrInvalidTransition 描述非法状态转换。
type ErrInvalidTransition struct{ From, To State }

func (e ErrInvalidTransition) Error() string {
	return fmt.Sprintf("session: 非法状态转换 %s -> %s", e.From, e.To)
}
