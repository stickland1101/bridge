package sched

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/logx"
)

// memGateCandidate 构造一台内存水位可控的 colab 候选：总 8000MB，已用由 avail 反推。
// 默认 MaxMemUsedPct=85 → 投影上限 6800MB。
func memGateCandidate(name string, memAvail int64) Candidate {
	c := colabCandidate(name, 2*time.Hour)
	c.MemTotalMB = 8000
	c.MemAvailMB = memAvail
	return c
}

// 投影准入门拒绝：used 6000 + reserved 0 + est 900 = 6900 > 6800。
func TestMemProjectedGateReject(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := memGateCandidate("colab-a", 2000)
	adm := m.ColabAdmissionMem(c, time.Now(), 900, 0)
	if adm.Admitted {
		t.Fatalf("投影 6900 > 上限 6800 应拒绝: %+v", adm)
	}
	if adm.Code != WaitReasonResourcePressureMem {
		t.Fatalf("拒绝码应为 %s，实际 %s", WaitReasonResourcePressureMem, adm.Code)
	}
	if adm.MemProjectedMB != 6900 || adm.MemLimitMB != 6800 || adm.MemEstMB != 900 {
		t.Fatalf("结构化字段错: %+v", adm)
	}
}

// 投影准入门放行：used 6000 + est 700 = 6700 ≤ 6800。
func TestMemProjectedGateAdmit(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := memGateCandidate("colab-a", 2000)
	adm := m.ColabAdmissionMem(c, time.Now(), 700, 0)
	if !adm.Admitted {
		t.Fatalf("投影 6700 ≤ 6800 应放行: %s", adm.Reason)
	}
	if adm.MemProjectedMB != 6700 || adm.MemReservedMB != 0 {
		t.Fatalf("结构化字段错: %+v", adm)
	}
}

// 投影门含预留合计：used 6000 + reserved 500 + est 400 = 6900 > 6800 拒绝。
func TestMemProjectedGateWithReservedMB(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := memGateCandidate("colab-a", 2000)
	adm := m.ColabAdmissionMem(c, time.Now(), 400, 500)
	if adm.Admitted || adm.MemReservedMB != 500 || adm.MemProjectedMB != 6900 {
		t.Fatalf("应拒绝且字段对齐: %+v", adm)
	}
}

// est=0 且无预留时投影门不触发（与旧行为一致：只用 usedPct 门）。
func TestMemProjectedGateZeroEstKeepsOldBehavior(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := memGateCandidate("colab-a", 2000) // used 75% < 85%
	adm := m.ColabAdmissionMem(c, time.Now(), 0, 0)
	if !adm.Admitted {
		t.Fatalf("est=0/reserved=0 应与旧行为一致放行: %s", adm.Reason)
	}
	if adm.MemProjectedMB != 0 {
		t.Fatalf("未触发投影门时结构化字段应为 0: %+v", adm)
	}
}

// MB 预留：记账/合计/释放与会话数预留同生命周期同路径。
func TestInflightMBReserveRelease(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	if err := m.Colab.ReserveInflightMB("colab-a", InflightTTL, now, 300); err != nil {
		t.Fatal(err)
	}
	if err := m.Colab.ReserveInflightMB("colab-a", InflightTTL, now, 450); err != nil {
		t.Fatal(err)
	}
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 2 {
		t.Fatalf("会话数预留应为 2，实际 %d", got)
	}
	if got := m.Colab.InflightReservedMB(now)["colab-a"]; got != 750 {
		t.Fatalf("MB 预留合计应为 750，实际 %d", got)
	}
	// 释放一笔：计数与 MB 同步减（最早到期那笔 300 先走）。
	if err := m.Colab.ReleaseInflight("colab-a"); err != nil {
		t.Fatal(err)
	}
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 1 {
		t.Fatalf("释放后计数应为 1，实际 %d", got)
	}
	if got := m.Colab.InflightReservedMB(now)["colab-a"]; got != 450 {
		t.Fatalf("释放后 MB 合计应为 450，实际 %d", got)
	}
}

// TTL 幻影清理：到期后计数与 MB 合计都归零（预留文件同路径自动失效）。
func TestInflightMBTTLPhantomCleanup(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	if err := m.Colab.ReserveInflightMB("colab-a", InflightTTL, now, 300); err != nil {
		t.Fatal(err)
	}
	later := now.Add(InflightTTL + time.Second)
	if got := m.Colab.InflightCounts(later); len(got) != 0 {
		t.Fatalf("TTL 后计数应清空: %v", got)
	}
	if got := m.Colab.InflightReservedMB(later); len(got) != 0 {
		t.Fatalf("TTL 后 MB 合计应清空: %v", got)
	}
}

// 旧格式（v1：只有 expires 计数数组）双读兼容：计数照常、MB 合计为 0，
// 新写入升级为 v2 且老字段继续双写。
func TestInflightV1FileCompat(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	dir := filepath.Dir(m.Colab.LeasePath)
	v1 := `{"version":1,"reservations":{"colab-a":{"expires":[` +
		strconv.FormatInt(now.Add(30*time.Second).Unix(), 10) + `]}}}`
	if err := os.WriteFile(filepath.Join(dir, "colab-inflight.json"), []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 1 {
		t.Fatalf("v1 文件计数应为 1，实际 %d", got)
	}
	if got := m.Colab.InflightReservedMB(now)["colab-a"]; got != 0 {
		t.Fatalf("v1 文件没有 est_mb，合计应为 0，实际 %d", got)
	}
	// 新预留写入后：计数 2、MB 500，且文件里 v1 字段仍在（双写）。
	if err := m.Colab.ReserveInflightMB("colab-a", InflightTTL, now, 500); err != nil {
		t.Fatal(err)
	}
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 2 {
		t.Fatalf("v1+v2 混合后计数应为 2，实际 %d", got)
	}
	if got := m.Colab.InflightReservedMB(now)["colab-a"]; got != 500 {
		t.Fatalf("MB 合计应只有新笔 500，实际 %d", got)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "colab-inflight.json"))
	if !strings.Contains(string(raw), `"expires"`) || !strings.Contains(string(raw), `"reservations"`) {
		t.Fatalf("写入后应双写 v1 expires 与 v2 reservations:\n%s", raw)
	}
}

// MEM-1 分支内验收：6 路混合 lane 类批量派发模拟（预留先行 + 投影判定）。
// 单台 8000MB、已用 5000MB、上限 85%（6800MB）；pi agent 依次声明
// audit/build-go/test-go/build-node/pytest/crawl，画像 est 合计 1600MB，
// 6 路全部放行（第 6 路投影 6600 ≤ 6800），零撞门等待；第 7 路再派
// merge（200MB）投影 6800 恰好压线放行，第 8 路投影 7000 > 6800 拒绝。
func TestMEM1SixLaneBurstAcceptance(t *testing.T) {
	var buf bytes.Buffer
	oldLogger := memAdmitLogger
	memAdmitLogger = func() *slog.Logger { return logx.New(&buf, slog.LevelInfo) }
	defer func() { memAdmitLogger = oldLogger }()

	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := memGateCandidate("colab-a", 3000) // used = 5000MB
	c.MaxSessions = 58
	c.Sessions = 0

	lanes := []string{LaneAudit, LaneBuildGo, LaneTestGo, LaneBuildNode, LanePytest, LaneCrawl}
	for i, lane := range lanes {
		est := p.ProfileEstMB("pi", lane, 0)
		adm, inflight := m.ColabAdmissionForPoolClaimMB([]Candidate{c}, now, true, est)
		if !adm.Admitted {
			t.Fatalf("第 %d 路 lane=%s est=%d 应放行（零撞门等待）: %s", i+1, lane, est, adm.Reason)
		}
		if inflight == "" {
			t.Fatalf("第 %d 路应拿到预留句柄", i+1)
		}
	}
	if got := m.Colab.InflightReservedMB(now)["colab-a"]; got != 1600 {
		t.Fatalf("6 路后 MB 预留合计应为 1600，实际 %d", got)
	}
	// 第 7 路 merge：投影 6800 恰好等于上限，放行（边界）。
	adm, _ := m.ColabAdmissionForPoolClaimMB([]Candidate{c}, now, true, p.ProfileEstMB("pi", LaneMerge, 0))
	if !adm.Admitted || adm.MemProjectedMB != 6800 {
		t.Fatalf("第 7 路应压线放行 projected=6800: %+v", adm)
	}
	// 第 8 路再派 audit：投影 7000 > 6800，必须拒绝。
	adm, inflight := m.ColabAdmissionForPoolClaimMB([]Candidate{c}, now, true, p.ProfileEstMB("pi", LaneAudit, 0))
	if adm.Admitted || inflight != "" {
		t.Fatalf("第 8 路应被投影门拒绝且不记账: %+v inflight=%q", adm, inflight)
	}
	if adm.Code != WaitReasonResourcePressureMem {
		t.Fatalf("拒绝码应为 %s: %s", WaitReasonResourcePressureMem, adm.Code)
	}
	// 判定日志结构化节选（报告引用）。
	log := buf.String()
	for _, want := range []string{`"msg":"mem_admit"`, `"projected_mb":6800`, `"projected_mb":7000`, `"reserved_mb":1600`} {
		if !strings.Contains(log, want) {
			t.Fatalf("判定日志缺少 %s:\n%s", want, log)
		}
	}
	t.Logf("MEM-1 判定日志节选:\n%s", log)
}
