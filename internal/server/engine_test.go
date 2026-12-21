package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/procutil"
	"github.com/stickland1101/bridge/internal/proto"
)

// ---- 测试夹具 ----

func engineServer(t *testing.T, cfg Config) (*httptest.Server, *Server) {
	t.Helper()
	cfg.Token, cfg.Name = testToken, "t"
	cfg.AllowSession = true
	if cfg.MaxJobs == 0 {
		cfg.MaxJobs = 4
	}
	if cfg.MaxSessions == 0 {
		cfg.MaxSessions = 4
	}
	if cfg.MaxOutput == 0 {
		cfg.MaxOutput = 8 << 20
	}
	srv := New(cfg)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { srv.Close(); ts.Close() })
	return ts, srv
}

// rconn 是一条可恢复会话的测试客户端连接。
type rconn struct {
	t    *testing.T
	ws   *websocket.Conn
	wel  proto.Welcome
	seen uint64
	out  bytes.Buffer
	exit *int
	wmu  sync.Mutex // gorilla 不允许并发写
}

func (c *rconn) write(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.ws.WriteMessage(websocket.BinaryMessage, b)
}

func dialHello(t *testing.T, tsURL, cwd string, argv []string, hello proto.Hello) *rconn {
	t.Helper()
	q := url.Values{}
	q.Set("cwd", cwd)
	q.Set("resume", "1")
	for _, a := range argv {
		q.Add("arg", a)
	}
	u := "ws" + strings.TrimPrefix(tsURL, "http") + "/v1/session?" + q.Encode()
	ws, _, err := websocket.DefaultDialer.Dial(u, websocketHeaders(t, u, strconv.FormatInt(time.Now().Unix(), 10)))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { ws.Close() })
	if err := ws.WriteMessage(websocket.BinaryMessage, proto.HelloFrame(hello)); err != nil {
		t.Fatal(err)
	}
	c := &rconn{t: t, ws: ws, seen: hello.LastSeen}
	for {
		c.wel = readWelcome(t, ws)
		if !strings.HasPrefix(c.wel.Reason, "queued:") {
			return c
		}
	}
}

// read 读到满足 until、进程退出、连接断开或超时为止，沿途按协议 2 确认输出。
func (c *rconn) read(d time.Duration, ack bool, until func() bool) {
	c.t.Helper()
	_ = c.ws.SetReadDeadline(time.Now().Add(d))
	var pending uint64
	for !until() {
		_, data, err := c.ws.ReadMessage()
		if err != nil {
			return
		}
		f, _ := proto.Parse(data)
		switch f.Type {
		case proto.TypeSeq:
			pending, _ = proto.ParseSeq(f.Data)
		case proto.TypeStdout, proto.TypeStderr:
			if pending <= c.seen {
				c.t.Fatalf("收到重复或乱序的帧 seq=%d seen=%d", pending, c.seen)
			}
			if pending != c.seen+1 && !c.wel.Resync {
				c.t.Fatalf("序号有缺口：seq=%d seen=%d", pending, c.seen)
			}
			c.seen = pending
			c.out.Write(f.Data)
			if ack {
				_ = c.write(proto.AckFrame(c.seen))
			}
		case proto.TypeExit:
			code, _ := proto.ParseExit(f.Data)
			c.exit = &code
			return
		}
	}
}

func (c *rconn) stdin(s string) {
	c.t.Helper()
	if err := c.write(proto.New(proto.TypeStdin, []byte(s))); err != nil {
		c.t.Error(err)
	}
}

func (c *rconn) has(sub string) func() bool {
	return func() bool { return strings.Contains(c.out.String(), sub) }
}

func v2Hello(id, token string, lastSeen uint64, create bool) proto.Hello {
	h := proto.Hello{SessionID: id, ResumeToken: token, LastSeen: lastSeen, Protocol: 2}
	if create {
		h.CommandID = "create"
	}
	return h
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

func pidAlive(pid int) bool { return procutil.Alive(pid) }

func sessionPID(t *testing.T, srv *Server, id string) int {
	t.Helper()
	s := srv.smgr.get(id)
	if s == nil {
		t.Fatalf("会话 %s 不在注册表里", id)
	}
	return s.p.pid
}

// ---- 可恢复会话 ----

// B1 回归：重连成功后，旧连接的协程晚退出不得把新附件踢掉、不得启动回收。
func TestOldAttachmentExitDoesNotEvictNew(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 300 * time.Millisecond})

	c1 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("s1", "tok-1", 0, true))
	c1.stdin("one\n")
	c1.read(2*time.Second, true, c1.has("one\n"))

	// 不关 c1，直接用第二条连接接管（网络切换时旧连接常常还"半活着"）。
	c2 := dialHello(t, ts.URL, root, nil2cat(), v2Hello("s1", "tok-1", c1.seen, false))
	if !c2.wel.Resumed || c2.wel.Resync {
		t.Fatalf("应无缝接管：%+v", c2.wel)
	}
	// 旧连接必须被服务端踢掉。
	_ = c1.ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := c1.ws.ReadMessage(); err == nil {
		t.Fatal("旧连接应被关闭")
	}
	c1.ws.Close()

	// 熬过 grace 的两倍：如果旧附件的退出触发了回收，进程此时已被杀。
	time.Sleep(700 * time.Millisecond)
	c2.stdin("two\n")
	c2.read(2*time.Second, true, c2.has("two\n"))
	if !strings.Contains(c2.out.String(), "two\n") {
		t.Fatalf("新附件在旧附件退出后失效：out=%q，注册表会话数=%d", c2.out.String(), srv.smgr.count())
	}
}

func nil2cat() []string { return []string{"cat"} }

// 断线期间的输出不丢、不重；stdin 按偏移续传。
func TestResumeIsLosslessBothDirections(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})

	// 子进程把每行输入原样回显，并在后台每 50ms 自己吐一行。
	script := `( i=0; while [ $i -lt 40 ]; do echo tick-$i; i=$((i+1)); sleep 0.05; done ) & cat; wait`
	argv := []string{"sh", "-c", script}

	c1 := dialHello(t, ts.URL, root, argv, v2Hello("loss", "tok", 0, true))
	if c1.wel.Protocol < 2 || c1.wel.StdinOff != 0 {
		t.Fatalf("新会话应声明协议 2 且 stdin_off=0：%+v", c1.wel)
	}
	c1.stdin("alpha\n")
	c1.read(2*time.Second, true, c1.has("alpha\n"))
	c1.ws.Close() // 断线

	time.Sleep(600 * time.Millisecond) // 断线期间 tick 继续产生

	c2 := dialHello(t, ts.URL, root, argv, v2Hello("loss", "tok", c1.seen, false))
	if !c2.wel.Resumed || c2.wel.Resync {
		t.Fatalf("应续传而非 resync：%+v", c2.wel)
	}
	if c2.wel.StdinOff != uint64(len("alpha\n")) {
		t.Fatalf("stdin_off 应为已收下的 6 字节，得到 %d", c2.wel.StdinOff)
	}
	c2.out.Write(c1.out.Bytes())
	c2.stdin("beta\n")
	_ = c2.ws.WriteMessage(websocket.BinaryMessage, proto.CtrlFrame(proto.Ctrl{EOF: true}))
	c2.read(6*time.Second, true, func() bool { return false })
	if c2.exit == nil || *c2.exit != 0 {
		t.Fatalf("应正常退出，exit=%v out=%q", c2.exit, c2.out.String())
	}
	out := c2.out.String()
	for i := 0; i < 40; i++ {
		if n := strings.Count(out, fmt.Sprintf("tick-%d\n", i)); n != 1 {
			t.Fatalf("tick-%d 出现 %d 次（应恰好 1 次）", i, n)
		}
	}
	for _, w := range []string{"alpha\n", "beta\n"} {
		if n := strings.Count(out, w); n != 1 {
			t.Fatalf("%q 出现 %d 次（应恰好 1 次）", w, n)
		}
	}
}

// 进程在断线期间退出：重连必须拿到剩余输出和退出码，而不是只有一个 exit。
func TestExitWhileDetachedIsDeliveredOnResume(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})
	argv := []string{"sh", "-c", "echo first; sleep 0.4; echo last; exit 7"}

	c1 := dialHello(t, ts.URL, root, argv, v2Hello("ex", "tok", 0, true))
	c1.read(2*time.Second, true, c1.has("first\n"))
	c1.ws.Close()
	time.Sleep(800 * time.Millisecond) // 进程已退出

	if h := healthOfURL(t, ts.URL); h.Sessions != 0 {
		t.Fatalf("进程退出后槽位应立即归还，sessions=%d", h.Sessions)
	}
	c2 := dialHello(t, ts.URL, root, argv, v2Hello("ex", "tok", c1.seen, false))
	c2.read(2*time.Second, true, func() bool { return false })
	if c2.out.String() != "last\n" || c2.exit == nil || *c2.exit != 7 {
		t.Fatalf("应补发 last 并给出退出码 7：out=%q exit=%v", c2.out.String(), c2.exit)
	}
	waitFor(t, 2*time.Second, "exit 送达后会话出表", func() bool { return srv.smgr.get("ex") == nil })
}

// B2 回归：槽位跟进程走。断线期间不释放（不超卖），重连不需要重新抢。
func TestSlotFollowsProcessNotConnection(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}, MaxSessions: 1, SessionDetachGrace: 5 * time.Second})

	c1 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("slot", "tok", 0, true))
	c1.ws.Close()
	time.Sleep(100 * time.Millisecond)
	if h := healthOfURL(t, ts.URL); h.Sessions != 1 {
		t.Fatalf("断线保活期间槽位应仍被占用，sessions=%d", h.Sessions)
	}
	// 唯一的槽被占着，重连必须照样成功。
	c2 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("slot", "tok", 0, false))
	if !c2.wel.Resumed {
		t.Fatalf("槽位已满时重连应直接接回：%+v", c2.wel)
	}
	c2.stdin("ok\n")
	c2.read(2*time.Second, true, c2.has("ok\n"))
	if !strings.Contains(c2.out.String(), "ok\n") {
		t.Fatal("接回后会话不可用")
	}
}

// Welcome 丢失后的重试必须幂等：同一个 id+令牌再发一次"创建"，接回原进程而不是报重复。
func TestCreateRetryIsIdempotent(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})

	c1 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("idem", "tok", 0, true))
	pid := sessionPID(t, srv, "idem")
	c1.ws.Close()

	c2 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("idem", "tok", 0, true))
	if c2.wel.Resync || !c2.wel.Resumed {
		t.Fatalf("重试创建应接回原会话：%+v", c2.wel)
	}
	if got := sessionPID(t, srv, "idem"); got != pid {
		t.Fatalf("重试创建起了新进程：%d -> %d", pid, got)
	}
	// 令牌不对的人拿不到会话，也不能把它顶掉。
	c3 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("idem", "wrong", 0, true))
	if c3.wel.Reason != "bad_resume_token" {
		t.Fatalf("错误令牌应被拒：%+v", c3.wel)
	}
	c2.stdin("still\n")
	c2.read(2*time.Second, true, c2.has("still\n"))
	if !strings.Contains(c2.out.String(), "still\n") {
		t.Fatal("错误令牌的连接影响了正常附件")
	}
}

// 旧 shim 的行为：每次 Hello（含重连）都带 CommandID。旧服务端因此永远回 duplicate_session，
// 新服务端必须能接回去。
func TestOldShimReconnectWithCommandID(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})

	c1 := dialHello(t, ts.URL, root, []string{"cat"}, proto.Hello{Protocol: 1, CommandID: "c-1"})
	if c1.wel.SessionID == "" || c1.wel.ResumeToken == "" {
		t.Fatalf("应下发会话 id 与令牌：%+v", c1.wel)
	}
	c1.stdin("a\n")
	c1.read(2*time.Second, false, c1.has("a\n"))
	c1.ws.Close()

	c2 := dialHello(t, ts.URL, root, []string{"cat"}, proto.Hello{
		SessionID: c1.wel.SessionID, ResumeToken: c1.wel.ResumeToken, LastSeen: c1.seen, Protocol: 1, CommandID: "c-2"})
	if !c2.wel.Resumed || c2.wel.Resync {
		t.Fatalf("旧 shim 的重连应成功接回：%+v", c2.wel)
	}
}

// 会话不在了（grace 已过）：纯恢复请求得到 unknown_session，不会悄悄另起一个进程。
func TestResumeUnknownSession(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})
	c := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("ghost", "tok", 3, false))
	if !c.wel.Resync || c.wel.Reason != "unknown_session" {
		t.Fatalf("got %+v", c.wel)
	}
	if srv.smgr.get("ghost") != nil {
		t.Fatal("恢复请求不应创建会话")
	}
}

// grace 到期：进程组被回收（先 TERM），槽位归还。
func TestGraceExpiryReapsProcessGroup(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 200 * time.Millisecond})
	marker := filepath.Join(root, "got-term")
	script := fmt.Sprintf(`trap 'echo y > %s; exit 0' TERM; sleep 30 & wait`, marker)

	c := dialHello(t, ts.URL, root, []string{"sh", "-c", script}, v2Hello("reap", "tok", 0, true))
	pid := sessionPID(t, srv, "reap")
	time.Sleep(100 * time.Millisecond) // 等 trap 装好
	c.ws.Close()

	waitFor(t, 4*time.Second, "grace 到期后进程退出", func() bool { return !pidAlive(pid) })
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("回收应先发 SIGTERM 给进程收尾的机会，而不是直接 SIGKILL")
	}
	waitFor(t, 2*time.Second, "会话出表且槽位归还", func() bool {
		return srv.smgr.get("reap") == nil && healthOfURL(t, ts.URL).Sessions == 0
	})
}

// 客户端明确 Close：不等 grace，立即回收。
func TestCtrlCloseDestroysImmediately(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: time.Minute})
	c := dialHello(t, ts.URL, root, []string{"sleep", "60"}, v2Hello("bye", "tok", 0, true))
	pid := sessionPID(t, srv, "bye")
	_ = c.ws.WriteMessage(websocket.BinaryMessage, proto.CtrlFrame(proto.Ctrl{Close: true}))
	waitFor(t, 4*time.Second, "Close 后进程立即被回收", func() bool { return !pidAlive(pid) })
}

// 客户端静默失联（不回 pong）：探活超时后 detach，进程保活；不是立刻杀。
func TestDeadClientDetachesThenResumes(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})
	srv.attachPing, srv.attachTimeout = 50*time.Millisecond, 200*time.Millisecond

	c1 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("dead", "tok", 0, true))
	pid := sessionPID(t, srv, "dead")
	// c1 从此不读：gorilla 只在读的时候处理 ping，所以它不会回 pong。
	waitFor(t, 3*time.Second, "探活超时后附件被摘除", func() bool {
		s := srv.smgr.get("dead")
		if s == nil {
			return false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.att == nil
	})
	if !pidAlive(pid) {
		t.Fatal("客户端失联不应立刻杀进程")
	}
	c2 := dialHello(t, ts.URL, root, []string{"cat"}, v2Hello("dead", "tok", 0, false))
	// c2 一直在读（因而会回 pong）：熬过数倍探活超时也不应被误判失联。
	// （不能用"读超时"来等：gorilla 的连接读超时一次就永久失效。）
	go func() {
		time.Sleep(600 * time.Millisecond)
		c2.stdin("alive\n")
	}()
	c2.read(3*time.Second, true, c2.has("alive\n"))
	if !strings.Contains(c2.out.String(), "alive\n") {
		t.Fatal("失联后重连未能接回")
	}
	_ = c1
}

// 背压：客户端不确认时，输出环满了就暂停读管道，内存不增长、数据不丢。
func TestOutputBackpressureIsBoundedAndLossless(t *testing.T) {
	root := t.TempDir()
	const ring = 128 << 10
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second, SessionReplayBytes: ring})

	const total = 2 << 20
	argv := []string{"sh", "-c", fmt.Sprintf("head -c %d /dev/zero | tr '\\0' 'x'; echo; echo END", total)}
	c1 := dialHello(t, ts.URL, root, argv, v2Hello("bp", "tok", 0, true))
	c1.ws.Close() // 立刻断线：2MiB 输出无处可去

	time.Sleep(500 * time.Millisecond)
	s := srv.smgr.get("bp")
	if s == nil {
		t.Fatal("会话应仍存活")
	}
	s.mu.Lock()
	held, exited := s.bytes, s.exited
	s.mu.Unlock()
	if held > ring+32<<10 {
		t.Fatalf("输出环占用 %d 字节，超过上限 %d", held, ring)
	}
	if exited {
		t.Fatal("环只有 128KiB 却已读完 2MiB：背压未生效，数据必然被丢")
	}

	c2 := dialHello(t, ts.URL, root, argv, v2Hello("bp", "tok", 0, false))
	c2.read(15*time.Second, true, func() bool { return false })
	if c2.exit == nil {
		t.Fatalf("应读到 exit；已收 %d 字节", c2.out.Len())
	}
	if n := strings.Count(c2.out.String(), "x"); n != total {
		t.Fatalf("应无损收到 %d 字节，实际 %d", total, n)
	}
	if !strings.HasSuffix(c2.out.String(), "\nEND\n") {
		t.Fatal("尾部丢失")
	}
}

// B4 回归：子进程不读 stdin 时，读循环不能被卡死——控制帧必须仍然生效。
func TestStdinBlockedChildStillTakesSignals(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})
	c := dialHello(t, ts.URL, root, []string{"sleep", "60"}, v2Hello("stuck", "tok", 0, true))
	pid := sessionPID(t, srv, "stuck")

	// 管道缓冲 64KiB；塞 512KiB 给一个永远不读 stdin 的进程。
	chunk := strings.Repeat("z", 32<<10)
	for i := 0; i < 16; i++ {
		c.stdin(chunk)
	}
	_ = c.ws.WriteMessage(websocket.BinaryMessage, proto.CtrlFrame(proto.Ctrl{Signal: "TERM"}))
	waitFor(t, 3*time.Second, "stdin 堵塞时信号仍送达", func() bool { return !pidAlive(pid) })
	c.read(3*time.Second, true, func() bool { return false })
	if c.exit == nil || *c.exit != 128+int(syscall.SIGTERM) {
		t.Fatalf("应以 143 退出，得到 %v", c.exit)
	}
}

// 排队：协议 2 的客户端在可恢复路径上也能看到排队反馈，槽位释放后建连成功。
func TestResumableQueueFeedback(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}, MaxSessions: 1,
		SessionDetachGrace: 5 * time.Second, SessionQueueWait: 5 * time.Second})
	dialHello(t, ts.URL, root, []string{"sleep", "0.6"}, v2Hello("q1", "t1", 0, true))

	start := time.Now()
	c2 := dialHello(t, ts.URL, root, []string{"echo", "DEQUEUED"}, v2Hello("q2", "t2", 0, true))
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("第二个会话没有排队就拿到了槽位")
	}
	c2.read(3*time.Second, true, func() bool { return false })
	if c2.out.String() != "DEQUEUED\n" || c2.exit == nil {
		t.Fatalf("排队后应正常运行：%q", c2.out.String())
	}
}

// ---- 旧式客户端：帧序列必须与旧实现逐帧一致 ----

func TestLegacyFrameSequence(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})
	// 服务端开了 grace，但客户端没带 resume=1：必须走旧式帧序列。
	conn := dialSession(t, ts, root, "sh", "-c", "cat; echo err >&2; exit 3")
	_ = conn.WriteMessage(websocket.BinaryMessage, proto.New(proto.TypeStdin, []byte("hello\n")))
	_ = conn.WriteMessage(websocket.BinaryMessage, proto.CtrlFrame(proto.Ctrl{EOF: true}))

	var types []byte
	var stdout, stderr string
	code := -1
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				t.Fatalf("exit 之后应是正常关闭，得到 %v", err)
			}
			break
		}
		f, _ := proto.Parse(data)
		types = append(types, f.Type)
		switch f.Type {
		case proto.TypeStdout:
			stdout += string(f.Data)
		case proto.TypeStderr:
			stderr += string(f.Data)
		case proto.TypeExit:
			code, _ = proto.ParseExit(f.Data)
		}
	}
	if len(types) < 2 || types[0] != proto.TypeMeta {
		t.Fatalf("首帧必须是 Meta：% x", types)
	}
	if types[len(types)-1] != proto.TypeExit {
		t.Fatalf("末帧必须是 Exit：% x", types)
	}
	for _, ty := range types {
		if ty == proto.TypeSeq || ty == proto.TypeWelcome {
			t.Fatalf("旧式客户端不应收到 0x%02x 帧：% x", ty, types)
		}
	}
	if stdout != "hello\n" || stderr != "err\n" || code != 3 {
		t.Fatalf("stdout=%q stderr=%q code=%d", stdout, stderr, code)
	}
}

// 旧式客户端断开 = 回收进程组（旧语义），但先 TERM。
func TestLegacyDisconnectReaps(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: time.Minute})
	conn := dialSession(t, ts, root, "sleep", "60")
	waitSessions(t, ts, 1)
	var pid int
	for _, s := range srv.smgr.all() {
		pid = s.p.pid
	}
	conn.Close()
	waitFor(t, 4*time.Second, "旧式断开后进程被回收", func() bool { return !pidAlive(pid) })
	waitSessions(t, ts, 0)
}

// 大输出尾部完整：进程退出时管道里还有数据，exit 帧必须排在全部输出之后。
func TestSessionTailNotLost(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}})
	for i := 0; i < 5; i++ {
		conn := dialSession(t, ts, root, "sh", "-c", "head -c 300000 /dev/zero | tr '\\0' 'a'; echo TAIL")
		var out bytes.Buffer
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("未读到 exit：%v", err)
			}
			f, _ := proto.Parse(data)
			if f.Type == proto.TypeStdout {
				out.Write(f.Data)
			}
			if f.Type == proto.TypeExit {
				break
			}
		}
		if out.Len() != 300000+5 || !strings.HasSuffix(out.String(), "TAIL\n") {
			t.Fatalf("第 %d 轮：输出 %d 字节，尾部=%q", i, out.Len(), tail(out.String(), 10))
		}
		conn.Close()
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// ---- exec ----

func execClient(tsURL string) *client.Client {
	return client.New(client.Backend{Name: "t", URL: tsURL, Token: testToken})
}

func runExec(t *testing.T, tsURL string, req client.ExecReq) (stdout, stderr string, code int, truncated bool) {
	t.Helper()
	var o, e bytes.Buffer
	code, err := execClient(tsURL).Exec(context.Background(), req, func(ev client.Event) {
		switch ev.T {
		case "out":
			o.Write(ev.Bytes())
		case "err":
			e.Write(ev.Bytes())
		case "exit":
			truncated = ev.Truncated
		}
	})
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	return o.String(), e.String(), code, truncated
}

// B7 回归：旧实现先 Wait 再读管道，尾部输出偶发丢失。循环多轮确认每次都完整。
func TestExecTailNeverLost(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}})
	for i := 0; i < 30; i++ {
		out, _, code, _ := runExec(t, ts.URL, client.ExecReq{
			Argv: []string{"sh", "-c", "head -c 200000 /dev/zero | tr '\\0' 'b'; echo TAIL"}, Cwd: root})
		if code != 0 || len(out) != 200005 || !strings.HasSuffix(out, "TAIL\n") {
			t.Fatalf("第 %d 轮：code=%d len=%d 尾部=%q", i, code, len(out), tail(out, 10))
		}
	}
}

// B7 回归：大 stdin + 大输出同时进行，不得互锁。
func TestExecLargeStdinNoDeadlock(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}})
	in := strings.Repeat("0123456789abcdef", 40<<10) // 640KiB，远超管道缓冲
	done := make(chan struct{})
	var out string
	var code int
	go func() {
		defer close(done)
		out, _, code, _ = runExec(t, ts.URL, client.ExecReq{Argv: []string{"cat"}, Cwd: root, Stdin: in, TimeoutS: 20})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("exec 在大 stdin + 大输出下卡死")
	}
	if code != 0 || out != in {
		t.Fatalf("code=%d，回显 %d/%d 字节", code, len(out), len(in))
	}
}

func TestExecContract(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}, MaxOutput: 1000})

	out, errOut, code, _ := runExec(t, ts.URL, client.ExecReq{Argv: []string{"sh", "-c", "echo o; echo e >&2; exit 5"}, Cwd: root})
	if out != "o\n" || errOut != "e\n" || code != 5 {
		t.Fatalf("out=%q err=%q code=%d", out, errOut, code)
	}
	// 超时 → 124。
	start := time.Now()
	_, _, code, _ = runExec(t, ts.URL, client.ExecReq{Argv: []string{"sleep", "30"}, Cwd: root, TimeoutS: 1})
	if code != 124 || time.Since(start) > 5*time.Second {
		t.Fatalf("超时应返回 124：code=%d 用时 %v", code, time.Since(start))
	}
	// 输出截断：精确到上限。
	out, _, code, truncated := runExec(t, ts.URL, client.ExecReq{Argv: []string{"sh", "-c", "head -c 5000 /dev/zero | tr '\\0' 'c'"}, Cwd: root})
	if len(out) != 1000 || !truncated || code != 0 {
		t.Fatalf("应截断到 1000 字节：len=%d truncated=%v code=%d", len(out), truncated, code)
	}
	// 孙进程握着管道不放：请求不得悬挂。
	start = time.Now()
	out, _, code, _ = runExec(t, ts.URL, client.ExecReq{Argv: []string{"sh", "-c", "sleep 20 & echo started"}, Cwd: root})
	if out != "started\n" || code != 0 || time.Since(start) > 6*time.Second {
		t.Fatalf("后台孙进程不应拖住请求：out=%q code=%d 用时 %v", out, code, time.Since(start))
	}
	// 越界 cwd。
	if _, err := execClient(ts.URL).Exec(context.Background(), client.ExecReq{Argv: []string{"true"}, Cwd: "/etc"}, nil); err == nil || !strings.Contains(err.Error(), "outside allowed roots") {
		t.Fatalf("越界 cwd 应 403：%v", err)
	}
}

func TestExecTracePropagates(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}})
	var traces []string
	code, err := execClient(ts.URL).Exec(context.Background(), client.ExecReq{
		Argv: []string{"true"}, Cwd: root, Trace: "trace-abc.1",
	}, func(ev client.Event) {
		if ev.Trace != "" {
			traces = append(traces, ev.Trace)
		}
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if len(traces) < 2 {
		t.Fatalf("meta/exit 应都带回 trace：%v", traces)
	}
	for _, tr := range traces {
		if tr != "trace-abc.1" {
			t.Fatalf("trace 被改写：%q", tr)
		}
	}
}

func TestCleanTraceFiltersUnsafe(t *testing.T) {
	if got := cleanTrace("  a/b c\nx-1_2.3 "); got != "abcx-1_2.3" {
		t.Fatalf("cleanTrace = %q", got)
	}
	long := strings.Repeat("a", 200)
	if got := cleanTrace(long); len(got) != 64 {
		t.Fatalf("应限长 64，得到 %d", len(got))
	}
}

// ---- /v1/fs/file ----

func signedGet(t *testing.T, tsURL, path, rawQuery string) *http.Response {
	t.Helper()
	u := tsURL + path
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, _ := auth.NewNonce()
	req.Header.Set(auth.HeaderVer, auth.SigVersion)
	req.Header.Set(auth.HeaderNonce, nonce)
	req.Header.Set(auth.HeaderTs, ts)
	req.Header.Set(auth.HeaderSig, auth.Sign(testToken, ts, nonce, http.MethodGet, path, rawQuery, ""))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestFSFileEndpoint(t *testing.T) {
	root := t.TempDir()
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}})
	content := []byte("line1\nline2\nline3\n")
	p := filepath.Join(root, "s.jsonl")
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	get := func(q url.Values) (int, []byte, http.Header) {
		resp := signedGet(t, ts.URL, "/v1/fs/file", q.Encode())
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b, resp.Header
	}

	code, body, hdr := get(url.Values{"path": {p}})
	if code != 200 || !bytes.Equal(body, content) || hdr.Get(HeaderFile) != "1" {
		t.Fatalf("code=%d body=%q hdr=%v", code, body, hdr)
	}
	code, body, hdr = get(url.Values{"path": {p}, "offset": {"6"}})
	if code != 200 || string(body) != "line2\nline3\n" || hdr.Get("X-Bridge-File-Size") != "18" {
		t.Fatalf("offset 读取：code=%d body=%q", code, body)
	}
	if code, body, _ = get(url.Values{"path": {p}, "offset": {"999"}}); code != 200 || len(body) != 0 {
		t.Fatalf("offset 越过末尾应返回空：code=%d len=%d", code, len(body))
	}
	if code, _, hdr = get(url.Values{"path": {filepath.Join(root, "nope")}}); code != 404 || hdr.Get(HeaderFile) != "1" {
		t.Fatalf("不存在应 404 且带标记头：code=%d", code)
	}
	if code, _, _ = get(url.Values{"path": {root}}); code != 400 {
		t.Fatalf("目录应 400：%d", code)
	}
	if code, _, _ = get(url.Values{"path": {"/etc/passwd"}}); code != 403 {
		t.Fatalf("越界路径应 403：%d", code)
	}
	// 未签名一律 401。
	resp, _ := http.Get(ts.URL + "/v1/fs/file?path=" + url.QueryEscape(p))
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("未签名应 401：%d", resp.StatusCode)
	}
}

func healthOfURL(t *testing.T, tsURL string) client.Health {
	t.Helper()
	return client.New(client.Backend{Name: "t", URL: tsURL, Token: testToken}).Health(context.Background())
}

// 旧执行端的兼容路径：首次建连不能带非空 resume_token（会被判 bad_resume_token）。
// 新客户端靠 command_id 做幂等重试，令牌只在 Welcome 下发后使用。
func TestCreateRetryWithoutToken(t *testing.T) {
	root := t.TempDir()
	ts, srv := engineServer(t, Config{AllowedRoots: []string{root}, SessionDetachGrace: 5 * time.Second})
	h := proto.Hello{SessionID: "idem2", Protocol: 2, CommandID: "create-idem2"} // 无 ResumeToken

	c1 := dialHello(t, ts.URL, root, []string{"cat"}, h)
	if c1.wel.Resync || c1.wel.ResumeToken == "" {
		t.Fatalf("首次建连应成功并下发令牌：%+v", c1.wel)
	}
	pid := sessionPID(t, srv, "idem2")
	c1.ws.Close()
	time.Sleep(100 * time.Millisecond)

	c2 := dialHello(t, ts.URL, root, []string{"cat"}, h) // Welcome 丢失后的重试
	if c2.wel.Resync || !c2.wel.Resumed {
		t.Fatalf("同一 command_id 的重试应接回原会话：%+v", c2.wel)
	}
	if got := sessionPID(t, srv, "idem2"); got != pid {
		t.Fatalf("重试创建起了新进程：%d -> %d", pid, got)
	}
	// 没有令牌、command_id 又对不上：不许接管。
	c3 := dialHello(t, ts.URL, root, []string{"cat"}, proto.Hello{SessionID: "idem2", Protocol: 2, CommandID: "other"})
	if c3.wel.Reason != "duplicate_session" {
		t.Fatalf("错误 command_id 应被拒：%+v", c3.wel)
	}
	c2.stdin("still\n")
	c2.read(2*time.Second, true, c2.has("still\n"))
}

// 会话子进程的 HOME 可以因 -child-home 变成持久目录，但 pi 的配置/会话目录
// 必须固定在 shim 的同步目标 /tmp/.pi/agent，否则 pi 会在空注册表下拒绝每轮。
func TestSessionChildEnvPinsPiConfigDir(t *testing.T) {
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "")
	root := t.TempDir()
	home := filepath.Join(root, "child-home")
	ts, _ := engineServer(t, Config{AllowedRoots: []string{root}, ChildHome: home})
	conn := dialSession(t, ts, root, "sh", "-c", "echo HOME=$HOME; echo PI=$PI_CODING_AGENT_DIR; echo PS=$PI_CODING_AGENT_SESSION_DIR")

	var stdout string
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		f, _ := proto.Parse(data)
		if f.Type == proto.TypeStdout {
			stdout += string(f.Data)
		}
	}
	if !strings.Contains(stdout, "HOME="+home+"\n") {
		t.Fatalf("child home 未生效: %q", stdout)
	}
	if !strings.Contains(stdout, "PI="+filepath.Join(home, ".pi", "agent")+"\n") {
		t.Fatalf("pi 配置目录未跟随 child-home: %q", stdout)
	}
	if !strings.Contains(stdout, "PS="+filepath.Join(home, ".pi", "agent", "sessions")+"\n") {
		t.Fatalf("pi sessions 目录未跟随 child-home: %q", stdout)
	}
}
