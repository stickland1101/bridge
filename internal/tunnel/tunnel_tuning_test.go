package tunnel

import (
	"errors"
	"fmt"
	"io"
	"testing"
	"time"
)

// 默认旗标/零值 Options 必须保持改前的窗口、心跳与早期授信行为；
// pong 超时默认 3× 心跳间隔（RELAY-STREAMDROP-1808：1× 时单次 PONG
// 迟到即杀整条隧道，在被节流的共享机上持续制造 STREAM-DROP）。
func TestOptionsDefaultsLockExistingBehavior(t *testing.T) {
	o := Options{}.withDefaults()
	if o.Window != DefaultWindow {
		t.Fatalf("默认窗口 %d，want %d", o.Window, DefaultWindow)
	}
	if o.PingInterval != DefaultPingInterval {
		t.Fatalf("默认心跳 %s，want %s", o.PingInterval, DefaultPingInterval)
	}
	if o.PongTimeout != DefaultPongTimeout {
		t.Fatalf("默认 pong 超时 %s，want 3×心跳 %s", o.PongTimeout, 3*DefaultPingInterval)
	}
	if o.DisableEarlyWindowUpdate {
		t.Fatal("默认必须开启早期 WindowUpdate（改前行为）")
	}
	if o.ReadTimeout != DefaultReadTimeout || o.WriteTimeout != DefaultWriteTimeout || o.AcceptBacklog != DefaultAcceptBacklog {
		t.Fatalf("其它默认被改动：%+v", o)
	}

	short := Options{PingInterval: 20 * time.Millisecond}.withDefaults()
	if short.PongTimeout != 60*time.Millisecond {
		t.Fatalf("pong 超时未跟随 3×心跳：%s，want 60ms", short.PongTimeout)
	}

	custom := Options{
		Window: 1 << 20, PingInterval: time.Second, PongTimeout: 2 * time.Second,
		DisableEarlyWindowUpdate: true, ReadTimeout: 3 * time.Second,
		WriteTimeout: 4 * time.Second, AcceptBacklog: 7,
	}.withDefaults()
	if custom.Window != 1<<20 || custom.PingInterval != time.Second || custom.PongTimeout != 2*time.Second ||
		!custom.DisableEarlyWindowUpdate || custom.ReadTimeout != 3*time.Second ||
		custom.WriteTimeout != 4*time.Second || custom.AcceptBacklog != 7 {
		t.Fatalf("显式配置被默认值覆盖：%+v", custom)
	}
}

func streamCredit(s *Stream) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credit
}

func streamUnacked(s *Stream) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unacked
}

// 早期授信默认开：读到半窗就回 WINDOW；关掉后只在读空缓冲时回。
func TestEarlyWindowUpdateToggle(t *testing.T) {
	const window = 1024
	for _, tc := range []struct {
		name      string
		disable   bool
		firstRead int // 第一次读的字节数
		wantHold  int // 第一次读后仍未归还的字节数
		lastRead  int // 第二次读的字节数（0 表示已读完）
	}{
		{name: "early-on", disable: false, firstRead: 512, wantHold: 0},
		{name: "early-off", disable: true, firstRead: 256, wantHold: 256, lastRead: 256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 心跳拉长：本测试只数 WINDOW，不想让 PING/PONG 干扰计数。
			opt := Options{V2: true, Window: window, PingInterval: time.Hour}
			opt.DisableEarlyWindowUpdate = tc.disable
			opener, acceptor := muxPair(t, opt)

			s, err := opener.Open()
			if err != nil {
				t.Fatal(err)
			}
			peer, err := acceptor.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			defer peer.Close()

			payload := make([]byte, window/2)
			for i := range payload {
				payload[i] = byte(i)
			}
			if _, err := s.Write(payload); err != nil {
				t.Fatal(err)
			}

			// early-on：一次读满半窗，应立即触发授信；
			// early-off：只读一半，缓冲未空，不应提前授信。
			first := make([]byte, tc.firstRead)
			if _, err := io.ReadFull(peer, first); err != nil {
				t.Fatal(err)
			}
			if tc.disable {
				// 未读空时不能提前归还，给对端一点时间确认没有 WINDOW 发来。
				time.Sleep(50 * time.Millisecond)
			}
			eventually(t, time.Second, "接收端 unacked 符合预期", func() bool {
				return streamUnacked(peer) == tc.wantHold
			})
			if tc.disable {
				if got := streamCredit(s); got != window-window/2 {
					t.Fatalf("关闭早期授信后不应提前回信用，credit=%d", got)
				}
			}

			// early-off 模式下读完剩余数据后必须归还全部信用，否则发送端永久卡死。
			if tc.lastRead > 0 {
				rest := make([]byte, tc.lastRead)
				if _, err := io.ReadFull(peer, rest); err != nil {
					t.Fatal(err)
				}
			}
			eventually(t, time.Second, "读空后信用归还", func() bool {
				return streamCredit(s) == window
			})
			if got := streamUnacked(peer); got != 0 {
				t.Fatalf("读空后 unacked=%d，want 0", got)
			}
		})
	}
}

// v2 心跳有 pong 超时：对端只读不回 PONG 时，隧道应在 PongTimeout 后关闭，
// 而不是等到读超时。
func TestPongTimeoutClosesSilentV2Peer(t *testing.T) {
	a, b := wsPair(t)
	// 黑洞：一直读（读 deadline 会一直被刷新），但绝不发 PONG。
	go func() {
		for {
			if _, _, err := b.ReadMessage(); err != nil {
				return
			}
		}
	}()
	m := NewWithOptions(a, false, Options{
		V2: true, PingInterval: 20 * time.Millisecond, PongTimeout: 80 * time.Millisecond,
		ReadTimeout: 3 * time.Second,
	})
	defer m.Close()

	select {
	case <-m.Done():
	case <-time.After(time.Second):
		t.Fatal("对端不回 PONG 时隧道未按 pong 超时关闭")
	}
	if !errors.Is(m.Err(), ErrPongTimeout) {
		t.Fatalf("关闭原因应为 pong 超时，得到 %v", m.Err())
	}
}

// 健康的 v2 隧道不能被 pong 超时误杀：PONG 正常回来时持续保活。
func TestHealthyV2TunnelSurvivesPongTimeout(t *testing.T) {
	opener, acceptor := muxPair(t, Options{
		V2: true, PingInterval: 20 * time.Millisecond, PongTimeout: 80 * time.Millisecond,
	})
	echoAccept(acceptor)

	s, err := opener.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := []byte(fmt.Sprintf("keepalive-%d", time.Now().UnixNano()))
	if _, err := s.Write(want); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(s)
	if err != nil || string(got) != string(want) {
		t.Fatalf("回显失败：got %q err=%v", got, err)
	}

	// 跨多个 pong 超时窗口持续空闲，隧道都不能被错杀。
	const idle = 400 * time.Millisecond
	time.Sleep(idle)
	select {
	case <-opener.Done():
		t.Fatalf("健康隧道被 pong 超时误杀：%v", opener.Err())
	case <-acceptor.Done():
		t.Fatalf("健康隧道（接受端）被 pong 超时误杀：%v", acceptor.Err())
	default:
	}
	if rtt := opener.Stats().RTT; rtt <= 0 || rtt > time.Second {
		t.Fatalf("PONG 应持续更新 RTT，得到 %v", rtt)
	}
}

// v1 不期待 PONG，即便显式给了很短的 pong 超时也不能误杀互通隧道。
func TestV1IgnoresPongTimeout(t *testing.T) {
	a, b := wsPair(t)
	opt := Options{PingInterval: 20 * time.Millisecond, PongTimeout: 20 * time.Millisecond, ReadTimeout: time.Second}
	m1 := NewWithOptions(a, false, opt)
	m2 := NewWithOptions(b, true, opt)
	defer m1.Close()
	defer m2.Close()

	time.Sleep(200 * time.Millisecond) // ≈10 个 ping 周期
	select {
	case <-m1.Done():
		t.Fatalf("v1 隧道不应要求 PONG：%v", m1.Err())
	case <-m2.Done():
		t.Fatalf("v1 隧道不应要求 PONG：%v", m2.Err())
	default:
	}
}
