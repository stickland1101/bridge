package server

import (
	"fmt"
	"math"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

// 动态会话容量。
//
// 固定的 -max-sessions 是硬顶，不是“当前能开多少”。执行端真正能接多少会话，
// 取决于宿主此刻的 MemAvailable 和自身 cgroup 的余量；把两个数取小，再按
// 每会话预算折算，得到的才是可用的动态上限。
//
// 这里只做 admission control，不修改 cgroup。systemd 的 MemoryMax/MemoryHigh
// 如果存在，会被当作硬边界参与计算；没有设置时以宿主 MemAvailable 为准。
// 这样既不会因为写死 2.4G 在空闲机器上浪费内存，也不会在紧张时继续放会话进来。

// capacityInputs 是一次内存采样。抽成结构体便于测试注入，不用真读 /proc。
type capacityInputs struct {
	HostAvailMB      int64 // /proc/meminfo 的 MemAvailable
	CgroupHeadroomMB int64 // cgroup high/max 到 working 的余量；-1 表示没有限制
	Sessions         int   // 采样瞬间已占用的会话槽位
	// SessionRSSMB 是“已成熟”会话实际占用的常驻内存（含子孙进程）；-1 表示测不到。
	// 刚启动的会话 RSS 还没稳定，不能拿来当稳态均值，见 SessionMemWarmup。
	SessionRSSMB int64
	// MeasuredSessions 是 SessionRSSMB 对应的会话数（只计已过 warmup 的会话）。
	MeasuredSessions int
	// SuspendedRSSMB 是其中已冻结（SIGSTOP）会话的常驻内存合计；-1 表示测不到。
	// 冻结只停 CPU，RSS 仍全额常驻，所以它已经包含在 SessionRSSMB/MemAvailable 里，
	// 这里单独拆出来只用于观测（/v1/health.suspended_mem_mb），不能再从预算里减一次。
	SuspendedRSSMB    int64
	SuspendedSessions int
}

// sessionCapacity 是某一刻的会话容量快照。
type sessionCapacity struct {
	Limit         int   // 当前允许的总会话槽位
	Cap           int   // -max-sessions 配置值（动态模式下只作展示/回退）
	Ceiling       int   // 动态模式的绝对安全上限（-session-max-ceiling）
	Dynamic       bool  // 是否启用了动态计算
	Sessions      int   // 已占槽位（ACTIVE + SUSPENDED）
	HeadroomMB    int64 // 宿主/cgroup 余量的较小值；-1 表示未知
	BudgetMB      int64 // 扣掉 reserve 后可给新会话用的内存；-1 表示未知
	PerSessionMB  int64 // 每会话预算（实测均值；退回声明值时才乘 safety）
	MeasuredMB    int64 // 单会话实测占用（-1 表示测不到）
	MeasuredCount int   // 实测样本数（已成熟会话）
	// SuspendedMB 是冻结会话的常驻内存合计（-1 表示测不到）。它已计入
	// BudgetMB 所用的 MemAvailable，此处仅作观测，不重复扣减。
	SuspendedMB    int64
	SuspendedCount int
	Reason         string // 面板/排障用的计算说明
}

// defaultCapacityInputs 读取真实宿主/cgroup。测试会替换 Server.capProbe。
func defaultCapacityInputs() capacityInputs {
	cg := sysprobe.ReadCgroup("")
	return capacityInputs{
		HostAvailMB:      sysprobe.MemAvailableMB(),
		CgroupHeadroomMB: cg.HeadroomMB(),
	}
}

// sessionGroupsMB 实测当前“已成熟”会话实际占了多少内存（含子进程）。
//
// 刚启动的会话 RSS 只有几十 MB，把它当稳态会把上限估得过高；默认等待
// SessionMemWarmup 后才纳入样本。没有成熟样本时返回 (-1, 0)，由调用方退回
// 声明值，不让采样失败变成“容量归零”。
//
// 冻结会话（SIGSTOP）仍是活进程、p 不清空，因此和 ACTIVE 一样计入样本：
// 容量必须按全额 RSS 记账，不能因为“已归还槽位”就当成不占内存。
func (s *Server) sessionGroupsMB() (int64, int) {
	total, n, _, _ := s.sessionGroupsSplitMB()
	return total, n
}

// sessionGroupsSplitMB 在 sessionGroupsMB 的基础上拆出冻结会话的占用，
// 供 /v1/health 的 suspended_mem_mb 观测。冻结部分已经包含在 all 里，
// 调用方不得再从预算里重复扣减。
func (s *Server) sessionGroupsSplitMB() (allMB int64, allN int, suspMB int64, suspN int) {
	sessions := s.smgr.all()
	warmup := s.cfg.SessionMemWarmup
	pgids := make([]int, 0, len(sessions))
	frozen := make([]int, 0, 4)
	for _, sess := range sessions {
		sess.mu.Lock()
		exited, isFrozen := sess.exited, sess.frozen
		sess.mu.Unlock()
		if sess.p == nil || exited {
			continue
		}
		if warmup > 0 && time.Since(sess.created) < warmup {
			continue
		}
		pgids = append(pgids, sess.p.pid)
		if isFrozen {
			frozen = append(frozen, sess.p.pid)
		}
	}
	if len(pgids) == 0 {
		return -1, 0, -1, 0
	}
	allMB = s.groupRSSMB(pgids)
	if allMB < 0 {
		return -1, 0, -1, 0
	}
	allN = len(pgids)
	if len(frozen) == 0 {
		return allMB, allN, 0, 0
	}
	suspMB = s.groupRSSMB(frozen)
	if suspMB < 0 {
		return allMB, allN, -1, 0
	}
	return allMB, allN, suspMB, len(frozen)
}

// groupRSSMB 走可注入的进程组 RSS 采样；默认用 sysprobe 扫 /proc。
func (s *Server) groupRSSMB(pgids []int) int64 {
	if s.capGroupRSS != nil {
		return s.capGroupRSS(pgids)
	}
	return sysprobe.GroupRSSMB(pgids)
}

// memoryInputs 读取带 TTL 的采样，避免每个准入请求都扫 /proc。
func (s *Server) memoryInputs() capacityInputs {
	ttl := s.cfg.SessionCapacityRefresh
	if ttl <= 0 {
		ttl = 5 * time.Second
	}
	s.capMu.Lock()
	if s.capReady && time.Since(s.capAt) < ttl {
		in := s.capInputs
		s.capMu.Unlock()
		return in
	}
	s.capMu.Unlock()

	// 先记会话数，再读内存：采样期间新起的会话宁可少算，也不要多算。
	base := int(atomic.LoadInt64(&s.sessions))
	in := s.capProbe()
	in.Sessions = base
	// 实测会话占用：这才是“每会话到底吃多少”的真相，预估值只当兜底。
	if s.capRSS == nil {
		in.SessionRSSMB, in.MeasuredSessions,
			in.SuspendedRSSMB, in.SuspendedSessions = s.sessionGroupsSplitMB()
	} else {
		in.SessionRSSMB = s.capRSS(base)
		in.MeasuredSessions = base
		in.SuspendedRSSMB = -1
		in.SuspendedSessions = 0
	}
	s.capMu.Lock()
	s.capInputs = in
	s.capAt = time.Now()
	s.capReady = true
	s.capMu.Unlock()
	return in
}

// capacity 计算当前会话容量。内存采样有 TTL；采样瞬间的会话数一起缓存，
// 避免在 TTL 内把同一个 MemAvailable 重复折算成新槽位。
//
// 动态模式下 -max-sessions 不再当硬顶（否则用户写了 6 就永远用不到空闲内存），
// 上限由用户要求的公式决定：
//
//	当前会话数 + 空余内存 / 平均当前会话内存占用
//
// 再用 -session-max-ceiling 兜一个防止公式失控的绝对上限。-max-sessions 只在
// 关闭动态容量时作为固定上限。
func (s *Server) capacity() sessionCapacity {
	used := int(atomic.LoadInt64(&s.sessions))
	cap := s.cfg.MaxSessions
	out := sessionCapacity{
		Limit:         cap,
		Cap:           cap,
		Ceiling:       s.cfg.SessionMaxCeiling,
		Sessions:      used,
		HeadroomMB:    -1,
		BudgetMB:      -1,
		MeasuredMB:    -1,
		MeasuredCount: 0,
		SuspendedMB:   -1,
	}
	if s.cfg.SessionMemMB <= 0 {
		// 动态容量关闭也要能观测冻结会话的常驻内存；采样带 TTL，不会每次
		// health 都扫 /proc。该值只展示，不参与固定上限计算。
		in := s.memoryInputs()
		out.SuspendedMB = in.SuspendedRSSMB
		out.SuspendedCount = in.SuspendedSessions
		out.Reason = "动态容量未启用（session-mem-mb=0）"
		return out
	}
	out.Dynamic = true

	in := s.memoryInputs()
	out.SuspendedMB = in.SuspendedRSSMB
	out.SuspendedCount = in.SuspendedSessions

	// 每会话占用直接取实测均值 = 会话占用内存 / 会话数。这正是用户要的公式，
	// 实测值不再乘 safety，否则“空余内存充裕”时会被无谓地压低上限。
	// safety 只在测不到成熟样本（刚启动/无会话）时放大声明值，给估算留余量。
	declared := s.cfg.SessionMemMB
	out.MeasuredMB = -1
	out.MeasuredCount = in.MeasuredSessions
	if in.MeasuredSessions > 0 && in.SessionRSSMB > 0 {
		out.MeasuredMB = in.SessionRSSMB / int64(in.MeasuredSessions)
	}
	var per int64
	if out.MeasuredMB > 0 {
		per = out.MeasuredMB
	} else {
		per = int64(math.Ceil(float64(declared) * s.cfg.SessionMemSafety))
	}
	if per <= 0 {
		per = declared
	}
	out.PerSessionMB = per
	// 宿主余量要扣 reserve；cgroup 余量本身已经扣过 working，不能再扣一次。
	hostBudget := int64(-1)
	if in.HostAvailMB > 0 {
		hostBudget = in.HostAvailMB - s.cfg.SessionMemReserveMB
		if hostBudget < 0 {
			hostBudget = 0
		}
	}
	budget := hostBudget
	if in.CgroupHeadroomMB >= 0 && (budget < 0 || in.CgroupHeadroomMB < budget) {
		budget = in.CgroupHeadroomMB
	}

	headroom := in.HostAvailMB
	if in.CgroupHeadroomMB >= 0 && (headroom <= 0 || in.CgroupHeadroomMB < headroom) {
		headroom = in.CgroupHeadroomMB
	}
	out.HeadroomMB = headroom
	out.BudgetMB = budget

	if budget < 0 || out.PerSessionMB <= 0 {
		out.Limit = cap
		out.Reason = "内存水位未知，退回固定 max_sessions"
		return out
	}

	extra := int(budget / out.PerSessionMB)
	// 用采样瞬间的会话数，而不是当前值：MemAvailable 是采样时的快照，
	// 在 TTL 内新起的会话还没反映到余量里，不能重复加分。
	//
	sampled := in.Sessions
	limit := sampled + extra
	if s.cfg.SessionMin > 0 && limit < s.cfg.SessionMin {
		limit = s.cfg.SessionMin
	}
	// 已经超过新上限的会话不杀；只停止继续放新会话，所以展示上限至少等于在用数。
	if limit < used {
		limit = used
	}
	// 动态模式不使用 -max-sessions 硬顶；只保留一个防止公式失控的绝对上限。
	if out.Ceiling > 0 && limit > out.Ceiling {
		limit = out.Ceiling
	}
	out.Limit = limit
	out.Sessions = sampled
	measured := "实测=未知"
	if out.MeasuredMB >= 0 {
		measured = fmt.Sprintf("实测=%dMB/%d会话", out.MeasuredMB, out.MeasuredCount)
	}
	ceiling := "∞"
	if out.Ceiling > 0 {
		ceiling = fmt.Sprintf("%d", out.Ceiling)
	}
	out.Reason = fmt.Sprintf("%d 在用 + %dMB/%dMB（%s 声明=%dMB%s）= %d，动态上限=%s，固定配置=%d；宿主余量=%dMB cgroup余量=%dMB reserve=%dMB",
		sampled, budget, out.PerSessionMB, measured, declared, safetyNote(out.MeasuredMB, s.cfg.SessionMemSafety),
		limit, ceiling, cap, in.HostAvailMB, in.CgroupHeadroomMB, s.cfg.SessionMemReserveMB)
	return out
}

// safetyNote 只在退回声明值时说明 safety；实测均值不参与放大。
func safetyNote(measuredMB int64, safety float64) string {
	if measuredMB > 0 {
		return "（实测均值，不乘 safety）"
	}
	return fmt.Sprintf(" safety=%.2f", safety)
}

// effectiveMaxSessions 是所有准入/展示路径的唯一入口。
func (s *Server) effectiveMaxSessions() int {
	return s.capacity().Limit
}

// tryTakeQueuedSlot 让队首在容量动态变大时立刻拿到刚出现的槽位。
// 只能由队首调用；调用方持有 waiters 中的 w。
func (s *Server) tryTakeQueuedSlot(w *slotWaiter) bool {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	if len(s.waiters) == 0 || s.waiters[0] != w {
		return false
	}
	if limit := s.effectiveMaxSessions(); limit > 0 && s.slotsUsed >= limit {
		return false
	}
	s.waiters[0] = nil
	s.waiters = s.waiters[1:]
	s.slotsUsed++
	atomic.StoreInt64(&s.sessions, int64(s.slotsUsed))
	s.notifyMovedLocked()
	return true
}
