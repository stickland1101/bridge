package sched

import (
	"math"
	"testing"
	"time"
)

// 档位权重：T1..T4 按设计折损；缺失/未知一律 1.0（向后兼容，不报错）。
func TestCostTierWeightFallback(t *testing.T) {
	cases := map[string]float64{
		"T1": 1.0, "t1": 1.0, " T2 ": 0.85,
		"T3": 0.6, "T4": 0.3,
		"": 1.0, "T9": 1.0, "unknown": 1.0,
	}
	for tier, want := range cases {
		if got := tierWeight(tier); got != want {
			t.Errorf("tierWeight(%q)=%v, want %v", tier, got, want)
		}
	}
}

// provider 权重：colab 基线 1.0；kaggle/modelscope 常数预留但影子模式不生效。
func TestCostProviderWeightShadowReserved(t *testing.T) {
	// 常数表保留设计值（供回标对照）。
	if providerWeightTable(LeaseKindKaggle) != providerWeightKaggle {
		t.Fatalf("kaggle 预留权重常数丢失")
	}
	if providerWeightTable(LeaseKindModelScope) != providerWeightModelScope {
		t.Fatalf("modelscope 预留权重常数丢失")
	}
	// 影子模式实际参与打分：所有 provider 取基线 1.0（kaggle/modelscope 不生效）。
	for _, kind := range []string{LeaseKindColab, LeaseKindKaggle, LeaseKindModelScope} {
		if got := providerWeightShadow(kind); got != 1.0 {
			t.Errorf("影子模式 providerWeightShadow(%q)=%v, want 1.0", kind, got)
		}
	}
}

// τ：colab 分钟级、modelscope 168s、kaggle 占位同 colab 量级。
func TestCostTauByProvider(t *testing.T) {
	if got := tauMin(LeaseKindColab); got != 1.0 {
		t.Errorf("colab tau=%v, want 1.0", got)
	}
	if got := tauMin(LeaseKindModelScope); math.Abs(got-168.0/60.0) > 1e-9 {
		t.Errorf("modelscope tau=%v, want 168s", got)
	}
	if got := tauMin(LeaseKindKaggle); got != tauColabMin {
		t.Errorf("kaggle tau=%v, want %v", got, tauColabMin)
	}
}

// 成本分项逐项核对：τ + 排队 + 危害惩罚 + 冷启动惩罚 - 打包奖励 - 存活增益。
func TestCostScoreBreakdown(t *testing.T) {
	now := time.Now()
	c := colabCandidate("colab-a", 3*time.Hour)
	c.CPU = 2
	c.Load1 = 0.4
	c.Sessions = 3
	c.MaxSessions = 10
	c.Tier = "T1"
	// busy 且已活过 45 分钟护栏 -> 长寿段危害、受护栏保护。
	c.LeaseStartedAt = now.Add(-60 * time.Minute).Unix()

	b := costScore(c, 1, now)

	if b.Slots != 6 { // MaxSessions-Sessions-inflight = 10-3-1
		t.Errorf("slots=%d, want 6", b.Slots)
	}
	if !b.Busy || !b.Guardrailed {
		t.Errorf("busy/guardrailed 应为 true: busy=%v guardrailed=%v", b.Busy, b.Guardrailed)
	}
	if b.HazardPerMin != hazardSurvivorPerMin {
		t.Errorf("hazard=%v, want %v", b.HazardPerMin, hazardSurvivorPerMin)
	}
	// 期望有效分钟 = 剩余期望存活（危害倒数封顶）× 槽位；租约剩 ~180min 封顶。
	if b.ExpectedEffectiveMin < 179.9*6 || b.ExpectedEffectiveMin > 180.1*6 {
		t.Errorf("eff_min=%v, want ~%.1f..%.1f", b.ExpectedEffectiveMin, 179.9*6, 180.1*6)
	}
	if b.SurvivalGain != b.ExpectedEffectiveMin {
		t.Errorf("SurvivalGain 应等于 ExpectedEffectiveMin")
	}
	if b.TauCost != tauColabMin {
		t.Errorf("tau=%v, want %v", b.TauCost, tauColabMin)
	}
	if math.Abs(b.QueueCost-0.2) > 1e-9 {
		t.Errorf("queue=%v, want 0.2", b.QueueCost)
	}
	if b.HazardPenalty != uncheckpointedLossMin {
		t.Errorf("hazard_pen=%v, want %v", b.HazardPenalty, uncheckpointedLossMin)
	}
	if b.ColdStartPenalty != 0 {
		t.Errorf("busy 租约不应有冷启动惩罚: %v", b.ColdStartPenalty)
	}
	if math.Abs(b.PackReward-0.2*3) > 1e-9 {
		t.Errorf("pack=%v, want 0.6", b.PackReward)
	}
	if b.TierWeight != 1.0 || b.ProviderWeight != 1.0 {
		t.Errorf("weights tier=%v provider=%v, want 1/1", b.TierWeight, b.ProviderWeight)
	}
	wantNet := b.SurvivalGain - (b.TauCost + b.QueueCost + b.HazardPenalty + b.ColdStartPenalty) + b.PackReward
	if math.Abs(b.Score-wantNet) > 1e-6 {
		t.Errorf("score=%v, want %v", b.Score, wantNet)
	}
	// 旧分对照：free/(1+load) = 6/(1+0.2) = 5.0；P0-5 对在用租约
	// （Sessions=3）×1.05，现行 poolScore = 5.25。
	if math.Abs(b.OldScore-5.25) > 1e-9 {
		t.Errorf("old_score=%v, want 5.25", b.OldScore)
	}
}

// 冷启动惩罚：会话冷（Sessions==0）才付；打包奖励：有会话才享。
func TestCostColdStartAndPack(t *testing.T) {
	now := time.Now()
	cold := colabCandidate("colab-cold", 3*time.Hour)
	cold.Sessions = 0
	cold.MaxSessions = 10
	b := costScore(cold, 0, now)
	if b.ColdStartPenalty != coldStartPenaltyMin {
		t.Errorf("冷租约应有冷启动惩罚: %v", b.ColdStartPenalty)
	}
	if b.PackReward != 0 {
		t.Errorf("冷租约不应有打包奖励: %v", b.PackReward)
	}
}

// H1 复验 V5 硬约束#1：busy 且已活过 45 分钟护栏的租约受保护，不因空闲
// 危害被降权；空闲短命租约按空闲危害降权。
func TestCostGuardrailBusyLongNotDemoted(t *testing.T) {
	now := time.Now()

	busyOld := colabCandidate("colab-busy", 3*time.Hour)
	busyOld.Sessions = 3
	busyOld.MaxSessions = 10
	busyOld.LeaseStartedAt = now.Add(-46 * time.Minute).Unix()

	idleShort := colabCandidate("colab-idle", 3*time.Hour)
	idleShort.Sessions = 0
	idleShort.MaxSessions = 10
	idleShort.LeaseStartedAt = now.Add(-2 * time.Minute).Unix()

	busyOldC := costScore(busyOld, 0, now)
	idleShortC := costScore(idleShort, 0, now)

	if !busyOldC.Guardrailed {
		t.Fatalf("busy 且活过 45 分钟应命中护栏")
	}
	if busyOldC.HazardPerMin != hazardSurvivorPerMin {
		t.Errorf("护栏后应取长寿段危害 %v，实际 %v", hazardSurvivorPerMin, busyOldC.HazardPerMin)
	}
	if idleShortC.HazardPerMin <= busyOldC.HazardPerMin {
		t.Errorf("空闲短命危害(%v)应高于受护栏忙碌长活(%v)",
			idleShortC.HazardPerMin, busyOldC.HazardPerMin)
	}
	// 空闲短命租约必须排在忙碌长活租约之后。
	if idleShortC.Score >= busyOldC.Score {
		t.Errorf("空闲短命 score(%v) 应低于忙碌长活(%v)", idleShortC.Score, busyOldC.Score)
	}
}

// 同负载下危害低者优先（两个 busy 租约，年龄跨越 15 分钟长寿阈值）。
func TestCostLowerHazardWinsSameLoad(t *testing.T) {
	now := time.Now()
	young := colabCandidate("colab-young", 10*time.Hour)
	young.Sessions = 3
	young.MaxSessions = 10
	young.CPU = 2
	young.Load1 = 0.4
	young.LeaseStartedAt = now.Add(-5 * time.Minute).Unix() // 未过 15min -> 忙碌危害

	old := colabCandidate("colab-old", 10*time.Hour)
	old.Sessions = 3
	old.MaxSessions = 10
	old.CPU = 2
	old.Load1 = 0.4
	old.LeaseStartedAt = now.Add(-20 * time.Minute).Unix() // 过 15min -> 长寿段低危害

	youngC := costScore(young, 0, now)
	oldC := costScore(old, 0, now)
	if oldC.HazardPerMin >= youngC.HazardPerMin {
		t.Fatalf("长寿段危害(%v)应低于忙碌中位危害(%v)", oldC.HazardPerMin, youngC.HazardPerMin)
	}
	if oldC.Score <= youngC.Score {
		t.Errorf("同负载下危害低者应优先：old=%v young=%v", oldC.Score, youngC.Score)
	}
}

// 影子开关关闭：CostBreakdownFor 返回 enabled=false 且 Score==OldScore（逐字一致）。
func TestCostShadowDisabledScoreEqualsOld(t *testing.T) {
	p := testPolicy() // DefaultPolicy: Floor.IncludeLeasedPools=false
	if p.Floor.IncludesLeasedPools() {
		t.Fatal("默认策略不应开启 include_leased_pools")
	}
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	c := colabCandidate("colab-a", 3*time.Hour)
	c.Sessions = 3
	c.MaxSessions = 10
	c.CPU = 2
	c.Load1 = 0.4
	c.LeaseStartedAt = now.Add(-60 * time.Minute).Unix()

	b, enabled := m.CostBreakdownFor(c, now)
	if enabled {
		t.Fatal("开关关闭时不应 enabled")
	}
	if b.Score != b.OldScore {
		t.Errorf("开关关闭时 Score(%v) 必须等于 OldScore(%v)", b.Score, b.OldScore)
	}
	if want := poolScore(c, 0); b.OldScore != want {
		t.Errorf("OldScore(%v) 必须等于现行 poolScore(%v)", b.OldScore, want)
	}
}

// 影子开关关闭：poolDecide 的排序与打分必须与现行 poolScore 逐字一致。
func TestPoolDecideShadowOffOrderUnchanged(t *testing.T) {
	p := testPolicy()
	if p.Floor.IncludesLeasedPools() {
		t.Fatal("默认策略不应开启 include_leased_pools")
	}
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	cands := []Candidate{
		poolTestCandidate("colab-a", "lease-a", 1, 10, 0.2, 11000),
		poolTestCandidate("colab-b", "lease-b", 4, 10, 0.4, 11000),
	}
	for _, n := range []string{"colab-a", "colab-b"} {
		m.Colab.Leases[n] = poolTestLease(n, "lease-"+n[len(n)-1:], "active", 3*time.Hour)
	}
	res := m.poolDecide(cands, nil, now, true)
	if len(res.admitted) != 2 {
		t.Fatalf("两台都应通过: %+v", res.rejects)
	}
	for _, ps := range res.admitted {
		if want := poolScore(ps.cand, 0); ps.score != want {
			t.Errorf("%s score=%v, want 现行 poolScore=%v", ps.cand.Name, ps.score, want)
		}
		if ps.cost.Score != 0 {
			t.Errorf("开关关闭时不应填充 cost 分项: %+v", ps.cost)
		}
	}
	// 现行口径下 colab-a（free 9）应排在 colab-b（free 6）之前。
	if res.admitted[0].cand.Name != "colab-a" {
		t.Fatalf("现行口径应选 colab-a，实际 %s", res.admitted[0].cand.Name)
	}
}

// 影子开关开启：poolDecide 改用广义成本排序，且填充 cost 分项。
// 关键对照：现行口径选空闲多但短命的 colab-idle；成本口径选忙碌长活的
// colab-busy（受护栏保护、期望有效分钟高）。
func TestPoolDecideShadowOnUsesCostOrder(t *testing.T) {
	p := testPolicy()
	p.Floor.IncludeLeasedPools = boolPtr(true)
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()

	idle := poolTestCandidate("colab-idle", "lease-idle", 0, 10, 0.2, 11000)
	idle.LeaseStartedAt = now.Add(-2 * time.Minute).Unix() // 空闲短命

	busy := poolTestCandidate("colab-busy", "lease-busy", 3, 10, 0.2, 11000)
	busy.LeaseStartedAt = now.Add(-60 * time.Minute).Unix() // 忙碌长活，过护栏

	m.Colab.Leases["colab-idle"] = poolTestLease("colab-idle", "lease-idle", "active", 3*time.Hour)
	m.Colab.Leases["colab-busy"] = poolTestLease("colab-busy", "lease-busy", "active", 3*time.Hour)

	cands := []Candidate{idle, busy}

	// 现行口径（直接调 poolScore）：空闲多的 colab-idle 分更高。
	if poolScore(idle, 0) <= poolScore(busy, 0) {
		t.Fatalf("前提不成立：现行口径应偏好空闲多的 colab-idle")
	}

	res := m.poolDecide(cands, nil, now, true)
	if len(res.admitted) != 2 {
		t.Fatalf("两台都应通过: %+v", res.rejects)
	}
	for _, ps := range res.admitted {
		if ps.cost.Score == 0 {
			t.Errorf("%s 开关开启时应填充 cost 分项", ps.cand.Name)
		}
		if ps.score != ps.cost.Score {
			t.Errorf("%s score 应等于广义成本分: %v vs %v", ps.cand.Name, ps.score, ps.cost.Score)
		}
	}
	if res.admitted[0].cand.Name != "colab-busy" {
		t.Fatalf("成本口径应选忙碌长活 colab-busy，实际 %s", res.admitted[0].cand.Name)
	}
}

// 影子日志（CostBreakdownFor）不影响决策：同一候选多次计算分数稳定。
func TestCostBreakdownForPure(t *testing.T) {
	p := testPolicy()
	p.Floor.IncludeLeasedPools = boolPtr(true)
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	c := colabCandidate("colab-a", 3*time.Hour)
	c.Sessions = 2
	c.MaxSessions = 10
	c.LeaseStartedAt = now.Add(-30 * time.Minute).Unix()

	b1, e1 := m.CostBreakdownFor(c, now)
	b2, e2 := m.CostBreakdownFor(c, now)
	if !e1 || !e2 {
		t.Fatalf("开关开启时应 enabled")
	}
	if b1.Score != b2.Score {
		t.Errorf("同一候选打分应稳定: %v vs %v", b1.Score, b2.Score)
	}
}
