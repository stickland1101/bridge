package main

// cmdShim() 拆分后的单测：覆盖 stripShimDashDash、resolveShimFallbackArgs、
// initShimSessionLog、resolveShimSession、resolveSchedRoute、applyPlacement、
// shimRun 的各准备阶段、finishRemoteSession，以及 shim.go 里原来
// 0% 的一批小函数（backendConfigured/namesOf/hasRemote、远端目录推导、
// dirSizeExceeds、atoiOr、logger/markActive、splitLines、isColabBackend）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/piauth"
	"github.com/stickland1101/bridge/internal/placement"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
	"github.com/stickland1101/bridge/internal/sessionfile"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

func testLogger(t *testing.T) *logger {
	t.Helper()
	t.Setenv("BRIDGE_LOG", filepath.Join(t.TempDir(), "shim.log"))
	return newLogger()
}

func shimHealthServer(t *testing.T, h client.Health) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func shimWriteBackends(t *testing.T, rows []map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{"backends": rows, "health_ttl_s": 1})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func shimLoadRouter(t *testing.T, path string) *router.Router {
	t.Helper()
	rt, err := router.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestStripShimDashDash(t *testing.T) {
	if got := stripShimDashDash([]string{"--", "--mode", "rpc"}); len(got) != 2 || got[0] != "--mode" {
		t.Fatalf("got %v", got)
	}
	if got := stripShimDashDash([]string{"--mode", "rpc"}); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if got := stripShimDashDash(nil); got != nil {
		t.Fatalf("got %v", got)
	}
}

func TestResolveShimFallbackArgs(t *testing.T) {
	logf := testLogger(t)
	args := []string{"--mode", "rpc"}
	t.Setenv("BRIDGE_FALLBACK_ARGS", "")
	if got := resolveShimFallbackArgs(args, logf); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	t.Setenv("BRIDGE_FALLBACK_ARGS", `["--output-format","stream-json","-p","hi"]`)
	if got := resolveShimFallbackArgs(args, logf); len(got) != 4 || got[3] != "hi" {
		t.Fatalf("got %v", got)
	}
	t.Setenv("BRIDGE_FALLBACK_ARGS", "not json")
	if got := resolveShimFallbackArgs(args, logf); len(got) != 2 {
		t.Fatalf("坏 JSON 应回退到当前 argv: %v", got)
	}
	t.Setenv("BRIDGE_FALLBACK_ARGS", "[]")
	if got := resolveShimFallbackArgs(args, logf); len(got) != 2 {
		t.Fatalf("空数组应回退到当前 argv: %v", got)
	}
}

func TestInitShimSessionLog(t *testing.T) {
	logf := testLogger(t)
	t.Setenv("BRIDGE_SESSIONS_FILE", "0")
	t.Setenv("BRIDGE_TRACE_ID", "trace-abc")
	if got := initShimSessionLog(logf); got != "trace-abc" {
		t.Fatalf("trace = %q", got)
	}
	if logf.sess == nil {
		t.Fatal("sess 不应为空")
	}
	// 未注入时自动生成。
	t.Setenv("BRIDGE_TRACE_ID", "")
	if got := initShimSessionLog(logf); got == "" {
		t.Fatal("trace 不应为空")
	}
	// 写文件时 START 事件应落盘。
	sessFile := filepath.Join(t.TempDir(), "sessions.jsonl")
	t.Setenv("BRIDGE_SESSIONS_FILE", sessFile)
	t.Setenv("BRIDGE_TRACE_ID", "trace-file")
	initShimSessionLog(logf)
	raw, err := os.ReadFile(sessFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "START") || !strings.Contains(string(raw), "trace-file") {
		t.Fatalf("sessions.jsonl = %s", raw)
	}
}

func TestResolveShimSession(t *testing.T) {
	logf := testLogger(t)
	dir := t.TempDir()
	plan, ok := resolveShimSession([]string{"--session", "/tmp/.pi/abc.jsonl"}, dir, "pi", logf)
	if !ok || plan.Kind != sessionfile.KindPath {
		t.Fatalf("plan=%+v ok=%v", plan, ok)
	}
	// claude 的 --session-id 必须隔离，不能走 pi 解析。
	if _, ok := resolveShimSession([]string{"--session", "/tmp/.pi/abc.jsonl"}, dir, "claude", logf); ok {
		t.Fatal("claude 不应启用 pi 会话计划")
	}
	if _, ok := resolveShimSession([]string{"--no-session"}, dir, "pi", logf); ok {
		t.Fatal("--no-session 应禁用")
	}
	plan, ok = resolveShimSession([]string{"--mode", "rpc"}, dir, "pi", logf)
	if !ok || plan.Kind != sessionfile.KindNew {
		t.Fatalf("新建应为 KindNew: %+v ok=%v", plan, ok)
	}
}

func fakeDecide(t *testing.T, seq []sched.Decision, errs []error) func(bool) (sched.Decision, error) {
	t.Helper()
	i := 0
	return func(ignoreAffinity bool) (sched.Decision, error) {
		t.Helper()
		if i >= len(seq) {
			t.Fatalf("decide 调用次数超出预期（第 %d 次）", i+1)
		}
		d, err := seq[i], errs[i]
		i++
		return d, err
	}
}

func TestResolveSchedRoute(t *testing.T) {
	logf := testLogger(t)
	cands := []client.Backend{{Name: "agent"}, {Name: "colab"}}
	never := func(d sched.Decision) time.Duration { return 0 }
	noPin := func(b string) []client.Backend { return nil }

	// decide 报错：fail-open，沿用旧选路。
	route, got, _ := resolveSchedRoute(
		func(bool) (sched.Decision, error) { return sched.Decision{}, errors.New("boom") },
		never, false, true, logf, cands, "", noPin)
	if route != routeUndecided || len(got) != 2 {
		t.Fatalf("route=%v got=%v", route, got)
	}
	// 本地 / 失败 / 排队超时。
	route, _, dec := resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{{Mode: sched.DecisionLocal, Reason: "local first"}},
		[]error{nil}), never, false, true, logf, cands, "", noPin)
	if route != routeLocal || dec.Reason != "local first" {
		t.Fatalf("route=%v dec=%+v", route, dec)
	}
	route, _, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{{Mode: sched.DecisionFail, Backend: "agent", Reason: "nope"}},
		[]error{nil}), never, false, true, logf, cands, "", noPin)
	if route != routeFail {
		t.Fatalf("route=%v", route)
	}
	route, _, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{{Mode: sched.DecisionQueue, Backend: "agent", Reason: "wait"}},
		[]error{nil}), never, true, true, logf, cands, "", noPin)
	if route != routeQueue {
		t.Fatalf("route=%v", route)
	}
	// observe 模式：决策只记日志，不改选路。
	route, got, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{{Mode: sched.DecisionRemote, Backend: "colab"}},
		[]error{nil}), never, false, false, logf, cands, "", noPin)
	if route != routeUndecided || len(got) != 2 || got[0].Name != "agent" {
		t.Fatalf("observe 应原样返回: route=%v got=%v", route, got)
	}
	// 远端：无 pin 时把首选挪到前面。
	route, got, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{{Mode: sched.DecisionRemote, Backend: "colab"}},
		[]error{nil}), never, false, true, logf, cands, "", noPin)
	if route != routeRemote || len(got) != 2 || got[0].Name != "colab" {
		t.Fatalf("route=%v got=%v", route, got)
	}
	// 远端 + pin：候选集里没有该后端时用 pinCands 补。
	pinCalled := false
	route, got, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{{Mode: sched.DecisionRemote, Backend: "colab"}},
		[]error{nil}), never, false, true, logf, []client.Backend{{Name: "agent"}}, "colab",
		func(b string) []client.Backend {
			pinCalled = true
			return []client.Backend{{Name: b}}
		})
	if route != routeRemote || !pinCalled || len(got) != 1 || got[0].Name != "colab" {
		t.Fatalf("route=%v pinCalled=%v got=%v", route, pinCalled, got)
	}
	// 排队等待：queue -> queue -> remote（每次 sleep 1s）。
	route, got, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{
			{Mode: sched.DecisionQueue, Backend: "agent"},
			{Mode: sched.DecisionQueue, Backend: "agent"},
			{Mode: sched.DecisionRemote, Backend: "agent"},
		},
		[]error{nil, nil, nil}),
		func(d sched.Decision) time.Duration { return 5 * time.Second },
		false, true, logf, cands, "", noPin)
	if route != routeRemote || got[0].Name != "agent" {
		t.Fatalf("排队后应走到远端: route=%v got=%v", route, got)
	}
	// 等待中 decide 报错：fail-open。
	route, _, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{{Mode: sched.DecisionQueue, Backend: "agent"}, {}},
		[]error{nil, errors.New("boom")}),
		func(d sched.Decision) time.Duration { return 5 * time.Second },
		false, true, logf, cands, "", noPin)
	if route != routeUndecided {
		t.Fatalf("route=%v", route)
	}
	// 软 affinity 回退：等不到执行端就回默认选路。
	route, _, dec = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{
			{Mode: sched.DecisionQueue, Backend: "agent", Reason: "affinity: wait"},
			{Mode: sched.DecisionLocal, Backend: "", Reason: "affinity fallback"},
		},
		[]error{nil, nil}), never, false, true, logf, cands, "", noPin)
	if route != routeLocal || dec.Mode != sched.DecisionLocal {
		t.Fatalf("route=%v dec=%+v", route, dec)
	}
	// affinity 回退仍排队：保持排队超时。
	route, _, _ = resolveSchedRoute(fakeDecide(t,
		[]sched.Decision{
			{Mode: sched.DecisionQueue, Backend: "agent", Reason: "affinity: wait"},
			{Mode: sched.DecisionQueue, Backend: "agent"},
		},
		[]error{nil, nil}), never, false, true, logf, cands, "", noPin)
	if route != routeQueue {
		t.Fatalf("route=%v", route)
	}
}

func testShimRun(t *testing.T) *shimRun {
	t.Helper()
	return &shimRun{
		logf:    testLogger(t),
		ctx:     context.Background(),
		sigDone: make(chan struct{}),
	}
}

func TestShimRunLoadLocalEnv(t *testing.T) {
	r := testShimRun(t)
	t.Setenv("BRIDGE_REMOTE_BIN", "pi-test")
	t.Setenv("BRIDGE_LOCAL_BIN", "/bin/true")
	t.Setenv("BRIDGE_CONFIG", "/tmp/x-test.json")
	t.Setenv("BRIDGE_FALLBACK", "0")
	t.Setenv("BRIDGE_FALLBACK_ARGS", "")
	r.args = []string{"--mode", "rpc"}
	r.loadLocalEnv()
	if r.cwd == "" || r.remoteBin != "pi-test" || r.localBin != "/bin/true" {
		t.Fatalf("cwd/remoteBin/localBin = %q/%q/%q", r.cwd, r.remoteBin, r.localBin)
	}
	if r.cfgPath != "/tmp/x-test.json" || r.fallback {
		t.Fatalf("cfgPath/fallback = %q/%v", r.cfgPath, r.fallback)
	}
	if len(r.localArgs) != 2 {
		t.Fatalf("localArgs = %v", r.localArgs)
	}
	t.Setenv("BRIDGE_FALLBACK_ARGS", `["orig","--x"]`)
	r.loadLocalEnv()
	if len(r.localArgs) != 2 || r.localArgs[0] != "orig" {
		t.Fatalf("localArgs = %v", r.localArgs)
	}
}

func TestShimRunLoadRouter(t *testing.T) {
	r := testShimRun(t)
	r.cfgPath = filepath.Join(t.TempDir(), "no-such.json")
	if _, err := r.loadRouter(); err == nil {
		t.Fatal("配置缺失应报错")
	}
	agent := shimHealthServer(t, client.Health{OK: true, Name: "agent", Session: true, MaxJobs: 4})
	r.cfgPath = shimWriteBackends(t, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
	})
	rt, err := r.loadRouter()
	if err != nil {
		t.Fatal(err)
	}
	if len(rt.Config().Backends) != 1 {
		t.Fatalf("backends = %v", rt.Config().Backends)
	}
}

func TestShimRunPreparePathsAndSession(t *testing.T) {
	r := testShimRun(t)
	dir := t.TempDir()
	agent := shimHealthServer(t, client.Health{OK: true, Name: "agent", Session: true, MaxJobs: 4})
	cfgPath := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"backends":     []map[string]any{{"name": "agent", "url": agent.URL, "session": true, "exec": true}},
		"path_map":     map[string]string{dir: "/work"},
		"health_ttl_s": 1,
	})
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r.rt = shimLoadRouter(t, cfgPath)
	r.args = []string{"--session", "/tmp/.pi/abc.jsonl"}
	r.remoteBin = "pi"
	r.cwd = dir
	t.Setenv("BRIDGE_AGENT", "")
	r.preparePaths()
	if r.remoteCwd != "/work" || len(r.baseArgv) != 3 || r.baseArgv[0] != "pi" {
		t.Fatalf("remoteCwd/baseArgv = %q/%v", r.remoteCwd, r.baseArgv)
	}
	r.prepareSession()
	if r.agent != "pi" || !r.sessOK || r.sessPlan.Kind != sessionfile.KindPath {
		t.Fatalf("agent/sessOK/kind = %q/%v/%v", r.agent, r.sessOK, r.sessPlan.Kind)
	}
	// claude 不启用 pi 会话计划。
	r2 := testShimRun(t)
	r2.rt = r.rt
	r2.args = []string{"--session", "/tmp/.pi/abc.jsonl"}
	r2.remoteBin = "/usr/local/bin/claude"
	r2.cwd = dir
	t.Setenv("BRIDGE_AGENT", "")
	r2.preparePaths()
	r2.prepareSession()
	if r2.agent != "claude" || r2.sessOK {
		t.Fatalf("agent/sessOK = %q/%v", r2.agent, r2.sessOK)
	}
}

func TestShimRunPrepareRoute(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("BRIDGE_SCHED", filepath.Join(dir, "sched.json"))
	t.Setenv("BRIDGE_PLACEMENT", filepath.Join(dir, "placement.json"))
	t.Setenv("BRIDGE_FORCE_BACKEND", "")
	t.Setenv("BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE", "")
	t.Setenv("BRIDGE_AGENT", "")
	r := testShimRun(t)
	r.rt = shimLoadRouter(t, shimWriteBackends(t, []map[string]any{}))
	r.args = []string{"--mode", "rpc"}
	r.cwd = dir
	r.agent = "pi"
	pl, err := placement.Load("")
	if err != nil {
		t.Fatal(err)
	}
	r.placements = pl
	r.prepareRoute()
	if r.schedKey != "cwd:"+dir {
		t.Fatalf("schedKey = %q", r.schedKey)
	}
	if r.pinBackend != "" || !r.remoteOK || r.resumed {
		t.Fatalf("pin/remoteOK/resumed = %q/%v/%v, want \"\"/true/false (pi 恒可远端)", r.pinBackend, r.remoteOK, r.resumed)
	}
	if r.estRemote != 0 {
		t.Fatalf("默认不应预置 estRemote，得到 %d", r.estRemote)
	}
	if r.policy.Mode == "" || r.schedMgr == nil {
		t.Fatal("policy/mgr 不应为空")
	}
}

func TestShimRunSelectCandidatesEmpty(t *testing.T) {
	r := testShimRun(t)
	r.rt = shimLoadRouter(t, shimWriteBackends(t, []map[string]any{}))
	r.agent = "pi"
	r.estRemote = 200
	r.remoteOK = true
	r.policy = sched.DefaultPolicy()
	if got := r.selectCandidates(); len(got) != 0 {
		t.Fatalf("无后端时应为空: %v", got)
	}
}

func TestApplyPlacement(t *testing.T) {
	agent := shimHealthServer(t, client.Health{OK: true, Name: "agent", Session: true, MaxJobs: 4})
	rt := shimLoadRouter(t, shimWriteBackends(t, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
	}))
	newRun := func(pin placement.Pin) *shimRun {
		r := testShimRun(t)
		r.rt = rt
		r.ctx = context.Background()
		r.pinRule = pin
		r.localBin = "/bin/true"
		return r
	}
	// 未配置的后端：硬失败。
	if _, handled, code := newRun(placement.Pin{Backend: "nope"}).applyPlacement(nil); !handled || code != 1 {
		t.Fatalf("handled/code = %v/%d", handled, code)
	}
	// 已配置且在线：返回该后端候选。
	// 注意 atoiOr 把 0 当无效值回退到 30s，所以等待时限用 1s 而不是 0。
	t.Setenv("BRIDGE_PLACEMENT_WAIT", "1")
	cands, handled, code := newRun(placement.Pin{Backend: "agent"}).applyPlacement(nil)
	if handled || code != 0 || len(cands) != 1 || cands[0].Name != "agent" {
		t.Fatalf("handled/code/cands = %v/%d/%v", handled, code, cands)
	}
	// 已配置但不在线：硬失败（不回落本地）。
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	rtDown := shimLoadRouter(t, shimWriteBackends(t, []map[string]any{
		{"name": "agent", "url": down.URL, "session": true, "exec": true},
	}))
	r := testShimRun(t)
	r.rt = rtDown
	r.ctx = context.Background()
	r.pinRule = placement.Pin{Backend: "agent"}
	if _, handled, code := r.applyPlacement(nil); !handled || code != 1 {
		t.Fatalf("handled/code = %v/%d", handled, code)
	}
}

func testFinishRun(t *testing.T) *shimRun {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "leases.json")))
	r := testShimRun(t)
	r.schedMgr = mgr
	r.schedKey = "cwd:/tmp"
	r.fallback = true
	r.localBin = "/bin/true"
	r.localArgs = []string{"--x"}
	r.stdinBuf = sessionclient.NewInput(8 << 20)
	r.sigCh = make(chan os.Signal, 2)
	return r
}

func TestFinishRemoteSession(t *testing.T) {
	agent := shimHealthServer(t, client.Health{OK: true, Name: "agent", Session: true, MaxJobs: 4})
	rt := shimLoadRouter(t, shimWriteBackends(t, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
		{"name": "colab", "url": agent.URL, "kind": "colab", "session": true, "exec": true},
	}))
	// 压根没接上：换下一个后端。
	r := testFinishRun(t)
	r.rt = rt
	if code, done := r.finishRemoteSession(client.Backend{Name: "agent"}, client.New(client.Backend{Name: "agent"}),
		sessionclient.Result{NeverConnected: true, Reason: "dial fail"}, "", time.Now(), client.Health{}); done || code != 0 {
		t.Fatalf("code/done = %d/%v", code, done)
	}
	// colab 没接上：记一次连续失败，同样换下一个。
	r = testFinishRun(t)
	r.rt = rt
	if code, done := r.finishRemoteSession(client.Backend{Name: "colab", Kind: "colab"}, client.New(client.Backend{Name: "colab"}),
		sessionclient.Result{NeverConnected: true, Reason: "dial fail"}, "", time.Now(), client.Health{}); done || code != 0 {
		t.Fatalf("code/done = %d/%v", code, done)
	}
	// 正常退出。
	r = testFinishRun(t)
	r.rt = rt
	if code, done := r.finishRemoteSession(client.Backend{Name: "agent"}, client.New(client.Backend{Name: "agent"}),
		sessionclient.Result{Exited: true, Code: 3}, "", time.Now(), client.Health{}); !done || code != 3 {
		t.Fatalf("code/done = %d/%v", code, done)
	}
	// 不可回退的异常结束：按退出码结束。
	r = testFinishRun(t)
	r.rt = rt
	if code, done := r.finishRemoteSession(client.Backend{Name: "agent"}, client.New(client.Backend{Name: "agent"}),
		sessionclient.Result{Code: 5, Reason: "boom"}, "", time.Now(), client.Health{}); !done || code != 5 {
		t.Fatalf("code/done = %d/%v", code, done)
	}
	// 收到信号：128+信号号。
	r = testFinishRun(t)
	r.rt = rt
	r.gotSignal = syscall.SIGTERM
	close(r.sigDone)
	if code, done := r.finishRemoteSession(client.Backend{Name: "agent"}, client.New(client.Backend{Name: "agent"}),
		sessionclient.Result{Exited: true, Code: 0}, "", time.Now(), client.Health{}); !done || code != 143 {
		t.Fatalf("code/done = %d/%v, want 143/true", code, done)
	}
}

func TestBuildRemoteArgvInactive(t *testing.T) {
	r := testShimRun(t)
	r.baseArgv = []string{"pi", "--mode", "rpc"}
	r.args = []string{"--mode", "rpc"}
	r.remoteBin = "pi"
	argv, sessionPath := r.buildRemoteArgv(nil, "/tmp/.pi/agent/sessions")
	if sessionPath != "" || len(argv) != 3 || argv[0] != "pi" {
		t.Fatalf("argv/path = %v/%q", argv, sessionPath)
	}
}

func TestShimSmallHelpers(t *testing.T) {
	agent := shimHealthServer(t, client.Health{OK: true, Name: "agent", Session: true, MaxJobs: 4})
	rt := shimLoadRouter(t, shimWriteBackends(t, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
	}))
	if !backendConfigured(rt, "agent") || backendConfigured(rt, "nope") {
		t.Fatal("backendConfigured 错误")
	}
	if got := namesOf([]client.Backend{{Name: "a"}, {Name: "b"}}); len(got) != 2 || got[1] != "b" {
		t.Fatalf("namesOf = %v", got)
	}
	if !hasRemote([]client.Backend{{Name: "agent"}}) || hasRemote([]client.Backend{{Name: "x", Local: true}}) {
		t.Fatal("hasRemote 错误")
	}
	if hasRemote(nil) {
		t.Fatal("空候选不应算有远端")
	}
	// 远端目录推导：显式环境 > health 上报 > child_home > /tmp。
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	h := client.Health{PiAgentDir: "/x/agent", PiSessionDir: "/x/sessions", ChildHome: "/home/c"}
	if got := piauth.RemoteAgentDir(h); got != "/x/agent" {
		t.Fatalf("agentDir = %q", got)
	}
	if got := remoteSessionsDir(h); got != "/x/sessions" {
		t.Fatalf("sessionsDir = %q", got)
	}
	if got := remoteSessionHome(h); got != "/home/c" {
		t.Fatalf("sessionHome = %q", got)
	}
	if got := piauth.RemoteAgentDir(client.Health{ChildHome: "/home/c"}); got != "/home/c/.pi/agent" {
		t.Fatalf("child_home 推导错误: %q", got)
	}
	if got := remoteSessionsDir(client.Health{ChildHome: "/home/c"}); got != "/home/c/.pi/agent/sessions" {
		t.Fatalf("sessions 推导错误: %q", got)
	}
	if got := piauth.RemoteAgentDir(client.Health{}); got != "/tmp/.pi/agent" {
		t.Fatalf("兜底错误: %q", got)
	}
	if got := remoteSessionHome(client.Health{}); got != "/tmp" {
		t.Fatalf("兜底错误: %q", got)
	}
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "/env/agent/")
	if got := piauth.RemoteAgentDir(h); got != "/env/agent" {
		t.Fatalf("环境变量应优先: %q", got)
	}
	// dirSizeExceeds：跳过重目录。
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git", "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "objects", "big"), make([]byte, 100000), 0o600); err != nil {
		t.Fatal(err)
	}
	if size, over := dirSizeExceeds(dir, 1<<20); over || size != 5 {
		t.Fatalf("size/over = %d/%v, want 5/false", size, over)
	}
	if _, over := dirSizeExceeds(dir, 4); !over {
		t.Fatal("超过上限应报 over")
	}
	// atoiOr：0 与非法值都退回默认值。
	if atoiOr("12", 7) != 12 || atoiOr("0", 7) != 7 || atoiOr("x", 7) != 7 || atoiOr("", 7) != 7 {
		t.Fatal("atoiOr 语义错误")
	}
	// isColabBackend：kind 声明或 health 自报任一命中。
	if !isColabBackend(rt, client.Backend{Name: "colab", Kind: "colab"}) {
		t.Fatal("kind=colab 应命中")
	}
	if isColabBackend(rt, client.Backend{Name: "agent"}) {
		t.Fatal("agent 不应命中")
	}
}

func TestGotSignalOrNil(t *testing.T) {
	done := make(chan struct{})
	var sig os.Signal = syscall.SIGTERM
	if gotSignalOrNil(done, &sig) != nil {
		t.Fatal("未关闭时应返回 nil")
	}
	close(done)
	if gotSignalOrNil(done, &sig) != syscall.SIGTERM {
		t.Fatal("关闭后应返回信号")
	}
}

func TestSplitLinesAndHasPrefixPID(t *testing.T) {
	lines := splitLines([]byte("a\nb\nc"))
	if len(lines) != 3 || string(lines[2]) != "c" {
		t.Fatalf("lines = %q", lines)
	}
	if len(splitLines([]byte("a\n"))) != 1 || len(splitLines(nil)) != 0 {
		t.Fatal("尾部换行/空输入处理错误")
	}
	if !hasPrefixPID([]byte("1234 hello"), 1234) || hasPrefixPID([]byte("123 hello"), 1234) {
		t.Fatal("hasPrefixPID 错误")
	}
}

func TestLoggerEventAndMarkActive(t *testing.T) {
	dir := t.TempDir()
	logf := testLogger(t)
	logf.sess = sessionlog.NewWriter(filepath.Join(dir, "sessions.jsonl"), "test-id", dir)
	logf.event(sessionlog.KindStart, "", "", 0, false)
	raw, err := os.ReadFile(filepath.Join(dir, "sessions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "START") {
		t.Fatalf("事件未落盘: %s", raw)
	}
	logf.Close()

	// markActive：写 pid 行，release 后清除。
	markFile := filepath.Join(dir, "mark")
	t.Setenv("BRIDGE_MARK", markFile)
	release := markActive(logf)
	raw, err = os.ReadFile(markFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), fmt.Sprintf("%d ", os.Getpid())) {
		t.Fatalf("mark 文件内容错误: %s", raw)
	}
	release()
	raw, _ = os.ReadFile(markFile)
	if strings.TrimSpace(string(raw)) != "" {
		t.Fatalf("release 后 mark 应清空: %q", raw)
	}
}

func TestStartHeartbeat(t *testing.T) {
	logf := testLogger(t)
	t.Setenv("BRIDGE_HEARTBEAT", "0")
	stop := startHeartbeat(logf)
	stop() // 0 表示关闭，应为 no-op
	t.Setenv("BRIDGE_HEARTBEAT", "1")
	stop = startHeartbeat(logf)
	stop()
}

func TestDefaultPaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BRIDGE_CONFIG", filepath.Join(dir, "backends.json"))
	if got := defaultConfigPath(); got != filepath.Join(dir, "backends.json") {
		t.Fatalf("BRIDGE_CONFIG 应优先: %q", got)
	}
	if got := defaultLogPath(); !strings.HasSuffix(got, "shim.log") {
		t.Fatalf("defaultLogPath = %q", got)
	}
}
