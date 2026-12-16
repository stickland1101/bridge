package sched

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func poolLease(backend, id string, expiresIn time.Duration) ColabLease {
	l := activeLease(backend, id, expiresIn)
	l.Role = "pool"
	return l
}

func TestRotationViewExcludesPool(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	// 现网文件的形状：backend="colab" + role=pool。兜底逻辑只能认 role 为空的
	// 旧记录，不能因为 status=active 就把它当成 active。
	m.Colab.Leases["colab"] = poolLease("colab", "lease-pool", 2*time.Hour)
	m.Colab.Leases["colab-p"] = poolLease("colab-p", "lease-pool2", 2*time.Hour)

	rot := m.Colab.RotationView(time.Now(), 3600)
	if rot.Active != nil {
		t.Fatalf("pool 租约不能被当成 active: %+v", rot.Active)
	}
	if rot.Warm != nil {
		t.Fatalf("pool 租约不能被当成 warm: %+v", rot.Warm)
	}

	// 有 warm 时仍然只认 active/warm，pool 不参与轮转。
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-warm", "warm", "active", 3*time.Hour)
	rot = m.Colab.RotationView(time.Now(), 3600)
	if rot.Active != nil {
		t.Fatalf("只有 pool+warm 时 active 应为空: %+v", rot.Active)
	}
	if rot.Warm == nil || rot.Warm.ID != "lease-warm" {
		t.Fatalf("warm 仍应按 role 认出: %+v", rot.Warm)
	}
}

func TestRotationViewLegacyActiveBeatsPool(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab"] = poolLease("colab", "lease-pool", 2*time.Hour)
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-legacy", 2*time.Hour)

	rot := m.Colab.RotationView(time.Now(), 3600)
	if rot.Active == nil || rot.Active.ID != "lease-legacy" {
		t.Fatalf("role 为空的旧记录才是 active: %+v", rot.Active)
	}
}

func TestPoolLeasesAndView(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-pb"] = poolLease("colab-pb", "pool-b", 2*time.Hour)
	m.Colab.Leases["colab-pa"] = poolLease("colab-pa", "pool-a", 2*time.Hour)
	// starting 的 pool 成员还不能接活，不进视图。
	m.Colab.Leases["colab-ps"] = rotationLease("colab-ps", "pool-starting", "pool", "starting", 2*time.Hour)
	// 非 pool 角色一律不算。
	m.Colab.Leases["colab-a"] = rotationLease("colab-a", "active-a", "active", "active", 2*time.Hour)
	m.Colab.Leases["colab-w"] = rotationLease("colab-w", "warm-w", "warm", "active", 2*time.Hour)

	got := m.Colab.PoolLeases()
	if len(got) != 2 || got[0].ID != "pool-a" || got[1].ID != "pool-b" {
		t.Fatalf("PoolLeases 应只返回 active 的 pool 成员并排序: %+v", got)
	}
	pv := m.Colab.PoolView()
	if len(pv.Members) != 2 {
		t.Fatalf("PoolView 成员数=%d", len(pv.Members))
	}
	if !pv.Ready(time.Now()) {
		t.Fatal("有健康 pool 成员时应 Ready")
	}

	// draining / degraded / 过期都不算就绪。
	m.Colab.Leases["colab-pa"] = func() ColabLease { l := poolLease("colab-pa", "pool-a", 2*time.Hour); l.Draining = true; return l }()
	m.Colab.Leases["colab-pb"] = func() ColabLease { l := poolLease("colab-pb", "pool-b", 2*time.Hour); l.Degraded = true; return l }()
	if pv := m.Colab.PoolView(); pv.Ready(time.Now()) {
		t.Fatal("draining/degraded 的 pool 成员不应 Ready")
	}
}

func TestColabAdmitsPoolLease(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-p"] = poolLease("colab-p", "lease-1", 2*time.Hour)

	c := colabCandidate("colab-p", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if !adm.Admitted {
		t.Fatalf("active 的 pool 租约应放行新会话: %+v", adm)
	}
	if !adm.ViaPool || adm.ViaWarm {
		t.Fatalf("应标记 ViaPool 且不是 ViaWarm: %+v", adm)
	}
	if adm.Lease.Role != "pool" || adm.Lease.ID != "lease-1" {
		t.Fatalf("准入应按 pool 租约算: %+v", adm.Lease)
	}
	if !strings.Contains(adm.Reason, "pool") {
		t.Fatalf("原因应带 pool 标记: %q", adm.Reason)
	}
	if adm.RemainingS < int64(time.Hour/time.Second) {
		t.Fatalf("remaining=%d", adm.RemainingS)
	}
}

func TestColabAdmitsPoolLeaseByRuntimeID(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	// 后端名与租约 backend 不一致时，按执行端自报的 runtime id 命中 pool。
	m.Colab.Leases["colab-p"] = poolLease("colab-p", "lease-1", 2*time.Hour)

	c := colabCandidate("colab", 2*time.Hour) // RuntimeID = lease-1
	adm := m.ColabAdmission(c, time.Now())
	if !adm.Admitted || !adm.ViaPool {
		t.Fatalf("按 runtime id 命中 pool 租约也应放行: %+v", adm)
	}
}

func TestColabPoolDrainingRejectsNewSessionsButKeepsAffinity(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	draining := poolLease("colab-p", "lease-1", 2*time.Hour)
	draining.Draining = true
	m.Colab.Leases["colab-p"] = draining
	// 即使 warm 就绪，draining 的 pool 成员也只停新会话，不改走 warm。
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-warm", "warm", "active", 3*time.Hour)

	c := colabCandidate("colab-p", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || adm.Fatal || adm.ViaWarm {
		t.Fatalf("draining 的 pool 成员应拒绝新会话（非 fatal，不改走 warm）: %+v", adm)
	}
	if !strings.Contains(adm.Reason, "draining") {
		t.Fatalf("原因应说明 draining: %q", adm.Reason)
	}
	// 已有会话的接续不受影响：fitForAffinity 只看 Fatal。
	if !m.fitForAffinity(c, 300, true, time.Now()) {
		t.Fatal("draining 的 pool 成员不应挡住已有会话的接续")
	}
}

func TestColabPoolSameGatesAsActive(t *testing.T) {
	now := time.Now()
	t.Run("degraded", func(t *testing.T) {
		p := testPolicy()
		m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
		l := poolLease("colab-p", "lease-1", 2*time.Hour)
		l.Degraded = true
		m.Colab.Leases["colab-p"] = l

		adm := m.ColabAdmission(colabCandidate("colab-p", 2*time.Hour), now)
		if adm.Admitted || adm.Fatal || !strings.Contains(adm.Reason, "degraded") {
			t.Fatalf("degraded 的 pool 成员应拒绝新会话但不 fatal: %+v", adm)
		}
	})
	t.Run("expired", func(t *testing.T) {
		p := testPolicy()
		m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
		l := poolLease("colab-p", "lease-1", -time.Hour)
		m.Colab.Leases["colab-p"] = l

		adm := m.ColabAdmission(colabCandidate("colab-p", -time.Hour), now)
		if adm.Admitted || !adm.Fatal || !strings.Contains(adm.Reason, "expired") {
			t.Fatalf("过期的 pool 成员应 fatal: %+v", adm)
		}
	})
	t.Run("draining but expired", func(t *testing.T) {
		p := testPolicy()
		m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
		l := poolLease("colab-p", "lease-1", -time.Hour)
		l.Draining = true
		m.Colab.Leases["colab-p"] = l

		c := colabCandidate("colab-p", -time.Hour)
		adm := m.ColabAdmission(c, now)
		if adm.Admitted || !adm.Fatal || !strings.Contains(adm.Reason, "expired") {
			t.Fatalf("过期的 pool 成员即使 draining 也应 fatal: %+v", adm)
		}
		if m.fitForAffinity(c, 300, true, now) {
			t.Fatal("过期的 pool 成员不应接续")
		}
	})
	t.Run("reserved slot", func(t *testing.T) {
		p := testPolicy()
		m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
		m.Colab.Leases["colab-p"] = poolLease("colab-p", "lease-1", 2*time.Hour)

		c := colabCandidate("colab-p", 2*time.Hour)
		c.Sessions = 1 // 2 个槽位，保留 1 个
		adm := m.ColabAdmission(c, now)
		if adm.Admitted || !strings.Contains(adm.Reason, "reserve") {
			t.Fatalf("pool 成员同样受会话保留槽位约束: %+v", adm)
		}
	})
}
func poolTestLease(backend, id, role string, expiresIn time.Duration) ColabLease {
	l := activeLease(backend, id, expiresIn)
	l.Role = role
	return l
}

func poolTestCandidate(name, runtimeID string, sessions, maxSessions int, load1 float64, memAvail int64) Candidate {
	c := colabCandidate(name, 2*time.Hour)
	c.RuntimeID = runtimeID
	c.Sessions = int64(sessions)
	c.MaxSessions = maxSessions
	c.Load1 = load1
	c.MemTotalMB = 12000
	c.MemAvailMB = memAvail
	return c
}

// P0-2 回归：6 路探针全落 colab-b，role=active 的 colab-d（更健康、剩余
// 时间更长）0 路——因为 HealthyPoolLease 只看 pool 角色。池内准入必须把
// active 租约也当候选，且空闲的 active 应赢过拥挤的 pool。
func TestColabAdmissionForPoolIncludesActiveRole(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-b"] = poolTestLease("colab-b", "lease-b", "pool", 2*time.Hour)
	m.Colab.Leases["colab-d"] = poolTestLease("colab-d", "lease-d", "active", 3*time.Hour)

	cands := []Candidate{
		// b：只剩 1 个空闲槽，负载高。
		poolTestCandidate("colab-b", "lease-b", 9, 10, 8.0, 2000),
		// d：9 个空闲槽，负载低，剩余时间更长。
		poolTestCandidate("colab-d", "lease-d", 1, 10, 0.2, 11000),
	}
	adm := m.ColabAdmissionForPool(cands, now, true)
	if !adm.Admitted {
		t.Fatalf("应选中空闲的 active 租约: %+v", adm)
	}
	if adm.Lease.Backend != "colab-d" {
		t.Fatalf("应选中 colab-d，实际选中 %s: %+v", adm.Lease.Backend, adm)
	}
	if adm.ViaPool {
		t.Fatalf("active 租约不应标记 ViaPool: %+v", adm)
	}
	if !strings.Contains(adm.Reason, "pool 最优") {
		t.Fatalf("原因应说明是池内最优: %q", adm.Reason)
	}
}

func TestColabAdmissionForPoolPicksBestScore(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-a"] = poolTestLease("colab-a", "lease-a", "pool", 2*time.Hour)
	m.Colab.Leases["colab-b"] = poolTestLease("colab-b", "lease-b", "pool", 2*time.Hour)

	cands := []Candidate{
		// a：free=2，load/cpu=0.1 → score≈1.82。
		poolTestCandidate("colab-a", "lease-a", 8, 10, 0.2, 11000),
		// b：free=8，load/cpu=0.5 → score≈5.33，应赢。
		poolTestCandidate("colab-b", "lease-b", 2, 10, 1.0, 11000),
	}
	adm := m.ColabAdmissionForPool(cands, now, true)
	if !adm.Admitted || adm.Lease.Backend != "colab-b" {
		t.Fatalf("应选中分数更高的 colab-b: %+v", adm)
	}
	if !adm.ViaPool {
		t.Fatalf("pool 租约应标记 ViaPool: %+v", adm)
	}
}

func TestColabAdmissionForPoolRejectsAll(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	// a：内存用满（95.8% > 85% 门）。
	m.Colab.Leases["colab-a"] = poolTestLease("colab-a", "lease-a", "pool", 2*time.Hour)
	// b：排空中。
	draining := poolTestLease("colab-b", "lease-b", "pool", 2*time.Hour)
	draining.Draining = true
	m.Colab.Leases["colab-b"] = draining

	cands := []Candidate{
		poolTestCandidate("colab-a", "lease-a", 0, 10, 0.2, 500),
		poolTestCandidate("colab-b", "lease-b", 0, 10, 0.2, 11000),
	}
	adm := m.ColabAdmissionForPool(cands, now, true)
	if adm.Admitted {
		t.Fatalf("全部不合格时应拒绝: %+v", adm)
	}
	if !strings.Contains(adm.Reason, "colab-a") || !strings.Contains(adm.Reason, "colab-b") {
		t.Fatalf("拒绝原因应列出每台租约: %q", adm.Reason)
	}
}

// 在途预留应从 free 里扣掉：两台完全相同的租约，给 A 记一笔在途后应选中 B。
func TestColabAdmissionForPoolInflightDeduction(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-a"] = poolTestLease("colab-a", "lease-a", "pool", 2*time.Hour)
	m.Colab.Leases["colab-b"] = poolTestLease("colab-b", "lease-b", "pool", 2*time.Hour)

	if err := m.Colab.ReserveInflight("colab-a", InflightTTL, now); err != nil {
		t.Fatalf("预留写失败: %v", err)
	}
	if got := m.Colab.InflightCounts(now); got["colab-a"] != 1 {
		t.Fatalf("在途计数应为 1: %+v", got)
	}

	cands := []Candidate{
		poolTestCandidate("colab-a", "lease-a", 2, 10, 0.2, 11000),
		poolTestCandidate("colab-b", "lease-b", 2, 10, 0.2, 11000),
	}
	adm := m.ColabAdmissionForPool(cands, now, true)
	if !adm.Admitted || adm.Lease.Backend != "colab-b" {
		t.Fatalf("在途预留后应选中未被占的 colab-b: %+v", adm)
	}
	// 胜出者也被记了一笔在途。
	if got := m.Colab.InflightCounts(now); got["colab-b"] != 1 {
		t.Fatalf("胜出者应被记在途: %+v", got)
	}
}

func TestInflightReserveReleaseTTL(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()

	if err := m.Colab.ReserveInflight("colab-a", InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := m.Colab.ReserveInflight("colab-a", InflightTTL, now); err != nil {
		t.Fatalf("reserve again: %v", err)
	}
	if got := m.Colab.InflightCounts(now); got["colab-a"] != 2 {
		t.Fatalf("两次预留应为 2: %+v", got)
	}
	if err := m.Colab.ReleaseInflight("colab-a"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if got := m.Colab.InflightCounts(now); got["colab-a"] != 1 {
		t.Fatalf("释放一次后应为 1: %+v", got)
	}
	// TTL 过期后不再计数（即使文件里还有条目）。
	if got := m.Colab.InflightCounts(now.Add(InflightTTL + time.Second)); len(got) != 0 {
		t.Fatalf("过期预留不应再计数: %+v", got)
	}
	// 释放到 0 后条目消失，再释放也不报错。
	if err := m.Colab.ReleaseInflight("colab-a"); err != nil {
		t.Fatalf("release to zero: %v", err)
	}
	if err := m.Colab.ReleaseInflight("colab-a"); err != nil {
		t.Fatalf("release absent: %v", err)
	}
	if got := m.Colab.InflightCounts(now); len(got) != 0 {
		t.Fatalf("全部释放后应为空: %+v", got)
	}
}

func TestLiveLeasesForPool(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-a"] = poolTestLease("colab-a", "lease-a", "pool", 2*time.Hour)
	m.Colab.Leases["colab-d"] = poolTestLease("colab-d", "lease-d", "active", 2*time.Hour)
	m.Colab.Leases["colab-w"] = poolTestLease("colab-w", "lease-w", "warm", 2*time.Hour)
	draining := poolTestLease("colab-pd", "lease-pd", "pool", 2*time.Hour)
	draining.Draining = true
	m.Colab.Leases["colab-pd"] = draining
	degraded := poolTestLease("colab-dg", "lease-dg", "active", 2*time.Hour)
	degraded.Degraded = true
	m.Colab.Leases["colab-dg"] = degraded
	expired := poolTestLease("colab-ex", "lease-ex", "pool", -time.Hour)
	m.Colab.Leases["colab-ex"] = expired
	stopped := poolTestLease("colab-st", "lease-st", "pool", 2*time.Hour)
	stopped.Status = "stopped"
	m.Colab.Leases["colab-st"] = stopped

	got := m.Colab.LiveLeasesForPool(now)
	if len(got) != 3 {
		t.Fatalf("应只返回 3 台活租约，实际 %d: %+v", len(got), got)
	}
	if got[0].Backend != "colab-a" || got[1].Backend != "colab-d" || got[2].Backend != "colab-w" {
		t.Fatalf("应按后端名排序返回 a/d/w: %+v", got)
	}
}

func TestPoolScore(t *testing.T) {
	c := poolTestCandidate("colab-a", "lease-a", 2, 10, 0.2, 11000)
	// free=8，load/cpu=0.1 → 8/1.1 ≈ 7.27；已有 2 个会话 ×1.05（P0-5）
	// → ≈ 7.64。
	if got := poolScore(c, 0); got < 7.6 || got > 7.7 {
		t.Fatalf("score=%.2f，应≈7.64（含在用加权）", got)
	}
	// 在途扣 2：free=6 → 6/1.1×1.05 ≈ 5.73。
	if got := poolScore(c, 2); got < 5.7 || got > 5.8 {
		t.Fatalf("在途扣 2 后 score=%.2f，应≈5.73", got)
	}
	// 无容量信号时退回只按负载（在用加权仍生效）。
	c.MaxSessions = 0
	c.FreeSessions = 0
	if got := poolScore(c, 0); got < 0.95 || got > 0.96 {
		t.Fatalf("无容量信号时 score=%.2f，应≈0.91", got)
	}
	// FreeSessions 兜底：5/1.1×1.05 ≈ 4.77。
	c.FreeSessions = 5
	if got := poolScore(c, 0); got < 4.7 || got > 4.8 {
		t.Fatalf("FreeSessions=5 时 score=%.2f，应≈4.77", got)
	}
}

// TestInflightExpiresPerReservation 是在途计数累积 bug 的回归单测：旧实现
// 每次预留都刷新整条目的 TTL，导致 burst 里计数越积越多（实测 colab-c
// 到 14 仍不回落），最终会把空闲租约也算满。新实现每条预留独立到期。
func TestInflightExpiresPerReservation(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	if err := m.Colab.ReserveInflight("colab-a", InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := m.Colab.ReserveInflight("colab-a", InflightTTL, now.Add(50*time.Second)); err != nil {
		t.Fatalf("reserve again: %v", err)
	}
	// T+61 秒：第一条已过期，第二条仍在 → 1。
	if got := m.Colab.InflightCounts(now.Add(61 * time.Second)); got["colab-a"] != 1 {
		t.Fatalf("61 秒后应只剩 1 条，实际 %+v", got)
	}
	// T+111 秒：两条都过期 → 0。
	if got := m.Colab.InflightCounts(now.Add(111 * time.Second)); len(got) != 0 {
		t.Fatalf("111 秒后应全部过期: %+v", got)
	}
}

// —— ROOTFIX-L3FIX2：在途预留的生命周期 ——
//
// 2026-12-02 事故：colab-f 真实 sessions=10 / max_sessions=58，colab-inflight.json
// 里却压着 49–56 条未过期预留，槽位门限把预留折进 Sessions 后 adj.Sessions ≥ 58，
// 池准入整池全拒。预留只在准入成功时记一笔，却没有任何调用方释放（只靠 60s
// TTL），而一次派发在 7 行 colab 上各记一笔、重试又不停记账，TTL 压不住。
//
// 下面三条用例锁死修复后的契约：准入返回预留句柄、调用方交还即归零、反复
// 「准入成功→绑定失败」不会把门限饱和。

// 准入成功时返回预留句柄；交还后计数归零。
func TestColabAdmissionForPoolReservedHandle(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-f"] = poolTestLease("colab-f", "lease-f", "active", 3*time.Hour)

	cands := []Candidate{poolTestCandidate("colab-f", "lease-f", 10, 58, 0.2, 11000)}
	adm, inflight := m.ColabAdmissionForPoolReserved(cands, now, true)
	if !adm.Admitted {
		t.Fatalf("空闲租约应准入: %+v", adm)
	}
	if !strings.HasPrefix(inflight, "colab-f/") {
		t.Fatalf("应返回预留句柄 colab-f，实际 %q", inflight)
	}
	if got := m.Colab.InflightCounts(now); got["colab-f"] != 1 {
		t.Fatalf("准入成功后应记一笔预留: %+v", got)
	}
	m.ReleaseColabInflight(inflight)
	if got := m.Colab.InflightCounts(now); len(got) != 0 {
		t.Fatalf("交还后不应还剩预留: %+v", got)
	}
	// 幂等：再交还一次不能误扣别人的预留。
	if err := m.Colab.ReserveInflight("colab-f", InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	m.ReleaseColabInflight("")
	if got := m.Colab.InflightCounts(now); got["colab-f"] != 1 {
		t.Fatalf("空句柄交还应为 no-op: %+v", got)
	}
}

func TestPoolClaimsReleaseAndRenewOnlyOwnedReservation(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-f"] = poolTestLease("colab-f", "lease-f", "active", 3*time.Hour)
	cands := []Candidate{poolTestCandidate("colab-f", "lease-f", 10, 58, 0.2, 11000)}
	_, first := m.ColabAdmissionForPoolClaimMB(cands, now, true, 123)
	_, second := m.ColabAdmissionForPoolClaimMB(cands, now, true, 456)
	if first == "" || second == "" || first == second {
		t.Fatalf("expected independent claims on one backend, got %q and %q", first, second)
	}
	m.ReleaseColabInflight("colab-f") // old name-only callers cannot release these claims
	if !m.RenewColabInflight(first, now.Add(30*time.Second)) {
		t.Fatal("could not renew first claim")
	}
	m.ReleaseColabInflight(second)
	m.ReleaseColabInflight(second)
	if m.RenewColabInflight(second, now) {
		t.Fatal("released claim renewed a different reservation")
	}
	later := now.Add(70 * time.Second)
	if n := m.Colab.InflightCounts(later)["colab-f"]; n != 1 {
		t.Fatalf("remaining reservations = %d, want 1", n)
	}
	if mb := m.Colab.InflightReservedMB(later)["colab-f"]; mb != 123 {
		t.Fatalf("remaining estimated MB = %d, want 123", mb)
	}
	m.ReleaseColabInflight(first)
	if n := m.Colab.InflightCounts(later)["colab-f"]; n != 0 {
		t.Fatalf("first claim was not released: %d", n)
	}
}

// 拒绝路径不记账（没有中标租约就没有要交还的预留）。
func TestColabAdmissionForPoolRejectHasNoHandle(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-f"] = poolTestLease("colab-f", "lease-f", "active", 3*time.Hour)

	// 58/58 已满：留 1 个保留槽也被吃掉。
	cands := []Candidate{poolTestCandidate("colab-f", "lease-f", 58, 58, 0.2, 11000)}
	adm, inflight := m.ColabAdmissionForPoolReserved(cands, now, true)
	if adm.Admitted {
		t.Fatalf("槽位满时不应准入: %+v", adm)
	}
	if inflight != "" {
		t.Fatalf("拒绝路径不应返回预留句柄，实际 %q", inflight)
	}
	if got := m.Colab.InflightCounts(now); len(got) != 0 {
		t.Fatalf("拒绝路径不应记预留: %+v", got)
	}
}

// 连续 60 次「准入成功→绑定失败」：每次失败后交还预留，门限不能被幻影预留
// 饱和（真实 sessions 一直是 10）。
func TestRepeatedBindFailureDoesNotSaturatePoolGate(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-f"] = poolTestLease("colab-f", "lease-f", "active", 3*time.Hour)
	cands := []Candidate{poolTestCandidate("colab-f", "lease-f", 10, 58, 0.2, 11000)}
	// sessions=10/max=58、保留 1 槽：free 要 > 1 才准入，故最多容得下 46 笔
	// 未过期预留。60 次不交还会在第 47 次开始被拒——正是线上现象。
	for i := 0; i < 60; i++ {
		adm, inflight := m.ColabAdmissionForPoolReserved(cands, now, true)
		if !adm.Admitted {
			t.Fatalf("第 %d 次派发被幻影预留挡住（真实 sessions=10/58，预留=%+v）: %s",
				i+1, m.Colab.InflightCounts(now), adm.Reason)
		}
		// 绑定失败：交还本笔预留。
		m.ReleaseColabInflight(inflight)
	}
	if got := m.Colab.InflightCounts(now); len(got) != 0 {
		t.Fatalf("60 次失败绑定并交还后不应还剩预留: %+v", got)
	}
}

// 对照组（复现原始缺陷）：预留从不交还时，第 47 笔就会把门限吃满，
// 之后任何派发都被拒——这就是 2026-12-02 的「池准入全拒」。
func TestPhantomInflightSaturatesPoolGate(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-f"] = poolTestLease("colab-f", "lease-f", "active", 3*time.Hour)
	cands := []Candidate{poolTestCandidate("colab-f", "lease-f", 10, 58, 0.2, 11000)}

	// 46 笔未释放预留仍能准入。
	for i := 0; i < 46; i++ {
		if err := m.Colab.ReserveInflight("colab-f", InflightTTL, now); err != nil {
			t.Fatalf("reserve: %v", err)
		}
	}
	if adm, _ := m.ColabAdmissionForPoolReserved(cands, now, true); !adm.Admitted {
		t.Fatalf("46 笔预留时应仍可准入: %s", adm.Reason)
	}
	// 第 47 笔把 free 压到保留槽：全拒。
	if err := m.Colab.ReserveInflight("colab-f", InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	adm, inflight := m.ColabAdmissionForPoolReserved(cands, now, true)
	if adm.Admitted {
		t.Fatalf("47 笔未释放预留应把槽位门限吃满（线上现象）: %+v", adm)
	}
	if inflight != "" {
		t.Fatalf("拒绝时不应返回预留句柄: %q", inflight)
	}
	// TTL 到期后自动恢复（兜底仍然有效，只是压不住重试速率）。
	if got := m.Colab.InflightCounts(now.Add(InflightTTL + time.Second)); len(got) != 0 {
		t.Fatalf("TTL 到期后预留应失效: %+v", got)
	}
}

// —— ROOTFIX-L3FIX5：批量派发的打散（sharding）与在途续期 ——
//
// L5R3 验收现象：一次 5~6 个探针的批量派发全落同一台租约
// （DIST {"colab-e":5}），而验收要求 ≥4 个探针落在 ≥3 台租约上。
// 根因有两层，对应下面两组用例：
//  1. 准入是「读在途 → 打分 → 写预留」三步非原子：N 个一次性进程同时进来，
//     每个都读到 0 在途，于是每个都算出同一台最优；
//  2. 打分在没有容量信号（MaxSessions/FreeSessions 都为 0）时完全忽略在途
//     数，预留对决策等于不存在。
// 另外预留 TTL 只有 60s，一次派发在绑定前的工作（下工件、推工作区、传 env）
// 可以超过它，过期后 burst 又看不见彼此——续期用例锁住这条。

// 并发 burst：6 路同时 claim，3 台健康租约必须摊开（≥3 台、每台 ≤2 个）。
func TestPoolClaimSpreadsConcurrentBurst(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	names := []string{"colab-e", "colab-f", "colab-g"}
	for _, n := range names {
		m.Colab.Leases[n] = poolTestLease(n, "lease-"+n[len(n)-1:], "active", 3*time.Hour)
	}
	// 三台完全同构（同会话数、同负载）——线上 colab-e/f/g 就是这个形状，
	// 唯一的区分信号只能是「刚被谁占了」。
	var cands []Candidate
	for _, n := range names {
		cands = append(cands, poolTestCandidate(n, "lease-"+n[len(n)-1:], 0, 0, 0.2, 11000))
	}

	const burst = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[string]int{}
	var handles []string
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			adm, inflight := m.ColabAdmissionForPoolClaim(cands, time.Now(), true)
			mu.Lock()
			defer mu.Unlock()
			if !adm.Admitted {
				t.Errorf("burst 里的派发不应被拒: %s", adm.Reason)
				return
			}
			got[adm.Lease.Backend]++
			if !strings.HasPrefix(inflight, adm.Lease.Backend+"/") {
				t.Errorf("预留句柄 %q 应与中标租约 %q 一致", inflight, adm.Lease.Backend)
			}
			handles = append(handles, inflight)
		}()
	}
	wg.Wait()
	if len(got) < 3 {
		t.Fatalf("6 路 burst 应摊到 ≥3 台租约，实际 DIST %v", got)
	}
	for name, n := range got {
		if n > 2 {
			t.Fatalf("%s 落了 %d 路，均匀打散时每台 ≤2 路: DIST %v", name, n, got)
		}
	}
	total := 0
	for _, n := range m.Colab.InflightCounts(time.Now()) {
		total += n
	}
	if total != burst {
		t.Fatalf("6 路派发应留下 %d 笔预留，实际 %+v", burst, m.Colab.InflightCounts(time.Now()))
	}
	for _, h := range handles {
		m.ReleaseColabInflight(h)
	}
	if got := m.Colab.InflightCounts(time.Now()); len(got) != 0 {
		t.Fatalf("全部交还后不应还剩预留: %+v", got)
	}
	_ = now
}

// 对照组（复现原始缺陷）：非原子的读-评-写路径在并发下会 herd 到同一台。
func TestPoolAdmissionReservedHerdsUnderBurst(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	names := []string{"colab-e", "colab-f", "colab-g"}
	var cands []Candidate
	for _, n := range names {
		m.Colab.Leases[n] = poolTestLease(n, "lease-"+n[len(n)-1:], "active", 3*time.Hour)
		cands = append(cands, poolTestCandidate(n, "lease-"+n[len(n)-1:], 0, 0, 0.2, 11000))
	}
	// 三轮各 1 次、每轮后不交还：非原子路径只看「已有预留」，串行时能摊开；
	// 但并发同一瞬间进来时，大家读到同一份快照 → 全落 colab-e（名字定序）。
	const n = 6
	snapshot := m.Colab.InflightCounts(time.Now()) // 都是 0
	if len(snapshot) != 0 {
		t.Fatalf("初始不应有预留: %+v", snapshot)
	}
	// 用同一份快照模拟并发（这正是非原子路径的病根）。
	res := m.poolDecide(cands, snapshot, time.Now(), true)
	if len(res.admitted) == 0 {
		t.Fatalf("三台空闲租约都应通过: %+v", res.rejects)
	}
	best := res.admitted[0].cand.Name
	for i := 0; i < n; i++ {
		// 同一快照下每次决策都是同一台。
		if got := m.poolDecide(cands, snapshot, time.Now(), true).admitted[0].cand.Name; got != best {
			t.Fatalf("同一快照下应稳定选中同一台（herd 的成因）: %s", got)
		}
	}
}

// 没有容量信号时，在途数必须影响打分：串行 claim 6 次也要摊开。
func TestPoolClaimCountsInflightWithoutCapacitySignal(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	names := []string{"colab-e", "colab-f", "colab-g"}
	var cands []Candidate
	for _, n := range names {
		m.Colab.Leases[n] = poolTestLease(n, "lease-"+n[len(n)-1:], "active", 3*time.Hour)
		// Sessions/MaxSessions/FreeSessions 全 0：没有槽位信号。
		c := poolTestCandidate(n, "lease-"+n[len(n)-1:], 0, 0, 0.2, 11000)
		c.MaxSessions = 0
		cands = append(cands, c)
	}
	got := map[string]int{}
	for i := 0; i < 6; i++ {
		adm, inflight := m.ColabAdmissionForPoolClaim(cands, time.Now(), true)
		if !adm.Admitted {
			t.Fatalf("第 %d 次派发被拒: %s", i, adm.Reason)
		}
		got[adm.Lease.Backend]++
		if inflight == "" {
			t.Fatalf("第 %d 次派发没有预留句柄", i)
		}
	}
	if len(got) < 3 {
		t.Fatalf("无容量信号时 6 次派发仍应摊到 ≥3 台，实际 DIST %v", got)
	}
	// 打分本身：在途越多分越低。
	c := cands[0]
	if poolScore(c, 0) <= poolScore(c, 1) {
		t.Fatalf("在途数必须降低分数: %v vs %v", poolScore(c, 0), poolScore(c, 1))
	}
}

// 续期：条数不变、到期时间后移；预留已不在时不凭空造一笔。
func TestInflightRenewKeepsCountAndExtends(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	if ok, err := m.Colab.RenewInflight("colab-f", InflightTTL, now); err != nil || ok {
		t.Fatalf("没有预留时续期应返回 ok=false, err=nil: ok=%v err=%v", ok, err)
	}
	if err := m.Colab.ReserveInflight("colab-f", InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	// T+40s 续期：原到期 T+60s 被后移，条数仍是 1。
	if ok, err := m.Colab.RenewInflight("colab-f", InflightTTL, now.Add(40*time.Second)); err != nil || !ok {
		t.Fatalf("续期失败: ok=%v err=%v", ok, err)
	}
	if got := m.Colab.InflightCounts(now.Add(80 * time.Second))["colab-f"]; got != 1 {
		t.Fatalf("续期后 T+80s 应仍算 1 笔在途（旧实现此时已过期）: %d", got)
	}
	// 连续 5 次也不能把条数堆起来。
	for i := 0; i < 5; i++ {
		if ok, err := m.Colab.RenewInflight("colab-f", InflightTTL, now.Add(50*time.Second)); err != nil || !ok {
			t.Fatalf("第 %d 次续期失败: ok=%v err=%v", i, ok, err)
		}
	}
	if got := m.Colab.InflightCounts(now.Add(51 * time.Second))["colab-f"]; got != 1 {
		t.Fatalf("反复续期不应增加条数，实际 %d", got)
	}
	// 交还后不能再续期（避免给已结束的派发凭空记账）。
	m.ReleaseColabInflight("colab-f")
	if ok, _ := m.Colab.RenewInflight("colab-f", InflightTTL, now.Add(55*time.Second)); ok {
		t.Fatal("已交还的预留不应能续期")
	}
	if got := m.Colab.InflightCounts(now.Add(56 * time.Second)); len(got) != 0 {
		t.Fatalf("交还 + 续期失败后不应有预留: %+v", got)
	}
}

func TestPoolScorePrefersStableAndBusyLeases(t *testing.T) {
	now := int64(1_800_000_000)
	base := colabCandidate("colab", 2*time.Hour)
	base.LeaseStarted = 0
	base.Sessions = 0

	fresh := base
	fresh.LeaseStarted = now - 60 // 刚 READY 的空闲新租约

	old := base
	old.LeaseStarted = now - 1200 // 已稳定 20 分钟

	busy := old
	// 多一个会话、同时多一个槽位：free 不变，只比较“在用加权”。
	busy.Sessions = 1
	busy.MaxSessions++

	unknown := base // 旧租约文件没有 started

	if got, want := poolScoreAt(fresh, 0, now), poolScoreAt(base, 0, now)*0.8; !almostEqual(got, want) {
		t.Fatalf("fresh idle lease should be down-weighted: got %v want %v", got, want)
	}
	if poolScoreAt(old, 0, now) <= poolScoreAt(fresh, 0, now) {
		t.Fatalf("stable lease must outrank fresh idle lease: old=%v fresh=%v",
			poolScoreAt(old, 0, now), poolScoreAt(fresh, 0, now))
	}
	if poolScoreAt(busy, 0, now) <= poolScoreAt(old, 0, now) {
		t.Fatalf("busy lease must outrank idle lease: busy=%v idle=%v",
			poolScoreAt(busy, 0, now), poolScoreAt(old, 0, now))
	}
	if got, want := poolScoreAt(unknown, 0, now), poolScoreAt(base, 0, now); !almostEqual(got, want) {
		t.Fatalf("unknown age must not be adjusted: got %v want %v", got, want)
	}
}

func almostEqual(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 1e-9
}
