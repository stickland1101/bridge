package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

// healthyColabHealth 是 exec 测试用的健康 colab 后端画像。
func healthyColabHealth() client.Health {
	return client.Health{
		OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2,
		RuntimeKind: "colab", RuntimeID: "lease-1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix(),
	}
}

// execTestSetup 建一个健康 colab 后端 + 配置文件，返回配置路径。
func execTestSetup(t *testing.T) string {
	t.Helper()
	isolateArtifactSched(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	return writeArtifactBackends(t, srv.URL)
}

// downHealthServer 对 /v1/health 一律回 503。
func downHealthServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// writeMixedBackends 写一份含本地 + 远端后端的配置。
func writeMixedBackends(t *testing.T, url string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"health_ttl_s": 1,
		"backends": []map[string]any{
			{"name": "local", "local": true, "priority": 0},
			{"name": "colab", "url": url, "kind": "colab",
				"session": true, "exec": true, "priority": 50, "max_concurrent": 2},
		},
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseExecFlags(t *testing.T) {
	f := parseExecFlags([]string{
		"-cwd", "/tmp", "-timeout", "30", "-backend", "agent", "-agent", "pi",
		"-est-mb", "200", "-remote", "-fallback", "-why", "-v",
		"-wait", "1m", "-queue-priority", "2", "-queue-deadline", "30s",
		"-trace", "abc", "-tasks", "off", "--", "/bin/echo", "hi",
	})
	if f.cwd != "/tmp" || f.timeout != 30 || f.backend != "agent" || f.agent != "pi" {
		t.Fatalf("基本字段不对: %+v", f)
	}
	if f.estMB != 200 || !f.remoteOnly || !f.fallback || !f.why || !f.verbose {
		t.Fatalf("布尔/数值字段不对: %+v", f)
	}
	if f.waitMax != time.Minute || f.queuePriority != 2 || f.queueDeadline != 30*time.Second {
		t.Fatalf("排队字段不对: %+v", f)
	}
	if f.trace != "abc" || f.tasks != "off" {
		t.Fatalf("trace/tasks 不对: %+v", f)
	}
	if len(f.argv) != 2 || f.argv[0] != "/bin/echo" || f.argv[1] != "hi" {
		t.Fatalf("argv 不对: %v", f.argv)
	}
}

func TestParseExecFlagsDefaults(t *testing.T) {
	f := parseExecFlags([]string{"--", "/bin/true"})
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if f.cwd != filepath.Clean(cwd) {
		t.Fatalf("默认 cwd 应为当前目录，得到 %q", f.cwd)
	}
	if f.timeout != 0 || f.estMB != 0 || f.remoteOnly || f.fallback || f.why {
		t.Fatalf("默认标志应为零值: %+v", f)
	}
	if f.tasks == "" {
		t.Fatalf("tasks 应有默认值")
	}
}

func TestParseExecFlagsCleansCwd(t *testing.T) {
	f := parseExecFlags([]string{"-cwd", "/tmp/../tmp", "--", "/bin/true"})
	if f.cwd != "/tmp" {
		t.Fatalf("cwd 应 Clean，得到 %q", f.cwd)
	}
}

func TestNewExecSession(t *testing.T) {
	cfg := execTestSetup(t)
	tl := filepath.Join(t.TempDir(), "tasks.jsonl")
	f := execFlags{
		cwd: "/tmp", cfg: cfg, trace: "trace-1", agent: "pi",
		tasks: tl, argv: []string{"/bin/echo", "hi"},
	}
	s := newExecSession(f)
	defer s.cancel()
	if s.traceID != "trace-1" {
		t.Fatalf("traceID=%q", s.traceID)
	}
	if s.localCwd != "/tmp" || s.cwd != "/tmp" {
		t.Fatalf("cwd=%q localCwd=%q", s.cwd, s.localCwd)
	}
	if s.tlPath != tl {
		t.Fatalf("tlPath=%q", s.tlPath)
	}
	if s.estMB != s.policy.RemoteCost("pi") || s.estMB != 0 {
		t.Fatalf("默认不应预置远端估算 estMB=%d policy=%d", s.estMB, s.policy.RemoteCost("pi"))
	}
	if s.opts.Agent != "pi" || s.opts.EstMB != s.estMB {
		t.Fatalf("opts=%+v", s.opts)
	}
	if s.rt == nil || s.mgr == nil || s.ctx == nil {
		t.Fatalf("router/mgr/ctx 不应为空")
	}
}

func TestNewExecSessionTasksOffAndAgentFromArgv(t *testing.T) {
	cfg := execTestSetup(t)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", argv: []string{"/usr/bin/claude", "x"}})
	defer s.cancel()
	if s.tlPath != "" {
		t.Fatalf("tasks=off 时 tlPath 应为空，得到 %q", s.tlPath)
	}
	if s.f.agent != "claude" {
		t.Fatalf("应从 argv 推断 claude，得到 %q", s.f.agent)
	}
	if s.traceID == "" {
		t.Fatalf("traceID 应自动生成")
	}

	s2 := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "0", estMB: 123, argv: []string{"/bin/echo"}})
	defer s2.cancel()
	if s2.tlPath != "" {
		t.Fatalf("tasks=0 时 tlPath 应为空，得到 %q", s2.tlPath)
	}
	if s2.estMB != 123 {
		t.Fatalf("显式 estMB 应保留，得到 %d", s2.estMB)
	}
}

func TestExecSessionTaskRecords(t *testing.T) {
	cfg := execTestSetup(t)
	tl := filepath.Join(t.TempDir(), "tasks.jsonl")
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: tl, trace: "rec-1", agent: "pi", argv: []string{"/bin/echo"}})
	defer s.cancel()

	tgt := preflight.Target{
		Backend:    client.Backend{Name: "colab"},
		Reason:     "ok",
		RemainingS: 60,
	}
	s.startRecord()
	s.startAttempt(tgt, "prev")
	s.endTask(3, "boom", remoteStats{PID: 42, PeakRSSMB: 7, Truncated: true}, 1500*time.Millisecond)

	raw, err := os.ReadFile(tl)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("应写出 3 行记录，得到 %d:\n%s", len(lines), string(raw))
	}
	var recs []tasklog.Record
	for _, ln := range lines {
		var r tasklog.Record
		if err := json.Unmarshal([]byte(ln), &r); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, r)
	}
	if recs[0].Phase != "start" || recs[0].Trace != "rec-1" {
		t.Fatalf("startRecord 记录不对: %+v", recs[0])
	}
	if recs[1].Phase != "start" || recs[1].FallbackFrom != "prev" || recs[1].Backend != "colab" ||
		recs[1].Mode != "remote" || recs[1].LeaseRemainingS != 60 {
		t.Fatalf("startAttempt 记录不对: %+v", recs[1])
	}
	if recs[2].Phase != "end" || recs[2].ExitCode != 3 || recs[2].Error != "boom" ||
		recs[2].RemotePID != 42 || recs[2].PeakRSSMB != 7 || !recs[2].Truncated || recs[2].DurMS != 1500 {
		t.Fatalf("endTask 记录不对: %+v", recs[2])
	}
}

func TestExecSessionStartRecord(t *testing.T) {
	cfg := execTestSetup(t)
	tl := filepath.Join(t.TempDir(), "tasks.jsonl")
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: tl, trace: "rec-2", agent: "pi", argv: []string{"/bin/echo", "hi"}})
	defer s.cancel()
	s.targets = []preflight.Target{{Backend: client.Backend{Name: "colab"}, Reason: "ok"}}
	s.startRecord()
	if s.rec.Phase != "start" || s.rec.Trace != "rec-2" || s.rec.Kind != "exec" {
		t.Fatalf("startRecord 记录不对: %+v", s.rec)
	}
	if s.rec.Argv0 != "echo" || s.rec.Backend != "colab" || s.rec.Mode != "remote" {
		t.Fatalf("startRecord 目标字段不对: %+v", s.rec)
	}
	recs, err := tasklog.Read(tl, 0)
	if err != nil || len(recs) != 1 {
		t.Fatalf("应写出 1 条记录: recs=%d err=%v", len(recs), err)
	}
}

func TestExecSessionPreflightSuccess(t *testing.T) {
	cfg := execTestSetup(t)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", trace: "pf-1"})
	defer s.cancel()
	s.preflight()
	if !s.chosen.OK() || len(s.targets) == 0 {
		t.Fatalf("预检应通过: chosen=%+v targets=%d", s.chosen, len(s.targets))
	}
	if s.targets[0].Backend.Name != "colab" {
		t.Fatalf("首选后端应为 colab，得到 %q", s.targets[0].Backend.Name)
	}
}

func TestExecTargets(t *testing.T) {
	cfg := execTestSetup(t)
	rt := mustRouter(cfg)
	mgr := sched.NewManager(loadExecPolicy(), sched.OpenStore(""))
	ctx := context.Background()
	opts := preflight.Options{NeedSession: false}

	targets, chosen, err := execTargets(ctx, rt, mgr, opts, "", false)
	if err != nil || !chosen.OK() || len(targets) == 0 {
		t.Fatalf("默认选端应通过: err=%v chosen=%+v n=%d", err, chosen, len(targets))
	}
	targets, _, err = execTargets(ctx, rt, mgr, opts, "colab", false)
	if err != nil || len(targets) != 1 || targets[0].Backend.Name != "colab" {
		t.Fatalf("显式后端应返回 1 个目标: err=%v n=%d", err, len(targets))
	}
	targets, _, err = execTargets(ctx, rt, mgr, opts, "colab", true)
	if err != nil || len(targets) != 1 {
		t.Fatalf("fallback 时无其它后端，仍应 1 个目标: err=%v n=%d", err, len(targets))
	}
	noWant := opts
	noWant.Want = "nope"
	if _, _, err = execTargets(ctx, rt, mgr, noWant, "nope", false); err == nil {
		t.Fatalf("不存在的后端应返回错误")
	}
}

func TestExecTargetsNoBackends(t *testing.T) {
	isolateArtifactSched(t)
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{"health_ttl_s": 1, "backends": []map[string]any{}})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt := mustRouter(path)
	mgr := sched.NewManager(loadExecPolicy(), sched.OpenStore(""))
	targets, chosen, err := execTargets(context.Background(), rt, mgr, preflight.Options{}, "", false)
	if err != nil {
		t.Fatalf("空后端列表不应报错: %v", err)
	}
	if chosen.OK() || len(targets) != 0 {
		t.Fatalf("空后端列表应无目标: chosen=%+v n=%d", chosen, len(targets))
	}
}

func TestWaitForTargetsEarlyReturn(t *testing.T) {
	cfg := execTestSetup(t)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", waitMax: time.Minute})
	defer s.cancel()
	s.targets = []preflight.Target{{Backend: client.Backend{Name: "colab"}}}
	s.waitForTargets() // targets 非空：立即返回

	s2 := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", waitMax: 0})
	defer s2.cancel()
	s2.waitForTargets() // waitMax<=0：立即返回

	s3 := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", waitMax: time.Minute, why: true})
	defer s3.cancel()
	s3.waitForTargets() // -why：立即返回
}

func TestWaitForTargetsQueueTimesOut(t *testing.T) {
	isolateArtifactSched(t)
	qpath := filepath.Join(t.TempDir(), "queue.json")
	t.Setenv("BRIDGE_QUEUE", qpath)
	srv := downHealthServer(t)
	cfg := writeArtifactBackends(t, srv.URL)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", trace: "wait-1", waitMax: time.Second})
	defer s.cancel()
	s.chosen = preflight.Plan{Rejected: map[string]string{"colab": "unhealthy"}}
	start := time.Now()
	s.waitForTargets()
	elapsed := time.Since(start)
	if len(s.targets) != 0 {
		t.Fatalf("后端一直不可用，targets 应仍为空")
	}
	if elapsed < time.Second || elapsed > 15*time.Second {
		t.Fatalf("等待耗时异常: %s", elapsed)
	}
	tickets, err := taskqueue.Open(qpath).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 0 {
		t.Fatalf("超时后票据应已离队，残留 %d", len(tickets))
	}
}

func TestWaitForTargetsQueueFindsBackend(t *testing.T) {
	cfg := execTestSetup(t)
	qpath := filepath.Join(t.TempDir(), "queue.json")
	t.Setenv("BRIDGE_QUEUE", qpath)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", trace: "wait-2", waitMax: 30 * time.Second})
	defer s.cancel()
	s.chosen = preflight.Plan{Rejected: map[string]string{"colab": "busy"}}
	start := time.Now()
	s.waitForTargets()
	if len(s.targets) == 0 {
		t.Fatalf("后端恢复后应拿到目标")
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("等待耗时异常: %s", time.Since(start))
	}
	tickets, err := taskqueue.Open(qpath).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 0 {
		t.Fatalf("拿到目标后票据应已离队，残留 %d", len(tickets))
	}
}

func TestPrintWhy(t *testing.T) {
	cfg := execTestSetup(t)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", trace: "why-1"})
	defer s.cancel()
	tgt := preflight.Target{Backend: client.Backend{Name: "agent"}, Reason: "ready", RemainingS: 3600}
	s.chosen = preflight.Plan{Target: tgt, Ordered: []preflight.Target{tgt}}
	s.targets = []preflight.Target{tgt}
	out := captureStdout(t, func() { s.printWhy() })
	for _, want := range []string{"trace=why-1", "backend=agent", "reason=ready", "lease_remaining_s=3600", "order=agent"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printWhy 输出缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "rejected=") {
		t.Fatalf("无拒绝时不应打印 rejected 行:\n%s", out)
	}
}

func TestPrintWhyFallbackAndRejected(t *testing.T) {
	cfg := execTestSetup(t)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", trace: "why-2"})
	defer s.cancel()
	tgt := preflight.Target{Backend: client.Backend{Name: "colab"}, Reason: "ok", RemainingS: -1}
	s.chosen = preflight.Plan{Target: preflight.Target{}, Rejected: map[string]string{"agent": "down"}, RejectedCode: map[string]string{"agent": "backend_unhealthy"}}
	s.targets = []preflight.Target{tgt}
	out := captureStdout(t, func() { s.printWhy() })
	for _, want := range []string{"backend=colab", "reason=fallback: ok", "order=colab", "rejected=agent: down [code=backend_unhealthy]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printWhy 输出缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "lease_remaining_s=") {
		t.Fatalf("RemainingS<0 时不应打印 lease_remaining_s:\n%s", out)
	}
}

func TestPrintWhyLeaseOnly(t *testing.T) {
	cfg := execTestSetup(t)
	s := newExecSession(execFlags{cwd: "/tmp", cfg: cfg, tasks: "off", trace: "why-3"})
	defer s.cancel()
	s.chosen = preflight.Plan{Target: preflight.Target{
		Lease:      sched.ColabLease{ID: "lease-9", Status: "active"},
		RemainingS: -1,
	}}
	out := captureStdout(t, func() { s.printWhy() })
	if !strings.Contains(out, "lease=lease-9 status=active") {
		t.Fatalf("应打印 lease 行:\n%s", out)
	}
}

func TestTraceEnv(t *testing.T) {
	if traceEnv("") != nil {
		t.Fatalf("空 trace 应返回 nil")
	}
	env := traceEnv("t1")
	if env["BRIDGE_TRACE_ID"] != "t1" || env["BRIDGE_TASK_ID"] != "t1" {
		t.Fatalf("traceEnv 不对: %v", env)
	}
}

func TestRunLocalExec(t *testing.T) {
	ctx := context.Background()
	if code := runLocalExec(ctx, []string{"/bin/true"}, "/tmp", 0, "x"); code != 0 {
		t.Fatalf("/bin/true 应返回 0，得到 %d", code)
	}
	if code := runLocalExec(ctx, []string{"/bin/false"}, "/tmp", 0, "x"); code != 1 {
		t.Fatalf("/bin/false 应返回 1，得到 %d", code)
	}
	if code := runLocalExec(ctx, []string{"/bin/true"}, "/tmp", 10, "x"); code != 0 {
		t.Fatalf("带超时 true 应返回 0，得到 %d", code)
	}
	start := time.Now()
	if code := runLocalExec(ctx, []string{"sleep", "5"}, "/tmp", 1, "x"); code != 124 {
		t.Fatalf("超时应返回 124，得到 %d", code)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("超时应约 1s，实际 %s", time.Since(start))
	}
	if code := runLocalExec(ctx, []string{"nonexistent-binary-xyz"}, "/tmp", 0, "x"); code != 1 {
		t.Fatalf("不存在的二进制应返回 1，得到 %d", code)
	}
}

func TestAgentFromArgv(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{nil, ""},
		{[]string{"/usr/bin/claude"}, "claude"},
		{[]string{"claude-agent-acp"}, "claude"},
		{[]string{"/usr/local/bin/pi"}, "pi"},
		{[]string{"pi-acp"}, "pi"},
		{[]string{"/bin/echo"}, ""},
	}
	for _, c := range cases {
		if got := agentFromArgv(c.argv); got != c.want {
			t.Fatalf("agentFromArgv(%v)=%q want %q", c.argv, got, c.want)
		}
	}
}

func TestIsColabTarget(t *testing.T) {
	if !isColabTarget(client.Backend{Kind: "colab"}, client.Health{}) {
		t.Fatalf("kind=colab 应为 true")
	}
	if !isColabTarget(client.Backend{}, client.Health{RuntimeKind: "CoLab"}) {
		t.Fatalf("runtimeKind=colab 应为 true（大小写不敏感）")
	}
	if isColabTarget(client.Backend{Kind: "agent"}, client.Health{RuntimeKind: "vm"}) {
		t.Fatalf("普通后端应为 false")
	}
}

func TestValueOrAndPct(t *testing.T) {
	if valueOr("", "-") != "-" || valueOr("  ", "-") != "-" || valueOr("x", "-") != "x" {
		t.Fatalf("valueOr 不对")
	}
	if pct(12.34) != "12.3" || pct(0) != "0.0" || pct(100) != "100.0" {
		t.Fatalf("pct 不对: %q %q %q", pct(12.34), pct(0), pct(100))
	}
}

func TestPrintStatusRow(t *testing.T) {
	row := router.Row{
		Backend: client.Backend{Name: "agent", URL: "http://127.0.0.1:19001"},
		Health:  client.Health{OK: true, Active: 1, MaxJobs: 4, Sessions: 1, MaxSessions: 2, LatencyM: 5, Session: true},
		OK:      true,
	}
	out := captureStdout(t, func() { printStatusRow(row) })
	for _, want := range []string{"agent", "yes", "1/4", "1/2", "5ms"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status 行缺少 %q:\n%s", want, out)
		}
	}

	local := router.Row{Backend: client.Backend{Name: "local", Local: true}, Health: client.Health{}, OK: true}
	out = captureStdout(t, func() { printStatusRow(local) })
	if !strings.Contains(out, "(local)") || !strings.Contains(out, "本机执行") {
		t.Fatalf("本地行不对:\n%s", out)
	}

	satSess := router.Row{
		Backend: client.Backend{Name: "a"},
		Health:  client.Health{OK: true, Sessions: 2, MaxSessions: 2, Active: 0, MaxJobs: 4},
		OK:      true,
	}
	out = captureStdout(t, func() { printStatusRow(satSess) })
	if !strings.Contains(out, "会话已饱和") {
		t.Fatalf("会话饱和应报会话已饱和:\n%s", out)
	}
	satJobs := router.Row{
		Backend: client.Backend{Name: "a"},
		Health:  client.Health{OK: true, Sessions: 0, MaxSessions: 2, Active: 4, MaxJobs: 4},
		OK:      true,
	}
	out = captureStdout(t, func() { printStatusRow(satJobs) })
	if !strings.Contains(out, "任务已饱和") {
		t.Fatalf("任务饱和应报任务已饱和:\n%s", out)
	}
	down := router.Row{Backend: client.Backend{Name: "a"}, Health: client.Health{ErrText: "boom"}, OK: false}
	out = captureStdout(t, func() { printStatusRow(down) })
	if !strings.Contains(out, "no") || !strings.Contains(out, "boom") {
		t.Fatalf("离线行不对:\n%s", out)
	}
}

func TestPrintSysRowsLocal(t *testing.T) {
	// 只保留本地后端，走 localSysInfo 分支。
	rt2 := mustRouter(writeLocalOnlyBackends(t))
	out := captureStdout(t, func() { printSysRows(context.Background(), rt2) })
	for _, want := range []string{"BACKEND", "MEM(avail/total)", "local"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printSysRows 输出缺少 %q:\n%s", want, out)
		}
	}
}

func writeLocalOnlyBackends(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"backends": []map[string]any{{"name": "local", "local": true}},
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPrintSysRowsRemote(t *testing.T) {
	const token = "sysinfo-test-token-0123456789"
	srv := httptest.NewServer(server.New(server.Config{Token: token}).Handler())
	defer srv.Close()
	cfg := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(router.Config{Backends: []client.Backend{
		{Name: "agent-x", URL: srv.URL, Token: token},
	}})
	if err := os.WriteFile(cfg, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt := mustRouter(cfg)
	out := captureStdout(t, func() { printSysRows(context.Background(), rt) })
	if !strings.Contains(out, "agent-x") {
		t.Fatalf("printSysRows 应列出远端后端:\n%s", out)
	}
}

func TestCmdStatus(t *testing.T) {
	cfg := execTestSetup(t)
	out := captureStdout(t, func() { cmdStatus([]string{"-config", cfg}) })
	if !strings.Contains(out, "colab") || !strings.Contains(out, "yes") {
		t.Fatalf("cmdStatus 输出不对:\n%s", out)
	}
}

func TestCmdStatusMissingConfigDegradesGracefully(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-backends.json")
	out := captureStdout(t, func() {
		cmdStatus([]string{"-config", missing})
	})
	if !strings.Contains(out, "no backend config found") ||
		!strings.Contains(out, missing) {
		t.Fatalf("missing config 应优雅降级并说明路径:\n%s", out)
	}
}

func TestCmdStatusMissingEnvConfigDegradesGracefully(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-backends.json")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_CONFIG", missing)
	out := captureStdout(t, func() { cmdStatus(nil) })
	if !strings.Contains(out, "no backend config found") ||
		!strings.Contains(out, missing) {
		t.Fatalf("BRIDGE_CONFIG 缺失应优雅降级并说明路径:\n%s", out)
	}
}

func TestCmdStatusVerbose(t *testing.T) {
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeMixedBackends(t, srv.URL)
	out := captureStdout(t, func() { cmdStatus([]string{"-config", cfg, "-v"}) })
	for _, want := range []string{"colab", "local", "MEM(avail/total)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("cmdStatus -v 输出缺少 %q:\n%s", want, out)
		}
	}
}

func TestPickRemoteBackend(t *testing.T) {
	cfg := execTestSetup(t)
	rt := mustRouter(cfg)
	b := pickRemoteBackend(rt, context.Background(), "colab")
	if b.Name != "colab" {
		t.Fatalf("显式指定应返回 colab，得到 %q", b.Name)
	}
	b = pickRemoteBackend(rt, context.Background(), "")
	if b.Name != "colab" || b.Local {
		t.Fatalf("空 want 应返回远端 colab，得到 %+v", b)
	}
}

func TestLoadExecPolicy(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(valid, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_SCHED", valid)
	p := loadExecPolicy()
	if p.Mode != sched.DefaultPolicy().Mode {
		t.Fatalf("空策略文件应回默认 mode，得到 %q", p.Mode)
	}
	if p.RemoteCost("pi") != 0 {
		t.Fatalf("空策略不应预置 RemoteCost(pi)，得到 %d", p.RemoteCost("pi"))
	}
	explicit := filepath.Join(dir, "explicit.json")
	if err := os.WriteFile(explicit, []byte(`{"remote":{"est_mb":{"pi":200}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_SCHED", explicit)
	if got := loadExecPolicy().RemoteCost("pi"); got != 200 {
		t.Fatalf("显式 RemoteCost(pi)=%d，期望 200", got)
	}
	t.Setenv("BRIDGE_SCHED", valid)

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{invalid`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_SCHED", bad)
	p2 := loadExecPolicy()
	if p2.Mode != sched.DefaultPolicy().Mode {
		t.Fatalf("坏策略文件应回默认策略，得到 %q", p2.Mode)
	}
}

func TestMustRouter(t *testing.T) {
	cfg := execTestSetup(t)
	rt := mustRouter(cfg)
	if len(rt.Config().Backends) != 1 || rt.Config().Backends[0].Name != "colab" {
		t.Fatalf("mustRouter 应读出 colab 后端: %+v", rt.Config().Backends)
	}
}

// captureStderr 运行 fn 并捕获其 os.Stderr 输出。
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	w.Close()
	os.Stderr = old
	return <-done
}

func TestCmdExecWhy(t *testing.T) {
	cfg := execTestSetup(t)
	out := captureStdout(t, func() {
		cmdExec([]string{"-config", cfg, "-why", "-tasks", "off", "--", "/bin/echo", "hi"})
	})
	if !strings.Contains(out, "backend=colab") || !strings.Contains(out, "trace=") {
		t.Fatalf("cmdExec -why 应只打印预检结论:\n%s", out)
	}
}

func TestPreflightFallbackMessage(t *testing.T) {
	isolateArtifactSched(t)
	down := downHealthServer(t)
	up := artifactHealthServer(t, healthyColabHealth())
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"health_ttl_s": 1,
		"backends": []map[string]any{
			{"name": "agent", "url": down.URL, "session": true, "exec": true, "priority": 100, "max_concurrent": 2},
			{"name": "colab", "url": up.URL, "kind": "colab", "session": true, "exec": true, "priority": 50, "max_concurrent": 2},
		},
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s := newExecSession(execFlags{cwd: "/tmp", cfg: path, tasks: "off", trace: "pf-2", backend: "agent", fallback: true})
	defer s.cancel()
	errOut := captureStderr(t, func() { s.preflight() })
	if len(s.targets) == 0 || s.targets[0].Backend.Name != "colab" {
		t.Fatalf("回退后应选中 colab: targets=%v", s.targets)
	}
	if !strings.Contains(errOut, "agent 不可用") || !strings.Contains(errOut, "回退 colab") {
		t.Fatalf("preflight 应打印回退提示:\n%s", errOut)
	}
}

// 只读视图入口：缺 backends.json 是明确空态（与 status 一致），不是致命错误。
func TestLoadRouterForViewMissingConfigDegrades(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-backends.json")
	var rt *router.Router
	out := captureStdout(t, func() { rt, _ = loadRouterForView(missing) })
	if rt == nil || len(rt.Config().Backends) != 0 {
		t.Fatalf("missing config 应返回空 Router，得到 %+v", rt)
	}
	if !strings.Contains(out, "no backend config found") || !strings.Contains(out, missing) {
		t.Fatalf("missing config 应说明查找路径:\\n%s", out)
	}
}

// 0 字节配置：加载成功但明确说没有后端，不能静默。
func TestLoadRouterForViewZeroByteConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "backends.json")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var rt *router.Router
	out := captureStdout(t, func() { rt, _ = loadRouterForView(p) })
	if rt == nil || len(rt.Config().Backends) != 0 {
		t.Fatalf("0 字节配置应返回空 Router，得到 %+v", rt)
	}
	if !strings.Contains(out, "no backends configured") {
		t.Fatalf("0 字节配置应显式说明空态:\\n%s", out)
	}
}
