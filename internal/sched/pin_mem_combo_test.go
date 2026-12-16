package sched

// PIN-1 × MEM-1 组合（D1 回归 + D3 正式组合用例）。
//
// 背景：MEM 合入后的第 6 步复验登记两项缺口，本文件把它们写成常驻用例：
//   - D1：直调 poolDecidePinMem 时若候选池未经 FilterLeasesForPinStrict 预过滤，
//     strict 过滤首台非 pin 候选就把 rejectCode 钉成 pin_mismatch，遮蔽 pin 目标
//     真正的硬门码（MEM 投影压力 resource_pressure_mem）。修复后 pin 面的码只在
//     没有候选级码时回退使用。
//   - D3：PIN 与 MEM 同时非零的组合此前只由临时探针覆盖（探针未入 git）；
//     这里补 PIN 命中+MEM 放行 / PIN 命中+MEM 拒绝 / PIN 代次不符+MEM /
//     PIN 不命中+MEM 拒绝 等正式组合。
//
// 用例全部走纯函数与准入入口，不发网络请求、不写宿主状态（newTestManager 已把
// BRIDGE_COLAB_* / BRIDGE_AFFINITY 全部指向 t.TempDir()）。

import (
	"strings"
	"testing"
	"time"
)

// pinMemManager 造一个带两台租约的状态：colab-a 为非 pin 目标，colab-d 为
// pin 目标（runtime_id=rd，delivery 代次固定 1，便于 pin 代次判定）。
func pinMemManager(t *testing.T) *Manager {
	t.Helper()
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	for _, name := range []string{"colab-a", "colab-d"} {
		l := activeLease(name, "r-"+name, 2*time.Hour)
		l.Generation = 1
		l.Updated = 0
		m.Colab.Leases[name] = l
	}
	_ = now
	return m
}

// pinMemCandidate 是一台内存水位可控的候选：总 8000MB，used = 8000 - avail。
// pin 目标的 runtime_id 用 "r-colab-d"，与 pinMemManager 里的租约一致。
func pinMemCandidate(name string, availMB int64) Candidate {
	c := colabCandidate(name, 2*time.Hour)
	c.RuntimeID = "r-" + name
	c.MemTotalMB = 8000
	c.MemAvailMB = availMB
	return c
}

// pinToD 是指向 colab-d 的 strict/refer 用 pin。
func pinToD(gen int64) *PinLease {
	return &PinLease{Backend: "colab-d", RuntimeID: "r-colab-d", Generation: gen}
}

// D1 回归：未预过滤的多候选（colab-a 在前且不是 pin 目标，colab-d 为 pin 目标
// 且 MEM 投影 6900 > 6800）。修复前 rejectCode=pin_mismatch（遮蔽）；修复后必须
// 是 resource_pressure_mem，且 rejects 里 pin 过滤明细与投影原因都在。
func TestPoolDecidePinMemUnfilteredMemNotMaskedByPin(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{
		pinMemCandidate("colab-a", 2000), // 非 pin 目标（pin 过滤掉）
		pinMemCandidate("colab-d", 2000), // pin 目标：used 6000 + est 900 = 6900 > 6800
	}
	res := m.poolDecidePinMem(cands, nil, nil, 900, now, true, pinToD(1), PinModeStrict, 0)
	if len(res.admitted) != 0 {
		t.Fatalf("两台都不该通过（a 被 pin 过滤、d 被 MEM 投影门拒绝）: %+v", res.admitted)
	}
	if res.rejectCode != WaitReasonResourcePressureMem {
		t.Fatalf("MEM 投影压力码被遮蔽：rejectCode=%q（期望 %s）", res.rejectCode, WaitReasonResourcePressureMem)
	}
	joined := strings.Join(res.rejects, "\n")
	if !strings.Contains(joined, "pin 过滤未命中") {
		t.Fatalf("pin 过滤明细应保留在 rejects 里:\n%s", joined)
	}
	if !strings.Contains(joined, "memory projected 6900MB") {
		t.Fatalf("MEM 投影原因应保留在 rejects 里:\n%s", joined)
	}
	if !strings.Contains(res.pinNote, "strict pin") {
		t.Fatalf("pinNote 应记录 strict 缩容: %q", res.pinNote)
	}
}

// D1 回归（准入入口）：同场景走 ColabAdmissionForPoolReservedPinMem（非原子
// 直调 API），返回的准入结论码也必须是 MEM 码，文案里同时带 pin 与投影原因。
func TestColabAdmissionReservedPinMemUnfilteredCodeIsMem(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{
		pinMemCandidate("colab-a", 2000),
		pinMemCandidate("colab-d", 2000),
	}
	adm, inflight := m.ColabAdmissionForPoolReservedPinMem(cands, now, true, pinToD(1), PinModeStrict, 0, 900)
	if adm.Admitted || inflight != "" {
		t.Fatalf("应拒绝且不记账: %+v inflight=%q", adm, inflight)
	}
	if adm.Code != WaitReasonResourcePressureMem {
		t.Fatalf("准入码应为 %s，实际 %q: %s", WaitReasonResourcePressureMem, adm.Code, adm.Reason)
	}
	if !strings.Contains(adm.Reason, "strict pin") || !strings.Contains(adm.Reason, "memory projected") {
		t.Fatalf("拒绝文案应同时带 pin 与投影原因: %s", adm.Reason)
	}
}

// D1 反例（不回归成“pin 码永不出现”）：整池都被 pin 过滤时，码仍是 pin 面的码。
func TestPoolDecidePinMemAllFilteredKeepsPinCode(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{pinMemCandidate("colab-a", 2000)}
	res := m.poolDecidePinMem(cands, nil, nil, 900, now, true, pinToD(1), PinModeStrict, 0)
	if res.rejectCode != WaitReasonPinMismatch {
		t.Fatalf("整池 pin 未命中时码应为 %s，实际 %q", WaitReasonPinMismatch, res.rejectCode)
	}
	// 代次不符比单纯不命中更具体：整池代次不符（同名后端、pin 代次 99 vs 租约 1）
	// 时取 pin_generation_mismatch。
	res = m.poolDecidePinMem(pinMemCandidatesD(t, "colab-d"), nil, nil, 0, now, true, pinToD(99), PinModeStrict, 0)
	if res.rejectCode != WaitReasonPinGeneration {
		t.Fatalf("整池代次不符时码应为 %s，实际 %q", WaitReasonPinGeneration, res.rejectCode)
	}
}

// pinMemCandidatesD 是构造单/多候选的小工具（名字保留原样，便于读日志）。
func pinMemCandidatesD(t *testing.T, names ...string) []Candidate {
	t.Helper()
	out := make([]Candidate, 0, len(names))
	for _, n := range names {
		out = append(out, pinMemCandidate(n, 2000))
	}
	return out
}

// —— D3：PIN 与 MEM 同时非零的正式组合用例 ——

// S1 strict 命中 + MEM 放行（est=200，used 5000 → 投影 5200 ≤ 6800）：
// 只准入 pin 目标，投影字段落库，预留按 est 记账。
func TestPinMemStrictHitAndMemAdmit(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{pinMemCandidate("colab-a", 3000), pinMemCandidate("colab-d", 3000)}
	adm, inflight := m.ColabAdmissionForPoolClaimPinMem(cands, now, true, pinToD(1), PinModeStrict, 0, 200)
	if !adm.Admitted || !strings.HasPrefix(inflight, "colab-d/") {
		t.Fatalf("strict 命中且投影放行应准入 colab-d 并记账: %+v inflight=%q", adm, inflight)
	}
	if adm.MemProjectedMB != 5200 || adm.MemEstMB != 200 || adm.MemLimitMB != 6800 {
		t.Fatalf("投影结构化字段错: %+v", adm)
	}
	if !strings.Contains(adm.Reason, "strict pin") {
		t.Fatalf("准入文案应带 strict pin 记录: %s", adm.Reason)
	}
	if got := m.Colab.InflightReservedMB(now)["colab-d"]; got != 200 {
		t.Fatalf("预留 est 应记 200MB，实际 %d", got)
	}
}

// S2 strict 命中 + MEM 拒绝（est=900，used 6000 → 投影 6900 > 6800）：
// 整池拒绝、不记账、码为 resource_pressure_mem，文案同时带 pin 与投影原因。
func TestPinMemStrictHitAndMemReject(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{pinMemCandidate("colab-a", 2000), pinMemCandidate("colab-d", 2000)}
	adm, inflight := m.ColabAdmissionForPoolClaimPinMem(cands, now, true, pinToD(1), PinModeStrict, 0, 900)
	if adm.Admitted || inflight != "" {
		t.Fatalf("投影超限应拒绝且不记账: %+v inflight=%q", adm, inflight)
	}
	if adm.Code != WaitReasonResourcePressureMem {
		t.Fatalf("码应为 %s: %q %s", WaitReasonResourcePressureMem, adm.Code, adm.Reason)
	}
	if !strings.Contains(adm.Reason, "strict pin") || !strings.Contains(adm.Reason, "memory projected 6900MB") {
		t.Fatalf("拒绝文案应同时带 pin 与投影原因: %s", adm.Reason)
	}
	if got := m.Colab.InflightReservedMB(now)["colab-d"]; got != 0 {
		t.Fatalf("拒绝不应记账，实际预留 %dMB", got)
	}
}

// S3 strict 代次不符 + MEM 压力：代次码优先且不回退（PIN 面硬失败不因 MEM 放宽）。
func TestPinMemStrictGenerationMismatchWithMemPressure(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{pinMemCandidate("colab-d", 2000)} // 投影 6900 > 6800
	adm, inflight := m.ColabAdmissionForPoolClaimPinMem(cands, now, true, pinToD(99), PinModeStrict, 0, 900)
	if adm.Admitted || inflight != "" {
		t.Fatalf("代次不符应拒绝: %+v", adm)
	}
	if adm.Code != WaitReasonPinGeneration {
		t.Fatalf("码应为 %s，实际 %q: %s", WaitReasonPinGeneration, adm.Code, adm.Reason)
	}
	if !strings.Contains(adm.Reason, "generation") {
		t.Fatalf("文案应带代次原因: %s", adm.Reason)
	}
}

// S4 prefer 命中 + MEM 放行：候选全留，pin 目标靠亲和奖励胜出（亲和 5.0）。
func TestPinMemPreferHitAndMemAdmit(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{pinMemCandidate("colab-a", 3000), pinMemCandidate("colab-d", 3000)}
	res := m.poolDecidePinMem(cands, nil, nil, 200, now, true, pinToD(1), PinModePrefer, 5.0)
	if len(res.admitted) != 2 {
		t.Fatalf("prefer 模式应两台都保留: %+v", res.admitted)
	}
	if res.admitted[0].cand.Name != "colab-d" {
		t.Fatalf("亲和奖励应让 pin 目标排第一: %v", res.admitted[0].cand.Name)
	}
	if res.admitted[0].cand.PinAffinity != 5.0 {
		t.Fatalf("pin 目标应带上亲和奖励: %+v", res.admitted[0].cand)
	}
	for _, a := range res.admitted {
		if a.adm.MemProjectedMB != 5200 {
			t.Fatalf("两台投影都应是 5200: %+v", a.adm)
		}
	}
}

// S5 pin 不命中（prefer 代次失效降级）+ MEM 拒绝：pin 面只留 pinNote，
// 主因仍是 MEM 投影压力码，不被 pin 记录遮蔽。
func TestPinMemPreferMissAndMemReject(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{pinMemCandidate("colab-a", 2000)} // 既非 pin 目标又投影超限
	res := m.poolDecidePinMem(cands, nil, nil, 900, now, true, pinToD(99), PinModePrefer, 5.0)
	if len(res.admitted) != 0 {
		t.Fatalf("投影超限应全拒: %+v", res.admitted)
	}
	if res.rejectCode != WaitReasonResourcePressureMem {
		t.Fatalf("码应为 %s，实际 %q", WaitReasonResourcePressureMem, res.rejectCode)
	}
	if !strings.Contains(res.pinNote, "失效") || !strings.Contains(res.pinNote, "降级") {
		t.Fatalf("prefer 代次失效应记降级 pinNote: %q", res.pinNote)
	}
}

// S6 strict 命中 + 仅靠预留把投影顶过限（est=200、reserved=1500 → 6700 放行；
// reserved=1700 → 6900 拒绝）：PIN 命中面下 reservedMB 边界与 MEM 门同口径。
func TestPinMemStrictReservedMBBoundary(t *testing.T) {
	m := pinMemManager(t)
	now := time.Now()
	cands := []Candidate{pinMemCandidate("colab-d", 3000)} // used 5000
	okRes := map[string]int64{"colab-d": 1500}
	res := m.poolDecidePinMem(cands, nil, okRes, 200, now, true, pinToD(1), PinModeStrict, 0)
	if len(res.admitted) != 1 || res.admitted[0].adm.MemProjectedMB != 6700 {
		t.Fatalf("6700 ≤ 6800 应放行: %+v", res.admitted)
	}
	if res.admitted[0].adm.MemReservedMB != 1500 {
		t.Fatalf("预留字段应为 1500: %+v", res.admitted[0].adm)
	}
	badRes := map[string]int64{"colab-d": 1700}
	res = m.poolDecidePinMem(cands, nil, badRes, 200, now, true, pinToD(1), PinModeStrict, 0)
	if len(res.admitted) != 0 || res.rejectCode != WaitReasonResourcePressureMem {
		t.Fatalf("6900 > 6800 应被 MEM 门拒绝: %+v code=%q", res.admitted, res.rejectCode)
	}
}
