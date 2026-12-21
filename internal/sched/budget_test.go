package sched

import "testing"

func TestWeightedBudgetUsesProfileMBAndCPUCores(t *testing.T) {
	pol := memProfilePolicy()
	pol.Local.CPUBudgetCores = 2.0
	// claude 默认画像 300MB、1 core；build-go lane 乘 1.5 => 450MB/1.5 cores
	d := pol.WeightedDemand("claude", LaneBuildGo, 0)
	if d.MemMB != 450 || d.CPUCores != 1.5 {
		t.Fatalf("weighted demand = %+v, want 450MB/1.5core", d)
	}
	usage := LocalUsage{MemAvailMB: 2000, CPU: 8, CLIByAgent: map[string]int{"claude": 1}}
	// 已落地 1.0 core + 本次 1.5 > 2.0 => 拒绝 CPU 预算
	r := pol.CheckWeightedBudget(usage, 0, "claude", LaneBuildGo, 0)
	if r.Allowed || r.Reason != BudgetRejectCPU {
		t.Fatalf("want CPU reject, got %+v", r)
	}
	// 换成 pi（0.5 core * 1.5 = 0.75）可放行
	if r2 := pol.CheckWeightedBudget(usage, 0, "pi", LaneBuildGo, 0); !r2.Allowed {
		t.Fatalf("want allow for pi, got %+v", r2)
	}
}

func TestWeightedBudgetFailOpenRecordsReason(t *testing.T) {
	pol := DefaultPolicy()
	pol.Local.CPUBudgetCores = 2
	r := pol.CheckWeightedBudget(LocalUsage{MemAvailMB: 0, CPU: 0}, 0, "claude", "", 0)
	if !r.Allowed || !r.FailOpen || joinFailOpenReasons(r.FailOpenReasons) != "mem_unknown,cpu_unknown" {
		t.Fatalf("fail-open = %+v", r)
	}
}
