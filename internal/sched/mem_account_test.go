package sched

import (
	"testing"
	"time"
)

// 2026-12-21 Colab 实测夹具（脱敏数值）：
//
//	/proc/meminfo   MemTotal=11028MB MemAvailable=7943MB -> used=3085MB
//	cgroup jupyter-children memory.max=12452MB memory.stat anon+kernel=6370MB
//
// meminfo 少算约 3285MB；85% 线按 meminfo 算是 9374MB，按 cgroup 硬限是
// 10584MB。准入必须用 cgroup 的实测硬限。
func colabCgroupCandidate(name string) Candidate {
	c := colabCandidate(name, 2*time.Hour)
	c.MemTotalMB = 11028
	c.MemAvailMB = 7943
	c.MemWorkingMB = 6370
	c.MemHighMB = 0
	c.MemMaxMB = 12452
	c.CgroupKnown = true
	return c
}

func TestMemAdmissionUsesCgroupHardLimit(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := colabCgroupCandidate("colab-a")

	// meminfo 口径：used 3085 + est 4300 = 7385 <= 9374，会放行（错）。
	// cgroup 口径：used 6370 + est 4300 = 10670 > 10584，应拒绝。
	adm := m.ColabAdmissionMem(c, time.Now(), 4300, 0)
	if adm.Admitted {
		t.Fatalf("cgroup 硬限下 10670 > 10584 应拒绝，实际放行: %+v", adm)
	}
	if adm.Code != WaitReasonResourcePressureMem {
		t.Fatalf("拒绝码应为 %s，实际 %s（reason=%s）", WaitReasonResourcePressureMem, adm.Code, adm.Reason)
	}
	if adm.MemLimitMB != 10584 {
		t.Fatalf("投影上限应来自 cgroup 硬限 12452*85%%=10584，实际 %d", adm.MemLimitMB)
	}
	if adm.MemProjectedMB != 10670 {
		t.Fatalf("投影应 = cgroup used 6370 + est 4300 = 10670，实际 %d", adm.MemProjectedMB)
	}
}

// Kaggle cgroup 可信（32.21GB）：meminfo 若只看到 16GB，不能拿它当硬限。
func TestMemAdmissionKaggleCgroupNoRegression(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["kaggle-a"] = activeLease("kaggle-a", "k-lease", 2*time.Hour)
	c := colabCandidate("kaggle-a", 2*time.Hour)
	c.Kind, c.RuntimeKind = "kaggle", "kaggle"
	c.MemTotalMB = 16384 // meminfo 幻象
	c.MemAvailMB = 14000
	c.MemWorkingMB = 8000
	c.MemMaxMB = 32983 // cgroup 32.21GiB
	c.CgroupKnown = true

	// meminfo：used 2384 + est 20000 = 22384 > 85%*16384=13926 -> 旧逻辑拒绝。
	// cgroup：used 8000 + est 20000 = 28000 <= 85%*32983=28035 -> 应放行。
	adm := m.ColabAdmissionMem(c, time.Now(), 20000, 0)
	if !adm.Admitted {
		t.Fatalf("Kaggle cgroup 可信口径下 28000 <= 28035 应放行，实际拒绝: %s", adm.Reason)
	}
}

// cgroup/内存都未知时必须保守放行（UNKNOWN 不等于 0，也不等于拒绝）。
func TestMemAdmissionUnknownDoesNotReject(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := colabCandidate("colab-a", 2*time.Hour)
	c.MemTotalMB, c.MemAvailMB, c.MemWorkingMB, c.MemMaxMB = 0, 0, 0, 0
	c.CgroupKnown = false

	adm := m.ColabAdmissionMem(c, time.Now(), 5000, 0)
	if !adm.Admitted {
		t.Fatalf("内存未知时不应拒绝，实际: %s", adm.Reason)
	}
}

// stale 帧 = UNKNOWN：旧数字不能用来拒绝，准入必须保守放行并标注来源。
func TestMemAdmissionStaleDoesNotReject(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := colabCgroupCandidate("colab-a")
	c.MemStale = true // 同一组数字，但已过期

	adm := m.ColabAdmissionMem(c, time.Now(), 4300, 0)
	if !adm.Admitted {
		t.Fatalf("stale 帧应保守放行，实际拒绝: %s", adm.Reason)
	}
	if adm.MemSource != "stale" {
		t.Fatalf("来源应标 stale，实际 %q", adm.MemSource)
	}
}

// meminfo 只报了 total、avail 缺失（0）时，缺失不等于 0：不能据此拒绝。
func TestMemAdmissionMissingAvailDoesNotReject(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = activeLease("colab-a", "lease-a", 2*time.Hour)
	c := colabCandidate("colab-a", 2*time.Hour)
	c.MemTotalMB, c.MemAvailMB = 8000, 0
	c.CgroupKnown = false

	adm := m.ColabAdmissionMem(c, time.Now(), 5000, 0)
	if !adm.Admitted {
		t.Fatalf("avail 缺失应视为 UNKNOWN 放行，实际拒绝: %s", adm.Reason)
	}
}
