package sessionclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stickland1101/bridge/internal/procutil"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/server"
)

const token = "0123456789abcdef0123456789abcdef"

// chaosProxy 是夹在客户端与执行端之间的 TCP 转发器，可以随时掐断全部连接、
// 或在一段时间内拒绝新连接——用来模拟隧道抖动与 relay 重启。
type chaosProxy struct {
	ln     net.Listener
	target string

	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	blocked bool
	accepts int
	cuts    int
}

func (p *chaosProxy) stats() (accepts, cuts int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepts, p.cuts
}

func newChaosProxy(t *testing.T, target string) *chaosProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &chaosProxy{ln: ln, target: target, conns: map[net.Conn]struct{}{}}
	go p.loop()
	t.Cleanup(func() { ln.Close(); p.cut() })
	return p
}

func (p *chaosProxy) url() string { return "http://" + p.ln.Addr().String() }

func (p *chaosProxy) loop() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		blocked := p.blocked
		p.accepts++
		p.mu.Unlock()
		if blocked {
			c.Close()
			continue
		}
		up, err := net.Dial("tcp", p.target)
		if err != nil {
			c.Close()
			continue
		}
		p.mu.Lock()
		p.conns[c], p.conns[up] = struct{}{}, struct{}{}
		p.mu.Unlock()
		go func() { io.Copy(up, c); up.Close(); c.Close() }()
		go func() { io.Copy(c, up); up.Close(); c.Close() }()
	}
}

// cut 掐断当前所有连接（RST 语义：两端都立刻看到错误）。
func (p *chaosProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cuts++
	for c := range p.conns {
		if tc, ok := c.(*net.TCPConn); ok {
			tc.SetLinger(0)
		}
		c.Close()
		delete(p.conns, c)
	}
}

func (p *chaosProxy) block(b bool) {
	p.mu.Lock()
	p.blocked = b
	p.mu.Unlock()
}

type harness struct {
	t     *testing.T
	root  string
	proxy *chaosProxy
	srv   *server.Server
	cl    *client.Client
}

func newHarness(t *testing.T, cfg server.Config) *harness {
	t.Helper()
	root := t.TempDir()
	cfg.Token, cfg.Name = token, "t"
	cfg.AllowSession = true
	cfg.AllowedRoots = []string{root}
	cfg.MaxJobs, cfg.MaxSessions = 4, 4
	srv := server.New(cfg)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { srv.Close(); ts.Close() })
	proxy := newChaosProxy(t, strings.TrimPrefix(ts.URL, "http://"))
	return &harness{t: t, root: root, proxy: proxy, srv: srv,
		cl: client.New(client.Backend{Name: "t", URL: proxy.url(), Token: token})}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
func (s *syncBuf) Len() int       { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Len() }

type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(f string, a ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(f, a...))
	l.mu.Unlock()
}
func (l *logSink) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}
func (l *logSink) dump() string { l.mu.Lock(); defer l.mu.Unlock(); return strings.Join(l.lines, "\n") }

func (h *harness) config(resume bool, argv []string, in *Input, out *syncBuf, lg *logSink) Config {
	return Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			if resume {
				return h.cl.SessionResumable(ctx, h.root, argv)
			}
			return h.cl.Session(ctx, h.root, argv)
		},
		Resume: resume, Input: in, Stdout: out, Stderr: out, Logf: lg.logf,
		// 测试里退避压到毫秒级，所以把次数预算放大，等效于线上"几分钟内持续重试"。
		BaseDelay: 5 * time.Millisecond, MaxDelay: 40 * time.Millisecond, MaxAttempts: 1000,
		PingEvery: 200 * time.Millisecond,
	}
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("超时未满足：%s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 核心回测（P1 透明）：链路被反复掐断期间持续双向传输，
// 最终下游看到的字节流必须与输入逐字节一致——不丢、不重、不乱序。
func TestPumpSurvivesRepeatedDisconnects(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(8 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	var out syncBuf
	var lg logSink

	var want bytes.Buffer
	const lines = 12000
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&want, "line-%06d %s\n", i, strings.Repeat("p", i%97))
	}
	fed := make(chan struct{})
	go func() {
		data := want.Bytes()
		for len(data) > 0 {
			n := 1000
			if n > len(data) {
				n = len(data)
			}
			pw.Write(data[:n])
			data = data[n:]
			time.Sleep(time.Millisecond)
		}
		pw.Close()
		close(fed) // 输入已发完：之后远端退出/送 exit 帧的窗口不再掐线
	}()
	stopCuts := make(chan struct{})
	// 只在会话已经建立、且还在双向传输时掐线。
	//
	// 之前从 Run 之前就开始按 60ms 掐，会随机打中两个不属于本用例
	// 断言的窗口：首帧握手还没完成（FirstAttempts 用尽就会按设计让位），
	// 以及 stdin EOF 后远端已经退出、exit 帧刚写进 socket 就被 RST 打掉
	// （服务端标记 delivered 并移除会话，客户端只看到 unknown_session）。
	// 本用例断言的是“稳定传输期间反复断链不丢字节”，所以从首次 Welcome
	// 之后开始掐、输入发完即停止，不删断言、不靠 sleep 规避。
	welcomed := make(chan struct{})
	var welcomeOnce sync.Once
	go func() {
		<-welcomed
		t := time.NewTicker(60 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stopCuts:
				return
			case <-fed:
				return
			case <-t.C:
				h.proxy.cut()
			}
		}
	}()

	cfg := h.config(true, []string{"cat"}, in, &out, &lg)
	cfg.OnWelcome = func(proto.Welcome) { welcomeOnce.Do(func() { close(welcomed) }) }
	res := Run(context.Background(), cfg)
	close(stopCuts)
	_, cuts := h.proxy.stats()
	if !res.Exited || res.Code != 0 {
		t.Fatalf("应正常退出：%+v\n%s", res, lg.dump())
	}
	if cuts < 3 || lg.count("SESSION-RESUMED") < 3 {
		t.Fatalf("测试没有真正经历重连：cuts=%d resumed=%d", cuts, lg.count("SESSION-RESUMED"))
	}
	if got := out.String(); got != want.String() {
		t.Fatalf("字节流不一致：got %d bytes want %d bytes（首个差异在 %d）；重连 %d 次",
			len(got), want.Len(), firstDiff(got, want.String()), lg.count("SESSION-RESUMED"))
	}
	t.Logf("掐线 %d 次、成功续传 %d 次，%d 字节往返无差异", cuts, lg.count("SESSION-RESUMED"), want.Len())
}

func firstDiff(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

// 断线期间远端产生的输出，重连后必须补齐。
func TestPumpCatchesUpOutputProducedWhileOffline(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	defer pw.Close()
	var out syncBuf
	var lg logSink
	script := `i=0; while [ $i -lt 30 ]; do echo n-$i; i=$((i+1)); sleep 0.03; done`

	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), h.config(true, []string{"sh", "-c", script}, in, &out, &lg)) }()
	waitFor(t, 3*time.Second, "先收到一些输出", func() bool { return strings.Contains(out.String(), "n-3\n") })
	h.proxy.block(true)
	h.proxy.cut()
	time.Sleep(500 * time.Millisecond) // 离线期间脚本继续跑
	h.proxy.block(false)

	res := <-done
	if !res.Exited || res.Code != 0 {
		t.Fatalf("%+v\n%s", res, lg.dump())
	}
	var want strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&want, "n-%d\n", i)
	}
	if out.String() != want.String() {
		t.Fatalf("输出不完整或有重复：\n%q", out.String())
	}
}

// 执行端没开可恢复（或是旧版本）：即便客户端想走可恢复路径，也要自动降级成直通。
func TestPumpFallsBackToLegacyServer(t *testing.T) {
	h := newHarness(t, server.Config{}) // 无 grace
	for _, resume := range []bool{true, false} {
		in := NewInput(1 << 20)
		go in.Feed(strings.NewReader("hello legacy\n"))
		var out syncBuf
		var lg logSink
		res := Run(context.Background(), h.config(resume, []string{"sh", "-c", "cat; exit 4"}, in, &out, &lg))
		if !res.Exited || res.Code != 4 || out.String() != "hello legacy\n" {
			t.Fatalf("resume=%v：%+v out=%q\n%s", resume, res, out.String(), lg.dump())
		}
		if resume && lg.count("SESSION-LEGACY") != 1 {
			t.Fatalf("应记录降级：\n%s", lg.dump())
		}
	}
}

func TestPumpReportsRemotePID(t *testing.T) {
	h := newHarness(t, server.Config{})
	in := NewInput(1 << 20)
	go in.Feed(strings.NewReader(""))
	var out syncBuf
	var lg logSink
	cfg := h.config(false, []string{"sh", "-c", "exit 0"}, in, &out, &lg)
	var got int
	cfg.OnMeta = func(pid int) { got = pid }
	res := Run(context.Background(), cfg)
	if got <= 0 || res.RemotePID != got {
		t.Fatalf("remote pid 未回传：callback=%d result=%d\n%s", got, res.RemotePID, lg.dump())
	}
}

// 旧式会话中途断线：没有恢复点，不重连、不回落本地（远端可能已执行了一半）。
func TestPumpLegacyDisconnectDoesNotRetry(t *testing.T) {
	h := newHarness(t, server.Config{})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	defer pw.Close()
	var out syncBuf
	var lg logSink
	done := make(chan Result, 1)
	go func() {
		done <- Run(context.Background(), h.config(false, []string{"sh", "-c", "echo up; cat"}, in, &out, &lg))
	}()
	waitFor(t, 3*time.Second, "会话建立", func() bool { return out.String() == "up\n" })
	before, _ := h.proxy.stats()
	h.proxy.cut()
	res := <-done
	if res.Exited || res.Code != 255 || res.Fallback || res.NeverConnected {
		t.Fatalf("got %+v", res)
	}
	if after, _ := h.proxy.stats(); after != before {
		t.Fatal("旧式会话断线后不应重拨")
	}
}

// 后端根本连不上：快速放弃并告诉调用方"可以换后端/回落本地"，输入一个字节不丢。
func TestPumpNeverConnectedIsFastAndReplayable(t *testing.T) {
	in := NewInput(1 << 20)
	go in.Feed(strings.NewReader("first prompt\n"))
	var lg logSink
	dials := 0
	cfg := Config{
		Dial:   func(context.Context) (*websocket.Conn, error) { dials++; return nil, errors.New("connection refused") },
		Resume: true, Input: in, Logf: lg.logf,
		BaseDelay: 5 * time.Millisecond, MaxDelay: 20 * time.Millisecond,
	}
	start := time.Now()
	res := Run(context.Background(), cfg)
	if !res.NeverConnected || !res.Fallback || res.Exited {
		t.Fatalf("got %+v", res)
	}
	if dials != 2 || time.Since(start) > time.Second {
		t.Fatalf("未建立会话时应只试 2 次并尽快让位：dials=%d 用时 %v", dials, time.Since(start))
	}
	// 回落本地：从第 0 字节重放。
	var local bytes.Buffer
	if err := in.CopyFrom(0, &local); err != nil || local.String() != "first prompt\n" {
		t.Fatalf("回落时输入应完整可重放：%q %v", local.String(), err)
	}
}

// 离线超过宽限期，远端会话已被回收：必须明确失败，不能悄悄另起一个进程接在半截输出后面。
func TestPumpSessionGoneIsFatal(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 150 * time.Millisecond})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	defer pw.Close()
	var out syncBuf
	var lg logSink
	marker := filepath.Join(h.root, "starts")
	script := fmt.Sprintf(`echo x >> %s; echo up; cat`, marker)

	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), h.config(true, []string{"sh", "-c", script}, in, &out, &lg)) }()
	waitFor(t, 3*time.Second, "会话建立", func() bool { return out.String() == "up\n" })
	h.proxy.block(true)
	h.proxy.cut()
	time.Sleep(700 * time.Millisecond) // 超过 grace + 回收
	h.proxy.block(false)

	res := <-done
	if res.Exited || res.Fallback || !strings.Contains(res.Reason, "unknown_session") {
		t.Fatalf("应以 unknown_session 明确失败且不回落：%+v\n%s", res, lg.dump())
	}
	if b, _ := os.ReadFile(marker); strings.Count(string(b), "x") != 1 {
		t.Fatalf("远端进程被启动了 %d 次（应恰好 1 次）", strings.Count(string(b), "x"))
	}
}

// TestPumpRetriesTransientStartFailure 覆盖 2026-11-23 事故的核心放大环节：
// 执行端 workspace 属主被临时改成别的 uid，chdir(cwd) 返回 EACCES，执行端
// reject 出 `start_failed: ... permission denied`。旧行为是把它当成"后端已死"
// 立即放弃并回落本地；本地内存被这样一次次填满后，调度器 headroom=0、全站排队。
//
// 这里把 cwd 先设成不可进入（chmod 000，属主也进不去），等重试发生后再放开：
// 期望会话最终照样起来，而不是回落。
func TestPumpRetriesTransientStartFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制，无法构造 EACCES")
	}
	h := newHarness(t, server.Config{SessionDetachGrace: time.Minute})
	locked := filepath.Join(h.root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	in := NewInput(1 << 20)
	var out syncBuf
	var lg logSink
	argv := []string{"sh", "-c", "echo up"}

	cfg := Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			return h.cl.SessionResumable(ctx, locked, argv)
		},
		Resume:             true,
		Input:              in,
		Stdout:             &out,
		Stderr:             &out,
		Logf:               lg.logf,
		BaseDelay:          5 * time.Millisecond,
		MaxDelay:           40 * time.Millisecond,
		MaxTotalWait:       5 * time.Second,
		StartRetryAttempts: 10,
		PingEvery:          200 * time.Millisecond,
	}

	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), cfg) }()

	// 至少重试过一次之后再放开目录权限。
	waitFor(t, 5*time.Second, "出现 SESSION-START-RETRY", func() bool {
		lg.mu.Lock()
		defer lg.mu.Unlock()
		for _, l := range lg.lines {
			if strings.Contains(l, "SESSION-START-RETRY attempt=2") {
				return true
			}
		}
		return false
	})
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}

	res := <-done
	if !res.Exited || res.Fallback {
		t.Fatalf("抖动过后应正常起会话而不是回落：%+v\n%s", res, lg.dump())
	}
	if got := out.String(); got != "up\n" {
		t.Fatalf("输出=%q，期望 %q\n%s", got, "up\n", lg.dump())
	}
}

// TestPumpTransientStartFailureGivesUp 确认重试是有界的：预算用尽后仍然回落，
// 不能因为"可能是暂时的"就把会话永远挂在那里。
func TestPumpTransientStartFailureGivesUp(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制，无法构造 EACCES")
	}
	h := newHarness(t, server.Config{SessionDetachGrace: time.Minute})
	locked := filepath.Join(h.root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	in := NewInput(1 << 20)
	var out syncBuf
	var lg logSink
	argv := []string{"sh", "-c", "echo never"}

	cfg := Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			return h.cl.SessionResumable(ctx, locked, argv)
		},
		Resume:             true,
		Input:              in,
		Stdout:             &out,
		Stderr:             &out,
		Logf:               lg.logf,
		BaseDelay:          5 * time.Millisecond,
		MaxDelay:           20 * time.Millisecond,
		MaxTotalWait:       3 * time.Second,
		StartRetryAttempts: 3,
		PingEvery:          200 * time.Millisecond,
	}

	res := Run(context.Background(), cfg)
	if !res.Fallback || res.Exited {
		t.Fatalf("预算用尽后应可安全回落本地：%+v\n%s", res, lg.dump())
	}
	if res.ErrorCode != "adapter_start_failed" {
		t.Fatalf("ErrorCode=%q，期望 adapter_start_failed（分类不能被重试改掉）", res.ErrorCode)
	}
	if !strings.Contains(res.Reason, "start_failed") {
		t.Fatalf("Reason=%q，应保留执行端给的原因", res.Reason)
	}
	if !strings.Contains(lg.dump(), "SESSION-START-RETRY 预算用尽") {
		t.Fatalf("应在日志里说明预算用尽：\n%s", lg.dump())
	}
	if out.Len() != 0 {
		t.Fatalf("不该有输出：%q", out.String())
	}
}

// TestTransientStartFailureClass 把"值得等"和"等也没用"分开，避免重试把
// 真正的永久错误也拖成几十秒的静默。
func TestTransientStartFailureClass(t *testing.T) {
	cases := []struct {
		reason string
		want   bool
	}{
		{"server refused session (transient): start_failed: fork/exec /usr/bin/env: permission denied", true},
		{"start_failed: chdir /work/x: permission denied", true},
		{"start_failed: fork/exec /bin/sh: resource temporarily unavailable", true},
		{"start_failed: no space left on device", true},
		{"start_failed: fork/exec /opt/bridge/bin/claude: no such file or directory", false},
		{"start_failed: 参数非法", false},
		{"unknown_session", false},
		{"bad_resume_token", false},
		{"", false},
	}
	for _, c := range cases {
		if got := transientStartFailure(c.reason); got != c.want {
			t.Errorf("transientStartFailure(%q)=%v，期望 %v", c.reason, got, c.want)
		}
	}
}

// 调用方取消（shim 收到终止信号）：执行端应立刻回收，而不是空等一个宽限期。
func TestPumpCancelReapsRemoteImmediately(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: time.Minute})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	defer pw.Close()
	var out syncBuf
	var lg logSink
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	go func() {
		done <- Run(ctx, h.config(true, []string{"sh", "-c", "echo $$; exec sleep 60"}, in, &out, &lg))
	}()
	waitFor(t, 3*time.Second, "拿到远端 pid", func() bool { return strings.HasSuffix(out.String(), "\n") })
	pid, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	res := <-done
	if res.Exited || res.Code != 255 {
		t.Fatalf("got %+v", res)
	}
	waitFor(t, 4*time.Second, "取消后远端进程立即被回收（grace 是 1 分钟）", func() bool {
		return !procutil.Alive(pid)
	})
}

// 重连预算在每次成功接回后清零：零星抖动的总次数超过 MaxAttempts 也不会判死。
func TestPumpRetryBudgetResetsAfterResume(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	var out syncBuf
	var lg logSink
	cfg := h.config(true, []string{"cat"}, in, &out, &lg)
	cfg.MaxAttempts = 3

	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), cfg) }()
	for i := 0; i < 8; i++ { // 8 次抖动 > MaxAttempts
		fmt.Fprintf(pw, "r%d\n", i)
		want := fmt.Sprintf("r%d\n", i)
		waitFor(t, 3*time.Second, "回显 "+want, func() bool { return strings.HasSuffix(out.String(), want) })
		h.proxy.cut()
	}
	pw.Close()
	res := <-done
	if !res.Exited || res.Code != 0 {
		t.Fatalf("8 次零星抖动后会话应仍然存活：%+v\n%s", res, lg.dump())
	}
}

// 回归：旧执行端（协议 1）在"新会话 + 非空 resume_token"时会回 bad_resume_token。
// 新泵首次建连必须不带令牌，只带 command_id。
func TestPumpFirstConnectCompatibleWithOldServer(t *testing.T) {
	up := websocket.Upgrader{}
	sawToken := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		f, _ := proto.Parse(data)
		hello, _ := proto.ParseHello(f.Data)
		sawToken <- hello.ResumeToken
		if hello.ResumeToken != "" {
			// 旧实现的行为：把客户端令牌当作坏令牌。
			ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{Resync: true, Reason: "bad_resume_token"}))
			return
		}
		id := hello.SessionID
		if id == "" {
			id = "srv-1"
		}
		ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{
			SessionID: id, ResumeToken: "srv-token", Protocol: 1})) // 旧协议：无 stdin_off
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			fr, _ := proto.Parse(data)
			switch fr.Type {
			case proto.TypeStdin:
				ws.WriteMessage(websocket.BinaryMessage, proto.New(proto.TypeStdout, fr.Data))
			case proto.TypeCtrl:
				ws.WriteMessage(websocket.BinaryMessage, proto.ExitFrame(0))
				return
			}
		}
	}))
	defer srv.Close()

	in := NewInput(1 << 20)
	go in.Feed(strings.NewReader("hello-old\n"))
	var out syncBuf
	res := Run(context.Background(), Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			return c, err
		},
		Resume: true, Input: in, Stdout: &out,
		BaseDelay: 5 * time.Millisecond, MaxDelay: 20 * time.Millisecond,
	})
	if tok := <-sawToken; tok != "" {
		t.Fatalf("首次建连不应携带 resume_token，实际 %q", tok)
	}
	if !res.Exited || res.Code != 0 || out.String() != "hello-old\n" {
		t.Fatalf("与旧执行端首次建连应成功：%+v out=%q", res, out.String())
	}
}

// fakeSessionServer 是最小可恢复会话服务端：完成 Hello/Welcome 握手后只读。
// replyHeartbeat=false 模拟「读循环活着、输出 sink 已死」——WS ping 会被
// gorilla 默认 handler 自动回 pong，但应用层心跳不会被回应。
func fakeSessionServer(t *testing.T, replyHeartbeat bool) string {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		for { // 握手
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if f, err := proto.Parse(data); err == nil && f.Type == proto.TypeHello {
				_ = ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{
					SessionID: "s1", ResumeToken: "t1", Protocol: proto.ProtocolVersion,
				}))
				break
			}
		}
		for { // 握手后：控制帧由 gorilla 自动处理；只有心跳可选地走数据路径回包
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if !replyHeartbeat {
				continue
			}
			if f, err := proto.Parse(data); err == nil && f.Type == proto.TypeHeartbeat {
				_ = ws.WriteMessage(websocket.BinaryMessage,
					proto.HeartbeatFrame(proto.Heartbeat{TS: time.Now().UnixNano()}))
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// 数据面死了（sink 不再写）但 WS ping 仍被 pong：必须靠应用层心跳发现并重连。
// 回归的是「旧执行端 detach 竞态 / 写失败后 sink 永久失效」被 pong 长期掩盖。
func TestPumpDetectsDeadDataPathDespitePongs(t *testing.T) {
	wsURL := fakeSessionServer(t, false)
	var dials atomic.Int32
	var lg logSink
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go Run(ctx, Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			dials.Add(1)
			c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			return c, err
		},
		Resume: true, Input: NewInput(1 << 20), Stdout: io.Discard, Stderr: io.Discard,
		PingEvery: 50 * time.Millisecond,
		BaseDelay: 10 * time.Millisecond, MaxDelay: 50 * time.Millisecond,
		MaxAttempts: 1000, MaxTotalWait: time.Minute, Logf: lg.logf,
	})
	waitFor(t, time.Second, "心跳超时后重连（pong 不应续命）", func() bool { return dials.Load() >= 2 })
}

// 数据路径正常（心跳有应答）时不能误重连。
func TestPumpHeartbeatKeepsHealthyDataPathAlive(t *testing.T) {
	wsURL := fakeSessionServer(t, true)
	var dials atomic.Int32
	var lg logSink
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	go Run(ctx, Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			dials.Add(1)
			c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			return c, err
		},
		Resume: true, Input: NewInput(1 << 20), Stdout: io.Discard, Stderr: io.Discard,
		PingEvery: 50 * time.Millisecond,
		BaseDelay: 10 * time.Millisecond, MaxDelay: 50 * time.Millisecond,
		MaxAttempts: 1000, MaxTotalWait: time.Minute, Logf: lg.logf,
	})
	<-ctx.Done()
	time.Sleep(100 * time.Millisecond)
	if got := dials.Load(); got != 1 {
		t.Fatalf("健康数据面不应重连：dials=%d\n%s", got, lg.dump())
	}
}

// 旧执行端在断线宽限期内把进程跑完时，重连会收到
// Welcome{Resync:true, Reason:"already_exited"}，随后是 Exit 帧。
// 这不是拒绝：必须继续读并把退出码交回上游，否则最后几帧和退出码都会丢。
func TestPumpAlreadyExitedDeliversFinalExit(t *testing.T) {
	up := websocket.Upgrader{}
	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		n := conns.Add(1)
		for { // Hello
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if f, err := proto.Parse(data); err == nil && f.Type == proto.TypeHello {
				break
			}
		}
		if n == 1 {
			// 首次建连：正常建立后立刻断开，逼出一次重连。
			_ = ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{
				SessionID: "s1", ResumeToken: "t1", Protocol: 1,
			}))
			return
		}
		// 重连：进程已在宽限期内退出（旧执行端行为）。
		_ = ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{
			SessionID: "s1", ResumeToken: "t1", Protocol: 1,
			Resync: true, Reason: "already_exited",
		}))
		_ = ws.WriteMessage(websocket.BinaryMessage, proto.ExitFrame(7))
	}))
	defer srv.Close()

	var lg logSink
	res := Run(context.Background(), Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			return c, err
		},
		Resume: true, Input: NewInput(1 << 20), Stdout: io.Discard, Stderr: io.Discard,
		PingEvery: time.Second,
		BaseDelay: 5 * time.Millisecond, MaxDelay: 20 * time.Millisecond,
		MaxAttempts: 10, MaxTotalWait: 5 * time.Second, Logf: lg.logf,
	})
	if !res.Exited || res.Code != 7 {
		t.Fatalf("already_exited 应交付退出码 7：%+v\n%s", res, lg.dump())
	}
	if conns.Load() < 2 {
		t.Fatalf("测试没有经历重连：conns=%d", conns.Load())
	}
}

func TestClassifyError(t *testing.T) {
	cases := []struct {
		reason string
		never  bool
		want   string
	}{
		{"server refused session: start_failed", true, "adapter_start_failed"},
		{"server refused session: start_failed: cred_spawn_rejected: missing_cred_env", true, "cred_spawn_rejected"},
		{"server refused session: start_failed: cred spawn rejected: refresh_backoff", true, "cred_spawn_rejected"},
		{"server refused session: unknown_session", true, "resume_expired"},
		{"server refused session: bad_resume_token", true, "resume_expired"},
		{"queued position 2", true, "queue_timeout"},
		{"connect: connection refused", true, "connect_failed"},
		{"http 503: empty backend", true, "backend_unavailable"},
		{"status 429: rate limited", false, "backend_busy"},
		// 端口号里的 429/503 不是后端状态码：:50398 / :42998 都是随机
		// 临时端口，不能把传输失败误判成后端限流/不可用。
		{"dial: dial 127.0.0.1:50398: connect: connection refused", true, "connect_failed"},
		{"abnormal close (1006) after 2 retries: ws read: read tcp 127.0.0.1:35036->127.0.0.1:37185: read: connection reset by peer", false, "transport_abnormal_close"},
		{"abnormal close (1006) after 2 retries: ws read: read tcp 127.0.0.1:42998->127.0.0.1:38223: read: connection reset by peer", false, "transport_abnormal_close"},
		{"context canceled", false, "cancelled"},
		{"ws read: websocket: close 1006 (abnormal closure): unexpected EOF", false, "transport_abnormal_close"},
		{"abnormal close (1006) after 3 retries: ws read: websocket: close 1006 (abnormal closure)", false, "transport_abnormal_close"},
		{"weird transport error", false, "remote_error"},
	}
	for _, c := range cases {
		if got := ClassifyError(c.reason, c.never); got != c.want {
			t.Fatalf("ClassifyError(%q)=%q want %q", c.reason, got, c.want)
		}
	}
}

// IsAbnormalClose 只认“传输层无正常 close 帧就断了”：1006 本体、
// 以及 RST/半截帧在底层的表现。正常关闭、读超时、取消都不算。
func TestIsAbnormalClose(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"1006 CloseError", &websocket.CloseError{Code: websocket.CloseAbnormalClosure, Text: "unexpected EOF"}, true},
		{"1006 文本（Wave 3/4 原样）", errors.New("ws read: websocket: close 1006 (abnormal closure): unexpected EOF"), true},
		{"TCP RST", errors.New("ws read: read tcp 127.0.0.1:1->127.0.0.1:2: read: connection reset by peer"), true},
		{"半截帧", errors.New("ws read: unexpected EOF"), true},
		{"写侧断管", errors.New("ws write: write tcp: broken pipe"), true},
		{"写失败后本地关连接", errors.New("ws read: read tcp: use of closed network connection"), true},
		{"正常关闭 1000", &websocket.CloseError{Code: websocket.CloseNormalClosure}, false},
		{"服务端离开 1001", &websocket.CloseError{Code: websocket.CloseGoingAway}, false},
		{"排队拒绝 1013", &websocket.CloseError{Code: websocket.CloseTryAgainLater, Text: "busy"}, false},
		{"读超时", errors.New("ws read: read tcp: i/o timeout"), false},
		{"拨号被拒", errors.New("dial: connect: connection refused"), false},
		{"上下文取消", errors.New("context canceled"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := IsAbnormalClose(c.err); got != c.want {
			t.Errorf("%s: IsAbnormalClose=%v want %v", c.name, got, c.want)
		}
	}
}

// P1：已建立的可恢复会话被 1006 掐断一次后，必须靠异常断开专用预算接回，
// 而不是像 MaxAttempts=1 的旧行为那样直接判死。
// 关键点：通用预算故意只给 1——能活下来只能是异常断开预算在起作用。
func TestPumpAbnormalCloseRetriesThenResumes(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	var out syncBuf
	var lg logSink
	cfg := h.config(true, []string{"cat"}, in, &out, &lg)
	cfg.MaxAttempts = 1
	cfg.FirstAttempts = 1
	cfg.AbnormalCloseRetries = 3
	cfg.AbnormalCloseDelays = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond}

	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), cfg) }()
	fmt.Fprint(pw, "before-cut\n")
	waitFor(t, 3*time.Second, "首行回显", func() bool { return out.String() == "before-cut\n" })
	h.proxy.cut() // 模拟 Wave 3/4：传输层瞬间断开（对端无 close 帧）
	fmt.Fprint(pw, "after-cut\n")
	// 断线后回显要走“重拨 + 握手 + 重放”全程，负载大的 -race 回测里会慢，
	// 给足 10s（仍在测试服务端 10s grace 内）；断言的是最终能接回，不是速度。
	waitFor(t, 10*time.Second, "断线后回显", func() bool { return strings.HasSuffix(out.String(), "after-cut\n") })
	pw.Close()
	res := <-done
	if !res.Exited || res.Code != 0 {
		t.Fatalf("1006 后应接回并正常退出：%+v\n%s", res, lg.dump())
	}
	if got := out.String(); got != "before-cut\nafter-cut\n" {
		t.Fatalf("字节流不一致：got %q", got)
	}
	if lg.count("SESSION-ABNORMAL-CLOSE ") < 1 {
		t.Fatalf("应记录异常断开重连：\n%s", lg.dump())
	}
	if lg.count("SESSION-RESUMED") < 1 {
		t.Fatalf("应记录成功接回：\n%s", lg.dump())
	}
}

// P1：1006 后恢复期内重拨也失败（relay 重启中），预算用尽必须放弃，
// 且结果要保留原始 1006 原因（error_code=transport_abnormal_close），
// 不能被最后一轮的拨号错误（connect_failed）掩盖。
func TestPumpAbnormalCloseExhaustion(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	go in.Feed(pr)
	defer pw.Close()
	var out syncBuf
	var lg logSink
	cfg := h.config(true, []string{"sh", "-c", "echo up; cat"}, in, &out, &lg)
	cfg.MaxAttempts = 1
	cfg.FirstAttempts = 1
	cfg.AbnormalCloseRetries = 2
	cfg.AbnormalCloseDelays = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}

	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), cfg) }()
	waitFor(t, 3*time.Second, "会话建立", func() bool { return out.String() == "up\n" })
	h.proxy.cut()
	h.proxy.block(true) // 恢复期内新连接也被拒：模拟 relay 重启窗口
	res := <-done
	if res.Exited || res.Code != 255 {
		t.Fatalf("预算用尽应以 255 退出：%+v\n%s", res, lg.dump())
	}
	if res.NeverConnected {
		t.Fatalf("会话已建立过，NeverConnected 应为 false：%+v", res)
	}
	if res.ErrorCode != "transport_abnormal_close" {
		t.Fatalf("ErrorCode 应为 transport_abnormal_close，实际 %q（reason=%q）\n%s", res.ErrorCode, res.Reason, lg.dump())
	}
	if lg.count("SESSION-ABNORMAL-CLOSE-GIVEUP") != 1 {
		t.Fatalf("应恰好记录一次预算用尽：\n%s", lg.dump())
	}
}

// P1：正常退出（TypeExit 帧）绝不能触发异常断开重连：
// 远端进程已经正常结束，重拨只会建一个新会话。
func TestPumpNormalCloseDoesNotAbnormalRetry(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(1 << 20)
	go in.Feed(strings.NewReader(""))
	var out syncBuf
	var lg logSink
	cfg := h.config(true, []string{"sh", "-c", "exit 0"}, in, &out, &lg)
	cfg.MaxAttempts = 1
	cfg.FirstAttempts = 1
	cfg.AbnormalCloseRetries = 3
	cfg.AbnormalCloseDelays = []time.Duration{5 * time.Millisecond}

	res := Run(context.Background(), cfg)
	if !res.Exited || res.Code != 0 {
		t.Fatalf("正常退出应交付退出码 0：%+v\n%s", res, lg.dump())
	}
	if n := lg.count("SESSION-ABNORMAL-CLOSE"); n != 0 {
		t.Fatalf("正常关闭不应触发异常断开重连，实际 %d 行：\n%s", n, lg.dump())
	}
}
