package dash

import (
	"strings"
	"time"
)

// applyColabProviderProviderStatus 把 Colab lane 发布的 provider status 事实
// 合并进同一台 backend 的租约卡。租约文件只声明槽位/角色/期限，不携带
// health_ok 与会话槽占用；本地 relay 探活失败（典型是 dash 与 relay 不在
// 同一网络命名空间，或控制端只看到状态目录）时，卡片不能因此整排显示离线、
// 概览也不能把 sessions 静默算成 0。
//
// 优先级：本轮 lease_probe 成功（Fresh && ProbeOK && OK）> provider status
// 的 health_ok/sessions；provider status 的 sessions.max=null（未知容量）
// 标到 MaxSessionsUnknown，绝不当成可信的 0。
func overlayColabProviderStatus(cards []Backend, statuses []ProviderStatus, now time.Time) {
	if len(cards) == 0 || len(statuses) == 0 {
		return
	}
	type indexedStatus struct {
		backend   ProviderBackendStatus
		updatedAt int64
	}
	idx := make(map[string]indexedStatus)
	for _, st := range statuses {
		for _, b := range st.Backends {
			name := strings.ToLower(strings.TrimSpace(b.Name))
			if name == "" {
				continue
			}
			// 同名条目不先到先得：离线历史条目排在前时不能压掉后面的
			// 在线条目（会话信号随之变 0）。质量分高者胜，同分后者胜。
			if prev, exists := idx[name]; !exists || providerBackendScore(b) >= providerBackendScore(prev.backend) {
				idx[name] = indexedStatus{backend: b, updatedAt: st.UpdatedAt}
			}
		}
	}
	for i := range cards {
		if cards[i].IdentityMismatch {
			continue // 端口上应答的是另一台设备：不得用状态文件粉饰在线
		}
		entry, ok := idx[strings.ToLower(strings.TrimSpace(cards[i].Name))]
		if !ok {
			continue
		}
		applyColabProviderStatus(&cards[i], entry.backend, entry.updatedAt, now)
	}
}

func providerBackendOnline(b ProviderBackendStatus) bool {
	state := strings.ToLower(strings.TrimSpace(b.State))
	return b.HealthOK && state != "offline"
}

func applyColabProviderStatus(card *Backend, b ProviderBackendStatus, updatedAtSec int64, now time.Time) {
	if card == nil {
		return
	}
	freshProbe := card.Fresh && card.OK && card.ProbeOK
	online := providerBackendOnline(b)
	state := strings.ToLower(strings.TrimSpace(b.State))

	if !online {
		// 本轮探活成功的事实优先于 provider 文件里可能滞后的 offline。
		if freshProbe {
			return
		}
		card.OK = false
		card.Online = false
		if card.OnlineSource == "provider_status" {
			card.OnlineSource = ""
		}
		switch state {
		case "draining":
			card.State = "draining"
			card.StateText = "执行端排空中（不再接新会话）"
			card.Draining = true
		case "degraded":
			card.State = "degraded"
			card.StateText = "执行端降级"
			card.Degraded = true
		case "offline":
			card.State = "offline"
			card.StateText = "离线（provider 状态上报）"
		default:
			if card.State == "" || card.State == "online" || card.State == "no_port" || card.ProbeOK {
				card.State = "offline"
				card.StateText = "健康检查未通过（provider 状态上报）"
			}
		}
		return
	}

	if freshProbe {
		// 探活拿到的是执行端实时画像（含动态 max_sessions），保持不动；
		// 仅当 sessions 为 0 而 registry 的 free 信号在场时按 max-free
		// 兜底（不读 health.active：那是 exec 槽，不数 ACP 会话）。
		if card.Sessions == 0 {
			card.Sessions = registryCardSessions(card)
		}
		return
	}

	// provider status 兜底：健康、会话与负载取 lane 发布的最新事实。
	card.OK = true
	card.Online = true
	card.OnlineSource = "provider_status"
	card.HealthPending = false
	card.ProfileStale = false
	card.ProfileAgeS = 0
	card.Err = ""
	card.State = "online"
	card.StateText = ""
	switch state {
	case "draining":
		card.State = "draining"
		card.StateText = "执行端排空中（不再接新会话）"
		card.Draining = true
	case "degraded":
		card.State = "degraded"
		card.StateText = "执行端降级"
		card.Degraded = true
	default:
		if card.Draining {
			card.State = "draining"
			card.StateText = "执行端排空中（不再接新会话）"
		}
	}
	card.Sessions = b.Sessions.Active
	card.MaxSessionsUnknown = !b.Sessions.MaxKnown()
	if b.Sessions.MaxKnown() {
		card.MaxSessions = b.Sessions.Max
	} else {
		card.MaxSessions = 0
	}
	card.Active = 0
	card.MaxJobs = 0
	card.Load1 = b.Load
	if b.MemPct > 0 {
		card.MemPct = b.MemPct
	}
	card.Telemetry = providerTelemetryView(card.Name, updatedAtSec, b.Load, b.MemPct, now)
	if card.Region == "" {
		card.Region = b.Region
	}
	if card.Size == "" {
		card.Size = b.Size
	}
	if card.InstanceID == "" {
		card.InstanceID = b.InstanceID
	}
	if b.Lease != nil {
		if card.Role == "" {
			card.Role = b.Lease.Role
		}
		if card.RoleBadge == "" || state == "draining" {
			card.RoleBadge = providerRoleBadge(b.Lease.Role, card.Draining, state)
		}
	}
}
