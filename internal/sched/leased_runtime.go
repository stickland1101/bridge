package sched

import "time"

// LeasedRuntimeKinds 是 leased-runtime 类别的稳定顺序（展示/遍历用）。
var LeasedRuntimeKinds = []string{LeaseKindColab, LeaseKindKaggle, LeaseKindModelScope}

// ServiceableCount 返回当前可服务的 leased-runtime 租约数，供 S5 启用门
// （serviceable≥N）使用。口径与池准入一致：租约 live（active/starting、
// 未过期）、未 degraded、未 draining；role 不限（active/warm/pool 都接新会话）。
//
// 默认只数 colab，保持既有 floor 语义不变；floor.include_leased_pools=true
// 时才把 kaggle/modelscope 的活租约一起计入跨池总数。各类别独立计数后相加，
// 不同类别即使有同名后端也不会互相覆盖。
func (m *Manager) ServiceableCount(now time.Time) int {
	if m == nil || m.Colab == nil {
		return 0
	}
	n := len(m.Colab.LiveLeasesForPoolKind(LeaseKindColab, now))
	if !m.Policy.Floor.IncludesLeasedPools() {
		return n
	}
	for _, kind := range LeasedRuntimeKinds {
		if kind == LeaseKindColab {
			continue
		}
		n += len(m.Colab.LiveLeasesForPoolKind(kind, now))
	}
	return n
}
