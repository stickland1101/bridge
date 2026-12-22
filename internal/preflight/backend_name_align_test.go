package preflight

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/sched"
)

// 失败夹具（先失败）：同一个常驻执行端在 backends.json 里叫 unicom-win，
// 而 legacy routing.order / -backend 仍写 agent。旧代码按字符串精确比较，
// 会把真实常驻后端排除在候选集之外。
func TestBackendNameAliasKeepsResidentCandidate(t *testing.T) {
	rt := dynFixtureRouter(t, []dynFixtureExec{{
		name: "unicom-win", priority: 1,
		health: map[string]any{
			"ok": true, "name": "unicom-win", "host": "unicom-win", "os": "windows",
			"uptime_s": 600, "active": 0, "max_jobs": 4,
			"sessions": 0, "max_sessions": 4, "free_sessions": 4,
			"mem_total_mb": 8192, "mem_avail_mb": 6000, "load1": 0.1, "cpu": 4,
		},
	}})
	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(t.TempDir(), "leases.json")))
	rp := dynPolicy([]string{"agent"}, false)
	opts := Options{
		Want: "agent", NeedSession: true, Agent: "pi", EstMB: 200,
		RemoteOnly: true, Routing: &rp,
	}
	plan, err := PreflightOne(context.Background(), rt, mgr, "agent", opts)
	if err != nil {
		t.Fatalf("legacy agent 应命中 unicom-win: %v", err)
	}
	if !plan.OK() {
		t.Fatalf("常驻后端应在候选集: target=%q rejected=%q", plan.Target.Backend.Name, plan.RejectedText())
	}
	if got := len(plan.Ordered); got != 1 {
		t.Fatalf("同一执行端只能出现一次，ordered=%d", got)
	}
	if plan.Target.Backend.Name != "unicom-win" {
		t.Fatalf("target = %q, want unicom-win", plan.Target.Backend.Name)
	}
}
