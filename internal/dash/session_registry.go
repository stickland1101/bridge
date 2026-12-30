package dash

import (
	"strings"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// SessionRegistry 是从会话事件流（sessions.jsonl + 连接态）归并出的
// live-session 对账结果。概览会话数在事件源已知时以它为准，避免把被
// DISCONNECT/RETRY/MIGRATE 淘汰的旧 SID 继续算作运行中会话。
type SessionRegistry struct {
	Known bool `json:"known"` // 事件文件可读、口径已知
	// TranscriptOnly 表示事件源不可读/缺失，registry 仅由磁盘转录增长构成：
	// 它只能补充实活，不得覆盖卡片上报的其它池会话数（overview 回退口径）。
	TranscriptOnly bool             `json:"transcript_only,omitempty"`
	Source         string           `json:"source,omitempty"`
	Live           int64            `json:"live"`
	Stale          int64            `json:"stale,omitempty"`
	LiveByPool     map[string]int64 `json:"live_by_pool,omitempty"`
	LiveByBackend  map[string]int64 `json:"live_by_backend,omitempty"`
	StaleSIDs      []string         `json:"stale_sids,omitempty"`
	LiveIDs        []string         `json:"live_ids,omitempty"`
	// EventLive 是纯事件流口径的 live 数；TranscriptLive 是磁盘转录
	// live 数；TranscriptAdded 是经 UUID 去重后新增补入的会话数。
	// 最终 Live = EventLive + TranscriptAdded（重叠只计一次）。
	EventLive         int64    `json:"event_live,omitempty"`
	TranscriptLive    int64    `json:"transcript_live,omitempty"`
	TranscriptAdded   int64    `json:"transcript_added,omitempty"`
	TranscriptOverlap int64    `json:"transcript_overlap,omitempty"`
	UpdatedAt         int64    `json:"updated_at,omitempty"`
	AgeS              *int64   `json:"age_s,omitempty"`
	seenIDs           []string // SID/Trace/Key 归一化，仅用于与转录 UUID 去重
}

// backendPoolKey 归一化 backend 名，供事件/转录归池查表。
func backendPoolKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// backendPoolsOf 从最终卡片列表建立 backend 名→池映射。
// 卡片带有 Local/Kind/Provider/RuntimeKind 元数据，不能只靠 backend 名前缀猜池：
// 例如名为 gpu-1 但配置 kind=colab 的后端必须归 colab，名为 workstation 的
// local 后端必须归 local。
func backendPoolsOf(cards []Backend) map[string]string {
	pools := make(map[string]string, len(cards))
	for i := range cards {
		key := backendPoolKey(cards[i].Name)
		if key == "" {
			continue
		}
		pools[key] = overviewPoolOf(&cards[i])
	}
	return pools
}

// poolOfBackend 优先用卡片/配置元数据推导的映射；未知 backend 再按旧名称
// 前缀规则兜底（兼容没有配置卡的历史事件）。
func poolOfBackend(backend string, pools map[string]string) string {
	if key := backendPoolKey(backend); key != "" {
		if pool := pools[key]; pool != "" {
			return pool
		}
	}
	return overviewPoolOf(&Backend{Name: backend})
}

// buildSessionRegistry 把事件流按逻辑会话（SID/trace/id）归并成每池 live 计数。
// 只统计 State=="running" 的逻辑会话；stale/ended/fallback/lost 均不计入。
// pools 可选：传入时按配置/卡片的元数据归池，未命中才回落名称前缀推断。
func buildSessionRegistry(events []sessionlog.Event, now time.Time, alive func(id string) (bool, bool), pools ...map[string]string) *SessionRegistry {
	var poolByBackend map[string]string
	if len(pools) > 0 {
		poolByBackend = pools[0]
	}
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
		pool := poolOfBackend(backend, poolByBackend)
		reg.Live++
		reg.LiveByPool[pool]++
		reg.LiveByBackend[backend]++
		id := s.SID
		if id == "" {
			id = s.Key
		}
		if id != "" {
			reg.LiveIDs = append(reg.LiveIDs, id)
		}
		for _, candidate := range []string{s.SID, s.Trace, s.Key} {
			if c := normalizeSessionID(candidate); c != "" {
				reg.seenIDs = append(reg.seenIDs, c)
			}
		}
	}
	reg.EventLive = reg.Live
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
	out.LiveIDs = append([]string{}, reg.LiveIDs...)
	out.seenIDs = append([]string{}, reg.seenIDs...)
	if reg.AgeS != nil {
		v := *reg.AgeS
		out.AgeS = &v
	}
	return &out
}

func normalizeSessionID(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}
