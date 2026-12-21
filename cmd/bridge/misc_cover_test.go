package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/dash"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// adminTestFiles 建一对临时的账号/审计文件。
func adminTestFiles(t *testing.T) (adminFile, auditFile string) {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "admins.json"), filepath.Join(dir, "audit.jsonl")
}

func TestCmdAdminFlow(t *testing.T) {
	adminFile, auditFile := adminTestFiles(t)
	flags := []string{"-admin-file", adminFile, "-audit-file", auditFile}

	out := captureStdout(t, func() { cmdAdmin(append([]string{"list"}, flags...)) })
	if !strings.Contains(out, "尚未创建账号") {
		t.Fatalf("空账号库 list 应提示先 add:\n%s", out)
	}

	out = captureStdout(t, func() {
		cmdAdmin(append([]string{"add", "root", "admin", "-pass", "secret123"}, flags...))
	})
	if !strings.Contains(out, "已写入账号 root") || !strings.Contains(out, "管理员账号") {
		t.Fatalf("add 输出不对:\n%s", out)
	}
	out = captureStdout(t, func() { cmdAdmin(append([]string{"list"}, flags...)) })
	if !strings.Contains(out, "root") || !strings.Contains(out, "admin") {
		t.Fatalf("list 应列出 root:\n%s", out)
	}

	out = captureStdout(t, func() {
		cmdAdmin(append([]string{"passwd", "root", "-pass", "newsecret456"}, flags...))
	})
	if !strings.Contains(out, "已写入账号 root") {
		t.Fatalf("passwd 输出不对:\n%s", out)
	}

	out = captureStdout(t, func() { cmdAdmin(append([]string{"audit"}, flags...)) })
	if !strings.Contains(out, "cli.admin.add") {
		t.Fatalf("audit 应含 add 记录:\n%s", out)
	}

	out = captureStdout(t, func() { cmdAdmin(append([]string{"del", "root"}, flags...)) })
	if !strings.Contains(out, "已删除 root") {
		t.Fatalf("del 输出不对:\n%s", out)
	}
	out = captureStdout(t, func() { cmdAdmin(append([]string{"list"}, flags...)) })
	if !strings.Contains(out, "尚未创建账号") {
		t.Fatalf("删光后 list 应提示空:\n%s", out)
	}
}

func TestCmdAdminAuditEmpty(t *testing.T) {
	adminFile, auditFile := adminTestFiles(t)
	out := captureStdout(t, func() {
		cmdAdmin([]string{"audit", "-admin-file", adminFile, "-audit-file", auditFile})
	})
	if !strings.Contains(out, "暂无审计记录") {
		t.Fatalf("空审计应提示暂无记录:\n%s", out)
	}
}

func TestReorderFlags(t *testing.T) {
	got := reorderFlags([]string{"add", "u", "admin", "-pass", "x"})
	want := []string{"-pass", "x", "add", "u", "admin"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("reorderFlags=%v want %v", got, want)
	}
	got = reorderFlags([]string{"add", "u", "-pass=x", "-n", "5"})
	want = []string{"-pass=x", "-n", "5", "add", "u"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("reorderFlags=%v want %v", got, want)
	}
	got = reorderFlags([]string{"-unknown", "v", "list"})
	if len(got) != 3 || got[0] != "-unknown" {
		t.Fatalf("未知 flag 应留在位置参数: %v", got)
	}
}

func TestResolvePass(t *testing.T) {
	if got := resolvePass("flagpw", false); got != "flagpw" {
		t.Fatalf("flag 密码优先，得到 %q", got)
	}
	t.Setenv("BRIDGE_ADMIN_PASS", "envpw")
	if got := resolvePass("", false); got != "envpw" {
		t.Fatalf("环境变量密码，得到 %q", got)
	}
	t.Setenv("BRIDGE_ADMIN_PASS", "")

	// stdin：写临时文件当 stdin。
	withStdin(t, "stdinpw\n", func() {
		if got := resolvePass("", false); got != "stdinpw" {
			t.Fatalf("stdin 密码，得到 %q", got)
		}
	})
	withStdin(t, "pw1\npw1\n", func() {
		if got := resolvePass("", true); got != "pw1" {
			t.Fatalf("两次一致应返回，得到 %q", got)
		}
	})
	withStdin(t, "pw1\npw2\n", func() {
		if got := resolvePass("", true); got != "" {
			t.Fatalf("两次不一致应返回空，得到 %q", got)
		}
	})
}

// withStdin 把给定内容当作 os.Stdin 跑 fn。
func withStdin(t *testing.T, content string, fn func()) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	defer func() { os.Stdin = old }()
	fn()
}

func TestCurrentUser(t *testing.T) {
	t.Setenv("USER", "alice")
	if currentUser() != "alice" {
		t.Fatalf("应取 USER 环境变量")
	}
	t.Setenv("USER", "")
	if currentUser() != "cli" {
		t.Fatalf("无 USER 时应回退 cli")
	}
}

func TestAdminUsageAndDefaultFiles(t *testing.T) {
	out := captureStderr(t, func() { adminUsage() })
	if !strings.Contains(out, "bridge admin") || !strings.Contains(out, "用法:") {
		t.Fatalf("adminUsage 输出不对:\n%s", out)
	}
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if got := defaultAdminFile(); got != filepath.Join(dir, "bridge", "admins.json") {
		t.Fatalf("defaultAdminFile=%q", got)
	}
	if got := defaultAuditFile(); got != filepath.Join(dir, "bridge", "audit.jsonl") {
		t.Fatalf("defaultAuditFile=%q", got)
	}
}

func TestDashHelpers(t *testing.T) {
	if got := logRoots("/a/b.json", "", "/c/d.jsonl"); len(got) != 2 || got[0] != "/a" || got[1] != "/c" {
		t.Fatalf("logRoots=%v", got)
	}
	if len(logRoots()) != 0 || len(logRoots("")) != 0 {
		t.Fatalf("空 logRoots 应为空")
	}

	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if got := defaultDashAdminFile(); got != dir+"/bridge/admins.json" {
		t.Fatalf("defaultDashAdminFile=%q", got)
	}
	if got := defaultDashAuditFile(); got != dir+"/bridge/audit.jsonl" {
		t.Fatalf("defaultDashAuditFile=%q", got)
	}
	if got := defaultDashLogsFile(); got != dir+"/bridge/logsources.json" {
		t.Fatalf("defaultDashLogsFile=%q", got)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := defaultStatePath(); got != home+"/.local/state/bridge/dash-history.jsonl" {
		t.Fatalf("defaultStatePath=%q", got)
	}
	if got := defaultQueuePath(); got != home+"/memmon/queue_state.json" {
		t.Fatalf("defaultQueuePath=%q", got)
	}

	if authState("") != "关闭（仅回环）" || authState("alice:secret") != "Basic alice" {
		t.Fatalf("authState 不对: %q %q", authState(""), authState("alice:secret"))
	}
	if authMode(true, nil, "") != "信任代理 X-Forwarded-User（仅回环）" {
		t.Fatalf("trustProxy 分支不对")
	}
	// 多账号启用
	adminFile, auditFile := adminTestFiles(t)
	st, err := dash.NewAdminStore(adminFile, auditFile, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if authMode(false, st, "") != "账号文件未配置=全部 401（-admin-file 指定但文件缺失）" {
		t.Fatalf("未配置分支不对: %q", authMode(false, st, ""))
	}
	if err := st.UpsertUser("root", "secret123", dash.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if authMode(false, st, "") != "账号文件（多账号）" {
		t.Fatalf("多账号分支不对: %q", authMode(false, st, ""))
	}
	if authMode(false, nil, "bob:x") != "Basic bob" || authMode(false, nil, "") != "关闭（仅回环）" {
		t.Fatalf("默认分支不对")
	}

	if adminFileOrEmpty(true, "/x") != "/x" || adminFileOrEmpty(false, "/x") != "" {
		t.Fatalf("adminFileOrEmpty 不对")
	}
	if displayAddr("0.0.0.0:8765") != "127.0.0.1:8765" || displayAddr("192.168.1.1:80") != "192.168.1.1:80" ||
		displayAddr("[::]:8080") != "127.0.0.1:8080" || displayAddr("bad") != "bad" {
		t.Fatalf("displayAddr 不对: %q %q %q %q", displayAddr("0.0.0.0:8765"), displayAddr("192.168.1.1:80"), displayAddr("[::]:8080"), displayAddr("bad"))
	}
}

func TestServeEnvHelpers(t *testing.T) {
	t.Setenv("T_INT", "42")
	t.Setenv("T_INT_BAD", "abc")
	if envInt64("T_INT", 1) != 42 || envInt64("T_INT_BAD", 1) != 1 || envInt64("T_INT_MISSING", 7) != 7 {
		t.Fatalf("envInt64 不对")
	}
	t.Setenv("T_FLOAT", "1.5")
	t.Setenv("T_FLOAT_BAD", "x")
	if envFloat64("T_FLOAT", 0) != 1.5 || envFloat64("T_FLOAT_BAD", 2.5) != 2.5 || envFloat64("T_FLOAT_MISSING", 3.5) != 3.5 {
		t.Fatalf("envFloat64 不对")
	}
	t.Setenv("T_DUR", "90s")
	t.Setenv("T_DUR_BAD", "x")
	if envDuration("T_DUR", time.Second) != 90*time.Second || envDuration("T_DUR_BAD", time.Second) != time.Second || envDuration("T_DUR_MISSING", 2*time.Second) != 2*time.Second {
		t.Fatalf("envDuration 不对")
	}
	t.Setenv("T_DUR2", "5s")
	t.Setenv("T_DUR2_ZERO", "0s")
	t.Setenv("T_DUR2_BAD", "xx")
	if durationEnv("T_DUR2") != 5*time.Second || durationEnv("T_DUR2_ZERO") != 0 || durationEnv("T_DUR2_BAD") != 0 || durationEnv("T_DUR2_MISSING") != 0 {
		t.Fatalf("durationEnv 不对")
	}

	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.String("a", "", "")
	fs.String("b", "", "")
	_ = fs.Parse([]string{"-a", "1"})
	if !flagWasSet(fs, "a") || flagWasSet(fs, "b") {
		t.Fatalf("flagWasSet 不对")
	}
	if muxVersion(&tunnel.Mux{}) != 1 {
		t.Fatalf("零值 Mux 应为 v1")
	}
}

func TestRunReverseSignal(t *testing.T) {
	sig := make(chan os.Signal, 1)
	sig <- syscall.SIGINT
	code := runReverse("ws://127.0.0.1:1/v1/tunnel/register", "agent", "token-0123456789abcdefghij", "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), time.Second, time.Minute, sig, nil)
	if code != 0 {
		t.Fatalf("收到信号应返回 0，得到 %d", code)
	}
}

func TestRunReverseRetryThenSignal(t *testing.T) {
	sig := make(chan os.Signal, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		sig <- syscall.SIGTERM
	}()
	start := time.Now()
	code := runReverse("ws://127.0.0.1:1/v1/tunnel/register", "agent", "token-0123456789abcdefghij", "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), 10*time.Millisecond, 0, sig, nil)
	if code != 0 {
		t.Fatalf("重连循环收到信号应返回 0，得到 %d", code)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("重连循环应被信号打断，耗时 %s", time.Since(start))
	}
}

func TestBackendListStringSet(t *testing.T) {
	var l backendList
	if l.String() != "" {
		t.Fatalf("空列表 String 应为空")
	}
	if err := l.Set(""); err != nil {
		t.Fatalf("空 Set 应成功: %v", err)
	}
	if err := l.Set("agent=:19001"); err != nil {
		t.Fatalf("合法 Set 应成功: %v", err)
	}
	if err := l.Set("colab=:19002"); err != nil {
		t.Fatalf("合法 Set 应成功: %v", err)
	}
	if l.String() != "agent=:19001,colab=:19002" {
		t.Fatalf("String=%q", l.String())
	}
	for _, bad := range []string{"noequals", "=x", "a="} {
		if err := l.Set(bad); err == nil {
			t.Fatalf("非法 Set %q 应报错", bad)
		}
	}
}

func TestPolicyBackends(t *testing.T) {
	dir, agentToken, _, _ := executorTestSetup(t)
	_ = agentToken
	all := policyBackends(dir, 0)
	if len(all) != 2 {
		t.Fatalf("应返回 2 条后端，得到 %+v", all)
	}
	agent := policyBackends(dir, 8780)
	if len(agent) != 1 || agent[0].Name != "agent" || agent[0].Addr != "127.0.0.1:19001" {
		t.Fatalf("按 relay 端口过滤不对: %+v", agent)
	}
	only := policyBackendsFor(dir, 0, filepath.Join(dir, "agent.token"))
	if len(only) != 1 || only[0].Name != "agent" {
		t.Fatalf("按 token 过滤不对: %+v", only)
	}
	if got := policyBackendsFor(dir, 8781, filepath.Join(dir, "agent.token")); len(got) != 0 {
		t.Fatalf("端口+token 都不匹配应返回空: %+v", got)
	}
	if got := policyBackends(t.TempDir(), 0); len(got) != 0 {
		t.Fatalf("不存在的策略目录应返回空，得到 %+v", got)
	}
}

// relayGroupPolicy 写一份指定端口的执行端策略。
func relayGroupPolicy(t *testing.T, dir, name string, relayPort, backendPort int) (executor.Policy, string) {
	t.Helper()
	tokenFile := filepath.Join(dir, name+".token")
	if err := os.WriteFile(tokenFile, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := executor.Load(writePolicyFile(t, dir, name, tokenFile, relayPort, backendPort))
	if err != nil {
		t.Fatal(err)
	}
	return pol, tokenFile
}

func writePolicyFile(t *testing.T, dir, name, tokenFile string, relayPort, backendPort int) string {
	t.Helper()
	path := filepath.Join(dir, name+".json")
	content := `{"version":1,"name":"` + name + `","token_file":"` + tokenFile + `","listen":{"backend":` + strconv.Itoa(backendPort) + `,"relay":` + strconv.Itoa(relayPort) + `}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewRelayGroup(t *testing.T) {
	dir := t.TempDir()
	pol, _ := relayGroupPolicy(t, dir, "agent", 18991, 19091)
	control := relayctl.NewControl()
	g, err := newRelayGroup([]executor.Policy{pol}, dir, 0, 0, control)
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	if g.id != "18991" || g.listen != "127.0.0.1:18991" {
		t.Fatalf("group 字段不对: id=%q listen=%q", g.id, g.listen)
	}
	st := g.status()
	if !st.Enabled || st.Listen != "127.0.0.1:18991" || len(st.Members) != 1 || st.Members[0] != "agent" {
		t.Fatalf("初始 status 不对: %+v", st)
	}
	if !g.setEnabled(false) {
		t.Fatalf("停用应返回 changed=true")
	}
	if g.setEnabled(false) {
		t.Fatalf("重复停用应返回 changed=false")
	}
	if !g.setEnabled(true) {
		t.Fatalf("重新启用应返回 changed=true")
	}
	g.setErr("boom")
	if g.status().Error != "boom" {
		t.Fatalf("setErr 后 status.Error 应为 boom")
	}
	g.setErr("")
	if g.status().Error != "" {
		t.Fatalf("setErr(\"\") 应清掉错误")
	}
}

func TestNewRelayGroupRefreshLoop(t *testing.T) {
	dir := t.TempDir()
	pol, _ := relayGroupPolicy(t, dir, "agent", 18992, 19092)
	g, err := newRelayGroup([]executor.Policy{pol}, dir, 0, 20*time.Millisecond, relayctl.NewControl())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	g.close()
	if st := g.status(); st.ID != "18992" {
		t.Fatalf("refresh 后 status 不对: %+v", st)
	}
}

func TestNewRelayGroupErrors(t *testing.T) {
	dir := t.TempDir()
	control := relayctl.NewControl()
	if _, err := newRelayGroup(nil, dir, 0, 0, control); err == nil {
		t.Fatalf("空 group 应报错")
	}
	p1, _ := relayGroupPolicy(t, dir, "a1", 18993, 19093)
	p2, _ := relayGroupPolicy(t, dir, "a2", 18994, 19094)
	if _, err := newRelayGroup([]executor.Policy{p1, p2}, dir, 0, 0, control); err == nil {
		t.Fatalf("relay 端口不一致应报错")
	}
	p3, _ := relayGroupPolicy(t, dir, "a3", 18995, 19095)
	p4, token4 := relayGroupPolicy(t, dir, "a4", 18995, 19096)
	_ = token4
	p4.TokenFile = filepath.Join(dir, "other.token")
	if err := os.WriteFile(p4.TokenFile, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 策略目录模式：同组不同 token_file 合法，relay 按注册名取各自密钥
	// （设备 enrollment）。静态 -backend 列表仍必须共用 token。
	gdiff, err := newRelayGroup([]executor.Policy{p3, p4}, dir, 0, 0, control)
	if err != nil {
		t.Fatalf("策略目录模式 token_file 不一致应按名取密钥，不应报错: %v", err)
	}
	gdiff.close()
	// 端口冲突：先占住，再建同端口 group。
	g, err := newRelayGroup([]executor.Policy{p1}, dir, 0, 0, control)
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	if _, err := newRelayGroup([]executor.Policy{p1}, dir, 0, 0, control); err == nil {
		t.Fatalf("监听端口冲突应报错")
	}
}

func TestAllPortsListening(t *testing.T) {
	if allPortsListening(nil) || allPortsListening([]int{}) {
		t.Fatalf("空端口列表应为 false")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if !allPortsListening([]int{port}) {
		t.Fatalf("已监听端口应为 true")
	}
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port2 := ln2.Addr().(*net.TCPAddr).Port
	ln2.Close()
	if allPortsListening([]int{port2}) {
		t.Fatalf("未监听端口应为 false")
	}
	if allPortsListening([]int{port, port2}) {
		t.Fatalf("混合端口应为 false")
	}
}

func TestHuman(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0 B"}, {500, "500 B"}, {1023, "1023 B"},
		{1024, "1.0 KiB"}, {2048, "2.0 KiB"},
		{3 << 20, "3.0 MiB"}, {2 << 30, "2.0 GiB"},
	}
	for _, c := range cases {
		if got := human(c.n); got != c.want {
			t.Fatalf("human(%d)=%q want %q", c.n, got, c.want)
		}
	}
}

func TestSplitFlagsMore(t *testing.T) {
	flags, rest := splitFlags([]string{"push", "/tmp", "--", "-to", "/work"})
	if len(flags) != 0 || len(rest) != 4 || rest[2] != "-to" {
		t.Fatalf("-- 后的 token 应全进 rest: flags=%v rest=%v", flags, rest)
	}
	flags, rest = splitFlags([]string{"-config=/x", "list"})
	if len(flags) != 1 || flags[0] != "-config=/x" || len(rest) != 1 || rest[0] != "list" {
		t.Fatalf("= 形式 flag 不应吞值: flags=%v rest=%v", flags, rest)
	}
	flags, rest = splitFlags([]string{"-config", "/x", "push", "/tmp"})
	if len(flags) != 2 || flags[1] != "/x" || len(rest) != 2 {
		t.Fatalf("flag+值应成对: flags=%v rest=%v", flags, rest)
	}
}

// realExecServer 起一个带 token 的真实执行端 server，返回配置路径与后端名。
func realExecServer(t *testing.T) (string, string) {
	t.Helper()
	const token = "misc-test-token-0123456789"
	srv := httptest.NewServer(server.New(server.Config{
		Token: token, AllowedRoots: []string{"/tmp"},
	}).Handler())
	t.Cleanup(srv.Close)
	cfg := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(router.Config{Backends: []client.Backend{
		{Name: "agent", URL: srv.URL, Token: token, Session: true, Exec: true},
	}})
	if err := os.WriteFile(cfg, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg, "agent"
}

func TestCmdSyncPushPull(t *testing.T) {
	cfg, _ := realExecServer(t)
	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("hello-sync"), 0o600); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(t.TempDir(), "remote")
	out := captureStdout(t, func() {
		cmdSync([]string{"push", src, "-config", cfg, "-to", remote})
	})
	if !strings.Contains(out, "push 完成") {
		t.Fatalf("push 输出不对:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(remote, "sub", "a.txt")); err != nil {
		t.Fatalf("push 后远端文件应存在: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "dst")
	out = captureStdout(t, func() {
		cmdSync([]string{"pull", dst, "-config", cfg, "-from", remote})
	})
	if !strings.Contains(out, "pull 完成") {
		t.Fatalf("pull 输出不对:\n%s", out)
	}
	raw, err := os.ReadFile(filepath.Join(dst, "sub", "a.txt"))
	if err != nil || string(raw) != "hello-sync" {
		t.Fatalf("pull 后文件内容不对: %q err=%v", raw, err)
	}
}

func TestBasicAuth(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := basicAuth(next, "u", "p")

	req := httptest.NewRequest("GET", "/", nil)
	req.SetBasicAuth("u", "p")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("正确凭证应 200，得到 %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "/", nil)
	req.SetBasicAuth("u", "wrong")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("错误凭证应 401 + WWW-Authenticate，得到 %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无凭证应 401，得到 %d", rec.Code)
	}
}

func TestCmdTasks(t *testing.T) {
	tl := filepath.Join(t.TempDir(), "tasks.jsonl")
	for _, rec := range []tasklog.Record{
		{Phase: "start", Trace: "trace-a", Kind: "exec", Agent: "pi", StartedAt: 1700000000000},
		{Phase: "end", Trace: "trace-a", Kind: "exec", Agent: "pi", ExitCode: 0, StartedAt: 1700000000000, EndedAt: 1700000001000, DurMS: 1000},
		{Phase: "end", Trace: "trace-b", Kind: "exec", Agent: "claude", ExitCode: 2, Error: "boom", StartedAt: 1700000000000, EndedAt: 1700000002000, DurMS: 2000},
	} {
		if err := tasklog.Append(tl, rec); err != nil {
			t.Fatal(err)
		}
	}
	out := captureStdout(t, func() { cmdTasks([]string{"list", "-tasks", tl}) })
	if !strings.Contains(out, "trace-a") || !strings.Contains(out, "trace-b") {
		t.Fatalf("tasks list 应列出两条:\n%s", out)
	}
	out = captureStdout(t, func() { cmdTasks([]string{"list", "-tasks", tl, "-json"}) })
	if !strings.Contains(out, "trace-a") {
		t.Fatalf("tasks list -json 应含 trace-a:\n%s", out)
	}
	out = captureStdout(t, func() { cmdTasks([]string{"show", "trace-b", "-tasks", tl}) })
	if !strings.Contains(out, "trace-b") || !strings.Contains(out, "boom") {
		t.Fatalf("tasks show 应展示详情:\n%s", out)
	}
	out = captureStdout(t, func() { cmdTasks([]string{"show", "trace-a", "-tasks", tl, "-json"}) })
	if !strings.Contains(out, "trace-a") {
		t.Fatalf("tasks show -json 应含 trace-a:\n%s", out)
	}
	errOut := captureStderr(t, func() { cmdTasks([]string{"list", "-tasks", "off"}) })
	if !strings.Contains(errOut, "任务历史已关闭") {
		t.Fatalf("tasks off 应提示已关闭:\n%s", errOut)
	}
}

func TestWriteJSONAndTrimTaskText(t *testing.T) {
	var sb strings.Builder
	writeJSON(&sb, map[string]any{"a": 1})
	if !strings.Contains(sb.String(), `"a": 1`) {
		t.Fatalf("writeJSON 应输出缩进 JSON:\n%s", sb.String())
	}
	if trimTaskText("short", 40) != "short" {
		t.Fatalf("短文本不应截断")
	}
	if got := trimTaskText("  abcdefghij  ", 5); got != "abcde…" {
		t.Fatalf("长文本应截断+省略号，得到 %q", got)
	}
	if trimTaskText("", 10) != "" {
		t.Fatalf("空文本应为空")
	}
}

func TestDefaultMCPRelaySecretPath(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "mcp-relay.secret")
	t.Setenv("BRIDGE_MCP_SECRET_FILE", secret)
	if got := defaultMCPRelaySecretPath(); got != secret {
		t.Fatalf("环境变量优先，得到 %q", got)
	}
	t.Setenv("BRIDGE_MCP_SECRET_FILE", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := defaultMCPRelaySecretPath(); got != filepath.Join(home, ".local", "state", "bridge", "mcp-relay.secret") {
		t.Fatalf("默认路径不对: %q", got)
	}
}

func TestLoadOrCreateMCPSecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "mcp-relay.secret")
	secret, err := loadOrCreateMCPSecret(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) != 64 {
		t.Fatalf("生成的密钥应为 64 hex 字符，得到 %d", len(secret))
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("密钥文件应为 0600: %v %v", st, err)
	}
	secret2, err := loadOrCreateMCPSecret(path)
	if err != nil || string(secret2) != string(secret) {
		t.Fatalf("再次读取应返回同一密钥: %v", err)
	}
	short := filepath.Join(dir, "short.secret")
	if err := os.WriteFile(short, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateMCPSecret(short); err == nil {
		t.Fatalf("过短的密钥应报错")
	}
}

func TestCmdQueue(t *testing.T) {
	qpath := filepath.Join(t.TempDir(), "queue.json")
	store := taskqueue.Open(qpath)
	if _, err := store.Enqueue(taskqueue.Ticket{ID: "t1", EstMB: 200, Want: "agent", Agent: "pi", Priority: 3}); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() { cmdQueue([]string{"list", "-queue", qpath}) })
	if !strings.Contains(out, "t1") || !strings.Contains(out, "agent") {
		t.Fatalf("queue list 应列出票据:\n%s", out)
	}
	out = captureStdout(t, func() { cmdQueue([]string{"list", "-queue", qpath, "-json"}) })
	if !strings.Contains(out, `"total": 1`) || !strings.Contains(out, "t1") {
		t.Fatalf("queue list -json 不对:\n%s", out)
	}
	empty := filepath.Join(t.TempDir(), "empty.json")
	out = captureStdout(t, func() { cmdQueue([]string{"list", "-queue", empty}) })
	if !strings.Contains(out, "No Data") {
		t.Fatalf("未初始化的队列应提示 No Data:\n%s", out)
	}
	if err := taskqueue.Open(empty).Leave("unused"); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { cmdQueue([]string{"list", "-queue", empty}) })
	if !strings.Contains(out, "暂无等待任务") {
		t.Fatalf("空队列应提示暂无等待:\n%s", out)
	}
}

func TestUsage(t *testing.T) {
	out := captureStderr(t, func() { usage() })
	if !strings.Contains(out, "bridge") || !strings.Contains(out, "用法:") || !strings.Contains(out, "bridge exec") {
		t.Fatalf("usage 输出不对:\n%s", out)
	}
}

func TestIsClaudeAuthStatus(t *testing.T) {
	if !isClaudeAuthStatus([]string{"auth", "status"}) {
		t.Fatalf("auth status 应为 true")
	}
	for _, args := range [][]string{nil, {"auth"}, {"auth", "x"}, {"version"}} {
		if isClaudeAuthStatus(args) {
			t.Fatalf("isClaudeAuthStatus(%v) 应为 false", args)
		}
	}
}
