package sched

import (
	"strings"
	"testing"
	"time"
)

func TestParsePinLease(t *testing.T) {
	p, err := ParsePinLease("colab-d:rt-123:7")
	if err != nil || p.Backend != "colab-d" || p.RuntimeID != "rt-123" || p.Generation != 7 {
		t.Fatalf("parse err=%v p=%+v", err, p)
	}
	if _, err := ParsePinLease("colab-d:rt:0"); err == nil {
		t.Fatal("代次 0 应报错（代次必填）")
	}
	if _, err := ParsePinLease("colab-d"); err == nil {
		t.Fatal("缺代次应报错")
	}
	if p, err := ParsePinLease(""); err != nil || p.Valid() {
		t.Fatal("空串应返回空 pin 且 Valid=false")
	}
	// runtime_id 含冒号：按首尾冒号切分，中间整体是 runtime_id。
	p, err = ParsePinLease("colab-d:rt:with:colon:9")
	if err != nil || p.RuntimeID != "rt:with:colon" || p.Generation != 9 {
		t.Fatalf("含冒号 runtime_id 解析错: %+v err=%v", p, err)
	}
}

func TestPinLeaseMatchGeneration(t *testing.T) {
	l := ColabLease{Backend: "colab-d", ID: "rt-1", Generation: 3}
	pin := PinLease{Backend: "colab-d", RuntimeID: "rt-1", Generation: 3}
	if ok, _ := PinMatchesLease(pin, l); !ok {
		t.Fatal("三项一致应命中")
	}
	pin2 := PinLease{Backend: "colab-d", RuntimeID: "rt-1", Generation: 4}
	if ok, why := PinMatchesLease(pin2, l); ok || !strings.Contains(why, "generation") {
		t.Fatalf("代次不符应不命中且原因含 generation: ok=%v why=%q", ok, why)
	}
	// 旧文件无 generation：回退 updated 当代次。
	legacy := ColabLease{Backend: "colab-d", ID: "rt-1", Updated: 1700000000}
	pin3 := PinLease{Backend: "colab-d", RuntimeID: "rt-1", Generation: 1700000000}
	if ok, _ := PinMatchesLease(pin3, legacy); !ok {
		t.Fatal("旧文件应以 updated 为代次命中")
	}
}

func TestFilterLeasesForPinStrict(t *testing.T) {
	leases := []ColabLease{
		{Backend: "colab-a", ID: "ra", Generation: 1},
		{Backend: "colab-d", ID: "rd", Generation: 5},
	}
	pin := PinLease{Backend: "colab-d", RuntimeID: "rd", Generation: 5}
	kept, dropped, code := FilterLeasesForPinStrict(leases, pin)
	if len(kept) != 1 || kept[0].Backend != "colab-d" || code != WaitReasonPinMismatch && len(dropped) == 0 {
		t.Fatalf("应只留 colab-d: kept=%v dropped=%v code=%s", kept, dropped, code)
	}
	// 代次不符：全部过滤，码为 pin_generation_mismatch。
	pinBad := PinLease{Backend: "colab-d", RuntimeID: "rd", Generation: 6}
	kept, dropped, code = FilterLeasesForPinStrict(leases, pinBad)
	if len(kept) != 0 || code != WaitReasonPinGeneration || len(dropped) == 0 {
		t.Fatalf("代次不符应全过滤且 code=pin_generation_mismatch: kept=%v code=%s", kept, code)
	}
}

// 池决策 strict：候选过滤为 pin 租约；硬门不过时拒绝原因与码带 pin。
func TestPoolDecidePinStrictHitAndGate(t *testing.T) {
	now := time.Now()
	m := &Manager{Policy: DefaultPolicy()}
	m.Colab = &ColabRuntimeState{}
	cands := []Candidate{
		{Name: "colab-a", Healthy: true, Kind: LeaseKindColab, RuntimeID: "ra", LeaseStatus: "active",
			LeaseExpiresAt: now.Add(2 * time.Hour).Unix(), MaxSessions: 4, Sessions: 0, CPU: 4, Load1: 0.1},
		{Name: "colab-d", Healthy: true, Kind: LeaseKindColab, RuntimeID: "rd", LeaseStatus: "active",
			LeaseExpiresAt: now.Add(2 * time.Hour).Unix(), MaxSessions: 4, Sessions: 0, CPU: 4, Load1: 0.1},
	}
	pin := &PinLease{Backend: "colab-d", RuntimeID: "rd", Generation: 1}
	res := m.poolDecidePin(cands, nil, now, true, pin, PinModeStrict, 0)
	if len(res.admitted) != 1 || res.admitted[0].cand.Name != "colab-d" {
		t.Fatalf("strict 应只准入 colab-d: %+v", res.admitted)
	}
	if len(res.rejects) == 0 || !strings.Contains(res.rejects[0], "pin") {
		t.Fatalf("被过滤的 colab-a 应带 pin 原因: %v", res.rejects)
	}
	// pin 目标硬门不过（租约临期）：整池拒绝，原因带 pin 且码为硬门码。
	cands[1].LeaseExpiresAt = now.Add(30 * time.Second).Unix() // < MinRemainingS
	res = m.poolDecidePin(cands, nil, now, true, pin, PinModeStrict, 0)
	if len(res.admitted) != 0 {
		t.Fatalf("pin 目标临期应整池拒绝: %+v", res.admitted)
	}
	if !strings.Contains(res.pinNote, "strict pin") || res.rejectCode == "" {
		t.Fatalf("拒绝应带 pinNote 与原因码: note=%q code=%s", res.pinNote, res.rejectCode)
	}
}

// 代次不符：strict 失败（pin_generation_mismatch），prefer 降级（无奖励、pinNote 记录）。
func TestPoolDecidePinGenerationMismatch(t *testing.T) {
	now := time.Now()
	m := &Manager{Policy: DefaultPolicy()}
	m.Colab = &ColabRuntimeState{}
	cands := []Candidate{
		{Name: "colab-d", Healthy: true, Kind: LeaseKindColab, RuntimeID: "rd", LeaseStatus: "active",
			LeaseExpiresAt: now.Add(2 * time.Hour).Unix(), MaxSessions: 4, Sessions: 0, CPU: 4, Load1: 0.1},
	}
	pin := &PinLease{Backend: "colab-d", RuntimeID: "rd", Generation: 99} // 租约 effective gen=1
	res := m.poolDecidePin(cands, nil, now, true, pin, PinModeStrict, 0)
	if len(res.admitted) != 0 || res.rejectCode != WaitReasonPinGeneration {
		t.Fatalf("strict 代次不符应失败且 code=pin_generation_mismatch: %+v code=%s", res.admitted, res.rejectCode)
	}
	res = m.poolDecidePin(cands, nil, now, true, pin, PinModePrefer, 5.0)
	if len(res.admitted) != 1 {
		t.Fatalf("prefer 代次不符应降级仍准入: %+v", res.admitted)
	}
	if res.admitted[0].cand.PinAffinity != 0 {
		t.Fatal("代次不符时 prefer 不应给奖励")
	}
	if !strings.Contains(res.pinNote, "失效") {
		t.Fatalf("prefer 降级应记 pinNote: %q", res.pinNote)
	}
}

// prefer：命中 pin 的候选拿奖励且在广义成本中成为新成本项（不改其它项）。
func TestPoolDecidePinPreferAffinity(t *testing.T) {
	now := time.Now()
	m := &Manager{Policy: DefaultPolicy()}
	m.Colab = &ColabRuntimeState{}
	mk := func(name string) Candidate {
		return Candidate{Name: name, Healthy: true, Kind: LeaseKindColab, RuntimeID: "r-" + name,
			LeaseStatus: "active", LeaseExpiresAt: now.Add(2 * time.Hour).Unix(),
			MaxSessions: 4, Sessions: 0, CPU: 4, Load1: 0.1}
	}
	cands := []Candidate{mk("colab-a"), mk("colab-d")}
	pin := &PinLease{Backend: "colab-d", RuntimeID: "r-colab-d", Generation: 1}
	res := m.poolDecidePin(cands, nil, now, true, pin, PinModePrefer, 2.0)
	if len(res.admitted) != 2 {
		t.Fatalf("prefer 不缩候选: %d", len(res.admitted))
	}
	var dScore, aScore float64
	for _, a := range res.admitted {
		if a.cand.Name == "colab-d" {
			dScore = a.score
		} else {
			aScore = a.score
		}
	}
	if dScore <= aScore {
		t.Fatalf("prefer 下 pin 目标应因奖励胜出: d=%.3f a=%.3f", dScore, aScore)
	}
	// 广义成本开启时奖励体现在 CostBreakdown.PinAffinityBonus。
	m.Policy.Floor.IncludeLeasedPools = boolPtr(true)
	res = m.poolDecidePin(cands, nil, now, true, pin, PinModePrefer, 2.0)
	for _, a := range res.admitted {
		if a.cand.Name == "colab-d" && a.cost.PinAffinityBonus != 2.0 {
			t.Fatalf("pin 目标的 PinAffinityBonus 应为 2.0，实际 %.2f", a.cost.PinAffinityBonus)
		}
		if a.cand.Name == "colab-a" && a.cost.PinAffinityBonus != 0 {
			t.Fatal("非 pin 目标 PinAffinityBonus 应为 0")
		}
	}
}

// RUL 护栏对 pin 同样生效：busy 且已活过 45 分钟的 pin 目标仍受护栏保护
// （危害率取长寿段，不被按空闲降权）；pin 不改变护栏判定。
func TestPinDoesNotBreakRULGuardrail(t *testing.T) {
	now := time.Now()
	started := now.Add(-60 * time.Minute).Unix() // 已活 60 分钟
	c := Candidate{Name: "colab-d", Kind: LeaseKindColab, RuntimeID: "rd",
		LeaseStatus: "active", LeaseStartedAt: started, LeaseExpiresAt: now.Add(2 * time.Hour).Unix(),
		Sessions: 2, MaxSessions: 4, CPU: 4, Load1: 1.0, PinAffinity: 2.0}
	b := costScore(c, 0, now)
	if !b.Guardrailed || b.HazardPerMin != hazardSurvivorPerMin {
		t.Fatalf("pin 目标命中 RUL 护栏后仍应取长寿段危害率: %+v", b)
	}
	// 将死租约（剩余 < DrainBeforeS）的 pin 不被护栏放行：硬门照常拦下。
	c.LeaseExpiresAt = now.Add(60 * time.Second).Unix()
	b2 := costScore(c, 0, now)
	if b2.ExpectedSurvivalMin > 1.0+1e-9 {
		t.Fatalf("将死租约的期望存活应按剩余时间封顶: %.3f", b2.ExpectedSurvivalMin)
	}
}

// probe 模式：只记录观测，不过滤、不加奖励。
func TestPoolDecidePinProbe(t *testing.T) {
	now := time.Now()
	m := &Manager{Policy: DefaultPolicy()}
	m.Colab = &ColabRuntimeState{}
	cands := []Candidate{
		{Name: "colab-a", Healthy: true, Kind: LeaseKindColab, RuntimeID: "ra", LeaseStatus: "active",
			LeaseExpiresAt: now.Add(2 * time.Hour).Unix(), MaxSessions: 4, Sessions: 0, CPU: 4, Load1: 0.1},
		{Name: "colab-d", Healthy: true, Kind: LeaseKindColab, RuntimeID: "rd", LeaseStatus: "active",
			LeaseExpiresAt: now.Add(2 * time.Hour).Unix(), MaxSessions: 4, Sessions: 0, CPU: 4, Load1: 0.1},
	}
	pin := &PinLease{Backend: "colab-d", RuntimeID: "rd", Generation: 1}
	res := m.poolDecidePin(cands, nil, now, true, pin, PinModeProbe, 5.0)
	if len(res.admitted) != 2 {
		t.Fatalf("probe 不应过滤候选: %d", len(res.admitted))
	}
	for _, a := range res.admitted {
		if a.cand.PinAffinity != 0 {
			t.Fatal("probe 不应加奖励")
		}
	}
	if !strings.Contains(res.pinNote, "probe") {
		t.Fatalf("probe 应有观测记录: %q", res.pinNote)
	}
}

// 回归：单冒号/空段的非法 pin 串必须报错而不是 panic。
func TestParsePinLeaseMalformed(t *testing.T) {
	for _, s := range []string{"colab-d", "colab-d:", ":lease:3", "colab-d:lease", "a:b:xyz", "a:b:-1"} {
		if _, err := ParsePinLease(s); err == nil {
			t.Fatalf("非法串 %q 应报错", s)
		}
	}
}
