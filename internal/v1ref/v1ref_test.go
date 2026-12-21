package v1ref

// 注意：本包是线上 v1 隧道的冻结副本，只用于互通回测。
// 测试只验证行为，不修 bug（包注释有言在先）。

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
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

// muxPair 返回 (client, server)：client 端 Open、server 端 Accept。
func muxPair(t testing.TB) (*Mux, *Mux) {
	t.Helper()
	a, b := wsPair(t)
	client := New(a, false)
	server := New(b, true)
	t.Cleanup(func() { client.Close(); server.Close() })
	return client, server
}

func fastPing(t testing.TB) {
	t.Helper()
	old := PingInterval
	PingInterval = 20 * time.Millisecond
	t.Cleanup(func() { PingInterval = old })
}

func frame(t byte, id uint32, payload []byte) []byte {
	buf := make([]byte, 5+len(payload))
	buf[0] = t
	binary.BigEndian.PutUint32(buf[1:5], id)
	copy(buf[5:], payload)
	return buf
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

// readFrame 等下一个指定类型的帧，跳过其他帧（如 ping）。
func readFrame(t testing.TB, c *websocket.Conn, wantType byte, timeout time.Duration) (uint32, []byte) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(timeout))
	for {
		mt, data, err := c.ReadMessage()
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if mt != websocket.BinaryMessage || len(data) < 5 {
			continue
		}
		if data[0] != wantType {
			continue
		}
		return binary.BigEndian.Uint32(data[1:5]), data[5:]
	}
}

func fakeMux() *Mux { return &Mux{done: make(chan struct{})} }

// ---- Stream：不走网络的纯单元测试 ----

func TestStreamReadWriteBuffering(t *testing.T) {
	s := newStream(fakeMux(), 1)
	s.push(nil)
	s.push([]byte{})
	s.push([]byte("hello world"))

	buf := make([]byte, 5)
	if n, err := s.Read(buf); err != nil || string(buf[:n]) != "hello" {
		t.Fatalf("first Read = %q, %v", buf[:n], err)
	}
	rest := make([]byte, 16)
	if n, err := s.Read(rest); err != nil || string(rest[:n]) != " world" {
		t.Fatalf("second Read = %q, %v", rest[:n], err)
	}
	// 缓冲区读空后，无数据时按 deadline 返回。
	_ = s.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := s.Read(rest); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("drained Read = %v, want ErrDeadlineExceeded", err)
	}
}

func TestStreamReadPartialThenEOF(t *testing.T) {
	s := newStream(fakeMux(), 1)
	s.push([]byte("abc"))
	s.markEOF()

	buf := make([]byte, 2)
	if n, err := s.Read(buf); err != nil || string(buf[:n]) != "ab" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	if n, err := s.Read(buf); err != nil || string(buf[:n]) != "c" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	if _, err := s.Read(buf); !errors.Is(err, io.EOF) {
		t.Fatalf("after EOF Read = %v, want io.EOF", err)
	}
	if _, err := s.Read(buf); !errors.Is(err, io.EOF) {
		t.Fatalf("second EOF Read = %v, want io.EOF", err)
	}
}

func TestStreamEmptyPushDeliversNothing(t *testing.T) {
	s := newStream(fakeMux(), 1)
	s.push(nil)
	_ = s.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := s.Read(make([]byte, 4)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Read = %v, want ErrDeadlineExceeded", err)
	}
}

func TestStreamReadDeadline(t *testing.T) {
	s := newStream(fakeMux(), 1)
	// 已过期的 deadline 立刻返回。
	_ = s.SetReadDeadline(time.Now().Add(-time.Second))
	if _, err := s.Read(make([]byte, 4)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expired deadline Read = %v, want ErrDeadlineExceeded", err)
	}
	// 未来的 deadline 下数据到达仍可读出。
	_ = s.SetReadDeadline(time.Now().Add(2 * time.Second))
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.push([]byte("late"))
	}()
	buf := make([]byte, 4)
	if n, err := s.Read(buf); err != nil || string(buf[:n]) != "late" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	// SetDeadline / SetWriteDeadline 是 no-op 式成功。
	if err := s.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatalf("SetDeadline: %v", err)
	}
	if err := s.SetWriteDeadline(time.Now()); err != nil {
		t.Fatalf("SetWriteDeadline: %v", err)
	}
}

func TestStreamReadClosedMux(t *testing.T) {
	m := fakeMux()
	s := newStream(m, 1)
	close(m.done)
	if _, err := s.Read(make([]byte, 4)); !errors.Is(err, ErrClosed) {
		t.Fatalf("Read = %v, want ErrClosed", err)
	}
	if _, err := s.Write([]byte("x")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Write = %v, want ErrClosed", err)
	}
}

func TestStreamMarkClosedReturnsBufferedThenEOF(t *testing.T) {
	s := newStream(fakeMux(), 1)
	s.push([]byte("x"))
	s.markClosed()
	buf := make([]byte, 4)
	if n, err := s.Read(buf); err != nil || string(buf[:n]) != "x" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	if _, err := s.Read(buf); !errors.Is(err, io.EOF) {
		t.Fatalf("after markClosed Read = %v, want io.EOF", err)
	}
	// 空流直接 EOF。
	s2 := newStream(fakeMux(), 2)
	s2.markClosed()
	if _, err := s2.Read(buf); !errors.Is(err, io.EOF) {
		t.Fatalf("empty closed Read = %v, want io.EOF", err)
	}
}

func TestStreamAddrs(t *testing.T) {
	s := newStream(fakeMux(), 1)
	for _, a := range []interface{ Network() string }{s.LocalAddr(), s.RemoteAddr()} {
		if a.Network() != "tunnel" {
			t.Fatalf("Network() = %q, want tunnel", a.Network())
		}
	}
	if s.LocalAddr().String() != "tunnel" || s.RemoteAddr().String() != "tunnel" {
		t.Fatalf("addrs = %q / %q", s.LocalAddr(), s.RemoteAddr())
	}
}

// ---- Mux：真实 WS 对子 ----

func TestMuxRoundTrip(t *testing.T) {
	client, server := muxPair(t)

	cs, err := client.Open()
	if err != nil {
		t.Fatal(err)
	}
	ss, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = cs.SetReadDeadline(time.Now().Add(5 * time.Second))
	_ = ss.SetReadDeadline(time.Now().Add(5 * time.Second))

	// client -> server 半关闭回显。
	go func() {
		_, _ = cs.Write([]byte("ping"))
		cs.CloseEOF()
	}()
	got, err := io.ReadAll(ss)
	if err != nil || string(got) != "ping" {
		t.Fatalf("server got %q, err %v", got, err)
	}
	go func() {
		_, _ = ss.Write([]byte("pong"))
		ss.CloseEOF()
	}()
	got, err = io.ReadAll(cs)
	if err != nil || string(got) != "pong" {
		t.Fatalf("client got %q, err %v", got, err)
	}
	cs.Close()
	ss.Close()
}

func TestMuxLargeRoundTrip(t *testing.T) {
	client, server := muxPair(t)
	cs, err := client.Open()
	if err != nil {
		t.Fatal(err)
	}
	ss, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = cs.SetReadDeadline(time.Now().Add(10 * time.Second))
	_ = ss.SetReadDeadline(time.Now().Add(10 * time.Second))

	want := bytes.Repeat([]byte("abcdefgh"), 32<<10) // 256 KiB：跨多帧
	go func() {
		_, _ = cs.Write(want)
		cs.CloseEOF()
	}()
	got, err := io.ReadAll(ss)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("large round trip: got %d bytes, err %v", len(got), err)
	}
}

func TestMuxOpenAllocIDs(t *testing.T) {
	// client 侧 Open 的帧 id 是奇数，server 侧是偶数（alloc 的 ±1 约定）。
	a, b := wsPair(t)
	client := New(a, false)
	defer client.Close()
	s, err := client.Open()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := readFrame(t, b, frameOpen, 2*time.Second)
	if id%2 != 1 {
		t.Fatalf("client Open id = %d, want odd", id)
	}
	if _, err := s.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	id2, payload := readFrame(t, b, frameData, 2*time.Second)
	if id2 != id || string(payload) != "data" {
		t.Fatalf("data frame id=%d payload=%q, want id=%d payload=data", id2, payload, id)
	}

	// server 侧 Open：偶数 id。
	c2, s2 := wsPair(t)
	server := New(s2, true)
	defer server.Close()
	if _, err := server.Open(); err != nil {
		t.Fatal(err)
	}
	id3, _ := readFrame(t, c2, frameOpen, 2*time.Second)
	if id3%2 != 0 {
		t.Fatalf("server Open id = %d, want even", id3)
	}
}

func TestMuxPingExchange(t *testing.T) {
	fastPing(t)
	a, b := wsPair(t)
	m := New(a, false)
	defer m.Close()

	// 保活 ping 会周期性发出。
	_, _ = readFrame(t, b, framePing, time.Second)
	// 对端发来的 ping 会被回弹一个 ping。
	if err := b.WriteMessage(websocket.BinaryMessage, frame(framePing, 0, nil)); err != nil {
		t.Fatal(err)
	}
	_, _ = readFrame(t, b, framePing, time.Second)
}

func TestReadLoopIgnoresJunkAndLateData(t *testing.T) {
	a, b := wsPair(t)
	server := New(b, true)
	defer server.Close()

	// 文本帧与不足 5 字节的二进制帧应被忽略，隧道保持可用。
	if err := a.WriteMessage(websocket.TextMessage, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := a.WriteMessage(websocket.BinaryMessage, []byte{0x01, 0x02}); err != nil {
		t.Fatal(err)
	}
	// open 帧自带初始数据。
	if err := a.WriteMessage(websocket.BinaryMessage, frame(frameOpen, 7, []byte("hi"))); err != nil {
		t.Fatal(err)
	}
	s, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = s.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 8)
	n, err := s.Read(buf)
	if err != nil || string(buf[:n]) != "hi" {
		t.Fatalf("open payload Read = %q, %v", buf[:n], err)
	}
	// 首个数据帧早于 open 帧到达：server 兜底建流。
	if err := a.WriteMessage(websocket.BinaryMessage, frame(frameData, 9, []byte("early"))); err != nil {
		t.Fatal(err)
	}
	s2, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = s2.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err = s2.Read(buf)
	if err != nil || string(buf[:n]) != "early" {
		t.Fatalf("late-data Read = %q, %v", buf[:n], err)
	}
	// 未知类型帧不影响隧道。
	if err := a.WriteMessage(websocket.BinaryMessage, frame(0x7f, 9, []byte("?"))); err != nil {
		t.Fatal(err)
	}
}

func TestMuxRST(t *testing.T) {
	client, server := muxPair(t)
	cs, err := client.Open()
	if err != nil {
		t.Fatal(err)
	}
	ss, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = ss.SetReadDeadline(time.Now().Add(2 * time.Second))
	cs.RST()
	if _, err := ss.Read(make([]byte, 4)); !errors.Is(err, io.EOF) {
		t.Fatalf("after RST Read = %v, want io.EOF", err)
	}
	eventually(t, 2*time.Second, "RST 后 server 流表清空", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.streams) == 0
	})
}

func TestMuxClose(t *testing.T) {
	client, server := muxPair(t)
	// 双关 Close 安全（sync.Once）。
	client.Close()
	client.Close()
	if _, err := client.Open(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Open after Close = %v, want ErrClosed", err)
	}
	select {
	case <-client.Done():
	default:
		t.Fatal("Done not closed after Close")
	}
	server.Close()
	if _, err := server.Accept(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Accept after Close = %v, want ErrClosed", err)
	}
}

func TestMuxOpenFailsAfterPeerGone(t *testing.T) {
	a, b := wsPair(t)
	client := New(a, false)
	defer client.Close()
	_ = b.Close()
	eventually(t, 5*time.Second, "对端断开后 Open 失败", func() bool {
		_, err := client.Open()
		return err != nil
	})
}
