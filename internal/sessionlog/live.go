package sessionlog

import (
	"sort"
	"time"
)

// LiveSession 是一条按“逻辑会话”归并后的连接态记录。
//
// 归并键优先用 SID：acp-remote 在 session/new 后写 SetSID，shim 通过
// BRIDGE_TRACE_ID 把同一 trace 传给执行端，因此 shim 的 START/END 与
// acp-remote 的 RETRY/CONNECT/MIGRATE/HEARTBEAT 能落到同一条逻辑会话上。
// 没有 SID 时退回 trace，再退回 event ID。
//
// State 只反映最近一次连接态事件：
//   - running：START/ROUTE/CONNECT/RESUME 后未断连；
//   - stale：被 RETRY/DISCONNECT/MIGRATE 淘汰的旧连接（没有后续重连），
//     这类 SID 不得计入 live session；
//   - ended / fallback / lost：已结束、回落或进程失联。
type LiveSession struct {
	Key        string `json:"key"`
	ID         string `json:"id"` // 用于 ShimAlive 的 shim 进程 ID（优先 START 的 ID）
	SID        string `json:"sid,omitempty"`
	Trace      string `json:"trace,omitempty"`
	Backend    string `json:"backend,omitempty"`
	Start      int64  `json:"start"`
	LastActive int64  `json:"last_active"`
	State      string `json:"state"` // running | stale | ended | fallback | lost
}

// LiveSessionsAt 从事件流计算逻辑会话的连接态，供概览/租约 busy 等
// “当前 live 会话数”口径使用。与 BuildSessionsAt 的展示口径不同：
// 这里把被 DISCONNECT/RETRY/MIGRATE 淘汰且没有后续 CONNECT/RESUME 的
// SID 标为 stale，调用方只统计 State=="running" 的记录。
func LiveSessionsAt(events []Event, now time.Time, alive func(id string) (bool, bool)) []LiveSession {
	// 事件通常已按时间正序落盘；这里稳定排序兼容直接构造的乱序单测输入。
	ordered := append([]Event(nil), events...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].TS < ordered[j].TS })

	// trace -> SID 先扫一遍，让 shim 早先写入的 START/ROUTE（尚无 SID）
	// 与 acp-remote 之后写入的同 trace 事件归并到同一逻辑会话。
	traceSID := make(map[string]string)
	for _, e := range ordered {
		if e.Trace != "" && e.SID != "" {
			if _, ok := traceSID[e.Trace]; !ok {
				traceSID[e.Trace] = e.SID
			}
		}
	}

	type acc struct {
		s       LiveSession
		live    bool
		stale   bool
		ended   bool
		procID  string
		startID string
	}
	byKey := make(map[string]*acc)
	var order []string

	for _, e := range ordered {
		sid := e.SID
		if sid == "" && e.Trace != "" {
			sid = traceSID[e.Trace]
		}
		key := ""
		switch {
		case sid != "":
			key = "sid:" + sid
		case e.Trace != "":
			key = "trace:" + e.Trace
		case e.ID != "":
			key = "id:" + e.ID
		default:
			continue
		}
		a, ok := byKey[key]
		if !ok {
			// 事件窗口可能从会话中段截断（START 已滚出 ReadTail 窗口）：
			// 首个可见事件若是 HEARTBEAT，说明这条连接此前处于活跃态，
			// 需要按 running 参与后续 StaleAfter + alive 检查；若首事件是
			// DISCONNECT/RETRY/MIGRATE/END，下面的状态机会立刻改成 stale/ended。
			a = &acc{s: LiveSession{Key: key, State: "running"}, live: true}
			byKey[key] = a
			order = append(order, key)
		}
		if sid != "" {
			a.s.SID = sid
		}
		if e.Trace != "" {
			a.s.Trace = e.Trace
		}
		if e.ID != "" {
			if a.startID == "" {
				a.startID = e.ID
				a.procID = e.ID
			}
			if e.Kind == KindStart {
				a.startID = e.ID
				a.procID = e.ID
			}
		}
		if a.s.Start == 0 || e.TS < a.s.Start {
			a.s.Start = e.TS
		}
		if e.TS > a.s.LastActive {
			a.s.LastActive = e.TS
		}
		if e.Backend != "" {
			a.s.Backend = e.Backend
		}

		switch e.Kind {
		case KindStart:
			a.live, a.stale, a.ended = true, false, false
			a.s.State = "running"
		case KindRoute:
			if !a.ended && !a.stale {
				a.live = true
				a.s.State = "running"
			}
		case KindPlace:
			if !a.ended && !a.stale {
				a.live = true
				a.s.State = "running"
			}
		case KindConnect, KindResume:
			a.live, a.stale, a.ended = true, false, false
			a.s.State = "running"
		case KindHeartbeat:
			// 心跳只刷新 LastActive；已 stale/ended/fallback 的连接不能靠心跳复活。
			if a.live {
				a.s.State = "running"
			}
		case KindRetry, KindDisconnect, KindMigrate:
			// END/FALLBACK 是终态，迟到的事件不能把已结束的会话改回 stale。
			if !a.ended && a.s.State != "fallback" {
				a.live, a.stale = false, true
				a.s.State = "stale"
			}
		case KindFallback:
			a.live, a.stale, a.ended = false, false, true
			a.s.State = "fallback"
		case KindEnd:
			a.live, a.stale, a.ended = false, false, true
			a.s.State = "ended"
		}
	}

	out := make([]LiveSession, 0, len(order))
	for _, key := range order {
		a := byKey[key]
		if a.live && alive != nil && now.Sub(time.Unix(a.s.LastActive, 0)) > StaleAfter {
			if ok, known := alive(a.procID); known && !ok {
				a.live = false
				a.s.State = "lost"
			}
		}
		if a.live {
			a.s.State = "running"
		}
		a.s.ID = a.startID
		out = append(out, a.s)
	}
	return out
}
