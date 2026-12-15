package dash

import (
	"time"

	"github.com/stickland1101/bridge/internal/sessionlog"
)

// SessionRegistry 是从会话事件流（sessions.jsonl + 连接态）归并出的
// live-session 对账结果。概览会话数在事件源已知时以它为准，避免把被
// DISCONNECT/RETRY/MIGRATE 淘汰的旧 SID 继续算作运行中会话。
type SessionRegistry struct {
	Known         bool             `json:"known"` // 事件文件可读、口径已知
	Source        string           `json:"source,omitempty"`
	Live          int64            `json:"live"`
	Stale         int64            `json:"stale,omitempty"`
	LiveByPool    map[string]int64 `json:"live_by_pool,omitempty"`
	LiveByBackend map[string]int64 `json:"live_by_backend,omitempty"`
	StaleSIDs     []string         `json:"stale_sids,omitempty"`
}

// buildSessionRegistry 把事件流按逻辑会话（SID/trace/id）归并成每池 live 计数。
// 只统计 State=="running" 的逻辑会话；stale/ended/fallback/lost 均不计入。
func buildSessionRegistry(events []sessionlog.Event, now time.Time, alive func(id string) (bool, bool)) *SessionRegistry {
	reg := &SessionRegistry{
		Known:         true,
		LiveByPool:    map[string]int64{},
		LiveByBackend: map[string]int64{},
	}
	for _, pool := range overviewPoolOrder {
		reg.LiveByPool[pool] = 0
	}
	for _, s := range sessionlog.LiveSessionsAt(events, now, alive) {
		if s.State == "stale" {
			reg.Stale++
			id := s.SID
			if id == "" {
				id = s.Key
			}
			if id != "" {
				reg.StaleSIDs = append(reg.StaleSIDs, id)
			}
			continue
		}
		if s.State != "running" {
			continue
		}
		backend := s.Backend
		if backend == "" {
			backend = "local"
		}
		pool := overviewPoolOf(&Backend{Name: backend})
		reg.Live++
		reg.LiveByPool[pool]++
		reg.LiveByBackend[backend]++
	}
	return reg
}

func cloneSessionRegistry(reg *SessionRegistry) *SessionRegistry {
	if reg == nil {
		return nil
	}
	out := *reg
	if reg.LiveByPool != nil {
		out.LiveByPool = make(map[string]int64, len(reg.LiveByPool))
		for k, v := range reg.LiveByPool {
			out.LiveByPool[k] = v
		}
	}
	if reg.LiveByBackend != nil {
		out.LiveByBackend = make(map[string]int64, len(reg.LiveByBackend))
		for k, v := range reg.LiveByBackend {
			out.LiveByBackend[k] = v
		}
	}
	out.StaleSIDs = append([]string{}, reg.StaleSIDs...)
	return &out
}
