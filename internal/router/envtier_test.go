package router

import (
	"context"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// 环境分级隔离：普通 lane 只能看到 prod/staging 后端，backtest 只能看到
// 显式标 backtest 的后端，避免回测占用普通 lane 的会话槽。
func TestCandidatesForEnvTierIsolation(t *testing.T) {
	fields := map[string]any{
		"ok": true, "active": 0, "max_jobs": 4,
		"sessions": 0, "max_sessions": 4, "session": true,
	}
	prodSrv := fakeHealth(t, fields)
	btSrv := fakeHealth(t, fields)
	stagingSrv := fakeHealth(t, fields)
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "prod", "url": prodSrv.URL, "priority": 10, "session": true, "exec": true},
			{"name": "bt", "url": btSrv.URL, "priority": 10, "session": true, "exec": true, "env_tier": "backtest"},
			{"name": "staging", "url": stagingSrv.URL, "priority": 10, "session": true, "exec": true, "env_tier": "staging"},
		},
	})
	ctx := context.Background()
	names := func(bs []client.Backend) []string {
		out := make([]string, 0, len(bs))
		for _, b := range bs {
			out = append(out, b.Name)
		}
		return out
	}
	cases := []struct {
		tier string
		want string
	}{
		{"", "prod"},
		{"prod", "prod"},
		{"staging", "staging"},
		{"backtest", "bt"},
	}
	for _, tc := range cases {
		got := names(rt.CandidatesFor(ctx, Request{NeedSession: true, EnvTier: tc.tier}))
		if len(got) != 1 || got[0] != tc.want {
			t.Fatalf("tier %q candidates = %v, want [%s]", tc.tier, got, tc.want)
		}
	}
}

func TestCandidatesForInvalidEnvTierFailsClosed(t *testing.T) {
	srv := fakeHealth(t, map[string]any{
		"ok": true, "active": 0, "max_jobs": 4,
		"sessions": 0, "max_sessions": 4, "session": true,
	})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "prod", "url": srv.URL, "priority": 10, "session": true, "exec": true},
			{"name": "bad", "url": srv.URL, "priority": 10, "session": true, "exec": true, "env_tier": "dev"},
		},
	})
	if got := rt.CandidatesFor(context.Background(), Request{NeedSession: true, EnvTier: "dev"}); len(got) != 0 {
		t.Fatalf("invalid request tier matched backends: %+v", got)
	}
	if got := rt.CandidatesFor(context.Background(), Request{NeedSession: true}); len(got) != 1 || got[0].Name != "prod" {
		t.Fatalf("invalid backend tier must be skipped: %+v", got)
	}
}
