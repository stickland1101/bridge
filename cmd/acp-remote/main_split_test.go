package main

// main() 拆分后的单测：覆盖 parseAcpFlags、loadAcpConfig、collectAcpEnv、
// waitForTargets、acpRunner 的任务记录与失败处置、runLocalFallback、
// buildArgv（无密钥分支）与 remoteTargets。

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
)

// parse 测试共用的确定性环境：默认路径全部显式化，避免碰真 HOME。
func isolateAcpFlagsEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("BRIDGE_CONFIG", filepath.Join(dir, "backends.json"))
	t.Setenv("BRIDGE_TASKS", "off")
	t.Setenv("ACP_REMOTE_ENV_FILE", "")
	t.Setenv("ACP_REMOTE_SETTINGS", "")
	t.Setenv("CODEG_MCP_WS_URL", "")
	t.Setenv("BRIDGE_MCP_SECRET_FILE", filepath.Join(dir, "mcp-relay.secret"))
}

func TestParseAcpFlags(t *testing.T) {
	isolateAcpFlagsEnv(t)
	f, err := parseAcpFlags([]string{
		"-backend", "colab", "-adapter", "/work/acp-bun/claude-agent-acp",
		"-cwd", "/home/collin/newapi", "-env", "A,B", "-set", "X=1", "-set", "Y=2",
		"-fallback", "-wait", "5m", "-queue-priority", "3", "-sync", "both",
		"-est-mb", "123", "-trace", "t-parse", "-tasks", "off", "-log",
		"extra", "--flag",
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.backend != "colab" || f.adapter != "/work/acp-bun/claude-agent-acp" {
		t.Fatalf("backend/adapter = %q/%q", f.backend, f.adapter)
	}
	if f.cwd != "/home/collin/newapi" || f.envKeys != "A,B" {
		t.Fatalf("cwd/envKeys = %q/%q", f.cwd, f.envKeys)
	}
	if strings.Join(f.sets, ",") != "X=1,Y=2" {
		t.Fatalf("sets = %v", f.sets)
	}
	if !f.fallback || !f.verbose || f.waitMax != 5*time.Minute || f.queuePriority != 3 {
		t.Fatalf("fallback/verbose/wait/priority = %v/%v/%v/%d", f.fallback, f.verbose, f.waitMax, f.queuePriority)
	}
	if f.syncMode != "both" || f.estMB != 123 || f.traceFlag != "t-parse" || f.tasksFlag != "off" {
		t.Fatalf("sync/estMB/trace/tasks = %q/%d/%q/%q", f.syncMode, f.estMB, f.traceFlag, f.tasksFlag)
	}
	if strings.Join(f.adapterArgs, ",") != "extra,--flag" {
		t.Fatalf("adapterArgs = %v", f.adapterArgs)
	}
	// 未显式给的开关保持原默认值。
	if !f.syncIfMissing || !f.envFile || !f.ensure || !f.pathRewrite || !f.mcpTunnel {
		t.Fatal("sync-if-missing/env-file/ensure/path-rewrite/mcp-tunnel 默认应为 true")
	}
	if f.syncMaxMB != 0 || f.mcpURL != "wss://colab.uglycat.cc/v1/mcp" {
		t.Fatalf("syncMaxMB/mcpURL = %d/%q", f.syncMaxMB, f.mcpURL)
	}
}

func TestParseAcpFlagsDefaults(t *testing.T) {
	isolateAcpFlagsEnv(t)
	f, err := parseAcpFlags([]string{"-adapter", "/work/x"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.envKeys, "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("env 默认白名单缺失: %q", f.envKeys)
	}
	if f.cfgPath != os.Getenv("BRIDGE_CONFIG") {
		t.Fatalf("cfgPath 默认应取 BRIDGE_CONFIG: %q", f.cfgPath)
	}
	if f.mcpSecret == "" || f.mcpWrapper != "/usr/local/bin/codeg-mcp" {
		t.Fatalf("mcpSecret/mcpWrapper = %q/%q", f.mcpSecret, f.mcpWrapper)
	}
	// §3.3：-sync 默认会话级按 manifest 判断，而不是 none。
	if f.syncMode != syncModePushIfManifestMismatch {
		t.Fatalf("sync 默认应为 %q，实际 %q", syncModePushIfManifestMismatch, f.syncMode)
	}
}

func TestParseAcpFlagsPositionalAdapter(t *testing.T) {
	isolateAcpFlagsEnv(t)
	f, err := parseAcpFlags([]string{"-backend", "agent", "/work/pi-acpinator", "--x"})
	if err != nil {
		t.Fatal(err)
	}
	if f.adapter != "/work/pi-acpinator" || strings.Join(f.adapterArgs, ",") != "--x" {
		t.Fatalf("adapter/args = %q/%v", f.adapter, f.adapterArgs)
	}
	// 首位与 -adapter 相同的参数会被去掉（codeg 传参习惯）。
	f, err = parseAcpFlags([]string{"-adapter", "/work/a", "/work/a", "--z"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.adapterArgs, ",") != "--z" {
		t.Fatalf("adapterArgs = %v", f.adapterArgs)
	}
}

func TestParseAcpFlagsMissingAdapter(t *testing.T) {
	isolateAcpFlagsEnv(t)
	if _, err := parseAcpFlags([]string{"-backend", "agent"}); !errors.Is(err, errNoAdapter) {
		t.Fatalf("err = %v, want errNoAdapter", err)
	}
	if _, err := parseAcpFlags(nil); !errors.Is(err, errNoAdapter) {
		t.Fatalf("err = %v, want errNoAdapter", err)
	}
}

func TestParseAcpFlagsBadFlagAndHelp(t *testing.T) {
	isolateAcpFlagsEnv(t)
	_, err := parseAcpFlags([]string{"-bogus"})
	var fe *flagParseError
	if !errors.As(err, &fe) {
		t.Fatalf("err = %T %v, want *flagParseError", err, err)
	}
	if fe.usage == "" || !strings.Contains(fe.usage, "flag provided but not defined") {
		t.Fatalf("usage = %q", fe.usage)
	}
	_, err = parseAcpFlags([]string{"-h"})
	if !errors.As(err, &fe) || !errors.Is(fe.err, flag.ErrHelp) {
		t.Fatalf("err = %v, want flag.ErrHelp", err)
	}
	if !strings.Contains(fe.usage, "Usage of acp-remote") {
		t.Fatalf("help usage = %q", fe.usage)
	}
}

func writeBackendsWithPathMap(t *testing.T, pathMap map[string]string, rows []map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"backends": rows, "health_ttl_s": 1, "path_map": pathMap,
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadAcpConfig(t *testing.T) {
	isolateAcpFlagsEnv(t)
	isolateColabState(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		MaxJobs: 4, SessionResume: true})
	cfgPath := writeBackendsWithPathMap(t, map[string]string{home: "/work"}, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
	})
	f, err := parseAcpFlags([]string{
		"-adapter", "/work/acp-bun/claude-agent-acp", "-config", cfgPath,
		"-cwd", home, "-trace", "t-cfg", "-tasks", "off", "-est-mb", "123",
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadAcpConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.localCwd != home || cfg.remoteCwd != "/work" {
		t.Fatalf("localCwd/remoteCwd = %q/%q", cfg.localCwd, cfg.remoteCwd)
	}
	if cfg.trace != "t-cfg" || cfg.tasksPath != "" || cfg.agent != "claude" || cfg.estMB != 123 {
		t.Fatalf("trace/tasksPath/agent/estMB = %q/%q/%q/%d", cfg.trace, cfg.tasksPath, cfg.agent, cfg.estMB)
	}
	if cfg.fwd == nil || cfg.rev == nil || cfg.rt == nil {
		t.Fatal("fwd/rev/rt 不应为空")
	}
	// trace 为空时自动生成；tasks=off 时不记任务。
	f2, err := parseAcpFlags([]string{"-adapter", "/work/pi-acpinator", "-config", cfgPath, "-tasks", "off"})
	if err != nil {
		t.Fatal(err)
	}
	cfg2, err := loadAcpConfig(f2)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.trace == "" || cfg2.agent != "pi" || cfg2.estMB != 0 {
		t.Fatalf("trace/agent/estMB = %q/%q/%d", cfg2.trace, cfg2.agent, cfg2.estMB)
	}
	if _, err := loadAcpConfig(&acpFlags{cfgPath: filepath.Join(home, "no-such.json")}); err == nil {
		t.Fatal("配置缺失应报错")
	}
}

// MEM-1 / BRIDGE_LANE 生产注入核：派发侧经进程 env 注入 BRIDGE_LANE 与
// BRIDGE_EST_MB，默认 -env 白名单必须包含它们；loadAcpConfig 必须把它们
// 落进 cfg.lane / cfg.estMB，随后由 runAcp 传给 preflight.Options。
func TestLaneAndEstDeclarationProductionInjection(t *testing.T) {
	isolateAcpFlagsEnv(t)
	isolateColabState(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_LANE", "build-go")
	t.Setenv("BRIDGE_EST_MB", "777")
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		MaxJobs: 4, SessionResume: true})
	cfgPath := writeBackendsWithPathMap(t, map[string]string{home: "/work"}, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
	})
	f, err := parseAcpFlags([]string{
		"-adapter", "/work/pi-acp-pkg.cjs", "-config", cfgPath,
		"-cwd", home, "-tasks", "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"BRIDGE_LANE", "BRIDGE_EST_MB", "BRIDGE_CRED_DIRECT_FETCH"} {
		if !strings.Contains(","+f.envKeys+",", ","+key+",") {
			t.Fatalf("默认 -env 白名单缺少 %s: %q", key, f.envKeys)
		}
	}
	cfg, err := loadAcpConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.lane != "build-go" {
		t.Fatalf("cfg.lane = %q，期望 build-go", cfg.lane)
	}
	if cfg.estMB != 777 {
		t.Fatalf("cfg.estMB = %d，期望 777", cfg.estMB)
	}
	opts := preflight.Options{NeedSession: true, Agent: cfg.agent, EstMB: cfg.estMB,
		Lane: cfg.lane, RemoteOnly: true}
	if opts.Lane != "build-go" || opts.EstMB != 777 {
		t.Fatalf("preflight.Options lane/est = %q/%d", opts.Lane, opts.EstMB)
	}
	if got := cfg.policy.ProfileEstMB(cfg.agent, cfg.lane, cfg.estMB); got < 777 {
		t.Fatalf("ProfileEstMB(%s,%s,777) = %d，不得低于显式声明", cfg.agent, cfg.lane, got)
	}
	pairs, err := collectAcpEnv(f, "trace-lane")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(pairs, "\n")
	for _, want := range []string{"BRIDGE_LANE=build-go", "BRIDGE_EST_MB=777"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("collectAcpEnv 缺少 %s: %v", want, pairs)
		}
	}
}

func TestLoadAcpConfigRootCwd(t *testing.T) {
	// 回归：codeg 为“加载配置项”等无会话操作派生 adapter 时，进程 cwd
	// 是 "/"（见 trace 11e48e52，cwd="/" 时远端 Stat 与 session/new 双双
	// 403）。根目录不是工作区，必须被钳住，绝不能原样发往远端。
	isolateAcpFlagsEnv(t)
	isolateColabState(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		MaxJobs: 4, SessionResume: true})
	cfgPath := writeBackendsWithPathMap(t, map[string]string{home: "/work"}, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
	})
	f, err := parseAcpFlags([]string{
		"-adapter", "/work/acp-bun/claude-agent-acp", "-config", cfgPath,
		"-cwd", "/", "-trace", "t-root", "-tasks", "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadAcpConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.localCwd != home || cfg.remoteCwd != "/work" {
		t.Fatalf("根目录 cwd 应回落到 $HOME/远端 /work：localCwd/remoteCwd = %q/%q", cfg.localCwd, cfg.remoteCwd)
	}
}

func TestCollectAcpEnv(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "acp.env")
	if err := os.WriteFile(envFile, []byte("FILE_K=fileval\nANTHROPIC_MODEL=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(dir, "settings.json")
	raw := `{"env": {"ANTHROPIC_MODEL": "from-settings", "ANTHROPIC_DEFAULT_HAIKU_MODEL": "deepseek-flash", "ANTHROPIC_AUTH_TOKEN": "sk-settings"}}`
	if err := os.WriteFile(settingsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_MODEL", "from-proc")
	t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "from-proc")
	f := &acpFlags{
		envKeys:      "FILE_K,ANTHROPIC_MODEL,ANTHROPIC_DEFAULT_HAIKU_MODEL,MISSING",
		envFrom:      envFile,
		settingsPath: settingsPath,
		sets:         []string{"EXTRA=1"},
	}
	got, err := collectAcpEnv(f, "t-env")
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]string{}
	for _, kv := range got {
		k, v, _ := strings.Cut(kv, "=")
		byKey[k] = v
	}
	if byKey["FILE_K"] != "fileval" || byKey["ANTHROPIC_MODEL"] != "from-file" {
		t.Fatalf("文件值应优先: %v", byKey)
	}
	if byKey["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "deepseek-flash" {
		t.Fatalf("settings 值应高于进程环境: %v", byKey)
	}
	if _, ok := byKey["MISSING"]; ok {
		t.Fatal("不存在的键不应出现")
	}
	if _, ok := byKey["ANTHROPIC_AUTH_TOKEN"]; ok {
		t.Fatal("settings 里的 token 绝不能转发")
	}
	if byKey["EXTRA"] != "1" || byKey["BRIDGE_TRACE_ID"] != "t-env" || byKey["BRIDGE_TASK_ID"] != "t-env" {
		t.Fatalf("-set 与 trace 对缺失: %v", got)
	}
	// -set 应在 trace 对之前。
	if got[len(got)-3] != "EXTRA=1" || got[len(got)-2] != "BRIDGE_TRACE_ID=t-env" {
		t.Fatalf("顺序错误: %v", got)
	}
	if _, err := collectAcpEnv(&acpFlags{envFrom: filepath.Join(dir, "no-such.env")}, "t"); err == nil {
		t.Fatal("env 文件缺失应报错")
	}
}

func TestEffectiveWait(t *testing.T) {
	if got := effectiveWait(5*time.Minute, 0); got != 5*time.Minute {
		t.Fatalf("got %v", got)
	}
	if got := effectiveWait(5*time.Minute, 2*time.Minute); got != 2*time.Minute {
		t.Fatalf("deadline 更小应取 deadline: %v", got)
	}
	if got := effectiveWait(2*time.Minute, 5*time.Minute); got != 2*time.Minute {
		t.Fatalf("wait 更小应取 wait: %v", got)
	}
}

func TestWaitForTargetsNoWait(t *testing.T) {
	isolateColabState(t)
	f := &acpFlags{waitMax: 0}
	targets := []preflight.Target{{Backend: client.Backend{Name: "agent"}, Reason: "ok"}}
	if _, got, rej := waitForTargets(nil, context.Background(), f, preflight.Options{}, "pi", 200, "t", targets, "", 0); len(got) != 1 || rej != "" {
		t.Fatalf("已有目标时应原样返回: %v %q", got, rej)
	}
	if started, got, _ := waitForTargets(nil, context.Background(), f, preflight.Options{}, "pi", 200, "t", nil, "none", 0); !started.IsZero() || len(got) != 0 {
		t.Fatalf("wait=0 时不应排队: started=%v got=%v", started, got)
	}
}

func TestWaitForTargetsQueuesAndLeaves(t *testing.T) {
	isolateColabState(t)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	queueFile := filepath.Join(dir, "queue.json")
	t.Setenv("BRIDGE_QUEUE", queueFile)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	rt := loadRouter(t, writeBackends(t, []map[string]any{
		{"name": "colab", "url": down.URL, "kind": "colab", "priority": 100, "session": true, "exec": true},
	}))
	opts := preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	targets, rejected := remoteTargets(rt, context.Background(), "colab", opts, false, "t-q")
	if len(targets) != 0 || rejected == "" {
		t.Fatalf("targets=%v rejected=%q", targets, rejected)
	}
	f := &acpFlags{backend: "colab", waitMax: time.Millisecond, queuePriority: 1}
	started, got, rej := waitForTargets(rt, context.Background(), f, opts, "pi", 200, "t-q", targets, rejected, f.waitMax)
	if started.IsZero() {
		t.Fatal("排过队应返回非零 queueStarted")
	}
	if len(got) != 0 || rej == "" {
		t.Fatalf("后端始终不可用时应返回空: got=%v rej=%q", got, rej)
	}
	// 放弃等待后票据必须已离队，不能残留。
	raw, err := os.ReadFile(queueFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "t-q") {
		t.Fatalf("队列残留票据: %s", raw)
	}
}

func TestRemoteTargets(t *testing.T) {
	isolateColabState(t)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		MaxJobs: 4, SessionResume: true})
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	rt := loadRouter(t, writeBackends(t, []map[string]any{
		{"name": "colab", "url": down.URL, "kind": "colab", "priority": 100, "session": true, "exec": true},
		{"name": "agent", "url": agent.URL, "priority": 50, "session": true, "exec": true},
	}))
	opts := preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	ctx := context.Background()
	if got, _ := remoteTargets(rt, ctx, "agent", opts, false, "t1"); len(got) != 1 || got[0].Backend.Name != "agent" {
		t.Fatalf("显式 agent 应命中: %v", got)
	}
	if got, rej := remoteTargets(rt, ctx, "colab", opts, false, "t2"); len(got) != 0 || rej == "" {
		t.Fatalf("colab 不可用且无 fallback 时应为空: %v %q", got, rej)
	}
	if got, _ := remoteTargets(rt, ctx, "colab", opts, true, "t3"); len(got) != 1 || got[0].Backend.Name != "agent" {
		t.Fatalf("fallback 应选 agent: %v", got)
	}
	if got, _ := remoteTargets(rt, ctx, "", opts, false, "t4"); len(got) == 0 {
		t.Fatal("不限后端时应返回可用项")
	}
}

// fakeLocalAdapter 写一个退出指定码的 shell 脚本，供本地回退测试。
func fakeLocalAdapter(t *testing.T, code int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "adapter.sh")
	script := "#!/bin/sh\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func testRunner(t *testing.T, f *acpFlags) (*acpRunner, string) {
	t.Helper()
	if os.Getenv("BRIDGE_STATE_DIR") == "" {
		t.Setenv("BRIDGE_STATE_DIR", t.TempDir())
	}
	dir := t.TempDir()
	tasksFile := filepath.Join(dir, "tasks.jsonl")
	if f == nil {
		f = &acpFlags{adapter: "/work/acp-bun/claude-agent-acp", syncMode: "none"}
	}
	cfg := &acpConfig{
		trace: "t-runner", tasksPath: tasksFile, agent: "claude",
		remoteCwd: "/work", localCwd: dir, estMB: 300,
	}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	return r, tasksFile
}

func readTaskPhases(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		out = append(out, rec)
	}
	return out
}

func TestRunnerEndAttemptAndMarkLocal(t *testing.T) {
	r, tasksFile := testRunner(t, nil)
	r.endAttempt(2, "boom", "test_code")
	r.markLocal("remote unavailable")
	recs := readTaskPhases(t, tasksFile)
	if len(recs) != 4 {
		t.Fatalf("应有 start/end/end/start 共 4 条记录: %d", len(recs))
	}
	if recs[0]["phase"] != "start" || recs[1]["phase"] != "end" || recs[1]["error"] != "boom" {
		t.Fatalf("前两条记录错误: %+v", recs[:2])
	}
	if recs[1]["error_code"] != "test_code" || recs[1]["exit_code"] != float64(2) {
		t.Fatalf("end 记录字段错误: %+v", recs[1])
	}
	// markLocal: 先 end（remote_fallback），再写本地 start。
	if recs[2]["phase"] != "end" || recs[2]["error_code"] != "remote_fallback" {
		t.Fatalf("markLocal 的 end 记录错误: %+v", recs[2])
	}
	if recs[3]["phase"] != "start" || recs[3]["backend"] != "local" || recs[3]["mode"] != "local" {
		t.Fatalf("markLocal 的 start 记录错误: %+v", recs[3])
	}
	if r.rec.Backend != "local" || r.rec.Reason != "remote unavailable" {
		t.Fatalf("runner 状态未切到本地: %+v", r.rec)
	}
}

func TestRunnerEndAttemptFillsErrorFromStderrTail(t *testing.T) {
	r, tasksFile := testRunner(t, nil)
	_, _ = r.errTail.Write([]byte("far end exploded"))
	r.endAttempt(3, "", "")
	recs := readTaskPhases(t, tasksFile)
	if !strings.Contains(recs[1]["error"].(string), "far end exploded") {
		t.Fatalf("无 errText 时应从 stderr 尾部补 error: %+v", recs[1])
	}
}

func TestHandleStepError(t *testing.T) {
	// 还有下一个远端：换端。
	r, tasksFile := testRunner(t, nil)
	s := r.handleStepError(stepTarget("agent"), errors.New("boom"), "artifact_failed", 0, 2, artifactStep)
	if s.action != stepNext {
		t.Fatalf("action = %v, want stepNext", s.action)
	}
	recs := readTaskPhases(t, tasksFile)
	if recs[1]["error_code"] != "artifact_failed" {
		t.Fatalf("error_code = %v", recs[1]["error_code"])
	}
	// 最后一个远端、无本地回退：致命。
	r2, tasksFile2 := testRunner(t, nil)
	s = r2.handleStepError(stepTarget("agent"), errors.New("boom"), "artifact_failed", 0, 1, artifactStep)
	if s.action != stepFatal || !strings.Contains(s.fatal, "远端工件准备失败") {
		t.Fatalf("action/fatal = %v/%q", s.action, s.fatal)
	}
	recs = readTaskPhases(t, tasksFile2)
	if recs[1]["phase"] != "end" || recs[1]["error"] != s.fatal {
		t.Fatalf("致命时应写 end 记录: %+v", recs[1])
	}
	// 最后一个远端、有本地回退：跑本地脚本并退出。
	script := fakeLocalAdapter(t, 5)
	f := &acpFlags{adapter: "/work/x", syncMode: "none", localAdapter: script}
	r3, _ := testRunner(t, f)
	s = r3.handleStepError(stepTarget("agent"), errors.New("boom"), "sync_failed", 0, 1, pushStep)
	if s.action != stepExit || s.code != 5 {
		t.Fatalf("action/code = %v/%d, want stepExit/5", s.action, s.code)
	}
	if r3.rec.Backend != "local" {
		t.Fatalf("本地回退后 backend = %q", r3.rec.Backend)
	}
	// MCP 隧道失败是 fail-closed：即使有本地 adapter 也不回退（本地沙箱
	// 没有宿主 MCP 工具，回退只会静默降级），最后一个远端直接致命。
	script4 := fakeLocalAdapter(t, 9)
	f4 := &acpFlags{adapter: "/work/x", syncMode: "none", localAdapter: script4}
	r4, _ := testRunner(t, f4)
	s = r4.handleStepError(stepTarget("agent"), errors.New("wrapper install failed"), "mcp_tunnel_failed", 0, 1, mcpTunnelStep)
	if s.action != stepFatal || !strings.Contains(s.fatal, "MCP tunnel (codeg-mcp wrapper) prepare failed") || !strings.Contains(s.fatal, "refusing to start session without lane_notify tools") {
		t.Fatalf("action/fatal = %v/%q", s.action, s.fatal)
	}
	if r4.rec.Backend == "local" {
		t.Fatalf("MCP 隧道失败不应本地回退：%+v", r4.rec)
	}
}

func twoTargets() []preflight.Target {
	return []preflight.Target{
		{Backend: client.Backend{Name: "agent"}, Reason: "agent ok"},
		{Backend: client.Backend{Name: "colab"}, Reason: "colab ok"},
	}
}

func TestHandleSessionResult(t *testing.T) {
	// 成功退出。
	r, _ := testRunner(t, nil)
	s := r.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 3}, 0, twoTargets())
	if s.action != stepExit || s.code != 3 {
		t.Fatalf("action/code = %v/%d, want stepExit/3", s.action, s.code)
	}
	// 可换端：写 end 记录 + 下一端的 start 记录。
	r, tasksFile := testRunner(t, nil)
	s = r.handleSessionResult(nil, sessionclient.Result{
		Code: 1, Reason: "dial fail", ErrorCode: "dial",
		NeverConnected: true, Fallback: true,
	}, 0, twoTargets())
	if s.action != stepNext {
		t.Fatalf("action = %v, want stepNext", s.action)
	}
	if r.rec.Backend != "colab" || r.rec.FallbackFrom != "agent" || r.rec.Phase != "start" {
		t.Fatalf("换端后记录错误: %+v", r.rec)
	}
	recs := readTaskPhases(t, tasksFile)
	if len(recs) != 3 || recs[1]["phase"] != "end" || recs[2]["phase"] != "start" {
		t.Fatalf("记录应为 start/end/start: %+v", recs)
	}
	// 不可回退：致命。
	r, _ = testRunner(t, nil)
	s = r.handleSessionResult(nil, sessionclient.Result{
		Code: 2, Reason: "boom", ErrorCode: "x", NeverConnected: true,
	}, 0, twoTargets())
	if s.action != stepFatal || !strings.Contains(s.fatal, "远端会话异常结束") {
		t.Fatalf("action/fatal = %v/%q", s.action, s.fatal)
	}
	// 可本地回退：跑本地脚本。
	script := fakeLocalAdapter(t, 7)
	f := &acpFlags{adapter: "/work/x", syncMode: "none", localAdapter: script}
	r, _ = testRunner(t, f)
	s = r.handleSessionResult(nil, sessionclient.Result{
		Reason: "dial fail", ErrorCode: "dial", NeverConnected: true, Fallback: true,
	}, 0, twoTargets()[:1])
	if s.action != stepExit || s.code != 7 {
		t.Fatalf("action/code = %v/%d, want stepExit/7", s.action, s.code)
	}
	// Fallback 且 code<=0 时换端记录的退出码应为 1。
	r, _ = testRunner(t, nil)
	s = r.handleSessionResult(nil, sessionclient.Result{
		Reason: "gone", ErrorCode: "gone", Fallback: true,
	}, 0, twoTargets())
	if s.action != stepNext {
		t.Fatalf("action = %v", s.action)
	}
}

func TestRunLocalFallback(t *testing.T) {
	if code := runLocalFallback(fakeLocalAdapter(t, 0), t.TempDir(), nil, nil, nil, "t"); code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	if code := runLocalFallback(fakeLocalAdapter(t, 3), t.TempDir(), nil, nil, nil, "t"); code != 3 {
		t.Fatalf("code = %d, want 3", code)
	}
	if code := runLocalFallback("/nonexistent/adapter", t.TempDir(), nil, nil, nil, "t"); code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
}

func TestBuildArgv(t *testing.T) {
	// 无敏感变量：走 sh export 分支，不碰 client（传 nil 也安全）。
	argv, envPath, err := buildArgv(context.Background(), nil,
		"/work/acp-bun/claude-agent-acp", []string{"--foo"},
		[]string{"HOME=/tmp", "ANTHROPIC_MODEL=x"}, true, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if envPath != "" {
		t.Fatalf("envPath = %q, want 空", envPath)
	}
	if len(argv) < 6 || argv[0] != "/bin/sh" || argv[1] != "-c" || argv[3] != "acp-env" || argv[4] != "/work/acp-bun/claude-agent-acp" {
		t.Fatalf("argv = %v", argv)
	}
	if argv[5] != "--foo" || !strings.Contains(argv[2], "export ANTHROPIC_MODEL='x'") {
		t.Fatalf("argv = %v", argv)
	}
	// 非法键名：renderEnvFile 在碰 client 之前就报错。
	if _, _, err := buildArgv(context.Background(), nil, "/work/x", nil,
		[]string{"ANTHROPIC_AUTH_TOKEN=sk", "BAD-NAME=x"}, true, "t1"); err == nil {
		t.Fatal("非法键名应报错")
	}
}

func TestEnvExportScriptAndTrace(t *testing.T) {
	s, err := envExportScript([]string{"A=1", "B=a'b c", "EMPTY="})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "export B='a'\\''b c'") || !strings.Contains(s, `exec "$@"`) {
		t.Fatalf("script = %q", s)
	}
	if _, err := envExportScript([]string{"BAD-NAME=x"}); err == nil {
		t.Fatal("非法键名应报错")
	}
	if _, err := envExportScript([]string{"NOEQ"}); err == nil {
		t.Fatal("无等号应报错")
	}
	if got := envFileTrace("abc-123_X.y"); got != "abc-123_X.y" {
		t.Fatalf("trace = %q", got)
	}
	if got := envFileTrace("a/b:c"); got != "a-b-c" {
		t.Fatalf("trace = %q", got)
	}
	if got := envFileTrace("../"); got == ".." || got == "" || strings.Contains(got, "/") {
		t.Fatalf("trace = %q", got)
	}
	if got := shSingleQuote("it's"); got != `'it'\''s'` {
		t.Fatalf("quote = %q", got)
	}
}

func TestEnvValueAgentAtoi(t *testing.T) {
	if got := envValue([]string{"A=1", "B=2", "A=3"}, "A"); got != "3" {
		t.Fatalf("同名取最后一个: %q", got)
	}
	if got := envValue([]string{"A=1"}, "Z"); got != "" {
		t.Fatalf("缺失应为空: %q", got)
	}
	if got := agentFromAdapter("/work/acp-bun/claude-agent-acp"); got != "claude" {
		t.Fatalf("agent = %q", got)
	}
	if got := agentFromAdapter("/work/pi-acpinator"); got != "pi" {
		t.Fatalf("agent = %q", got)
	}
	if got := agentFromAdapter("/work/unknown"); got != "pi" {
		t.Fatalf("未知默认 pi: %q", got)
	}
	if atoiOrTolerant("12", 7) != 12 || atoiOrTolerant("", 7) != 7 ||
		atoiOrTolerant("abc", 7) != 7 || atoiOrTolerant("-1", 7) != 7 {
		t.Fatal("atoiOrTolerant 语义错误")
	}
}

// TestAgentFromAdapterQoder: qoder 两路 live adapter 路径都必须映射到
// "qoder"，否则 RemoteCost 会取 pi 的 200，est_mb.qoder=410 永不生效。
// 反例锁定 claude/pi/未知默认映射不受本次改动影响。
func TestAgentFromAdapterQoder(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/work/qodercli/node_modules/.bin/qoder", "qoder"},
		{"/work/qoderclicn/node_modules/.bin/qoderclicn", "qoder"},
		{"/work/qoder-cli/bin/qoder", "qoder"},
		{"/work/QoderCLI/node_modules/.bin/Qoder", "qoder"},
		{"/work/acp-bun/claude-agent-acp", "claude"},
		{"/work/pi-acp-pkg.cjs", "pi"},
		{"/work/unknown", "pi"},
	}
	for _, c := range cases {
		if got := agentFromAdapter(c.path); got != c.want {
			t.Fatalf("agentFromAdapter(%q) = %q, want %q", c.path, got, c.want)
		}
	}
	// 默认不再预置发明成本；显式配置 qoder 键时才返回其预算。
	if got := sched.DefaultPolicy().RemoteCost("qoder"); got != 0 {
		t.Fatalf("default RemoteCost(qoder) = %d, want 0 (no preset estimate)", got)
	}
	p := sched.DefaultPolicy()
	p.Remote.EstMB = map[string]int64{"qoder": 410}
	if got := p.RemoteCost("qoder"); got != 410 {
		t.Fatalf("configured RemoteCost(qoder) = %d, want 410", got)
	}
}

// TestAgentFromAdapterCodex: codex-acp 的 live adapter 路径必须映射到 codex，
// 否则 est_mb 会取 pi 的 200（或按 claude 的 650MB 口径记账）。
func TestAgentFromAdapterCodex(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/index.js", "codex"},
		{"/work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/INDEX.JS", "codex"},
		{"/work/CodexACP/codex-acp", "codex"},
		{"/work/acp-bun/claude-agent-acp", "claude"},
		{"/work/qoderclicn/node_modules/.bin/qoderclicn", "qoder"},
		{"/work/pi-acpinator", "pi"},
		{"/work/unknown", "pi"},
	}
	for _, c := range cases {
		if got := agentFromAdapter(c.path); got != c.want {
			t.Fatalf("agentFromAdapter(%q) = %q, want %q", c.path, got, c.want)
		}
	}
	p := sched.DefaultPolicy()
	if got := p.RemoteCost(agentFromAdapter("/work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/index.js")); got != 0 {
		t.Fatalf("default codex adapter RemoteCost = %d, want 0 (no preset estimate)", got)
	}
	p.Remote.EstMB = map[string]int64{"codex": 120}
	p.Local.AgentCostMB = map[string]int64{"codex": 64}
	p.Local.AdapterCostMB = map[string]int64{"codex": 120}
	if got := p.RemoteCost(agentFromAdapter("/work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/index.js")); got != 120 {
		t.Fatalf("configured codex adapter RemoteCost = %d, want 120", got)
	}
	if got := p.LocalCost("codex") + p.AdapterCost("codex"); got != 184 {
		t.Fatalf("configured codex 内存预算 = %d, want 184", got)
	}
}

func TestMultiFlagAndDefaultPaths(t *testing.T) {
	var m multiFlag
	if err := m.Set("A=1"); err != nil {
		t.Fatal(err)
	}
	if err := m.Set("B=2"); err != nil {
		t.Fatal(err)
	}
	if m.String() != "A=1,B=2" {
		t.Fatalf("String = %q", m.String())
	}
	dir := t.TempDir()
	t.Setenv("BRIDGE_CONFIG", filepath.Join(dir, "backends.json"))
	if got := defaultConfigPath(); got != filepath.Join(dir, "backends.json") {
		t.Fatalf("BRIDGE_CONFIG 应优先: %q", got)
	}
	t.Setenv("BRIDGE_MCP_SECRET_FILE", filepath.Join(dir, "secret"))
	if got := defaultMCPSecretPath(); got != filepath.Join(dir, "secret") {
		t.Fatalf("BRIDGE_MCP_SECRET_FILE 应优先: %q", got)
	}
	t.Setenv("HOME", dir)
	t.Setenv("BRIDGE_MCP_SECRET_FILE", "")
	if got := defaultMCPSecretPath(); got != filepath.Join(dir, ".local", "state", "bridge", "mcp-relay.secret") {
		t.Fatalf("默认密钥路径错误: %q", got)
	}
}

func TestRunAcpNoTargets(t *testing.T) {
	isolateColabState(t)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	// 连接期默认排队 10 分钟（ROOTFIX-L3）；这条用例要的是「等不到就失败」
	// 的旧路径，所以把默认等待关掉。
	t.Setenv("BRIDGE_DISPATCH_WAIT", "0")
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	cfgPath := writeBackends(t, []map[string]any{
		{"name": "colab", "url": down.URL, "kind": "colab", "priority": 100, "session": true, "exec": true},
	})
	isolateAcpFlagsEnv(t)
	f, err := parseAcpFlags([]string{
		"-backend", "colab", "-adapter", "/work/x", "-config", cfgPath,
		"-tasks", "off", "-env-from", "", "-settings", "", "-trace", "t-runacp",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, fatalMsg := runAcp(f)
	if code != 1 || !strings.Contains(fatalMsg, "无可用远端后端") {
		t.Fatalf("code/fatal = %d/%q", code, fatalMsg)
	}
	// 本地回退：跑脚本的退出码。
	f2, err := parseAcpFlags([]string{
		"-backend", "colab", "-adapter", "/work/x", "-config", cfgPath,
		"-tasks", "off", "-env-from", "", "-settings", "", "-trace", "t-runacp2",
		"-local-adapter", fakeLocalAdapter(t, 4),
	})
	if err != nil {
		t.Fatal(err)
	}
	code, fatalMsg = runAcp(f2)
	if code != 4 || fatalMsg != "" {
		t.Fatalf("code/fatal = %d/%q, want 4/空", code, fatalMsg)
	}
}
