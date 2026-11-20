package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/proto"
)

func TestSeqDeduper(t *testing.T) {
	var d seqDeduper
	// 旧 server 无 Seq 帧：总是输出，不推进 seen。
	if emit, _ := d.take(); !emit {
		t.Fatal("无 Seq 应输出")
	}
	// 新帧 seq=5：输出。
	d.onSeq(5)
	if emit, seq := d.take(); !emit || seq != 5 {
		t.Fatalf("seq=5 应输出: emit=%v seq=%d", emit, seq)
	}
	// 重放的 seq=3（已过时）：跳过。
	d.onSeq(3)
	if emit, _ := d.take(); emit {
		t.Fatal("seq=3<=5 重放帧应跳过")
	}
	// 新帧 seq=6：输出。
	d.onSeq(6)
	if emit, seq := d.take(); !emit || seq != 6 {
		t.Fatalf("seq=6 应输出: emit=%v seq=%d", emit, seq)
	}
}

// 集成测试：模拟 server 两次连接。第一次发 seq1+数据A 后关闭；重连时 server
// 从 server 端看到 Hello.last_seen=1，回放 seq1(旧A，应被去重)+seq2+数据B+exit。
// 客户端最终输出应恰好是 "AB"（旧 A 不重复）。
func TestResilientPumpReconnectDedup(t *testing.T) {
	var mu sync.Mutex
	attempt := 0
	upgrader := websocket.Upgrader{}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		mu.Lock()
		attempt++
		n := attempt
		mu.Unlock()

		// 读 Hello。
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		hello, err := proto.ParseHello(data[1:])
		if err != nil {
			return
		}
		conn.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{
			SessionID: "s1", ResumeToken: "tok", Resumed: n > 1, Head: 2,
		}))

		if n == 1 {
			// 第一次：seq=1 + A，然后异常断开。
			conn.WriteMessage(websocket.BinaryMessage, proto.SeqFrame(1))
			conn.WriteMessage(websocket.BinaryMessage, proto.New(proto.TypeStdout, []byte("A")))
			time.Sleep(50 * time.Millisecond)
			return
		}
		// 第二次重连：验证 client 带回了 last_seen=1。
		if hello.LastSeen != 1 {
			t.Errorf("重连 last_seen 应为 1, got %d", hello.LastSeen)
		}
		// 回放 seq=1（旧A，应被去重）+ seq=2 (B) + exit。
		conn.WriteMessage(websocket.BinaryMessage, proto.SeqFrame(1))
		conn.WriteMessage(websocket.BinaryMessage, proto.New(proto.TypeStdout, []byte("A")))
		conn.WriteMessage(websocket.BinaryMessage, proto.SeqFrame(2))
		conn.WriteMessage(websocket.BinaryMessage, proto.New(proto.TypeStdout, []byte("B")))
		conn.WriteMessage(websocket.BinaryMessage, proto.ExitFrame(0))
		time.Sleep(100 * time.Millisecond)
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	var out strings.Builder
	var outMu sync.Mutex
	p := &resilientPump{
		dial: func(ctx context.Context) (*websocket.Conn, error) {
			c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			return c, err
		},
		stdinBuf: newStdinBuffer(1 << 20),
		emit: func(kind byte, data []byte) {
			outMu.Lock()
			out.Write(data)
			outMu.Unlock()
		},
		logf: func(string, ...any) {},
		cfg: resilientConfig{
			MaxAttempts: 5, MaxTotalWait: 10 * time.Second,
			BaseDelay: 10 * time.Millisecond, MaxDelay: 50 * time.Millisecond,
		},
	}
	res := p.run(context.Background())
	if res.Code != 0 {
		t.Fatalf("应正常退出 code=0, got %d fallback=%v", res.Code, res.Fallback)
	}
	outMu.Lock()
	got := out.String()
	outMu.Unlock()
	if got != "AB" {
		t.Fatalf("输出应为 AB（旧A去重）, got %q", got)
	}
	if attempt < 2 {
		t.Fatalf("应至少重连 2 次, got %d", attempt)
	}
}

// 从未成功输出且重连耗尽 -> fallback=true。
func TestResilientPumpFallbackWhenNoOutput(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn.Close() // 立刻断开，永不输出
	}))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	p := &resilientPump{
		dial: func(ctx context.Context) (*websocket.Conn, error) {
			c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			return c, err
		},
		stdinBuf: newStdinBuffer(1 << 20),
		emit:     func(byte, []byte) {},
		logf:     func(string, ...any) {},
		cfg: resilientConfig{
			MaxAttempts: 3, MaxTotalWait: time.Second,
			BaseDelay: 1 * time.Millisecond, MaxDelay: 5 * time.Millisecond,
		},
	}
	res := p.run(context.Background())
	if !res.Fallback {
		t.Fatal("无输出且重连耗尽应 fallback=true")
	}
}
