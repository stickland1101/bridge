package sched

import (
	"encoding/json"
	"time"
)

// LifecycleLog 是日志 schema 的一行（与 executor.LifecycleLog、relay 同形，
// dash 只按字段名解析）：{ts,level,provider,backend,kind,event,session_id?,msg}。
// ts 为 Unix 秒 int64，与 executor/relay 同形类型一致。
// sched 只发 drain（排空/恢复）与 error 两类生命周期事件；provider 在
// sched 层不可知（候选的 Provider 属 shim 层），恒空；kind 由后端是否有
// 活跃租约归一（有租约条目→leased，否则→resident，含常驻 provider）。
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

// LogLine 把一行日志 marshal 成单行 JSON。
func (l LifecycleLog) LogLine() string {
	raw, err := json.Marshal(l)
	if err != nil {
		return ""
	}
	return string(raw)
}

func (m *Manager) lifecycleKind(backend string) string {
	if m != nil && m.Colab != nil {
		if _, ok := m.Colab.Leases[backend]; ok {
			return "leased"
		}
	}
	return "resident"
}

func (m *Manager) emitLifecycle(event, level, backend, msg string) {
	if m == nil || m.Lifecyclef == nil {
		return
	}
	m.Lifecyclef(LifecycleLog{
		TS: time.Now().Unix(), Level: level, Backend: backend,
		Kind: m.lifecycleKind(backend), Event: event, Msg: msg,
	})
}
