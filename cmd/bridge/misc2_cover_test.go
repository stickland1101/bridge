package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/artifact"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/server"
)

func intPtr(i int) *int { return &i }

func TestSessionDetail(t *testing.T) {
	cases := []struct {
		x    proto.SessionInfo
		want string
	}{
		{proto.SessionInfo{State: "QUEUED", QueuePos: 3}, "排队第 3 位"},
		{proto.SessionInfo{State: "SUSPENDED", Frozen: true, DetachedS: 65, GraceLeftS: 120}, "断线 1m05s，已冻结保活，2m00s 后回收"},
		{proto.SessionInfo{State: "SUSPENDED", DetachedS: 30, GraceLeftS: 45}, "断线 30s，45s 后回收"},
		{proto.SessionInfo{State: "EXITED", ExitCode: intPtr(2)}, "已退出 code=2，待取走"},
		{proto.SessionInfo{State: "EXITED"}, "已退出，待取走"},
		{proto.SessionInfo{State: "ACTIVE", Resumable: false}, "直通（断开即回收）"},
		{proto.SessionInfo{State: "ACTIVE", Resumable: true, Attaches: 3}, "已重连 2 次"},
		{proto.SessionInfo{State: "ACTIVE", Resumable: true, Attaches: 1}, "已连接"},
		{proto.SessionInfo{State: "UNKNOWN"}, "-"},
	}
	for _, c := range cases {
		if got := sessionDetail(c.x); got != c.want {
			t.Fatalf("sessionDetail(%+v)=%q want %q", c.x, got, c.want)
		}
	}
}

func TestShortDurClipCmdClipErr(t *testing.T) {
	cases := []struct {
		sec  int64
		want string
	}{
		{-1, "-"}, {0, "0s"}, {59, "59s"}, {60, "1m00s"}, {65, "1m05s"},
		{3599, "59m59s"}, {3600, "1h00m"}, {3661, "1h01m"}, {7320, "2h02m"},
	}
	for _, c := range cases {
		if got := shortDur(c.sec); got != c.want {
			t.Fatalf("shortDur(%d)=%q want %q", c.sec, got, c.want)
		}
	}
	if clipCmd("abc", 48) != "abc" {
		t.Fatalf("短命令不应截断")
	}
	if got := clipCmd("0123456789", 5); got != "01234…" {
		t.Fatalf("长命令应截断，得到 %q", got)
	}
	if clipErr("short") != "short" {
		t.Fatalf("短错误不应截断")
	}
	long := strings.Repeat("x", 100)
	if got := clipErr(long); len(got) != 40 {
		t.Fatalf("长错误应截到 40 字节，得到 %d", len(got))
	}
}

func TestCmdSessionPS(t *testing.T) {
	cfg, _ := realExecServer(t)
	out := captureStdout(t, func() {
		if !cmdSessionPS(cfg, "") {
			t.Fatalf("健康后端 cmdSessionPS 应返回 true")
		}
	})
	if !strings.Contains(out, "agent") || !strings.Contains(out, "无会话") {
		t.Fatalf("cmdSessionPS 输出不对:\n%s", out)
	}

	down := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(router.Config{Backends: []client.Backend{
		{Name: "down", URL: "http://127.0.0.1:1", Token: "x", Session: true, Exec: true},
	}})
	if err := os.WriteFile(down, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() {
		if cmdSessionPS(down, "") {
			t.Fatalf("离线后端 cmdSessionPS 应返回 false")
		}
	})
	if !strings.Contains(out, "ERR") {
		t.Fatalf("离线后端应打印 ERR 行:\n%s", out)
	}
}

func TestCmdSessionKillNotFound(t *testing.T) {
	cfg, _ := realExecServer(t)
	err := cmdSessionKill(cfg, "", "nonexistent-id")
	if err == nil || !strings.Contains(err.Error(), "未找到会话") {
		t.Fatalf("无匹配会话应报错，得到 %v", err)
	}
	err = cmdSessionKill(cfg, "agent", "nonexistent-id")
	if err == nil {
		t.Fatalf("按后端过滤无匹配也应报错")
	}
}

func TestCmdSession(t *testing.T) {
	cfg, _ := realExecServer(t)
	for _, sub := range []string{"list", "status", "ps"} {
		out := captureStdout(t, func() { cmdSession([]string{sub, "-config", cfg}) })
		if !strings.Contains(out, "BACKEND") && !strings.Contains(out, "agent") {
			t.Fatalf("cmdSession %s 输出不对:\n%s", sub, out)
		}
	}
}

func TestCmdConfigOK(t *testing.T) {
	dir := t.TempDir()
	relayEnv := filepath.Join(dir, "relay.env")
	nginxConf := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(relayEnv, []byte(goodRelayEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nginxConf, []byte(goodNginx), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"check", "-relay-env", relayEnv, "-nginx-conf", nginxConf,
		"-canonical", dir, "-maint-flag", "", "-restart-unit", ""}
	out := captureStdout(t, func() { cmdConfig(args) })
	if strings.Count(out, "OK") < 3 {
		t.Fatalf("合规配置应全部 OK:\n%s", out)
	}
	jout := captureStdout(t, func() { cmdConfig(append(args, "-json")) })
	if !strings.Contains(jout, `"ok": true`) {
		t.Fatalf("cmdConfig -json 应报 ok:\n%s", jout)
	}
}

func TestCmdConfigMaintSkip(t *testing.T) {
	dir := t.TempDir()
	flagFile := filepath.Join(dir, "maint")
	if err := os.WriteFile(flagFile, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		cmdConfig([]string{"check", "-maint-flag", flagFile})
	})
	if !strings.Contains(out, "SKIP") || !strings.Contains(out, "维护中") {
		t.Fatalf("维护标志存在时应 SKIP:\n%s", out)
	}
}

func driftFunc(s string) string {
	if strings.Contains(s, "bad") {
		return "drift!"
	}
	return ""
}

func TestCheckOneRestoreBranches(t *testing.T) {
	dir := t.TempDir()
	canonDir := filepath.Join(dir, "canon")
	if err := os.MkdirAll(canonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(canonDir, "relay.env")
	if err := os.WriteFile(good, []byte("good\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 缺失文件，不恢复。
	c := checkOne("relay", "t", filepath.Join(dir, "missing.env"), canonDir, "relay.env", false, driftFunc)
	if c.OK || !strings.Contains(c.Drift, "读取失败") || !strings.Contains(c.Note, "-restore") {
		t.Fatalf("缺失文件应报读取失败+恢复提示: %+v", c)
	}
	// 缺失文件，恢复但无黄金副本。
	c = checkOne("relay", "t", filepath.Join(dir, "missing2.env"), canonDir, "nope.env", true, driftFunc)
	if c.OK || !strings.Contains(c.Note, "黄金副本不存在") {
		t.Fatalf("无黄金副本应提示: %+v", c)
	}
	// 缺失文件，恢复成功。
	target := filepath.Join(dir, "restored.env")
	c = checkOne("relay", "t", target, canonDir, "relay.env", true, driftFunc)
	if !c.OK || !c.Restored {
		t.Fatalf("恢复应成功: %+v", c)
	}
	raw, err := os.ReadFile(target)
	if err != nil || string(raw) != "good\n" {
		t.Fatalf("恢复后文件内容不对: %q err=%v", raw, err)
	}
	// 漂移内容，不恢复。
	badFile := filepath.Join(dir, "bad.env")
	if err := os.WriteFile(badFile, []byte("bad content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c = checkOne("relay", "t", badFile, canonDir, "relay.env", false, driftFunc)
	if c.OK || c.Drift != "drift!" || !strings.Contains(c.Note, canonDir) {
		t.Fatalf("漂移不恢复应保留漂移: %+v", c)
	}
	// 漂移内容，恢复成功。
	c = checkOne("relay", "t", badFile, canonDir, "relay.env", true, driftFunc)
	if !c.OK || !c.Restored {
		t.Fatalf("漂移恢复应成功: %+v", c)
	}
	// 漂移内容，黄金副本本身不合规。
	badCanon := filepath.Join(canonDir, "bad.env")
	if err := os.WriteFile(badCanon, []byte("bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badFile2 := filepath.Join(dir, "bad2.env")
	if err := os.WriteFile(badFile2, []byte("bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c = checkOne("relay", "t", badFile2, canonDir, "bad.env", true, driftFunc)
	if c.OK || !strings.Contains(c.Note, "恢复后仍不合规") {
		t.Fatalf("黄金副本不合规应提示: %+v", c)
	}
}

func TestPrintArtifactList(t *testing.T) {
	m := &artifact.Manifest{
		CacheDir: "/tmp/cache",
		Artifacts: []artifact.Spec{{
			Name: "acp", Kind: "file", Dest: "/work/acp",
			SHA256: strings.Repeat("a", 64), Provides: []string{"/work/acp"},
		}},
		Links:   []artifact.Link{{Path: "/work/l", Target: "/work/acp"}},
		Require: []string{"/usr/local/bin/pi"},
	}
	out := captureStdout(t, func() { printArtifactList(m, "(embedded)", false) })
	for _, want := range []string{"manifest: (embedded)", "cache:    /tmp/cache", "acp", "/work/acp", "aaaaaaaaaaaa", "link:     /work/l -> /work/acp", "require:  /usr/local/bin/pi"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printArtifactList 文本输出缺少 %q:\n%s", want, out)
		}
	}
	jout := captureStdout(t, func() { printArtifactList(m, "(embedded)", true) })
	if !strings.Contains(jout, `"source": "(embedded)"`) || !strings.Contains(jout, `"manifest"`) {
		t.Fatalf("printArtifactList JSON 输出不对:\n%s", jout)
	}
}

func TestCmdArtifactsList(t *testing.T) {
	// 指向不存在的清单路径，强制走内置清单（不依赖服务器现状）。
	t.Setenv("BRIDGE_ARTIFACTS", filepath.Join(t.TempDir(), "nope.json"))
	out := captureStdout(t, func() { cmdArtifacts([]string{"list"}) })
	if !strings.Contains(out, "manifest: (embedded agents)") {
		t.Fatalf("默认应列出内置清单:\n%s", out)
	}
	jout := captureStdout(t, func() { cmdArtifacts([]string{"list", "-json"}) })
	if !strings.Contains(jout, `"source": "(embedded agents)"`) {
		t.Fatalf("artifacts list -json 不对:\n%s", jout)
	}
	dir := t.TempDir()
	mp := filepath.Join(dir, "artifacts.json")
	raw, _ := json.Marshal(map[string]any{
		"version": 1, "cache_dir": "/tmp/c",
		"artifacts": []map[string]any{{
			"name": "a", "url": "http://x/a", "sha256": strings.Repeat("b", 64),
			"dest": "/work/a", "kind": "file", "provides": []string{"/work/a"},
		}},
	})
	if err := os.WriteFile(mp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { cmdArtifacts([]string{"list", "-manifest", mp}) })
	if !strings.Contains(out, mp) || !strings.Contains(out, "a") {
		t.Fatalf("指定清单应列出该文件内容:\n%s", out)
	}
}

func TestChooseArtifactBackendFallback(t *testing.T) {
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
	tgt, why, err := chooseArtifactBackend(path, "agent", true)
	if err != nil {
		t.Fatal(err)
	}
	if tgt.Backend.Name != "colab" || !strings.Contains(why, "回退") {
		t.Fatalf("回退应选中 colab: tgt=%+v why=%q", tgt, why)
	}
	if _, _, err := chooseArtifactBackend(path, "missing", false); err == nil {
		t.Fatalf("不存在的后端应报错")
	}
	empty := filepath.Join(t.TempDir(), "empty.json")
	raw, _ = json.Marshal(map[string]any{"health_ttl_s": 1, "backends": []map[string]any{}})
	if err := os.WriteFile(empty, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := chooseArtifactBackend(empty, "", false); err == nil || !strings.Contains(err.Error(), "没有可用的远端后端") {
		t.Fatalf("无远端后端应报错，得到 %v", err)
	}
}

func TestLoadSchedPolicyError(t *testing.T) {
	t.Setenv("BRIDGE_SCHED", t.TempDir()) // 指向目录：LoadPolicy 读失败
	p, mgr := loadSchedPolicy(newLogger())
	if p.Mode != sched.DefaultPolicy().Mode {
		t.Fatalf("策略读失败应回默认 observe，得到 %q", p.Mode)
	}
	if mgr == nil {
		t.Fatalf("mgr 不应为空")
	}
}

func TestBackendCanAgentUnknown(t *testing.T) {
	b := client.Backend{Session: true, Agents: []string{"foo"}}
	if !backendCanAgent(b, "foo") {
		t.Fatalf("未知 agent 应按 Agents 列表判断")
	}
	if backendCanAgent(client.Backend{Session: true}, "foo") {
		t.Fatalf("Agents 为空时未知 agent 应为 false")
	}
	if backendCanAgent(client.Backend{Session: false, Agents: []string{"foo"}}, "foo") {
		t.Fatalf("Session=false 时应为 false")
	}
	if backendCanAgent(client.Backend{Session: true, Agents: []string{"claude"}}, "claude") {
		// 已有覆盖：claude 必须显式声明
	} else {
		t.Fatalf("声明了 claude 的后端应能跑 claude")
	}
}

func TestOnlyBackendMiss(t *testing.T) {
	bs := []client.Backend{{Name: "a"}, {Name: "b"}}
	if got := onlyBackend(bs, "a"); len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("onlyBackend 应只留目标: %v", got)
	}
	if got := onlyBackend(bs, "nope"); got != nil {
		t.Fatalf("找不到时应返回 nil，得到 %v", got)
	}
}

func TestRemoteCapableClaude(t *testing.T) {
	srv := artifactHealthServer(t, healthyColabHealth())
	cfg := writeClaudeBackends(t, srv.URL, []string{"claude"})
	rt := mustRouter(cfg)
	if !remoteCapable(context.Background(), rt, "claude") {
		t.Fatalf("有 claude 后端时 remoteCapable 应为 true")
	}
	cfg2 := writeClaudeBackends(t, srv.URL, []string{"pi"})
	rt2 := mustRouter(cfg2)
	if remoteCapable(context.Background(), rt2, "claude") {
		t.Fatalf("无 claude 后端时 remoteCapable 应为 false")
	}
}

func TestShimSetupSignalsAndLoadPlacement(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BRIDGE_LOG", filepath.Join(dir, "shim.log"))
	t.Setenv("BRIDGE_PLACEMENT", filepath.Join(dir, "placement.json"))
	r := &shimRun{logf: newLogger()}
	r.setupSignals()
	if r.sigCh == nil || r.ctx == nil || r.sigDone == nil {
		t.Fatalf("setupSignals 应建好 sigCh/ctx/sigDone")
	}
	r.cancel()
	select {
	case <-r.sigDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("cancel 后 goroutine 应退出")
	}
	r2 := &shimRun{logf: newLogger()}
	r2.loadPlacement()
	if r2.placements == nil {
		t.Fatalf("loadPlacement 应设置 placements")
	}
}

// realExecClient 起一个真实执行端 server，返回带 token 的 client。
func realExecClient(t *testing.T) *client.Client {
	t.Helper()
	const token = "exec-remote-token-0123456789"
	srv := httptest.NewServer(server.New(server.Config{
		Token: token, AllowedRoots: []string{"/tmp"},
	}).Handler())
	t.Cleanup(srv.Close)
	return client.New(client.Backend{Name: "agent", URL: srv.URL, Token: token})
}

func TestExecRemoteWithStartRetry(t *testing.T) {
	t.Setenv("BRIDGE_START_RETRY_ATTEMPTS", "1")
	c := realExecClient(t)
	ctx := context.Background()
	code, err, wrote, st := execRemoteWithStartRetry(ctx, c, client.ExecReq{
		Argv: []string{"/bin/echo", "hi"}, Cwd: "/tmp", TimeoutS: 30, Trace: "exec-remote-1",
	}, false, "exec-remote-1", "agent")
	if err != nil || code != 0 || !wrote {
		t.Fatalf("echo 应成功: code=%d err=%v wrote=%v st=%+v", code, err, wrote, st)
	}
	if st.PID <= 0 {
		t.Fatalf("远端 PID 应 >0: %+v", st)
	}
	code, err, wrote, _ = execRemoteWithStartRetry(ctx, c, client.ExecReq{
		Argv: []string{"/bin/false"}, Cwd: "/tmp", TimeoutS: 30, Trace: "exec-remote-2",
	}, false, "exec-remote-2", "agent")
	if err != nil || code != 1 {
		t.Fatalf("/bin/false 应返回 code=1: code=%d err=%v", code, err)
	}
	code, err, wrote, st = execRemoteWithStartRetry(ctx, c, client.ExecReq{
		Argv: []string{"nonexistent-binary-xyz"}, Cwd: "/tmp", TimeoutS: 30, Trace: "exec-remote-3",
	}, false, "exec-remote-3", "agent")
	if code != -1 || st.StartErr == "" {
		t.Fatalf("不存在的二进制应 code=-1 + StartErr: code=%d err=%v st=%+v", code, err, st)
	}
}

func TestExecRemoteVerbose(t *testing.T) {
	c := realExecClient(t)
	code, err, wrote, st := execRemote(context.Background(), c, client.ExecReq{
		Argv: []string{"/bin/echo", "hi"}, Cwd: "/tmp", TimeoutS: 30, Trace: "exec-remote-v",
	}, true, "exec-remote-v")
	if err != nil || code != 0 || !wrote || st.PID <= 0 {
		t.Fatalf("verbose echo 应成功: code=%d err=%v wrote=%v st=%+v", code, err, wrote, st)
	}
}
