package dash

// 阶段 4（探活分级 + 事件化推送）的单测。
//
// 覆盖三件事：
//  1. 分档边界：priority 阈值与规则顺序（colab 先命中 low）；
//  2. 分档可配置：默认 5/15/30，JSON 文件能覆盖且缺项沿用默认；
//  3. 事件化：状态没变不推全量（指纹不变 → rev 不变 → 回增量），
//     后端状态一变就推全量；并给一份“探活请求量降幅”的可复现计数。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeTierBoundaries(t *testing.T) {
	p := DefaultProbeTierPolicy().normalized()
	cases := []struct {
		name string
		kind string
		prio int
		want ProbeTier
	}{
		{"a", "server", 25, ProbeTierCritical},
		{"b", "server", 20, ProbeTierCritical}, // 边界：>=20 是关键
		{"c", "server", 19, ProbeTierNormal},   // 边界：19 掉到普通
		{"d", "server", 10, ProbeTierNormal},   // 边界：>=10 是普通
		{"e", "server", 9, ProbeTierLow},       // 边界：9 是低
		{"f", "", 0, ProbeTierLow},             // 未设 priority：默认低
		{"colab-x", "colab", 30, ProbeTierLow}, // 规则顺序：colab 先命中 low
	}
	for _, c := range cases {
		got := p.TierFor(probeSubject{Name: c.name, Kind: c.kind, Priority: c.prio, Weight: probeWeightBackend})
		if got != c.want {
			t.Errorf("%s(kind=%q prio=%d): 档位=%s 期望 %s", c.name, c.kind, c.prio, got, c.want)
		}
	}
}

func TestProbeTierGlobRule(t *testing.T) {
	p := ProbeTierPolicy{
		Intervals: map[ProbeTier]time.Duration{
			ProbeTierCritical: 5 * time.Second,
			ProbeTierNormal:   15 * time.Second,
			ProbeTierLow:      30 * time.Second,
		},
		Rules: []ProbeTierRule{
			{NameGlobs: []string{"gpu-*"}, Tier: ProbeTierCritical},
			{MinPriority: 10, Tier: ProbeTierNormal},
		},
		Default: ProbeTierLow,
	}.normalized()
	if got := p.TierFor(probeSubject{Name: "gpu-1"}); got != ProbeTierCritical {
		t.Fatalf("gpu-1 应命中 glob 规则为 critical，得到 %s", got)
	}
	if got := p.TierFor(probeSubject{Name: "cpu-1", Priority: 10}); got != ProbeTierNormal {
		t.Fatalf("cpu-1(prio=10) 应为 normal，得到 %s", got)
	}
	if got := p.TierFor(probeSubject{Name: "cpu-2", Priority: 1}); got != ProbeTierLow {
		t.Fatalf("cpu-2 应为 low，得到 %s", got)
	}
}

func TestProbeTierIntervalsDefault(t *testing.T) {
	p := DefaultProbeTierPolicy().normalized()
	if d := p.Interval(ProbeTierCritical); d != 5*time.Second {
		t.Fatalf("critical 档应为 5s，得到 %s", d)
	}
	if d := p.Interval(ProbeTierNormal); d != 15*time.Second {
		t.Fatalf("normal 档应为 15s，得到 %s", d)
	}
	if d := p.Interval(ProbeTierLow); d != 30*time.Second {
		t.Fatalf("low 档应为 30s，得到 %s", d)
	}
}

func TestProbeTierIntervalsFromFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "probe-tiers.json")
	body := `{"critical_s":5,"normal_s":20,"low_s":60,"default":"normal","promote_on_change":false}`
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := LoadProbeTierPolicy(f)
	if err != nil {
		t.Fatalf("读配置失败: %v", err)
	}
	if d := p.Interval(ProbeTierNormal); d != 20*time.Second {
		t.Fatalf("normal 档应被配置成 20s，得到 %s", d)
	}
	if d := p.Interval(ProbeTierLow); d != 60*time.Second {
		t.Fatalf("low 档应被配置成 60s，得到 %s", d)
	}
	if got := p.TierFor(probeSubject{Name: "x", Priority: 5}); got != ProbeTierNormal {
		t.Fatalf("default=normal 时应落到 normal，得到 %s", got)
	}
	if p.PromoteOnChange {
		t.Fatal("promote_on_change=false 应生效")
	}
	// 未出现在文件里的项沿用默认：critical 仍是 5s。
	if d := p.Interval(ProbeTierCritical); d != 5*time.Second {
		t.Fatalf("critical 档应沿用默认 5s，得到 %s", d)
	}
}

// TestProbeVolumeReduction 是可复现的“探活请求量降幅”计数。
//
// 场景：1 个关键后端（prio 20）、1 个普通（prio 10）、2 个低（prio 0），
// 采集间隔 5s，跑 36 轮（180s）。权重 3 = 每轮本来要打的 health+sysinfo+procs。
//
//	基线 = 36 轮 × 4 对象 × 3 = 432 次请求
//	实探 = 关键每轮(36) + 普通每 15s(12) + 低每 30s(6+6) = 60 对象次 → 180 次
//	降幅 = 1 - 180/432 ≈ 58%
func TestProbeVolumeReduction(t *testing.T) {
	g := newProbeGate(DefaultProbeTierPolicy())
	base := time.Unix(1700000000, 0)
	var now time.Time
	clock := func() time.Time { return now }
	now = base
	g.setNow(clock)

	subs := []probeSubject{
		{Name: "crit", Kind: "server", Priority: 20, Weight: probeWeightBackend},
		{Name: "norm", Kind: "server", Priority: 10, Weight: probeWeightBackend},
		{Name: "low1", Kind: "server", Priority: 0, Weight: probeWeightBackend},
		{Name: "low2", Kind: "server", Priority: 0, Weight: probeWeightBackend},
	}
	const rounds = 36
	interval := 5 * time.Second
	for i := 0; i < rounds; i++ {
		now = base.Add(time.Duration(i) * interval)
		g.StartRound()
		for _, s := range subs {
			g.Expect(s)
			if g.Due(s, now) {
				g.Observe(s, ProbeKindHealth, true, "", now)
			}
		}
	}
	st := g.ProbeStats()
	wantBaseline := int64(rounds * len(subs) * probeWeightBackend)
	if st.BaselineProbes != wantBaseline {
		t.Fatalf("基线计数=%d 期望 %d", st.BaselineProbes, wantBaseline)
	}
	if st.Probes >= st.BaselineProbes*6/10 {
		t.Fatalf("探活次数没有明显下降：实探=%d 基线=%d 降幅=%.1f%%（要求 <60%%）",
			st.Probes, st.BaselineProbes, st.Reduction*100)
	}
	if st.Reduction < 0.5 {
		t.Fatalf("降幅 %.1f%% 低于 50%% 目标", st.Reduction*100)
	}
	// 关键档必须保持每轮都探：状态变更→显示不能劣化。
	if got := st.ByTier[string(ProbeTierCritical)]; got != int64(rounds*probeWeightBackend) {
		t.Fatalf("critical 档实探=%d 期望 %d（关键后端必须每轮探）", got, rounds*probeWeightBackend)
	}
	t.Logf("探活请求：基线=%d 实探=%d 降幅=%.1f%%（by_tier=%v）",
		st.BaselineProbes, st.Probes, st.Reduction*100, st.ByTier)
}

// TestProbeDueSlackKeepsCriticalEveryRound 保证关键档在采集抖动下不漏轮：
// 默认 tick 5s、critical 档 5s，ticker 早 0.2s 到也必须算到点，
// 否则关键后端会退化成 10s 一刷（显示延迟劣化）。
func TestProbeDueSlackKeepsCriticalEveryRound(t *testing.T) {
	g := newProbeGate(DefaultProbeTierPolicy())
	base := time.Unix(1700000000, 0)
	var now = base
	g.setNow(func() time.Time { return now })
	crit := probeSubject{Name: "c", Kind: "server", Priority: 20, Weight: probeWeightBackend}

	for i := 0; i < 5; i++ {
		g.StartRound()
		if !g.Due(crit, now) {
			t.Fatalf("第 %d 轮关键档应到点（t=+%s）", i, now.Sub(base))
		}
		g.Observe(crit, ProbeKindHealth, true, "", now)
		// 下一轮 ticker 提前 200ms：仍要算到点。
		now = now.Add(5*time.Second - 200*time.Millisecond)
	}
}

// TestProbeGatePromotesOnChange 保证“状态变化后回到 5s 档确认”，
// 这样 low 档后端的状态变更多久之内必被看见——仍是 5s 档的粒度。
func TestProbeGatePromotesOnChange(t *testing.T) {
	g := newProbeGate(DefaultProbeTierPolicy())
	base := time.Unix(1700000000, 0)
	var now = base
	g.setNow(func() time.Time { return now })
	low := probeSubject{Name: "low1", Kind: "server", Priority: 0, Weight: probeWeightBackend}

	g.StartRound()
	if !g.Due(low, now) {
		t.Fatal("首次出现必须到点")
	}
	g.Observe(low, ProbeKindHealth, true, "", now)

	// 5s 后 low 档（30s）不该到点。
	now = base.Add(5 * time.Second)
	g.StartRound()
	if g.Due(low, now) {
		t.Fatal("low 档 5s 内不应到点")
	}

	// 30s 后到点，这次结果翻转 → 应触发提升。
	now = base.Add(30 * time.Second)
	g.StartRound()
	if !g.Due(low, now) {
		t.Fatal("low 档 30s 应到点")
	}
	g.Observe(low, ProbeKindHealth, false, "connection refused", now)

	// 提升后 5s 就应该再探一次。
	now = base.Add(35 * time.Second)
	g.StartRound()
	if !g.Due(low, now) {
		t.Fatal("状态变化后应提升到 critical（5s）确认")
	}
	if st := g.ProbeStats(); st.StateChanges != 1 {
		t.Fatalf("状态变更计数=%d 期望 1", st.StateChanges)
	}
}

func TestStateSignatureIgnoresCurve(t *testing.T) {
	base := Snapshot{
		TS:       100,
		Backends: []Backend{{Name: "a", OK: true, LatencyMS: 10, History: []Sample{{TS: 1}}}},
	}
	moved := Snapshot{
		TS: 999,
		Backends: []Backend{{
			Name: "a", OK: true, LatencyMS: 88, Active: 7, Sessions: 3,
			ProbeTS: 555, Fresh: true, ProcsTotal: 12,
		}},
		Queue: QueueState{},
	}
	if stateSignature(base) != stateSignature(moved) {
		t.Fatal("只有曲线指标变化时指纹不应变化（否则每轮都推全量）")
	}
	flipped := Snapshot{Backends: []Backend{{Name: "a", OK: false, Err: "connection refused"}}}
	if stateSignature(base) == stateSignature(flipped) {
		t.Fatal("后端状态变化必须改变指纹（否则状态变更拿不到全量）")
	}
	added := Snapshot{Backends: []Backend{{Name: "a", OK: true}, {Name: "b", OK: true}}}
	if stateSignature(base) == stateSignature(added) {
		t.Fatal("后端增减必须改变指纹")
	}
}

func TestStatePushFullOnlyOnChange(t *testing.T) {
	c := &Collector{}
	snap := Snapshot{Backends: []Backend{{Name: "a", OK: true}}}
	rev1, changed := c.noteStateSignature(snap)
	if !changed {
		t.Fatal("首次采集必须算一次变化")
	}
	rev2, changed2 := c.noteStateSignature(snap)
	if changed2 || rev2 != rev1 {
		t.Fatalf("状态未变不应推进 rev：rev1=%d rev2=%d changed=%v", rev1, rev2, changed2)
	}

	// 状态未变的轮次：客户端带着相同 rev 来，只拿增量。
	snap.Rev = rev2
	c.mu.Lock()
	c.snap = snap
	c.mu.Unlock()
	payload, full := c.stateResponse(rev2, false, Viewer{})
	if full {
		t.Fatal("rev 相同时不应回全量")
	}
	hb, ok := payload.(stateHeartbeat)
	if !ok {
		t.Fatalf("rev 相同时应回 stateHeartbeat，得到 %T", payload)
	}
	if !hb.Unchanged {
		t.Fatal("增量响应必须标 unchanged=true")
	}
	if len(hb.Backends) != 1 || hb.Backends[0].Name != "a" {
		t.Fatalf("增量必须带曲线指标，得到 %+v", hb.Backends)
	}

	// 后端状态变化：指纹变化 → rev 前进 → 下次拉取拿全量。
	snap2 := Snapshot{Backends: []Backend{{Name: "a", OK: false, Err: "boom"}}}
	rev3, changed3 := c.noteStateSignature(snap2)
	if !changed3 || rev3 <= rev2 {
		t.Fatalf("状态变化必须推进 rev：rev2=%d rev3=%d", rev2, rev3)
	}
	snap2.Rev = rev3
	c.mu.Lock()
	c.snap = snap2
	c.mu.Unlock()
	payload, full = c.stateResponse(rev2, false, Viewer{})
	if !full {
		t.Fatal("rev 落后时必须回全量")
	}
	if got, ok := payload.(Snapshot); !ok || got.Backends[0].OK {
		t.Fatalf("全量里应看到新的后端状态，得到 %T", payload)
	}

	// 首屏（无 rev）与 ?full=1 一律全量。
	if _, full := c.stateResponse(0, false, Viewer{}); !full {
		t.Fatal("首屏必须回全量")
	}
	if _, full := c.stateResponse(rev3, true, Viewer{}); !full {
		t.Fatal("?full=1 必须回全量")
	}
}

func TestProbeStatsDisabled(t *testing.T) {
	c := &Collector{} // 没有 gate：未启用分级
	st := c.ProbeStats()
	if st.Enabled {
		t.Fatal("未配置分级时 Enabled 应为 false")
	}
}
