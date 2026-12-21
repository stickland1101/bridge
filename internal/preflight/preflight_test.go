package preflight

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestChooseSkipsUnhealthyBackend(t *testing.T) {
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 1, MaxSessions: 6})
	colab := healthServerStatus(t, http.StatusServiceUnavailable)

	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "colab", "url": colab.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true, "max_concurrent": 2},
		{"name": "agent", "url": agent.URL, "priority": 100,
			"session": true, "exec": true, "max_concurrent": 4},
	}))
	mgr := testManager(t, nil, "", "")

	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi", EstMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Target.Backend.Name != "agent" {
		t.Fatalf("应回落 agent，得到 %q（rejected=%s）", plan.Target.Backend.Name, plan.RejectedText())
	}
	if !strings.Contains(plan.Rejected["colab"], "503") {
		t.Fatalf("colab 拒绝原因应包含 503：%q", plan.Rejected["colab"])
	}
}

func TestChooseRejectsExpiringLease(t *testing.T) {
	colab := healthServer(t, client.Health{OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2,
		RuntimeKind: "colab", RuntimeID: "lease-1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(5 * time.Minute).Unix()})
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		MaxJobs: 4, MaxSessions: 6})

	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "colab", "url": colab.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true},
		{"name": "agent", "url": agent.URL, "priority": 100,
			"session": true, "exec": true},
	}))
	mgr := testManager(t, nil, "", "")

	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Target.Backend.Name != "agent" {
		t.Fatalf("临期租约不应接新会话，得到 %q", plan.Target.Backend.Name)
	}
	if !strings.Contains(plan.Rejected["colab"], "expiring") {
		t.Fatalf("拒绝原因应指出临期：%q", plan.Rejected["colab"])
	}
}

func TestChooseManualDrainBlocksExplicitBackend(t *testing.T) {
	colab := healthServer(t, client.Health{OK: true, Name: "colab", Session: true,
		MaxJobs: 2, MaxSessions: 2, RuntimeKind: "colab", RuntimeID: "lease-1",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "colab", "url": colab.URL, "kind": "colab", "session": true, "exec": true},
	}))

	control := filepath.Join(t.TempDir(), "colab-control.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "backends": map[string]any{
		"colab": map[string]any{"drain_until": time.Now().Add(10 * time.Minute).Unix(),
			"reason": "maintenance"},
	}})
	if err := os.WriteFile(control, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := testManager(t, nil, "", control)

	plan, err := PreflightOne(context.Background(), rt, mgr, "colab", Options{NeedSession: true, Agent: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("排空中的 colab 不应通过预检")
	}
	if !strings.Contains(plan.Rejected["colab"], "drain") {
		t.Fatalf("拒绝原因应指出排空：%q", plan.Rejected["colab"])
	}
}

func TestExecAdmissionIgnoresSessionReserve(t *testing.T) {
	colab := healthServer(t, client.Health{OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 2, MaxSessions: 2,
		RuntimeKind: "colab", RuntimeID: "lease-1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "colab", "url": colab.URL, "kind": "colab", "session": true, "exec": true},
	}))
	mgr := testManager(t, nil, "", "")

	sess, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	if sess.OK() {
		t.Fatalf("会话槽位应保留，得到 %+v", sess.Target)
	}
	if !strings.Contains(sess.Rejected["colab"], "saturated") &&
		!strings.Contains(sess.Rejected["colab"], "reserve") {
		t.Fatalf("会话拒绝原因应指出槽位：%q", sess.Rejected["colab"])
	}

	exec, err := Choose(context.Background(), rt, mgr, Options{NeedSession: false})
	if err != nil {
		t.Fatal(err)
	}
	if !exec.OK() {
		t.Fatalf("一次性任务不应被会话保留槽位挡住：%s", exec.RejectedText())
	}
	if exec.Target.RemainingS < 0 {
		t.Fatalf("应带回租约剩余时间：%+v", exec.Target)
	}
}

func TestChooseUnknownBackend(t *testing.T) {
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:1", "session": true, "exec": true},
	}))
	if _, err := PreflightOne(context.Background(), rt, nil, "nope", Options{}); err == nil {
		t.Fatal("未知后端应返回错误")
	}
}

func TestWaitForCapacity(t *testing.T) {
	var up atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(client.Health{OK: true, Name: "agent",
			Session: true, MaxJobs: 2, MaxSessions: 2})
	}))
	t.Cleanup(srv.Close)
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "agent", "url": srv.URL, "session": true, "exec": true},
	}))
	mgr := testManager(t, nil, "", "")
	go func() {
		time.Sleep(120 * time.Millisecond)
		up.Store(true)
	}()
	plan, err := Wait(context.Background(), rt, mgr, Options{}, 2*time.Second, 30*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Backend.Name != "agent" {
		t.Fatalf("应等到容量：%+v rejected=%s", plan, plan.RejectedText())
	}
	if plan.Waited < 100*time.Millisecond {
		t.Fatalf("Waited=%s，应确实等过一轮", plan.Waited)
	}
}

func TestWaitTimesOutWithLastReason(t *testing.T) {
	srv := healthServerStatus(t, http.StatusServiceUnavailable)
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "agent", "url": srv.URL, "session": true, "exec": true},
	}))
	mgr := testManager(t, nil, "", "")
	plan, err := Wait(context.Background(), rt, mgr, Options{}, 100*time.Millisecond, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() || !plan.TimedOut {
		t.Fatalf("应超时：%+v", plan)
	}
	if !strings.Contains(plan.Rejected["agent"], "503") {
		t.Fatalf("超时要带回最后原因：%q", plan.Rejected["agent"])
	}
}

func TestRetryable(t *testing.T) {
	for _, s := range []string{
		"503 Service Unavailable: empty backend",
		"dial tcp 127.0.0.1:19002: connect: connection refused",
		"no available backend",
	} {
		if !Retryable(errString(s)) {
			t.Fatalf("%q 应可重试", s)
		}
	}
	for _, s := range []string{"", "exit status 2", "http 401: unauthorized"} {
		if Retryable(errString(s)) {
			t.Fatalf("%q 不应重试", s)
		}
	}
}

func TestTraceID(t *testing.T) {
	a, b := NewTraceID(), NewTraceID()
	if len(a) != 8 || a == b {
		t.Fatalf("trace id 异常：%q %q", a, b)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func healthServer(t *testing.T, h client.Health) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func healthServerStatus(t *testing.T, code int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "empty backend", code)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func backends(t *testing.T, rows []map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, err := json.Marshal(map[string]any{"backends": rows, "health_ttl_s": 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadRouter(t *testing.T, path string) *router.Router {
	t.Helper()
	rt, err := router.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func testManager(t *testing.T, lease map[string]any, leasePath, controlPath string) *sched.Manager {
	t.Helper()
	if lease != nil && leasePath == "" {
		leasePath = filepath.Join(t.TempDir(), "colab-lease.json")
		raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{lease}})
		if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if leasePath == "" {
		leasePath = filepath.Join(t.TempDir(), "colab-lease.json")
	}
	if controlPath == "" {
		controlPath = filepath.Join(t.TempDir(), "colab-control.json")
	}
	p := sched.DefaultPolicy()
	// 隔离 relay 死亡标记（ROOTFIX-L2）：测试不能读宿主真实状态。
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(t.TempDir(), "executor-dead.json"))
	mgr := sched.NewManager(p, sched.OpenStore(filepath.Join(t.TempDir(), "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFrom(leasePath, controlPath,
		filepath.Join(t.TempDir(), "colab-health.json"))
	return mgr
}

func TestChooseRefreshesSaturatedHealthCache(t *testing.T) {
	var free atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := client.Health{OK: true, Name: "agent", Session: true, Active: 2, MaxJobs: 2,
			MaxSessions: 6, Sessions: 0}
		if free.Load() {
			h.Active = 0
		}
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "agent", "url": srv.URL, "session": true, "exec": true, "max_concurrent": 2},
	}))
	mgr := testManager(t, nil, "", "")
	if plan, err := Choose(context.Background(), rt, mgr, Options{}); err != nil || plan.OK() {
		t.Fatalf("第一次应饱和：ok=%v err=%v rejected=%s", plan.OK(), err, plan.RejectedText())
	}
	// 槽位释放后，即使 health_ttl 还没过期，也要清缓存重新探测。
	free.Store(true)
	plan, err := Choose(context.Background(), rt, mgr, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("第二次应清缓存后看到空槽：%s", plan.RejectedText())
	}
}
