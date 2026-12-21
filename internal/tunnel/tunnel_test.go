package tunnel

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/v1ref"
)

// wsPair 建一对真实的 WebSocket 连接（经回环 TCP），返回 (拨号端, 接受端)。
func wsPair(t testing.TB) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	got := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		got <- c
	}))
	t.Cleanup(srv.Close)
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	s := <-got
	t.Cleanup(func() { c.Close(); s.Close() })
	return c, s
}

// muxPair 返回 (opener, acceptor)：与线上一致，relay 侧 Open、执行端侧 Accept。
func muxPair(t testing.TB, opt Options) (*Mux, *Mux) {
	t.Helper()
	a, b := wsPair(t)
	opener := NewWithOptions(a, false, opt)
	acceptor := NewWithOptions(b, true, opt)
	t.Cleanup(func() { opener.Close(); acceptor.Close() })
	return opener, acceptor
}

func randBytes(t testing.TB, n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func eventually(t testing.TB, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("超时未满足：%s", what)
}

// echoAccept 在 acceptor 上把每条流原样回显，读到 EOF 后半关闭并关闭。
func echoAccept(m *Mux) {
	go func() {
		for {
			s, err := m.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(s, s)
				_ = s.CloseWrite()
				// 等对端读完再关：这里只做半关闭，Close 留给对端收尾。
				<-s.Done()
			}()
		}
	}()
}

func TestRoundTripBothModes(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%v", v2), func(t *testing.T) {
			opener, acceptor := muxPair(t, Options{V2: v2})
			echoAccept(acceptor)

			s, err := opener.Open()
			if err != nil {
				t.Fatal(err)
			}
			want := randBytes(t, 1<<20) // 远大于窗口与单帧上限：覆盖切片 + 授信循环
			go func() {
				_, _ = s.Write(want)
				_ = s.CloseWrite()
			}()
			got, err := io.ReadAll(s)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("回显不一致：got %d bytes want %d", len(got), len(want))
			}
			s.Close()
		})
	}
}

// 多条流并发互不串扰，也不互相饿死。
func TestConcurrentStreamsIntegrity(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true})
	echoAccept(acceptor)

	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := opener.Open()
			if err != nil {
				errs <- err
				return
			}
			defer s.Close()
			want := randBytes(t, 64<<10+i*1024)
			go func() {
				_, _ = s.Write(want)
				_ = s.CloseWrite()
			}()
			got, err := io.ReadAll(s)
			if err != nil {
				errs <- err
				return
			}
			if sha256.Sum256(got) != sha256.Sum256(want) {
				errs <- fmt.Errorf("stream %d 数据损坏", i)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	// 所有流关闭后两端的表都应回到 0 —— v1 在这里只增不减。
	eventually(t, 2*time.Second, "两端流表清空", func() bool {
		return opener.Stats().Streams == 0 && acceptor.Stats().Streams == 0
	})
}

// 半关闭：一端 CloseWrite 后仍能收对端的数据。
func TestHalfClose(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true})
	s, err := opener.Open()
	if err != nil {
		t.Fatal(err)
	}
	peer, err := acceptor.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("req")); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(peer); string(got) != "req" {
		t.Fatalf("peer got %q", got)
	}
	if _, err := s.Write([]byte("x")); !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("半关闭后写应失败，得到 %v", err)
	}
	if _, err := peer.Write([]byte("resp")); err != nil {
		t.Fatalf("对端半关闭后本端仍应可写：%v", err)
	}
	peer.Close()
	if got, _ := io.ReadAll(s); string(got) != "resp" {
		t.Fatalf("got %q", got)
	}
}

// 关闭语义：Close 之前写出的数据对端必须能读全，然后看到 EOF；之后写失败。
func TestCloseDeliversPendingData(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true})
	s, _ := opener.Open()
	peer, _ := acceptor.Accept()

	want := randBytes(t, 100<<10)
	if _, err := peer.Write(want); err != nil {
		t.Fatal(err)
	}
	peer.Close() // 立即正常关闭：数据帧在 FIN 之前，对端先读完再看到 EOF

	got, err := io.ReadAll(s)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("关闭前的数据应完整送达：n=%d err=%v", len(got), err)
	}
	select {
	case <-s.Done():
	case <-time.After(time.Second):
		t.Fatal("对端 RST 后 Done 应关闭")
	}
	if _, err := s.Write([]byte("x")); err == nil {
		t.Fatal("对端复位后写应失败")
	}
}

// 流控：接收方不读时，发送方必须被挡住，接收缓冲不得超过窗口。
func TestFlowControlBoundsReceiverMemory(t *testing.T) {
	const window = 64 << 10
	opener, acceptor := muxPair(t, Options{V2: true, Window: window})
	s, _ := opener.Open()
	peer, _ := acceptor.Accept()

	want := randBytes(t, 2<<20)
	wrote := make(chan error, 1)
	go func() {
		_, err := s.Write(want)
		_ = s.CloseWrite()
		wrote <- err
	}()

	// 给发送方充足时间把能塞的都塞进来。
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-wrote:
		t.Fatalf("接收方一个字节没读，2MiB 写入却已完成（err=%v）：流控未生效", err)
	default:
	}
	peer.mu.Lock()
	buffered := len(peer.buf) - peer.off
	peer.mu.Unlock()
	if buffered > window {
		t.Fatalf("接收缓冲 %d 超过窗口 %d", buffered, window)
	}
	if buffered == 0 {
		t.Fatal("接收缓冲为空：数据根本没到")
	}

	got, err := io.ReadAll(peer)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("放开读取后数据应完整：n=%d err=%v", len(got), err)
	}
	if err := <-wrote; err != nil {
		t.Fatalf("write: %v", err)
	}
}

// 被流控挡住的写必须能被 deadline 与关闭叫醒，不能永久挂起。
func TestBlockedWriteWakesOnDeadlineAndClose(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true, Window: 8 << 10})
	s, _ := opener.Open()
	if _, err := acceptor.Accept(); err != nil {
		t.Fatal(err)
	}
	_ = s.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := s.Write(make([]byte, 64<<10)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("应因写 deadline 返回，得到 %v", err)
	}

	_ = s.SetWriteDeadline(time.Time{})
	done := make(chan error, 1)
	go func() { _, err := s.Write(make([]byte, 64<<10)); done <- err }()
	time.Sleep(50 * time.Millisecond)
	s.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("流关闭后被挡住的写应返回错误")
		}
	case <-time.After(time.Second):
		t.Fatal("流关闭后写仍阻塞")
	}
}

// 读 deadline 必须能叫醒阻塞的 Read：net/http 的 hijack 依赖这一点。
func TestReadDeadlineWakesBlockedRead(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true})
	s, _ := opener.Open()
	_, _ = acceptor.Accept()

	done := make(chan error, 1)
	go func() { _, err := s.Read(make([]byte, 1)); done <- err }()
	time.Sleep(30 * time.Millisecond)
	_ = s.SetReadDeadline(time.Now().Add(-time.Second))
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SetReadDeadline 没能叫醒阻塞的 Read")
	}
	var ne net.Error
	if !errors.As(os.ErrDeadlineExceeded, &ne) || !ne.Timeout() {
		t.Fatal("deadline 错误必须是 net.Error 且 Timeout()==true")
	}
}

// 回归：线上 v1 的 ping 应答也是 ping，空闲隧道每秒上万帧。
// 新实现无论 v1/v2 模式，空闲帧数都必须只与心跳周期成正比。
func TestIdleTunnelHasNoPingStorm(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%v", v2), func(t *testing.T) {
			// 心跳缩短后 pong 超时放宽：本测试只数心跳帧，不让调度抖动误杀隧道。
			opener, acceptor := muxPair(t, Options{V2: v2, PingInterval: 20 * time.Millisecond, PongTimeout: 500 * time.Millisecond})
			time.Sleep(400 * time.Millisecond) // ≈20 个心跳周期
			for name, m := range map[string]*Mux{"opener": opener, "acceptor": acceptor} {
				st := m.Stats()
				// 每周期每端：发 1 个 ping，v2 再回 1 个 pong。给 3 倍余量。
				if st.FramesOut > 120 || st.FramesIn > 120 {
					t.Fatalf("%s 空闲 400ms 收发了 in=%d out=%d 帧：ping 在回弹", name, st.FramesIn, st.FramesOut)
				}
				if st.FramesOut < 5 {
					t.Fatalf("%s 只发了 %d 帧：心跳没在跑", name, st.FramesOut)
				}
			}
			if v2 {
				if rtt := opener.Stats().RTT; rtt <= 0 || rtt > time.Second {
					t.Fatalf("v2 应测到合理的 RTT，得到 %v", rtt)
				}
			}
		})
	}
}

// 对端静默失联（半开连接）：ReadTimeout 内必须判死，并叫醒所有流。
func TestDeadPeerDetected(t *testing.T) {
	a, b := wsPair(t)
	// b 是个"黑洞"：只读不回，模拟对端进程卡死/网络单向不通。
	go func() {
		for {
			if _, _, err := b.ReadMessage(); err != nil {
				return
			}
		}
	}()
	// 本测试盯的是读超时，pong 超时放宽，确保关闭由 ReadTimeout 触发。
	m := NewWithOptions(a, false, Options{V2: true, PingInterval: 20 * time.Millisecond, PongTimeout: time.Second, ReadTimeout: 150 * time.Millisecond})
	defer m.Close()
	s, err := m.Open()
	if err != nil {
		t.Fatal(err)
	}
	readErr := make(chan error, 1)
	go func() { _, err := s.Read(make([]byte, 1)); readErr <- err }()

	select {
	case <-m.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("对端失联后隧道未在 ReadTimeout 内关闭")
	}
	select {
	case err := <-readErr:
		if err == nil {
			t.Fatal("隧道关闭后阻塞的 Read 应返回错误")
		}
	case <-time.After(time.Second):
		t.Fatal("隧道关闭后 Read 仍阻塞")
	}
	if m.Err() == nil {
		t.Fatal("Err() 应给出关闭原因")
	}
	if _, err := m.Open(); !errors.Is(err, ErrClosed) {
		t.Fatalf("关闭后 Open 应失败，得到 %v", err)
	}
}

// 积压满时对端应立刻收到 RST，而不是无声丢弃后干等。
func TestAcceptBacklogOverflowResets(t *testing.T) {
	opener, _ := muxPair(t, Options{V2: true, AcceptBacklog: 2})
	var streams []*Stream
	for i := 0; i < 5; i++ {
		s, err := opener.Open()
		if err != nil {
			t.Fatal(err)
		}
		streams = append(streams, s)
	}
	reset := 0
	for _, s := range streams[2:] {
		select {
		case <-s.Done():
			reset++
		case <-time.After(time.Second):
		}
	}
	if reset != 3 {
		t.Fatalf("超出积压的 3 条流应被复位，实际 %d", reset)
	}
	eventually(t, time.Second, "opener 流表只剩积压内的 2 条", func() bool { return opener.Stats().Streams == 2 })
}

// 已关闭流的在途数据帧必须被丢弃，不能凭空生成新流（v1 的缺陷）。
func TestLateDataDoesNotCreateGhostStream(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true})
	s, _ := opener.Open()
	peer, _ := acceptor.Accept()
	peer.Close()
	<-s.Done()
	// 绕过 Stream 直接发一帧"迟到"的数据。
	if err := opener.send(frameData, s.id, []byte("late")); err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{})
	go func() {
		if _, err := acceptor.Accept(); err == nil {
			close(accepted)
		}
	}()
	select {
	case <-accepted:
		t.Fatal("迟到的数据帧生成了幽灵流")
	case <-time.After(150 * time.Millisecond):
	}
}

// http.Server 直接跑在隧道上，含 keep-alive 复用与 WebSocket 升级（执行端的真实用法）。
func TestHTTPAndWebSocketOverTunnel(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true})

	up := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/hello", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hi "+r.URL.Query().Get("n")) })
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			mt, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			if c.WriteMessage(mt, append([]byte("echo:"), data...)) != nil {
				return
			}
		}
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(NewListener(acceptor, "tunnel://test"))
	defer srv.Close()

	dial := func(string, string) (net.Conn, error) { return opener.Open() }
	hc := &http.Client{Transport: &http.Transport{Dial: dial}, Timeout: 5 * time.Second}
	for i := 0; i < 3; i++ {
		resp, err := hc.Get(fmt.Sprintf("http://tunnel/hello?n=%d", i))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != fmt.Sprintf("hi %d", i) {
			t.Fatalf("body %q", body)
		}
	}
	if n := opener.Stats().Opened; n != 1 {
		t.Fatalf("3 个顺序请求应复用同一条流（keep-alive），实际建了 %d 条", n)
	}

	d := websocket.Dialer{NetDial: dial, HandshakeTimeout: 3 * time.Second}
	ws, _, err := d.Dial("ws://tunnel/ws", nil)
	if err != nil {
		t.Fatalf("WS 升级经隧道失败：%v", err)
	}
	defer ws.Close()
	for _, msg := range []string{"a", strings.Repeat("b", 100<<10)} {
		if err := ws.WriteMessage(websocket.BinaryMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		_, got, err := ws.ReadMessage()
		if err != nil || string(got) != "echo:"+msg {
			t.Fatalf("ws echo 失败：len=%d err=%v", len(got), err)
		}
	}
}

// ---- 与线上 v1 实现互通（滚动升级的前提）----

func v1FastPing(t *testing.T) {
	old := v1ref.PingInterval
	v1ref.PingInterval = 20 * time.Millisecond
	t.Cleanup(func() { v1ref.PingInterval = old })
}

// 新 relay（Open 方）对旧执行端（Accept 方）。
func TestInteropNewOpenerOldAcceptor(t *testing.T) {
	v1FastPing(t)
	a, b := wsPair(t)
	oldAcc := v1ref.New(b, true)
	defer oldAcc.Close()
	newOpen := NewWithOptions(a, false, Options{PingInterval: 20 * time.Millisecond}) // 握手未协商出 v2
	defer newOpen.Close()

	go func() {
		for {
			s, err := oldAcc.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(s, s); s.Close() }()
		}
	}()

	s, err := newOpen.Open()
	if err != nil {
		t.Fatal(err)
	}
	want := randBytes(t, 300<<10)
	go func() { _, _ = s.Write(want); _ = s.CloseWrite() }()
	got, err := io.ReadAll(s)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("新→旧回显失败：n=%d err=%v", len(got), err)
	}
	s.Close()

	// 关键：新端不回弹，旧端的 ping 风暴就起不来。
	before := newOpen.Stats()
	time.Sleep(400 * time.Millisecond)
	after := newOpen.Stats()
	if d := after.FramesIn - before.FramesIn; d > 120 {
		t.Fatalf("与 v1 对端空闲 400ms 收到 %d 帧：风暴仍在", d)
	}
	select {
	case <-newOpen.Done():
		t.Fatalf("与 v1 对端空闲时隧道被误判失联：%v", newOpen.Err())
	default:
	}
}

// 旧 relay（Open 方）对新执行端（Accept 方）。
func TestInteropOldOpenerNewAcceptor(t *testing.T) {
	v1FastPing(t)
	a, b := wsPair(t)
	oldOpen := v1ref.New(a, false)
	defer oldOpen.Close()
	newAcc := NewWithOptions(b, true, Options{PingInterval: 20 * time.Millisecond})
	defer newAcc.Close()
	echoAccept(newAcc)

	s, err := oldOpen.Open()
	if err != nil {
		t.Fatal(err)
	}
	want := randBytes(t, 300<<10)
	go func() { _, _ = s.Write(want); s.CloseEOF() }()
	got, err := io.ReadAll(s)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("旧→新回显失败：n=%d err=%v", len(got), err)
	}
	s.RST()
	eventually(t, time.Second, "旧端 RST 后新端流表清空", func() bool { return newAcc.Stats().Streams == 0 })

	before := newAcc.Stats()
	time.Sleep(400 * time.Millisecond)
	if d := newAcc.Stats().FramesIn - before.FramesIn; d > 120 {
		t.Fatalf("与 v1 对端空闲 400ms 收到 %d 帧：风暴仍在", d)
	}
}

// 对照组：证明冻结的 v1 副本确实会回弹，上面两个互通测试才有意义。
// 数的是拨号端底层 TCP 的写次数（v1 没有帧计数器）。
func TestV1ReferenceReallyStorms(t *testing.T) {
	v1FastPing(t)
	up := websocket.Upgrader{}
	got := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := up.Upgrade(w, r, nil); err == nil {
			got <- c
		}
	}))
	defer srv.Close()
	var cc *countingConn
	d := websocket.Dialer{NetDial: func(network, addr string) (net.Conn, error) {
		c, err := net.Dial(network, addr)
		cc = &countingConn{Conn: c}
		return cc, err
	}}
	a, _, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	m1 := v1ref.New(a, false)
	m2 := v1ref.New(<-got, true)
	defer m1.Close()
	defer m2.Close()

	time.Sleep(100 * time.Millisecond) // 等首个 ping 发出、回弹开始
	w0 := cc.writes.Load()
	time.Sleep(400 * time.Millisecond)
	d400 := cc.writes.Load() - w0
	t.Logf("v1↔v1 空闲 400ms：拨号端写了 %d 帧（20 个心跳周期，正常应 ≈20）", d400)
	if d400 < 500 {
		t.Fatalf("v1 副本没有表现出回弹（%d 帧）：副本与线上实现不一致，互通测试失去意义", d400)
	}
}

type countingConn struct {
	net.Conn
	writes atomic.Int64
}

func (c *countingConn) Write(p []byte) (int, error) {
	c.writes.Add(1)
	return c.Conn.Write(p)
}

// P2：隧道关闭后 Stats().Streams 必须返回关闭瞬间快照到的流数，
// 而不是被清空的流表（0）——relay 的 DISCONNECT 日志靠它数出
// “这次断开同时杀了几个会话”。
func TestMuxStatsStreamsAtClose(t *testing.T) {
	opener, acceptor := muxPair(t, Options{V2: true})
	echoAccept(acceptor)

	var streams []*Stream
	for i := 0; i < 2; i++ {
		s, err := opener.Open()
		if err != nil {
			t.Fatal(err)
		}
		streams = append(streams, s)
	}
	for _, s := range streams {
		if _, err := s.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, time.Second, "两条流挂上", func() bool { return opener.Stats().Streams == 2 })

	opener.Close()
	if n := opener.Stats().Streams; n != 2 {
		t.Fatalf("关闭后应快照到 2 条流，实际 %d", n)
	}

	// 零流关闭时快照为 0，不凭空造数。
	a2, b2 := wsPair(t)
	m := NewWithOptions(a2, false, Options{})
	n := NewWithOptions(b2, true, Options{})
	m.Close()
	n.Close()
	if got := m.Stats().Streams; got != 0 {
		t.Fatalf("零流关闭应为 0，实际 %d", got)
	}
}
