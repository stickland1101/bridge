package preflight

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

// 现网形态夹具：unicom 常驻 Windows 4C/4.7G 可用，colab 4 核，kaggle 1 核。
// 旧逻辑 routing.order=[colab,kaggle]（+ -backend colab）会把 unicom 直接
// 排除在候选集之外；动态逻辑必须让 unicom 进入候选并给出可解释分数。
type dynFixtureExec struct {
	name     string
	kind     string
	priority int
	health   map[string]any
}

func dynFixtureNow() int64 { return time.Now().Unix() }

func dynFixtureExecs(expires int64) []dynFixtureExec {
	return []dynFixtureExec{
		{
			name: "unicom", priority: 1,
			health: map[string]any{
				"ok": true, "host": "cupc-jmz5lfh48gr40000", "os": "windows",
				"uptime_s": 39 * 3600, "active": 0, "max_jobs": 8,
				"sessions": 1, "max_sessions": 8, "free_sessions": 7,
				"mem_total_mb": 8192, "mem_avail_mb": 4713, "load1": 0.35, "cpu": 4,
			},
		},
		{
			name: "colab", kind: "colab", priority: 3,
			health: map[string]any{
				"ok": true, "host": "colab-runtime", "os": "linux",
				"uptime_s": 1800, "active": 1, "max_jobs": 4,
				"sessions": 1, "max_sessions": 4, "free_sessions": 3,
				"mem_total_mb": 12288, "mem_avail_mb": 9216, "load1": 0.8, "cpu": 4,
				"runtime_kind": "colab", "runtime_id": "colab-fixture-1",
				"lease_status": "active", "lease_expires_at": expires,
			},
		},
		{
			name: "kaggle", kind: "kaggle", priority: 2,
			health: map[string]any{
				"ok": true, "host": "kaggle-runtime", "os": "linux",
				"uptime_s": 1200, "active": 0, "max_jobs": 2,
				"sessions": 0, "max_sessions": 1, "free_sessions": 1,
				"mem_total_mb": 6144, "mem_avail_mb": 3072, "load1": 0.2, "cpu": 1,
				"runtime_kind": "kaggle", "runtime_id": "kaggle-fixture-1",
				"lease_status": "active", "lease_expires_at": expires,
			},
		},
	}
}

// dynFixtureRouter 为每台夹具执行端起一个真的 HTTP 健康端点，并写一份
// backends.json 交给 router.Load（真实配置解析 + 真实健康探测）。
func dynFixtureRouter(t *testing.T, execs []dynFixtureExec) *router.Router {
	t.Helper()
	type entry struct {
		Name         string   `json:"name"`
		URL          string   `json:"url"`
		Priority     int      `json:"priority"`
		Session      bool     `json:"session"`
		Exec         bool     `json:"exec"`
		Kind         string   `json:"kind,omitempty"`
		AllowedRoots []string `json:"allowed_roots,omitempty"`
	}
	entries := make([]entry, 0, len(execs))
	for _, e := range execs {
		e := e
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/health" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(e.health)
		}))
		t.Cleanup(srv.Close)
		entries = append(entries, entry{
			Name: e.name, URL: srv.URL, Priority: e.priority, Session: true, Exec: true, Kind: e.kind,
			AllowedRoots: []string{"/work", "/tmp", `C:\work`},
		})
	}
	raw, err := json.Marshal(map[string]any{
		"backends": entries, "health_ttl_s": 1,
		"max_load_per_cpu": 0, "failure_threshold": 2, "failure_cooldown_s": 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "backends.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := router.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func dynNames(bs []client.Backend) []string {
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, b.Name)
	}
	return out
}

func dynContains(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

func dynPolicy(order []string, dynamic bool) sched.RoutingPolicy {
	rp := sched.RoutingPolicy{Mode: sched.RoutingModePriority, BalanceMetric: sched.BalanceMetricScore, Order: order}
	if dynamic {
		on := true
		rp.Dynamic = &on
	}
	return rp
}

func dynCaptureLog(t *testing.T) *[]string {
	t.Helper()
	var lines []string
	prev := router.Logf
	router.Logf = func(format string, a ...any) { lines = append(lines, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { router.Logf = prev })
	return &lines
}

func TestDynamicRoutingAcceptanceFixture(t *testing.T) {
	expires := dynFixtureNow() + 7200
	execs := dynFixtureExecs(expires)
	rt := dynFixtureRouter(t, execs)
	ctx := context.Background()
	req := router.Request{NeedSession: true, EstMB: 2048}
	oldOrder := []string{"colab", "kaggle"}

	t.Run("first-failure-old-order-excludes-unicom", func(t *testing.T) {
		rp := dynPolicy(oldOrder, false)
		req.Routing = &rp
		got := dynNames(rt.CandidatesFor(ctx, req))
		if dynContains(got, "unicom") {
			t.Fatalf("旧逻辑不应包含 unicom，实际 %v", got)
		}
		// 派发方规格的失败原文：order 非空即候选集全集，unicom 永不入候选。
		t.Logf("FAIL(旧逻辑原文): routing.order=%v dynamic=off candidates=%v -> unicom 不在候选集", oldOrder, got)
	})

	t.Run("dynamic-order-is-weight-not-allowlist", func(t *testing.T) {
		lines := dynCaptureLog(t)
		rp := dynPolicy(oldOrder, true)
		req.Routing = &rp
		got := dynNames(rt.CandidatesFor(ctx, req))
		for _, want := range []string{"unicom", "colab", "kaggle"} {
			if !dynContains(got, want) {
				t.Fatalf("动态候选集应包含 %s，实际 %v", want, got)
			}
		}
		joined := strings.Join(*lines, "\n")
		for _, want := range []string{
			"DYN-ROUTE candidate=unicom", "DYN-ROUTE candidate=colab", "DYN-ROUTE candidate=kaggle",
			"DYN-SHADOW", "unknown=[", "downweight=[", "score=",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("决策日志缺少 %q：\n%s", want, joined)
			}
		}
		for _, line := range *lines {
			t.Logf("SMOKE-ON %s", line)
		}
	})

	t.Run("escape-switch-off-restores-old-exclusion", func(t *testing.T) {
		t.Setenv("BRIDGE_ROUTING_DYNAMIC", "0")
		rp := dynPolicy(oldOrder, true) // 配置仍开，env 显式覆盖为关
		req.Routing = &rp
		got := dynNames(rt.CandidatesFor(ctx, req))
		if dynContains(got, "unicom") {
			t.Fatalf("逃生开关关闭后应回到旧 order 白名单（不含 unicom），实际 %v", got)
		}
		t.Logf("SMOKE-OFF(escape) candidates=%v（旧 order=[colab,kaggle] 白名单）", got)
	})

	t.Run("join-and-leave-without-order-change", func(t *testing.T) {
		rp := dynPolicy(oldOrder, true)
		req.Routing = &rp
		// 下线 kaggle：候选集自动少一台，order 不变。
		down := dynFixtureRouter(t, execs[:2])
		gotDown := dynNames(down.CandidatesFor(ctx, req))
		if dynContains(gotDown, "kaggle") || !dynContains(gotDown, "unicom") {
			t.Fatalf("kaggle 下线后候选集应自动退出且保留 unicom，实际 %v", gotDown)
		}
		// 新接入一台 unicom2：零改 order 自动进候选。
		joined := append([]dynFixtureExec(nil), execs...)
		joined = append(joined, dynFixtureExec{
			name: "unicom2", priority: 0,
			health: map[string]any{
				"ok": true, "host": "unicom2", "os": "windows", "uptime_s": 600,
				"active": 0, "max_jobs": 4, "sessions": 0, "max_sessions": 4,
				"mem_total_mb": 8192, "mem_avail_mb": 6000, "load1": 0.1, "cpu": 8,
			},
		})
		up := dynFixtureRouter(t, joined)
		gotUp := dynNames(up.CandidatesFor(ctx, req))
		if !dynContains(gotUp, "unicom2") {
			t.Fatalf("新执行端应零改 order 自动进候选，实际 %v", gotUp)
		}
		t.Logf("JOIN-LEAVE order=%v down(kaggle 摘除)=%v up(unicom2 新接入)=%v", oldOrder, gotDown, gotUp)
	})

	t.Run("preflight-want-is-soft-in-dynamic", func(t *testing.T) {
		mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(t.TempDir(), "leases.json")))
		mgr.Colab = &sched.ColabRuntimeState{
			Leases: map[string]sched.ColabLease{}, Control: map[string]sched.ColabControl{}, Health: map[string]sched.ColabHealth{},
		}
		opts := Options{Want: "colab", NeedSession: true, EstMB: 2048}

		// 旧：-backend colab 是硬白名单，unicom 永不入候选。
		rpOld := dynPolicy(oldOrder, false)
		opts.Routing = &rpOld
		oldPlan, err := Choose(ctx, rt, mgr, opts)
		if err != nil {
			t.Fatal(err)
		}
		oldNames := dynNames([]client.Backend{oldPlan.Target.Backend})
		if oldPlan.Target.Backend.Name != "colab" {
			t.Fatalf("旧逻辑 want=colab 应只选 colab，实际 %v", oldNames)
		}
		t.Logf("FAIL(旧逻辑原文): want=colab dynamic=off ordered=%v -> unicom 不在候选集", oldNames)

		// 新：want 只作权重，unicom/colab/kaggle 全在候选集，分数可解释。
		rpNew := dynPolicy(oldOrder, true)
		opts.Routing = &rpNew
		newPlan, err := Choose(ctx, rt, mgr, opts)
		if err != nil {
			t.Fatal(err)
		}
		if !newPlan.Dynamic || len(newPlan.DynamicDecisions) < 3 {
			t.Fatalf("动态决策未生效：dynamic=%v decisions=%d", newPlan.Dynamic, len(newPlan.DynamicDecisions))
		}
		names := sched.DynamicNames(newPlan.DynamicDecisions)
		if !dynContains(names, "unicom") {
			t.Fatalf("want=colab 时动态候选集仍应包含 unicom，实际 %v", names)
		}
		t.Logf("SMOKE-ON %s", newPlan.DecisionLine("fixture"))
		for _, line := range newPlan.DynamicLines() {
			t.Logf("SMOKE-ON %s", line)
		}

		// 逃生：env 关掉，want 立刻回到硬白名单。
		t.Setenv("BRIDGE_ROUTING_DYNAMIC", "0")
		offPlan, err := Choose(ctx, rt, mgr, opts)
		if err != nil {
			t.Fatal(err)
		}
		if offPlan.Target.Backend.Name != "colab" || offPlan.Dynamic {
			t.Fatalf("逃生开关应回到旧 want 白名单，实际 backend=%s dynamic=%v", offPlan.Target.Backend.Name, offPlan.Dynamic)
		}
		t.Logf("SMOKE-OFF(escape) %s", offPlan.DecisionLine("fixture"))
	})
}
