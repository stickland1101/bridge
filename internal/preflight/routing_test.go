package preflight

import (
	"context"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
)

// TestChooseRoutingOrder：Choose 的排序与 router.CandidatesFor 一致，
// Order 分层优先于负载打分。
func TestChooseRoutingOrder(t *testing.T) {
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 6,
		MemTotalMB: 8000, MemAvailMB: 5000, Load1: 1.8, CPU: 2})
	beta := healthServer(t, client.Health{OK: true, Name: "beta", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 6,
		MemTotalMB: 8000, MemAvailMB: 1000, Load1: 0.1, CPU: 2})
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "agent", "url": agent.URL, "priority": 100, "session": true, "exec": true},
		{"name": "beta", "url": beta.URL, "priority": 50, "session": true, "exec": true},
	}))
	mgr := testManager(t, nil, "", "")
	ctx := context.Background()

	// 无 Routing：EstMB>0 按打分，余量大的 agent 第一。
	plan, err := Choose(ctx, rt, mgr, Options{NeedSession: true, Agent: "pi", EstMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Target.Backend.Name != "agent" {
		t.Fatalf("无 Routing 时应选 agent，得到 %q", plan.Target.Backend.Name)
	}
	// Order 指定 beta 优先：与 CandidatesFor 一致。
	rp := &sched.RoutingPolicy{Mode: sched.RoutingModePriority, Order: []string{"beta", "agent"}}
	plan, err = Choose(ctx, rt, mgr, Options{NeedSession: true, Agent: "pi", EstMB: 200, Routing: rp})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Target.Backend.Name != "beta" {
		t.Fatalf("Order 应选 beta，得到 %q", plan.Target.Backend.Name)
	}
	if len(plan.Ordered) != 2 || plan.Ordered[0].Backend.Name != "beta" || plan.Ordered[1].Backend.Name != "agent" {
		t.Fatalf("Ordered 应为 beta,agent，得到 %v", orderedNames(plan))
	}
}

// TestChooseBalanceSessions：balance 模式按最少会话数选端。
func TestChooseBalanceSessions(t *testing.T) {
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 5, MaxSessions: 6,
		MemTotalMB: 8000, MemAvailMB: 5000, Load1: 0.1, CPU: 2})
	beta := healthServer(t, client.Health{OK: true, Name: "beta", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 6,
		MemTotalMB: 8000, MemAvailMB: 1000, Load1: 0.1, CPU: 2})
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "agent", "url": agent.URL, "priority": 100, "session": true, "exec": true},
		{"name": "beta", "url": beta.URL, "priority": 50, "session": true, "exec": true},
	}))
	mgr := testManager(t, nil, "", "")
	rp := &sched.RoutingPolicy{Mode: sched.RoutingModeBalance, BalanceMetric: sched.BalanceMetricSessions}
	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi", EstMB: 200, Routing: rp})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Target.Backend.Name != "beta" {
		t.Fatalf("sessions 口径应选最空的 beta，得到 %q（ordered=%v）", plan.Target.Backend.Name, orderedNames(plan))
	}
}

func orderedNames(plan Plan) string {
	names := make([]string, 0, len(plan.Ordered))
	for _, t := range plan.Ordered {
		names = append(names, t.Backend.Name)
	}
	return strings.Join(names, ",")
}
