package router

import (
	"context"
	"testing"

	"github.com/stickland1101/bridge/internal/sched"
)

// unicom 单 lane canary 窄门必须真的作用在候选集上：非 canary lane 不探测
// 也不返回 unicom；canary lane 正常返回；其它后端不受影响。
func TestUnicomCanaryGateFiltersCandidates(t *testing.T) {
	unicom := fakeHealth(t, map[string]any{
		"ok": true, "sessions": 0, "max_sessions": 4, "session": true,
		"active": 0, "max_jobs": 4,
	})
	colab := fakeHealth(t, map[string]any{
		"ok": true, "sessions": 0, "max_sessions": 4, "session": true,
		"active": 0, "max_jobs": 4,
	})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "unicom-win", "url": unicom.URL, "priority": 10, "session": true, "exec": true},
			{"name": "colab-a", "url": colab.URL, "priority": 5, "session": true, "exec": true},
		},
		"health_ttl_s": 1,
	})

	on := true
	rp := sched.RoutingPolicy{UnicomCanary: &sched.UnicomCanaryPolicy{
		Enabled: &on, Mode: "enforce", LaneID: "lane-8068",
	}}
	ctx := context.Background()

	got := rt.CandidatesFor(ctx, Request{NeedSession: true, Routing: &rp, LaneID: "lane-other"})
	if len(got) != 1 || got[0].Name != "colab-a" {
		t.Fatalf("非 canary lane 不应拿到 unicom: %+v", got)
	}
	got = rt.CandidatesFor(ctx, Request{NeedSession: true, Routing: &rp, LaneID: "lane-8068"})
	if len(got) != 2 {
		t.Fatalf("canary lane 应拿到两个候选: %+v", got)
	}
	// 默认关闭时与非 canary lane 无关，unicom 照常参与。
	off := sched.RoutingPolicy{}
	got = rt.CandidatesFor(ctx, Request{NeedSession: true, Routing: &off, LaneID: "lane-other"})
	if len(got) != 2 {
		t.Fatalf("默认关闭不应过滤: %+v", got)
	}
}
