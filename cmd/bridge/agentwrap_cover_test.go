package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/placement"
	"github.com/stickland1101/bridge/internal/sched"
)

// wrapTestEnv 把 agentwrap 的文件依赖全部指到临时目录。
func wrapTestEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BRIDGE_LOG", filepath.Join(dir, "wrap.log"))
	schedPath := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(schedPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_SCHED", schedPath)
	t.Setenv("BRIDGE_PLACEMENT", filepath.Join(dir, "placement.json"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "claude"))
}

// writeClaudeBackends 写一份含一个 claude 后端的配置。
func writeClaudeBackends(t *testing.T, url string, agents []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"health_ttl_s": 1,
		"backends": []map[string]any{{
			"name": "agent", "url": url, "session": true, "exec": true,
			"priority": 100, "max_concurrent": 2, "agents": agents,
		}},
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fakeTranscriptSync 写一个按退出码返回的 transcript 同步脚本。
func fakeTranscriptSync(t *testing.T, exitCode int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sync.sh")
	script := "#!/bin/sh\nexit 0\n"
	if exitCode != 0 {
		script = "#!/bin/sh\nexit 1\n"
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewWrapState(t *testing.T) {
	wrapTestEnv(t)
	t.Setenv("BRIDGE_LOCAL_BIN", "/bin/true")
	w := newWrapState([]string{"--", "--resume", "sid-1"})
	if len(w.args) != 2 || w.args[0] != "--resume" || w.args[1] != "sid-1" {
		t.Fatalf("-- 应被剥掉，得到 %v", w.args)
	}
	if w.real != "/bin/true" {
		t.Fatalf("real 应取 BRIDGE_LOCAL_BIN，得到 %q", w.real)
	}
	cwd, _ := os.Getwd()
	if w.cwd != cwd {
		t.Fatalf("cwd=%q want %q", w.cwd, cwd)
	}
	w2 := newWrapState([]string{"--resume", "sid-2"})
	if len(w2.args) != 2 {
		t.Fatalf("无 -- 时 args 应原样，得到 %v", w2.args)
	}
}

func TestClaudeLocalBin(t *testing.T) {
	t.Setenv("BRIDGE_LOCAL_BIN", "/bin/echo")
	t.Setenv("BRIDGE_CLAUDE_REAL", "/bin/false")
	if got := claudeLocalBin(); got != "/bin/echo" {
		t.Fatalf("BRIDGE_LOCAL_BIN 优先，得到 %q", got)
	}
	t.Setenv("BRIDGE_LOCAL_BIN", "")
	if got := claudeLocalBin(); got != "/bin/false" {
		t.Fatalf("其次 BRIDGE_CLAUDE_REAL，得到 %q", got)
	}
	t.Setenv("BRIDGE_CLAUDE_REAL", "")
	got := claudeLocalBin()
	if got == "" {
		t.Fatalf("都无时应回退到某个默认值")
	}
	// 服务器上 /home/collin/.codeg/.../claude 可能真实存在：此时返回该路径，
	// 否则回退 "claude"。两种都是合法的“无显式配置”结果。
	if got != "claude" {
		if _, err := os.Stat(got); err != nil {
			t.Fatalf("回退路径应存在或是 claude，得到 %q: %v", got, err)
		}
	}
}

func TestIsClaudeWrapperName(t *testing.T) {
	for _, p := range []string{"claude-bridge", "/usr/bin/claude-wrapper", "claude-sched"} {
		if !isClaudeWrapperName(p) {
			t.Fatalf("%q 应是 wrapper 名", p)
		}
	}
	for _, p := range []string{"bridge", "claude", "pi"} {
		if isClaudeWrapperName(p) {
			t.Fatalf("%q 不应是 wrapper 名", p)
		}
	}
}

func TestAffLabelAndCwdRuleKey(t *testing.T) {
	if affLabel(sched.Affinity{}, false) != "-" || affLabel(sched.Affinity{Backend: ""}, true) != "-" {
		t.Fatalf("无亲和时应返回 -")
	}
	if affLabel(sched.Affinity{Backend: "agent"}, true) != "agent" {
		t.Fatalf("有亲和时应返回后端名")
	}
	if got := cwdRuleKey(nil, "/tmp/x"); got != "cwd:/tmp/x" {
		t.Fatalf("nil placement 应拼 cwd:abs，得到 %q", got)
	}
	pl, err := placement.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if got := cwdRuleKey(pl, "/tmp/x"); got != "cwd:/tmp/x" {
		t.Fatalf("空 placement 应拼 cwd:abs，得到 %q", got)
	}
}

func TestRunClaudeLocal(t *testing.T) {
	logf := &logger{}
	if code := runClaudeLocal(logf, "/bin/true", nil, nil); code != 0 {
		t.Fatalf("/bin/true 应返回 0，得到 %d", code)
	}
	if code := runClaudeLocal(logf, "/bin/false", nil, nil); code != 1 {
		t.Fatalf("/bin/false 应返回 1，得到 %d", code)
	}
	if code := runClaudeLocal(logf, "nonexistent-binary-xyz", nil, nil); code != 127 {
		t.Fatalf("不存在的二进制应返回 127，得到 %d", code)
	}
	if code := runClaudeLocal(logf, "/bin/true", []string{"--version"}, []string{"X=1"}); code != 0 {
		t.Fatalf("带参数/env 的 true 应返回 0，得到 %d", code)
	}
}

func TestRewriteMCPJSONCases(t *testing.T) {
	relay := "ws://relay:18995/v1/mcp"
	raw := `{"mcpServers":{"codeg":{"command":"codeg-mcp","args":["a"]},"other":{"command":"node"}}}`
	got := rewriteMCPJSON(raw, relay)
	if !strings.Contains(got, relay) || strings.Contains(got, `"command":"codeg-mcp"`) {
		t.Fatalf("codeg-mcp 应被换成 relay:\n%s", got)
	}
	if !strings.Contains(got, `"command":"node"`) {
		t.Fatalf("其它 server 不应动:\n%s", got)
	}
	plain := `{"mcpServers":{"other":{"command":"node"}}}`
	if got := rewriteMCPJSON(plain, relay); got != plain {
		t.Fatalf("无 codeg-mcp 时应原样返回，得到 %s", got)
	}
	if got := rewriteMCPJSON(`/tmp/mcp.json`, relay); got != `/tmp/mcp.json` {
		t.Fatalf("路径形式应原样返回，得到 %s", got)
	}
	if got := rewriteMCPJSON(`{broken`, relay); got != `{broken` {
		t.Fatalf("非法 JSON 应原样返回，得到 %s", got)
	}
}

func TestRewriteMCPForms(t *testing.T) {
	relay := "ws://relay:18995/v1/mcp"
	args := []string{"--mcp-config", `{"mcpServers":{"c":{"command":"/x/codeg-mcp"}}}`, "--resume", "s1"}
	got := rewriteMCP(args, relay)
	if !strings.Contains(got[1], relay) || got[2] != "--resume" {
		t.Fatalf("rewriteMCP 不对: %v", got)
	}
	args2 := []string{"--mcp-config=" + `{"mcpServers":{"c":{"command":"codeg-mcp"}}}`}
	got2 := rewriteMCP(args2, relay)
	if !strings.Contains(got2[0], relay) {
		t.Fatalf("--mcp-config= 形式应被改写: %v", got2)
	}
	args3 := []string{"--mcp-config"}
	got3 := rewriteMCP(args3, relay)
	if len(got3) != 1 || got3[0] != "--mcp-config" {
		t.Fatalf("末尾无值的 --mcp-config 应原样保留: %v", got3)
	}
}

func TestClaudeTranscriptLocalPositive(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if claudeTranscriptLocal("sid-1") {
		t.Fatalf("无 transcript 时应为 false")
	}
	if claudeTranscriptLocal("") {
		t.Fatalf("空 sid 应为 false")
	}
	if err := os.MkdirAll(filepath.Join(dir, "projects", "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "projects", "proj", "sid-1.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !claudeTranscriptLocal("sid-1") {
		t.Fatalf("存在 transcript 时应为 true")
	}
}

func TestKeepLocal(t *testing.T) {
	wrapTestEnv(t)
	w := &wrapState{logf: newLogger(), hasAff: true, pin: "agent", remoteOK: true, sid: "s1"}
	w.keepLocal("test")
	if w.remoteOK || !w.ignoreAffinity {
		t.Fatalf("keepLocal 应关 remoteOK、开 ignoreAffinity: %+v", w)
	}
	if w.pin != placement.BackendLocal {
		t.Fatalf("远端 pin 应被压成 local，得到 %q", w.pin)
	}
	w2 := &wrapState{logf: newLogger(), hasAff: false, pin: placement.BackendLocal, remoteOK: true}
	w2.keepLocal("test")
	if w2.pin != placement.BackendLocal {
		t.Fatalf("local pin 不应变，得到 %q", w2.pin)
	}
}

func TestLoadPolicy(t *testing.T) {
	wrapTestEnv(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	t.Setenv("BRIDGE_CONFIG", cfg)
	w := newWrapState([]string{"--resume", "sid-abc"})
	w.loadPolicy()
	if w.sid != "sid-abc" || !w.resumed {
		t.Fatalf("应解析出 resume 会话: sid=%q resumed=%v", w.sid, w.resumed)
	}
	if w.key != "sid:sid-abc" {
		t.Fatalf("key 应为 sid:sid-abc，得到 %q", w.key)
	}
	if w.rt == nil || w.mgr == nil {
		t.Fatalf("rt/mgr 不应为空")
	}
	if !w.canRemote || !w.remoteOK {
		t.Fatalf("claude 后端应 remoteCapable: canRemote=%v remoteOK=%v", w.canRemote, w.remoteOK)
	}
	if !w.remoteOnly {
		t.Fatalf("本地无 transcript 的恢复应 remoteOnly")
	}
	if w.continued {
		t.Fatalf("非 -c 调用 continued 应为 false")
	}
}

func TestLoadPolicyContinue(t *testing.T) {
	wrapTestEnv(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	t.Setenv("BRIDGE_CONFIG", cfg)
	w := newWrapState([]string{"-c"})
	w.loadPolicy()
	if !w.continued || w.resumed {
		t.Fatalf("-c 应 continued=true resumed=false: %+v", w)
	}
	if w.remoteOK {
		t.Fatalf("-c 无稳定 sid 时 remoteOK 应为 false")
	}
}

func TestLoadPolicyNoRemoteCapable(t *testing.T) {
	wrapTestEnv(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"pi"})
	t.Setenv("BRIDGE_CONFIG", cfg)
	w := newWrapState([]string{"--resume", "sid-9"})
	w.loadPolicy()
	if w.canRemote {
		t.Fatalf("后端不支持 claude 时 canRemote 应为 false")
	}
}

// enforceWrap 造一个 enforce 模式的 wrapState（绕过 loadPolicy 的文件依赖）。
func enforceWrap(t *testing.T, cfg string) *wrapState {
	t.Helper()
	wrapTestEnv(t)
	policy := sched.Policy{Mode: sched.ModeEnforce}
	mgr := sched.NewManager(policy, sched.OpenStore(""))
	return &wrapState{
		logf: newLogger(), policy: policy, mgr: mgr,
		rt: mustRouter(cfg), cwd: "/tmp", key: "sid:s1", sid: "s1",
		resumed: true, canRemote: true, remoteOK: true,
	}
}

func TestApplyResumeRulesNotResumed(t *testing.T) {
	w := enforceWrap(t, writeClaudeBackends(t, artifactHealthServer(t, healthyColabHealth()).URL, []string{"claude"}))
	w.resumed = false
	w.applyResumeRules()
	if w.remoteOK != true || w.affinityMode {
		t.Fatalf("非恢复调用应不动: %+v", w)
	}
}

func TestApplyResumeRulesObserveKeepsLocal(t *testing.T) {
	w := enforceWrap(t, writeClaudeBackends(t, artifactHealthServer(t, healthyColabHealth()).URL, []string{"claude"}))
	w.policy.Mode = sched.ModeObserve
	w.applyResumeRules()
	if w.remoteOK {
		t.Fatalf("observe 模式应 keepLocal")
	}
}

func TestApplyResumeRulesPinLocal(t *testing.T) {
	w := enforceWrap(t, writeClaudeBackends(t, artifactHealthServer(t, healthyColabHealth()).URL, []string{"claude"}))
	w.pin = placement.BackendLocal
	w.applyResumeRules()
	if w.remoteOK {
		t.Fatalf("pin local 应 keepLocal")
	}
}

func TestApplyResumeRulesEnvSwitch(t *testing.T) {
	cfg := writeClaudeBackends(t, artifactHealthServer(t, healthyColabHealth()).URL, []string{"claude"})
	w := enforceWrap(t, cfg)
	t.Setenv("BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE", "0")
	w.applyResumeRules()
	if w.remoteOK {
		t.Fatalf("ALLOW_RESUME_REMOTE=0 应 keepLocal")
	}

	w2 := enforceWrap(t, cfg)
	t.Setenv("BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE", "1")
	w2.applyResumeRules()
	if !w2.remoteOK || w2.affinityMode {
		t.Fatalf("ALLOW_RESUME_REMOTE=1 应保留 remoteOK 且不进 affinity: %+v", w2)
	}
}

func TestApplyResumeRulesNoRemote(t *testing.T) {
	w := enforceWrap(t, writeClaudeBackends(t, artifactHealthServer(t, healthyColabHealth()).URL, []string{"claude"}))
	w.canRemote = false
	w.applyResumeRules()
	if w.remoteOK {
		t.Fatalf("无可用执行端应 keepLocal")
	}
}

func TestApplyResumeRulesRemoteOnlyAffinity(t *testing.T) {
	w := enforceWrap(t, writeClaudeBackends(t, artifactHealthServer(t, healthyColabHealth()).URL, []string{"claude"}))
	w.remoteOnly = true
	w.hasAff = true
	w.aff = sched.Affinity{Backend: "agent"}
	w.applyResumeRules()
	if !w.remoteOK || w.pin != "agent" {
		t.Fatalf("remoteOnly + affinity 应 pin 到 affinity 后端: remoteOK=%v pin=%q", w.remoteOK, w.pin)
	}
}

func TestApplyResumeRulesNoAffinity(t *testing.T) {
	w := enforceWrap(t, writeClaudeBackends(t, artifactHealthServer(t, healthyColabHealth()).URL, []string{"claude"}))
	w.hasAff = false
	w.applyResumeRules()
	if w.remoteOK {
		t.Fatalf("无 affinity 应 keepLocal")
	}
}

func TestApplyResumeRulesMultiBackend(t *testing.T) {
	isolateArtifactSched(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"health_ttl_s": 1,
		"backends": []map[string]any{
			{"name": "agent", "url": srv.URL, "session": true, "agents": []string{"claude"}},
			{"name": "colab", "url": srv.URL, "kind": "colab", "session": true, "agents": []string{"claude"}},
		},
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	w := enforceWrap(t, path)
	w.hasAff = true
	w.aff = sched.Affinity{Backend: "agent"}
	w.applyResumeRules()
	if w.remoteOK {
		t.Fatalf("多执行端时 transcript 无法定向，应 keepLocal")
	}
}

func TestApplyResumeRulesTranscriptReady(t *testing.T) {
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	w := enforceWrap(t, cfg)
	w.hasAff = true
	w.aff = sched.Affinity{Backend: "agent"}
	t.Setenv("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", fakeTranscriptSync(t, 0))
	w.applyResumeRules()
	if !w.remoteOK || !w.affinityMode || w.pin != "agent" {
		t.Fatalf("transcript 就绪应远端恢复并 pin: remoteOK=%v affinity=%v pin=%q", w.remoteOK, w.affinityMode, w.pin)
	}
}

func TestApplyResumeRulesTranscriptNotReady(t *testing.T) {
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	w := enforceWrap(t, cfg)
	w.hasAff = true
	w.aff = sched.Affinity{Backend: "agent"}
	t.Setenv("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", fakeTranscriptSync(t, 1))
	w.applyResumeRules()
	if w.remoteOK || !w.ignoreAffinity {
		t.Fatalf("transcript 未就绪应 keepLocal + ignoreAffinity: %+v", w)
	}
}

func TestApplyRemoteOnlyAffinity(t *testing.T) {
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})

	w := enforceWrap(t, cfg)
	w.cwd = t.TempDir() // 真实 store 里可能有 cwd:/tmp 的 affinity，用干净 cwd
	w.remoteOnly = true
	w.hasAff = true
	w.aff = sched.Affinity{Backend: "agent"}
	w.applyRemoteOnlyAffinity()
	if !w.remoteOK || w.pin != "agent" {
		t.Fatalf("有 affinity 时应 pin 过去: %+v", w)
	}

	w2 := enforceWrap(t, cfg)
	w2.cwd = t.TempDir()
	w2.remoteOnly = true
	w2.applyRemoteOnlyAffinity()
	if !w2.remoteOK || w2.pin != "agent" {
		t.Fatalf("无 affinity、单后端时应 pin 到唯一后端: %+v", w2)
	}

	// 多后端且无亲和：pin 留空，等调度器挑。
	isolateArtifactSched(t)
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"health_ttl_s": 1,
		"backends": []map[string]any{
			{"name": "agent", "url": srv.URL, "session": true, "agents": []string{"claude"}},
			{"name": "colab", "url": srv.URL, "kind": "colab", "session": true, "agents": []string{"claude"}},
		},
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	w3 := enforceWrap(t, path)
	w3.cwd = t.TempDir() // 同上：避免真实 store 里的 cwd:/tmp affinity 干扰
	w3.remoteOnly = true
	w3.applyRemoteOnlyAffinity()
	if !w3.remoteOK || w3.pin != "" {
		t.Fatalf("多后端无亲和时 pin 应留空: %+v", w3)
	}
}

func TestWrapDecide(t *testing.T) {
	wrapTestEnv(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	policy, mgr := loadSchedPolicy(newLogger())
	w := &wrapState{
		logf: newLogger(), policy: policy, mgr: mgr,
		rt: mustRouter(cfg), cwd: "/tmp", key: "cwd:/tmp",
		remoteOK: false, resumed: false,
	}
	dec, err := w.decide(false)
	if err != nil {
		t.Fatalf("decide 不应报错: %v", err)
	}
	if dec.Mode == "" {
		t.Fatalf("decide 应返回决策: %+v", dec)
	}
}

func TestWaitQueuePassthrough(t *testing.T) {
	policy := sched.Policy{Remote: sched.RemotePolicy{QueueWaitS: 0}}
	mgr := sched.NewManager(policy, sched.OpenStore(""))
	w := &wrapState{logf: newLogger(), policy: policy, mgr: mgr}
	dec := sched.Decision{Mode: sched.DecisionLocal, Reason: "ok"}
	got, err := w.waitQueue(dec, nil)
	if err != nil || got.Mode != sched.DecisionLocal {
		t.Fatalf("非排队决策应原样返回: %+v err=%v", got, err)
	}
	q := sched.Decision{Mode: sched.DecisionQueue, Reason: "full"}
	got, err = w.waitQueue(q, nil)
	if err != nil || got.Mode != sched.DecisionQueue {
		t.Fatalf("QueueWait=0 时排队决策应立即返回: %+v err=%v", got, err)
	}
	wantErr := errors.New("boom")
	got, err = w.waitQueue(q, wantErr)
	if !errors.Is(err, wantErr) || got.Mode != sched.DecisionQueue {
		t.Fatalf("带错误时应原样返回: %+v err=%v", got, err)
	}
}

func TestWaitRemoteOnlyFailPassthrough(t *testing.T) {
	policy := sched.Policy{Remote: sched.RemotePolicy{QueueWaitS: 0}}
	mgr := sched.NewManager(policy, sched.OpenStore(""))
	w := &wrapState{logf: newLogger(), policy: policy, mgr: mgr, sid: "s1", aff: sched.Affinity{Backend: "agent"}, hasAff: true}
	dec := sched.Decision{Mode: sched.DecisionLocal, Reason: "ok"}
	got, err := w.waitRemoteOnlyFail(dec)
	if err != nil || got.Mode != sched.DecisionLocal {
		t.Fatalf("非失败决策应原样返回: %+v err=%v", got, err)
	}
}

func TestSoftFallback(t *testing.T) {
	wrapTestEnv(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	policy, mgr := loadSchedPolicy(newLogger())
	mk := func() *wrapState {
		return &wrapState{
			logf: newLogger(), policy: policy, mgr: mgr,
			rt: mustRouter(cfg), cwd: "/tmp", key: "cwd:/tmp",
		}
	}
	// err 透传
	w := mk()
	dec := sched.Decision{Mode: sched.DecisionQueue, Reason: "full"}
	got, err := w.softFallback(dec, errors.New("x"))
	if err == nil || got.Mode != sched.DecisionQueue {
		t.Fatalf("带错误应原样返回: %+v err=%v", got, err)
	}
	// 非排队透传
	got, err = w.softFallback(sched.Decision{Mode: sched.DecisionLocal}, nil)
	if err != nil || got.Mode != sched.DecisionLocal {
		t.Fatalf("非排队决策应原样返回: %+v err=%v", got, err)
	}
	// strict 透传
	strict := true
	w.policy.Affinity.Strict = &strict
	got, err = w.softFallback(dec, nil)
	if err != nil || got.Mode != sched.DecisionQueue {
		t.Fatalf("strict 时应原样返回: %+v err=%v", got, err)
	}
	w.policy.Affinity.Strict = nil
	// 软回退：重新决策一次
	got, err = w.softFallback(dec, nil)
	if err != nil || got.Mode == "" {
		t.Fatalf("软回退应返回决策: %+v err=%v", got, err)
	}
	// affinity 恢复回本地
	w2 := mk()
	w2.affinityMode = true
	w2.resumed = true
	w2.hasAff = true
	w2.aff = sched.Affinity{Backend: "agent"}
	w2.pin = "agent"
	got, err = w2.softFallback(dec, nil)
	if err != nil {
		t.Fatalf("affinity 回退不应报错: %v", err)
	}
	if w2.pin != placement.BackendLocal {
		t.Fatalf("affinity 回退应把 pin 改成本地，得到 %q", w2.pin)
	}
	_ = got
}

func TestRetryAffinityLocal(t *testing.T) {
	wrapTestEnv(t)
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	policy, mgr := loadSchedPolicy(newLogger())
	w := &wrapState{
		logf: newLogger(), policy: policy, mgr: mgr,
		rt: mustRouter(cfg), cwd: "/tmp", key: "cwd:/tmp",
		pin: "agent", aff: sched.Affinity{Backend: "agent"}, hasAff: true,
	}
	dec, err := w.retryAffinityLocal(sched.Decision{Mode: sched.DecisionFail, Reason: "pin backend agent unavailable"})
	if err != nil {
		t.Fatalf("retryAffinityLocal 不应报错: %v", err)
	}
	if w.pin != placement.BackendLocal {
		t.Fatalf("重试应把 pin 改成本地，得到 %q", w.pin)
	}
	if dec.Mode == "" {
		t.Fatalf("应返回新决策: %+v", dec)
	}
}
