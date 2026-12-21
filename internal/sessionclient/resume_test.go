package sessionclient

// HIB-WAKE-FIX：跨进程 ResumeFrom 的握手语义。
//
// 两条用例锁死“挂起唤醒只能 attach、不能静默新建”：
//   - 持久凭据（SessionID+ResumeToken）必须出现在首帧 Hello，且不带
//     create CommandID；成功后 Welcome.Resumed=true；
//   - 凭据过期/会话销毁时，服务端的 unknown_session 必须收敛成
//     resume_expired，客户端不得改用 create 再拨一次。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/proto"
)

func wsURLOf(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestPumpResumeFromCarriesPersistedCredentials(t *testing.T) {
	up := websocket.Upgrader{}
	hellos := make(chan proto.Hello, 4)
	stdinData := make(chan string, 4)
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
		f, err := proto.Parse(data)
		if err != nil || f.Type != proto.TypeHello {
			return
		}
		hello, err := proto.ParseHello(f.Data)
		if err != nil {
			return
		}
		hellos <- hello
		_ = ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{
			SessionID: hello.SessionID, ResumeToken: hello.ResumeToken,
			Resumed: true, Protocol: proto.ProtocolVersion, Head: 41, StdinOff: 500,
		}))
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			fr, _ := proto.Parse(data)
			if fr.Type == proto.TypeStdin {
				stdinData <- string(fr.Data)
			}
			if fr.Type == proto.TypeCtrl {
				_ = ws.WriteMessage(websocket.BinaryMessage, proto.ExitFrame(0))
				return
			}
		}
	}))
	defer srv.Close()

	in := NewInput(1 << 20)
	go in.Feed(strings.NewReader("NEW\n")) // 跨进程新输入，接在旧 stdin 偏移之后
	var out syncBuf
	res := Run(context.Background(), Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			c, _, err := websocket.DefaultDialer.Dial(wsURLOf(srv), nil)
			return c, err
		},
		Resume: true, Input: in, Stdout: &out,
		ResumeFrom: &ResumeState{SessionID: "exec-1", ResumeToken: "tok-1", LastSeen: 17},
		BaseDelay:  5 * time.Millisecond, MaxDelay: 20 * time.Millisecond,
	})
	if !res.Exited || res.Code != 0 {
		t.Fatalf("attach 后正常退出失败：%+v", res)
	}
	select {
	case got := <-stdinData:
		if got != "NEW\n" {
			t.Fatalf("attach 后新输入应从旧 stdin 偏移续发，实际 %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("执行端没收到新输入（stdin 偏移没有 rebase）")
	}
	select {
	case h := <-hellos:
		if h.SessionID != "exec-1" || h.ResumeToken != "tok-1" {
			t.Fatalf("首帧应带持久凭据 exec-1/tok-1，实际 %+v", h)
		}
		if h.CommandID != "" {
			t.Fatalf("恢复连接不能带 create CommandID，实际 %q", h.CommandID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("服务端没收到 Hello")
	}
}

func TestPumpTakeoverStdinAckAndOffsetGap(t *testing.T) {
	for _, gap := range []bool{false, true} {
		name := "resume"
		if gap {
			name = "reload"
		}
		t.Run(name, func(t *testing.T) {
			in := NewInput(32)
			in.RebaseTo(100)
			in.Append([]byte("prompt\n"))
			up := websocket.Upgrader{}
			var attaches int
			var mu sync.Mutex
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
				if !hello.StdinAck {
					t.Error("client did not negotiate stdin ACK")
				}
				mu.Lock()
				attaches++
				n := attaches
				mu.Unlock()
				wel := proto.Welcome{Protocol: proto.ProtocolVersion, StdinAck: true, ResumeToken: "token"}
				if n > 1 {
					wel.Resumed, wel.StdinOff = true, uint64(len("load\nprompt\n"))
					if gap {
						wel.StdinOff++
					}
				}
				_ = ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(wel))
				if n == 1 {
					for _, want := range []string{"load\n", "prompt\n"} {
						_, data, err := ws.ReadMessage()
						f, _ := proto.Parse(data)
						if err != nil || f.Type != proto.TypeStdin || string(f.Data) != want {
							t.Errorf("stdin = %q, %v; want %q", f.Data, err, want)
							return
						}
					}
					if got := in.Base(); got != 100 {
						t.Errorf("before ACK base = %d; want 100", got)
					}
					_ = ws.WriteMessage(websocket.BinaryMessage, proto.StdinAckFrame(wel.StdinOff+uint64(len("load\nprompt\n"))))
					return
				}
				if !gap {
					_ = ws.WriteMessage(websocket.BinaryMessage, proto.ExitFrame(0))
				}
				_ = ws.SetReadDeadline(time.Now().Add(time.Second))
				if _, data, err := ws.ReadMessage(); err == nil {
					t.Errorf("unexpected replay: %q", data)
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			res := Run(ctx, Config{
				Dial: func(ctx context.Context) (*websocket.Conn, error) {
					ws, _, err := websocket.DefaultDialer.DialContext(ctx, wsURLOf(srv), nil)
					return ws, err
				},
				Resume: true, StdinBase: 100, Input: in, Retain: 1,
				Takeover:  func(tio TakeoverIO) error { return tio.WriteLine([]byte("load")) },
				BaseDelay: time.Millisecond, MaxAttempts: 3,
			})
			if got := in.Base(); got != 107 {
				t.Fatalf("after ACK base = %d; want 107", got)
			}
			if gap {
				if res.ErrorCode != "stdin_offset_gap" || !res.Migratable || res.Fallback {
					t.Fatalf("expected full reload result: %+v", res)
				}
			} else if !res.Exited || res.Code != 0 {
				t.Fatalf("expected resumed exit: %+v", res)
			}
		})
	}
}

func TestPumpResumeFromUnknownSessionFailsExplicitly(t *testing.T) {
	up := websocket.Upgrader{}
	var mu sync.Mutex
	dials := 0
	var lastHello proto.Hello
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		mu.Lock()
		dials++
		mu.Unlock()
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		f, _ := proto.Parse(data)
		hello, _ := proto.ParseHello(f.Data)
		mu.Lock()
		lastHello = hello
		mu.Unlock()
		_ = ws.WriteMessage(websocket.BinaryMessage, proto.WelcomeFrame(proto.Welcome{
			Resync: true, Reason: "unknown_session", Protocol: proto.ProtocolVersion,
		}))
	}))
	defer srv.Close()

	in := NewInput(1 << 20)
	go in.Feed(strings.NewReader(""))
	var out syncBuf
	res := Run(context.Background(), Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			c, _, err := websocket.DefaultDialer.Dial(wsURLOf(srv), nil)
			return c, err
		},
		Resume: true, Input: in, Stdout: &out, Stderr: io.Discard,
		ResumeFrom: &ResumeState{SessionID: "exec-dead", ResumeToken: "tok-dead"},
		BaseDelay:  5 * time.Millisecond, MaxDelay: 20 * time.Millisecond,
	})
	if res.Exited {
		t.Fatalf("会话销毁应显式失败，不能返回“成功”：%+v", res)
	}
	if res.ErrorCode != "resume_expired" {
		t.Fatalf("错误码应为 resume_expired，实际 %+v reason=%s", res, res.Reason)
	}
	mu.Lock()
	n := dials
	h := lastHello
	mu.Unlock()
	if n != 1 {
		t.Fatalf("凭据被拒后不得再拨一次新建会话，实际 dial=%d", n)
	}
	if h.SessionID != "exec-dead" || h.ResumeToken != "tok-dead" || h.CommandID != "" {
		t.Fatalf("拒绝路径仍应只发 attach Hello，实际 %+v", h)
	}
}
