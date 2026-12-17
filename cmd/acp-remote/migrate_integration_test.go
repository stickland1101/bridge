package main

// 跨租约迁移的本地集成测试（ROOTFIX-L3）。
//
// 两个真执行端（internal/server）+ 两个假 adapter，全程走真实链路：
//   runTargets -> sessionclient -> ws -> 执行端 -> adapter(stdin/stdout)
//
// 剧本：
//   1. 会话建立在 lease-a 上，prompt#1 拿到 from-A 的输出（turn_end 触发同步）；
//   2. lease-a 的 runtime 被回收（server 直接销毁会话 + 关监听 = 1006，
//      重拨也连不上）；
//   3. acp-remote 不退出：把控制面的会话文件推到 lease-b，initialize +
//      session/load 重建同一条 ACP 会话，codeg 侧 sessionId/trace 不变；
//   4. prompt#2 落到 lease-b，输出继续（from-B），且 session/load 的回放
//      内容不会重复推给 codeg。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/sessionfile"
	"github.com/stickland1101/bridge/internal/sessionlog"
)

// streamSink 是线程安全的输出收集器（可按子串等待）。
type streamSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *streamSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *streamSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// waitFor 等到输出里出现 substr（或超时）。
func (s *streamSink) waitFor(t *testing.T, substr string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(s.String(), substr) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// logRecorder 收集 logf，并按子串等待（迁移进度信号）。
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (l *logRecorder) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.lines) >= 2000 { // 防重试类的日志无限膨胀
		return
	}
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logRecorder) has(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

func (l *logRecorder) waitFor(t *testing.T, substr string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if l.has(substr) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// snapshot 返回按时间顺序排列的日志副本，供「gap 之前不得报成功」这类断言使用。
func (l *logRecorder) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// adapterScript 写一个假 adapter：按 ACP 报文回应 initialize / session/new /
// session/load / session/prompt。
//
// 输出的标记取 $HOME 的 basename（执行端把 ChildHome 当子进程 HOME），
// 所以同一个 adapter 在两条租约上会分别打出 from-home-lease-a /
// from-home-lease-b——正好用来断言「迁移后是新租约在继续产出」。
func adapterScript(t *testing.T, dir string) string {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
tag=$(basename "$HOME")
reply() {
  line="$1"; res="$2"
  id=$(printf '%%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then
    printf '{"jsonrpc":"2.0","id":"%%s","result":%%s}\n' "$id" "$res"
    return
  fi
  id=$(printf '%%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%%s,"result":%%s}\n' "$id" "$res"
}
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      reply "$line" '{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}' ;;
    *'"session/new"'*)
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
      reply "$line" '{"sessionId":"sid-int"}' ;;
    *'"session/load"'*)
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"REPLAYED-HISTORY"}}}}'
      reply "$line" '{}' ;;
    *'"session/prompt"'*)
      echo "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"from-$tag\"}}}}"
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
      reply "$line" '{"stopReason":"end_turn"}' ;;
  esac
done
`)
	path := filepath.Join(dir, "adapter.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type fakeLease struct {
	name    string
	srv     *server.Server
	ts      *httptest.Server
	backend client.Backend
	target  preflight.Target
	home    string
}

// readyCheckout 把远端工作目录初始化成带 origin 的可用 checkout。
// 放置前 checkout 就绪门（2026-12-16 P0）会先探测 .git/HEAD/origin 可达性；
// 迁移/绑定集成测试的远端原本只是个空目录，不满足门。
func readyCheckout(t *testing.T, remote string) {
	t.Helper()
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
		}
	}
	git(remote, "init", "-q")
	git(remote, "config", "user.email", "test@example.test")
	git(remote, "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(remote, "README.checkout.md"), []byte("checkout\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(remote, "add", ".")
	git(remote, "commit", "-qm", "checkout")
	origin := remote + "-origin.git"
	git(filepath.Dir(remote), "init", "--bare", "-q", origin)
	git(remote, "remote", "add", "origin", origin)
	git(remote, "push", "-q", "origin", "HEAD")
}

func newFakeLease(t *testing.T, name, root string) *fakeLease {
	t.Helper()
	home := filepath.Join(root, "home-"+name)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := server.Config{
		// /tmp 也是允许的：ensureRemoteDir / env 文件苦作都跑在 /tmp。
		Name: name, Token: "tok", AllowedRoots: []string{root, "/tmp"},
		MaxJobs: 4, MaxSessions: 4, AllowSession: true,
		SessionDetachGrace: 30 * time.Second,
		// 测试里不要孤儿扫描噪音。
		OrphanScanInterval: -1,
		ChildHome:          home,
	}
	srv := server.New(cfg)
	ts := httptest.NewServer(srv.Handler())
	l := &fakeLease{name: name, srv: srv, ts: ts, home: home}
	l.backend = client.Backend{Name: name, URL: ts.URL, Token: "tok"}
	l.target = preflight.Target{
		Backend: l.backend,
		Lease:   sched.ColabLease{Backend: name},
		Reason:  name + " ok",
	}
	t.Cleanup(func() {
		srv.Close()
		ts.CloseClientConnections()
		ts.Close()
	})
	return l
}

// kill 模拟 runtime 被回收：销毁会话（连接 1006 关闭）+ 关掉监听（重拨失败）。
func (l *fakeLease) kill() {
	l.srv.Close()
	l.ts.CloseClientConnections()
	l.ts.Close()
}

func TestMigrationIntegrationDualLeases(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "50ms")
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := t.TempDir()
	leaseA := newFakeLease(t, "lease-a", root)
	leaseB := newFakeLease(t, "lease-b", root)

	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := adapterScript(t, root)

	tasksPath := filepath.Join(root, "tasks.jsonl")
	cfg := &acpConfig{
		trace: "t-migrate", tasksPath: tasksPath, agent: "pi",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none", verbose: false}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf

	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	// 迁移准入：测试里直接给 lease-b（线上走 preflight）。
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{leaseB.target}
	}

	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = r.runTargets([]preflight.Target{leaseA.target}, "")
	}()

	write := func(line string) {
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("写 stdin 失败: %v", err)
		}
	}

	// —— 1. 在 lease-a 上建会话 ——
	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	write(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"` + remote + `","mcpServers":[]}}`)
	if !out.waitFor(t, `"sessionId":"sid-int"`, 30*time.Second) {
		t.Fatalf("session/new 没有应答: %s", out.String())
	}

	// 控制面会话文件（真实链路里由 20s/turn_end 同步产出；这里预置，
	// 让迁移能把「这条会话的 transcript」推到新租约）。
	sid := "sid-int"
	syncer := r.currentSyncer()
	if syncer == nil {
		t.Fatal("没有同步器")
	}
	seed := filepath.Join(local, fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), sid))
	content := "{\"type\":\"session\",\"id\":\"" + sid + "\",\"cwd\":\"" + remote + "\",\"timestamp\":\"2026-12-02T00:00:00Z\"}\n" +
		"{\"type\":\"message\",\"id\":\"m1\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n"
	if err := os.WriteFile(seed, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer.mu.Lock()
	syncer.localPath = seed
	syncer.puller.LocalPath = seed
	syncer.mu.Unlock()

	write(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"one"}]}}`)
	if !out.waitFor(t, "from-home-lease-a", 30*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", out.String())
	}
	// 首个 prompt 带来 sessionId，从这里开始持续同步。
	if !lg.waitFor(t, "SESSION-SYNC-START", 10*time.Second) {
		t.Fatalf("首个 prompt 后应启动持续同步: %v", lg.lines)
	}

	// —— 2. runtime 被回收 ——
	leaseA.kill()

	if !lg.waitFor(t, "MIGRATE-START", 20*time.Second) {
		t.Fatalf("传输死亡后应进入迁移: %v", lg.lines)
	}
	if !lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("应在 lease-b 上 session/load 重建会话: %v", lg.lines)
	}
	if !lg.waitFor(t, "MIGRATE-SESSION-PUSH", 10*time.Second) {
		t.Fatalf("应先推会话文件: %v", lg.lines)
	}
	// 新契约：真实迁移必须走投递回执确认，不能只凭 session/load 回包或转录行数。
	if !lg.waitFor(t, "MIGRATE-DELIVERY-OK", 20*time.Second) {
		t.Fatalf("迁移应记录已确认投递的进度点: %v", lg.lines)
	}

	// 会话文件必须落在 lease-b 的 sessions 根下。
	pushed, err := findPushed(t, leaseB.home, sid)
	if err != nil {
		t.Fatalf("lease-b 上没有会话文件: %v", err)
	}
	if !strings.Contains(pushed, sid) {
		t.Fatalf("会话文件名不含 sid: %s", pushed)
	}

	// —— 3. 迁移后继续 ——
	write(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"two"}]}}`)
	if !out.waitFor(t, "from-home-lease-b", 20*time.Second) {
		t.Fatalf("迁移后应由 lease-b 继续输出: %s", out.String())
	}
	// 输出连续：迁移前的 lease-a 输出仍在同一条流里。
	if !strings.Contains(out.String(), "from-home-lease-a") {
		t.Fatalf("输出里丢了迁移前的内容: %s", out.String())
	}
	if out.waitFor(t, "REPLAYED-HISTORY", 300*time.Millisecond) {
		t.Fatalf("session/load 的历史回放不应推给 codeg: %s", out.String())
	}

	// —— 4. 收尾 ——
	// 关掉迁移开关再让 lease-b 死掉：此时应回到老语义（fatal），
	// runTargets 才能返回（否则会继续按 10 分钟预算找租约）。
	if err := os.Setenv("BRIDGE_SESSION_MIGRATE", "0"); err != nil {
		t.Fatal(err)
	}
	leaseB.srv.Close()
	leaseB.ts.CloseClientConnections()
	select {
	case <-done:
	case <-time.After(40 * time.Second):
		t.Fatalf("runTargets 没有结束: %v", lg.lines)
	}
	_ = code
	_ = fatal

	// 迁移事件必须进 sessionlog（可见性）。
	raw, err := os.ReadFile(filepath.Join(home, ".local", "state", "bridge", "sessions.jsonl"))
	if err == nil && !strings.Contains(string(raw), sessionlog.KindMigrate) {
		t.Fatalf("sessionlog 里没有迁移事件: %s", raw)
	}
}

// findPushed 在 lease 的 pi sessions 根下找 sid 对应的会话文件。
func findPushed(t *testing.T, home, sid string) (string, error) {
	t.Helper()
	root := filepath.Join(home, ".pi", "agent", "sessions")
	var found string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			if strings.Contains(filepath.Base(path), sid) && found == "" {
				found = path
			}
			return nil
		})
		if found != "" {
			return found, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", fmt.Errorf("在 %s 下没找到 %s", root, sid)
}

// 确保 sessionfile 的远端根推断在本测试里不会污染真实 HOME。
func TestRemoteSessionsRootFromHealth(t *testing.T) {
	root := t.TempDir()
	lease := newFakeLease(t, "lease-h", root)
	c := client.New(lease.backend)
	got := remoteSessionsRoot(t.Context(), c)
	want := filepath.Join(lease.home, ".pi", "agent", "sessions")
	if got != want {
		t.Fatalf("remoteSessionsRoot = %q, want %q", got, want)
	}
	if sessionfile.RemoteSessionsRoot() == "" {
		t.Fatal("RemoteSessionsRoot 兜底不应为空")
	}
	_ = strings.TrimSpace("")
	_ = json.Marshal
}

// —— ROOTFIX-L3FIX3：迁移后继续 + 首回合死亡兜底 ————————————

// resumingAdapterScript 模拟 conv 1819：首个 prompt 只回一段文本，不返回
// prompt 响应（旧租约随后死亡）；对迁移后注入的 continue prompt 才返回
// 正常 turn_end。
func resumingAdapterScript(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/bin/sh
tag=$(basename "$HOME")
reply() {
  line="$1"; res="$2"
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then
    printf '{"jsonrpc":"2.0","id":"%s","result":%s}\n' "$id" "$res"
    return
  fi
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$res"
}
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*) reply "$line" '{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}' ;;
    *'"session/new"'*) reply "$line" '{"sessionId":"sid-resume"}' ;;
    *'"session/load"'*)
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"REPLAYED-HISTORY"}}}}'
      reply "$line" '{}' ;;
    *'"session/prompt"'*)
      echo "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"from-$tag\"}}}}"
      case "$line" in
        *bridge-turn-retry*)
          echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"RESUMED-AFTER-MIGRATION"}}}}'
          echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
          reply "$line" '{"stopReason":"end_turn"}' ;;
      esac ;;
  esac
done
`
	path := filepath.Join(dir, "resuming-adapter.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// flakyLoadAdapterScript 第一次 session/load 故意不回包（模拟 colab-d 19005
// i/o timeout），同一租约上的第二次接管才成功。
func flakyLoadAdapterScript(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/bin/sh
reply() {
  line="$1"; res="$2"
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then
    printf '{"jsonrpc":"2.0","id":"%s","result":%s}\n' "$id" "$res"
    return
  fi
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$res"
}
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*) reply "$line" '{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}' ;;
    *'"session/new"'*) reply "$line" '{"sessionId":"sid-flaky"}' ;;
    *'"session/load"'*)
      n=0
      [ -f "$HOME/loadcount" ] && n=$(cat "$HOME/loadcount")
      n=$((n+1)); echo "$n" > "$HOME/loadcount"
      if [ "$n" -eq 1 ]; then
        sleep 5
      else
        reply "$line" '{}'
      fi ;;
  esac
done
`
	path := filepath.Join(dir, "flaky-adapter.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// migrationFixture 复用两条假租约 + runner 的搭建。
type migrationFixture struct {
	r      *acpRunner
	out    *streamSink
	lg     *logRecorder
	inW    *io.PipeWriter
	done   chan struct{}
	leaseA *fakeLease
	leaseB *fakeLease
	root   string
	local  string
	remote string
}

func newMigrationFixture(t *testing.T, adapter string) *migrationFixture {
	t.Helper()
	return newMigrationFixtureWithTargets(t, adapter, func(b *fakeLease) []preflight.Target {
		return []preflight.Target{b.target}
	})
}

func newMigrationFixtureWithTargets(t *testing.T, adapter string, targets func(*fakeLease) []preflight.Target) *migrationFixture {
	t.Helper()
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "50ms")
	home := t.TempDir()
	t.Setenv("HOME", home)
	// 测试进程可能继承 pi 自己的 PI_CODING_AGENT_SESSION_DIR（默认
	// /tmp/.pi/agent/sessions）；隔离它，避免不同测试的 sid 互相命中。
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	root := t.TempDir()
	leaseA := newFakeLease(t, "lease-a", root)
	leaseB := newFakeLease(t, "lease-b", root)
	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &acpConfig{
		trace: "t-l3fix3", tasksPath: filepath.Join(root, "tasks.jsonl"), agent: "pi",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none", verbose: false}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	candidates := targets(leaseB)
	r.admitFn = func(preflight.Options) []preflight.Target { return candidates }
	fx := &migrationFixture{r: r, out: out, lg: lg, inW: inW, done: make(chan struct{}), leaseA: leaseA, leaseB: leaseB, root: root, local: local, remote: remote}
	go func() {
		defer close(fx.done)
		_, _ = r.runTargets([]preflight.Target{leaseA.target}, "")
	}()
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+remote+`","mcpServers":[]}}`)
	if !out.waitFor(t, `"sessionId"`, 30*time.Second) {
		t.Fatalf("session/new 没有应答: %s", out.String())
	}
	return fx
}

func (fx *migrationFixture) write(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(fx.inW, line+"\n"); err != nil {
		t.Fatalf("写 stdin 失败: %v", err)
	}
}

// alignSeedHeaderID rewrites the first session header's id to the id the
// runner is actually serving. Delivery proof refuses an uploaded transcript
// whose header names another session; seed callers only care about turn state.
func alignSeedHeaderID(content, sid string) string {
	line, rest, ok := strings.Cut(content, "\n")
	if !ok || sid == "" {
		return content
	}
	var hdr map[string]any
	if json.Unmarshal([]byte(line), &hdr) != nil || hdr["type"] != "session" {
		return content
	}
	hdr["id"] = sid
	raw, err := json.Marshal(hdr)
	if err != nil {
		return content
	}
	return string(raw) + "\n" + rest
}

func (fx *migrationFixture) seed(t *testing.T, content string) {
	t.Helper()
	s := fx.r.currentSyncer()
	if s == nil {
		t.Fatal("没有同步器")
	}
	// The transcript header must name the session the runner is serving:
	// delivery proof binds the uploaded snapshot to (lease, sid) and refuses
	// a file whose header id differs. Seed callers only care about the tail
	// (turn state), so align the header with the adapter's real session id.
	content = alignSeedHeaderID(content, s.sid)
	if err := sessionfile.WriteLocal(s.localPath, []byte(content)); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.puller = &sessionfile.Puller{LocalPath: s.localPath, LocalCwd: fx.r.cfg.localCwd, MaxBytes: 32 << 20}
	s.mu.Unlock()
}

func (fx *migrationFixture) finish(t *testing.T) {
	t.Helper()
	_ = os.Setenv("BRIDGE_SESSION_MIGRATE", "0")
	fx.leaseB.kill()
	select {
	case <-fx.done:
	case <-time.After(30 * time.Second):
		t.Fatalf("runTargets 没有结束: %v", fx.lg.lines)
	}
}

func TestMigrationResumesAbortedTailWithTurnEnd(t *testing.T) {
	adapter := resumingAdapterScript(t, t.TempDir())
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-resume"
	fx.seed(t, `{"type":"session","id":"`+sid+`","cwd":"`+fx.remote+`"}`+"\n"+
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"PROMPT-ONE"}]}}`+"\n"+
		`{"type":"message","message":{"role":"assistant","stopReason":"aborted","content":[],"errorMessage":"This operation was aborted"}}`+"\n")
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-RESUME-INJECT", 40*time.Second) {
		t.Fatalf("aborted tail 迁移后应补 continue: %v", fx.lg.lines)
	}
	if !fx.out.waitFor(t, "RESUMED-AFTER-MIGRATION", 20*time.Second) {
		t.Fatalf("continue prompt 没有让 turn 继续: %s", fx.out.String())
	}
	if !fx.out.waitFor(t, `"id":3`, 20*time.Second) {
		t.Fatalf("迁移 continue 的响应应改回原 prompt id 3: %s", fx.out.String())
	}
	if !strings.Contains(fx.out.String(), `"stopReason":"end_turn"`) {
		t.Fatalf("codeg 应收到正常 turn_end: %s", fx.out.String())
	}
	if fx.out.waitFor(t, "REPLAYED-HISTORY", 200*time.Millisecond) {
		t.Fatalf("session/load 回放不应转发: %s", fx.out.String())
	}
}

func TestMigrationDoesNotReplayCompletedTurn(t *testing.T) {
	adapter := adapterScript(t, t.TempDir())
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-int"
	fx.seed(t, `{"type":"session","id":"`+sid+`","cwd":"`+fx.remote+`"}`+"\n"+
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"PROMPT-ONE"}]}}`+"\n"+
		`{"type":"message","message":{"role":"assistant","stopReason":"end_turn","content":[{"type":"text","text":"done"}]}}`+"\n")
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	// 让 prompt 响应/turn_end 落到 codeg 侧：等帧到达（有界条件等待，
	// 不用固定 sleep 同步——高负载下 200ms 未必够，未落地的 turn 会被
	// 误判 aborted tail 而注入 resume，本用例即以此 flake）。
	if !fx.out.waitFor(t, `"stopReason":"end_turn"`, 20*time.Second) {
		t.Fatalf("prompt 应先以 end_turn 完成再杀 lease-a: %s", fx.out.String())
	}
	if !fx.out.waitFor(t, `"id":3`, 20*time.Second) {
		t.Fatalf("prompt 响应(id=3)应先落到 codeg 侧: %s", fx.out.String())
	}
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("应在 lease-b 上重建: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-RESUME-SKIP", 10*time.Second) {
		t.Fatalf("正常完成的 turn 应跳过重放: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-RESUME-INJECT") {
		t.Fatalf("正常完成的 turn 不应注入 continue: %v", fx.lg.lines)
	}
	fx.write(t, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"two"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-b", 20*time.Second) {
		t.Fatalf("迁移后新 prompt 应由 lease-b 执行: %s", fx.out.String())
	}
}

// Set BRIDGE_TEST_MIGRATION_UPTIME=11m to exercise the real 10+ minute fault injection.
func TestMigrationGetsFreshBudgetAfterSecondLeaseDies(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "3s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_LEASES", "1")
	uptime := 4 * time.Second
	if value := os.Getenv("BRIDGE_TEST_MIGRATION_UPTIME"); value != "" {
		var err error
		uptime, err = time.ParseDuration(value)
		if err != nil || uptime <= 10*time.Minute {
			t.Fatalf("BRIDGE_TEST_MIGRATION_UPTIME must exceed 10m: %q", value)
		}
	}
	var leaseC *fakeLease
	fx := newMigrationFixtureWithTargets(t, adapterScript(t, t.TempDir()), func(b *fakeLease) []preflight.Target {
		leaseC = newFakeLease(t, "lease-c", filepath.Dir(b.home))
		return []preflight.Target{b.target, leaseC.target}
	})
	t.Cleanup(func() { _ = fx.inW.Close() })
	sid := "sid-int"
	fx.seed(t, `{"type":"session","id":"`+sid+`","cwd":"`+fx.remote+`"}`+"\n"+
		`{"type":"message","message":{"role":"assistant","stopReason":"end_turn","content":[{"type":"text","text":"done"}]}}`+"\n")
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 10*time.Second) {
		t.Fatal("lease-b did not load the session")
	}
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"on B"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-b", 10*time.Second) {
		t.Fatal("lease-b did not execute the prompt")
	}
	time.Sleep(uptime)
	fx.leaseB.kill()
	if !fx.lg.waitFor(t, "MIGRATE-START trace=t-l3fix3 from=lease-b", 10*time.Second) {
		t.Fatal("lease-b failure did not start a new migration round")
	}
	if !fx.lg.waitFor(t, "SESSION-TAKEOVER-OK backend=lease-c", 10*time.Second) {
		t.Fatal("lease-c did not finish takeover")
	}
	fx.write(t, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"on C"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-c", 10*time.Second) {
		t.Fatalf("lease-c did not execute the prompt: %s", fx.out.String())
	}
	_ = fx.inW.Close()
	select {
	case <-fx.done:
	case <-time.After(10 * time.Second):
		t.Fatal("runner did not exit after stdin closed")
	}
}

func TestMigrationFirstTurnDeathPushesBootstrap(t *testing.T) {
	adapter := adapterScript(t, t.TempDir())
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	// session/new 后没有任何 turn_end/prompt，直接死亡（conv 1816）。
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("首回合死亡也应能迁移: %v", fx.lg.lines)
	}
	for _, l := range fx.lg.lines {
		if strings.Contains(l, "MIGRATE-SESSION-PUSH-ERR") || strings.Contains(l, "控制面没有可用的会话文件") || strings.Contains(l, "MIGRATE-EXHAUSTED") {
			t.Fatalf("首回合死亡不应因无会话文件失败: %s", l)
		}
	}
	if !fx.lg.has("MIGRATE-SESSION-PUSH") {
		t.Fatalf("应推送 bootstrap 会话文件: %v", fx.lg.lines)
	}
}

func TestMigrationNoFileDegradesAndReplays(t *testing.T) {
	adapter := resumingAdapterScript(t, t.TempDir())
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-resume"
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	s := fx.r.currentSyncer()
	if s == nil {
		t.Fatal("没有同步器")
	}
	if err := os.Remove(s.localPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-DEGRADED", 40*time.Second) {
		t.Fatalf("无文件时应降级而不是 budget_exhausted: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-RESUME-INJECT", 20*time.Second) {
		t.Fatalf("降级后应重放/继续原 prompt: %v", fx.lg.lines)
	}
	if !fx.out.waitFor(t, "RESUMED-AFTER-MIGRATION", 20*time.Second) {
		t.Fatalf("降级后 turn 应继续: %s", fx.out.String())
	}
	if fx.lg.has("MIGRATE-EXHAUSTED") {
		t.Fatalf("无文件不应直接预算耗尽: %v", fx.lg.lines)
	}
}

func TestMigrationRetriesSessionLoadTimeout(t *testing.T) {
	t.Setenv("BRIDGE_MIGRATE_LOAD_TIMEOUT", "400ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_ATTEMPTS", "2")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "100ms")
	adapter := flakyLoadAdapterScript(t, t.TempDir())
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-RETRY", 30*time.Second) {
		t.Fatalf("session/load 超时应在同一租约重试: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 30*time.Second) {
		t.Fatalf("重试后应接管成功: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-EXHAUSTED") {
		t.Fatalf("一次 load 超时不应直接耗尽预算: %v", fx.lg.lines)
	}
}

// —— GUGU-READ-CURSOR-DONE：已投递证据 / 禁止跳读 ———————————————

// growingTranscriptAdapterScript 在第一次 session/load 时把一行新转录写进
// 控制面会话文件（环境里模拟「源端又涨了，但目标租约收到的还是旧推送」），
// 然后照样回 load 成功的 result。旧实现会把它当成 resumed；新契约必须拒绝
// 这条回执，重推补 gap 后才推进。
func growingTranscriptAdapterScript(t *testing.T, dir, pointer string) string {
	t.Helper()
	script := `#!/bin/sh
tag=$(basename "$HOME")
reply() {
  line="$1"; res="$2"
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then
    printf '{"jsonrpc":"2.0","id":"%s","result":%s}\n' "$id" "$res"
    return
  fi
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$res"
}
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      reply "$line" '{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}' ;;
    *'"session/new"'*)
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
      reply "$line" '{"sessionId":"sid-resume"}' ;;
    *'"session/load"'*)
      if [ -f '` + pointer + `' ] && [ ! -f "$HOME/grown-once" ]; then
        : > "$HOME/grown-once"
        target=$(cat '` + pointer + `' 2>/dev/null)
        if [ -n "$target" ]; then
          printf '{"type":"message","message":{"role":"user","content":[{"type":"text","text":"GROWN-AFTER-PUSH"}]}}\n' >> "$target"
        fi
      fi
      reply "$line" '{}' ;;
    *'"session/prompt"'*)
      echo "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"from-$tag\"}}}}"
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
      reply "$line" '{"stopReason":"end_turn"}' ;;
  esac
done
`
	path := filepath.Join(dir, "growing-adapter.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMigrationRejectsGrownTranscriptUntilGapIsRepushed(t *testing.T) {
	pointer := filepath.Join(t.TempDir(), "grow-pointer")
	adapter := growingTranscriptAdapterScript(t, t.TempDir(), pointer)
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-resume"
	fx.seed(t, `{"type":"session","id":"`+sid+`","cwd":"`+fx.remote+`"}`+"\n"+
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"PROMPT-ONE"}]}}`+"\n")

	// 告诉 adapter 往控制面会话副本追加新行；文件在 seed 后才知道。
	s := fx.r.currentSyncer()
	if s == nil {
		t.Fatal("没有同步器")
	}
	s.mu.Lock()
	local := s.localPath
	s.mu.Unlock()
	if err := os.WriteFile(pointer, []byte(local), 0o600); err != nil {
		t.Fatal(err)
	}

	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"one"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	fx.leaseA.kill()

	// 目标端虽然回了 load 成功，但源端转录在推送后继续涨了：必须判 gap。
	if !fx.lg.waitFor(t, "MIGRATE-CURSOR-GAP", 40*time.Second) {
		t.Fatalf("转录涨了但目标没收到，必须报投递 gap: %v", fx.lg.snapshot())
	}
	for _, line := range fx.lg.snapshot() {
		if strings.Contains(line, "MIGRATE-CURSOR-GAP") {
			break
		}
		if strings.Contains(line, "MIGRATE-OK") || strings.Contains(line, "MIGRATE-DELIVERY-OK") {
			t.Fatalf("gap 被判成成功（日志顺序错误）: %v", fx.lg.snapshot())
		}
	}
	if !fx.lg.waitFor(t, "MIGRATE-CURSOR-REPUSH", 20*time.Second) {
		t.Fatalf("gap 应先重推补上，而不是直接推进: %v", fx.lg.snapshot())
	}
	if !fx.lg.waitFor(t, "MIGRATE-DELIVERY-OK", 20*time.Second) {
		t.Fatalf("补 gap 后才应有已投递进度点: %v", fx.lg.snapshot())
	}
	// gap 补好后才把新 prompt 交给 lease-b：真实续跑必须在新租约上出字。
	fx.write(t, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"after-gap"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-b", 20*time.Second) {
		t.Fatalf("补 gap 后 lease-b 没有继续输出: %s", fx.out.String())
	}
	if !fx.lg.waitFor(t, "SESSION-TAKEOVER-OK backend=lease-b", 20*time.Second) {
		t.Fatalf("补 gap 后迁移应成功: %v", fx.lg.snapshot())
	}

	// 目标租约上最终必须真的收到那一行，才算推进。
	pushed, err := findPushed(t, fx.leaseB.home, sid)
	if err != nil {
		t.Fatalf("lease-b 上没有会话文件: %v", err)
	}
	data, err := os.ReadFile(pushed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "GROWN-AFTER-PUSH") {
		t.Fatalf("补 gap 后目标端仍缺新增行: %s", data)
	}
}
