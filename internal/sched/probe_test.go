package sched

import (
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

// 本地 cgroup 读不到时必须退回宿主内存，而不是把 -1 当成"无约束"。
func TestLocalHeadroomUnknownCgroupFallsBackToHost(t *testing.T) {
	u := LocalUsage{
		Cgroup:     sysprobe.CgroupStats{Unknown: "读不到", WorkingMB: 0, HighMB: 0, MaxMB: 0},
		MemAvailMB: 900,
	}
	// reserve 300 => host 余量 600
	if got := u.HeadroomMB(300); got != 600 {
		t.Fatalf("headroom=%d，应退回宿主 600MB", got)
	}
}

// 两边都读不到时返回 -1（未知），调用方必须当"不能确认有余量"处理。
func TestLocalHeadroomBothUnknown(t *testing.T) {
	u := LocalUsage{Cgroup: sysprobe.CgroupStats{Unknown: "x"}, MemAvailMB: 0}
	if got := u.HeadroomMB(300); got != -1 {
		t.Fatalf("headroom=%d，应为 -1（未知）", got)
	}
}

// 宿主余量高于 cgroup 余量时取小的（cgroup 是硬约束）。
func TestLocalHeadroomTakesMin(t *testing.T) {
	u := LocalUsage{
		Cgroup:     sysprobe.CgroupStats{WorkingMB: 700, HighMB: 900},
		MemAvailMB: 5000,
	}
	if got := u.HeadroomMB(300); got != 200 {
		t.Fatalf("headroom=%d，应取 cgroup 余量 200", got)
	}
}

// 执行端没报 cgroup（CgroupKnown=false）时，不能拿假的 working=0 算满额余量。
func TestCandidateHeadroomUnknownCgroupSkipsCgroupGate(t *testing.T) {
	c := Candidate{
		MemAvailMB:   2000,
		MemHighMB:    1000,
		MemWorkingMB: 0, // 假的 0：读不到 cgroup
		CgroupKnown:  false,
	}
	host, cg := candidateHeadrooms(c)
	if host != 2000 {
		t.Fatalf("host=%d", host)
	}
	if cg != -1 {
		t.Fatalf("cg=%d，未知时应为 -1（跳过 cgroup 闸）", cg)
	}
}

// 读得到时仍按 high-working 算。
func TestCandidateHeadroomKnownCgroup(t *testing.T) {
	c := Candidate{MemAvailMB: 2000, MemHighMB: 1000, MemWorkingMB: 400, CgroupKnown: true}
	_, cg := candidateHeadrooms(c)
	if cg != 600 {
		t.Fatalf("cg=%d，应为 1000-400=600", cg)
	}
}

// working 读不到时，Decision 要写成 known=false，展示据此写 "-"。
func TestDecisionMarksUnknownWorking(t *testing.T) {
	p := testPolicy()
	u := LocalUsage{
		Cgroup:     sysprobe.CgroupStats{Unknown: "boom"},
		MemAvailMB: 800,
		CPU:        2,
	}
	m, _ := newTestManager(t, p, u)
	d, err := m.Decide(Request{Key: "cwd:/tmp/x", Agent: "claude", Cwd: "/tmp/x"})
	if err != nil {
		t.Fatal(err)
	}
	if d.LocalWorkingKnown {
		t.Fatalf("cgroup 读不到时 LocalWorkingKnown 应为 false，得到 %+v", d)
	}
}

// pinLocalOverflowAllowed 在 cgroup 读不到时退回宿主内存，绝不因"未知"放行。
func TestPinOverflowUnknownCgroupUsesHost(t *testing.T) {
	pol := testPolicy()
	u := LocalUsage{
		Cgroup:     sysprobe.CgroupStats{Unknown: "boom"},
		MemAvailMB: 400,
	}
	// 400 > 450? 否 => 拒绝
	if pinLocalOverflowAllowed(pol, u, 450) {
		t.Fatal("宿主内存不够时不应放行")
	}
	// 400 > 100? 是 => 放行
	if !pinLocalOverflowAllowed(pol, u, 100) {
		t.Fatal("宿主内存够时应放行")
	}
	// 宿主也读不到 => 保守拒绝
	u.MemAvailMB = 0
	if pinLocalOverflowAllowed(pol, u, 100) {
		t.Fatal("两个数都拿不到时必须保守拒绝")
	}
}

// 读得到且有 max 时，越过 max 必须拒绝。
func TestPinOverflowRespectsKnownMax(t *testing.T) {
	pol := testPolicy()
	u := LocalUsage{
		Cgroup:     sysprobe.CgroupStats{CurrentMB: 1000, MaxMB: 1200},
		MemAvailMB: 100000, // 宿主很多，但 cgroup 已到顶
	}
	if pinLocalOverflowAllowed(pol, u, 450) {
		t.Fatal("越过 cgroup max 不应放行")
	}
	u.Cgroup.CurrentMB = 700
	if !pinLocalOverflowAllowed(pol, u, 450) {
		t.Fatal("未越过 max 应放行")
	}
}

// scanProcs 在 cgroup 未知时退回全机口径，ScanFilter 必须标出来。
func TestScanProcsUnknownCgroupFallsBackToAllProcs(t *testing.T) {
	u := LocalUsage{Cgroup: sysprobe.CgroupStats{Unknown: "boom"}}
	scanProcs(&u, u.Cgroup)
	if !strings.Contains(u.ScanFilter, "全机") {
		t.Fatalf("ScanFilter=%q，未知 cgroup 时应标为全机", u.ScanFilter)
	}
	if u.ScanErr == "" {
		t.Fatal("ScanErr 应说明退回原因")
	}
}

// 面板宿主口径强制全机扫描，不再按 dash 容器 cgroup 过滤掉宿主 adapter。
func TestSnapshotLocalAllProcsUsesHostWideScope(t *testing.T) {
	u := SnapshotLocalAllProcs("")
	if u.ScanFailed {
		t.Fatalf("全机 /proc 扫描不应失败: %v", u.ScanErr)
	}
	if u.ScanFilter != "全机（面板宿主口径）" {
		t.Fatalf("ScanFilter=%q，应为全机面板宿主口径", u.ScanFilter)
	}
	if u.ScanErr != "" {
		t.Fatalf("全机口径不应带降级错误: %q", u.ScanErr)
	}
}
