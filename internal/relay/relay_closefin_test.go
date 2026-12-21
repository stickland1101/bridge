package relay

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// rawPeer 注册一个裸执行端（不经 http.Server），由 handler 精确控制单流
// 是正常 FIN 关闭还是异常 RST。closeFIN 用于模拟旧执行端（false）与新端（true）。
func rawPeer(t *testing.T, f *fixture, runID, idKey string, closeFIN bool, handler func(*tunnel.Stream)) (*tunnel.Mux, string) {
	t.Helper()
	ack, ws := registerRawCloseFIN(t, f, runID, idKey, closeFIN)
	opt := fastPingOptions()
	opt.V2 = strings.Contains(ack, "mux=2")
	m := tunnel.NewWithOptions(ws, true, opt)
	t.Cleanup(func() { m.Close() })
	go func() {
		for {
			st, err := m.Accept()
			if err != nil {
				return
			}
			go handler(st)
		}
	}()
	f.waitAgents(1)
	return m, ack
}

func rawHTTPRequest(backend string, t *testing.T) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", backend, time.Second)
	if err != nil {
		t.Fatalf("dial backend: %v", err)
	}
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.ReadAll(conn)
	_ = conn.Close()
}

func waitStreamDrops(t *testing.T, f *fixture, want uint64) StreamDropStats {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := f.rs.StreamDropStats(); st.Total >= want {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待 StreamDrops>=%d 超时：%+v\n%s", want, f.rs.StreamDropStats(), f.logs.dump())
	return StreamDropStats{}
}

// 新执行端声明 close_fin 后：正常关闭走 FIN，不计 drop；/v1/agents 透出
// close_fin 便于滚动升级验收；注册日志也带能力位。
func TestCloseFINPeerNormalCloseIsNotDropAndExposed(t *testing.T) {
	f := newFixture(t, Config{})
	_, ack := rawPeer(t, f, "run-fin-normal", "key-fin-normal", true, func(st *tunnel.Stream) {
		buf := make([]byte, 1024)
		_, _ = st.Read(buf)
		_, _ = st.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		_ = st.Close()
	})
	waitLogCount(t, f, "REGISTER OK name=agent", 1)
	if !strings.Contains(ack, "mux=2") {
		t.Fatalf("新端注册 ack 应协商 mux=2，得到 %q", ack)
	}
	if !strings.Contains(f.logs.find("REGISTER OK name=agent"), "close_fin=true") {
		t.Fatalf("REGISTER OK 应带 close_fin=true：%s", f.logs.find("REGISTER OK name=agent"))
	}
	ag := f.rs.Agents()
	if len(ag) != 1 || !ag[0].CloseFIN {
		t.Fatalf("/v1/agents 应透出 close_fin=true：%+v", ag)
	}
	resp, err := http.Get(f.httpURL + "/v1/agents")
	if err != nil {
		t.Fatalf("GET /v1/agents: %v", err)
	}
	defer resp.Body.Close()
	var view struct {
		Agents []map[string]any `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatalf("decode /v1/agents: %v", err)
	}
	if len(view.Agents) != 1 || view.Agents[0]["close_fin"] != true {
		t.Fatalf("/v1/agents JSON 缺 close_fin=true：%+v", view.Agents)
	}

	rawHTTPRequest(f.backend, t)
	waitNoDrops := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(waitNoDrops) {
		if drops := f.rs.StreamDrops(); drops != 0 {
			t.Fatalf("FIN 正常关闭不应计 drop：%d\n%s", drops, f.logs.dump())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.logs.count("RELAY-STREAM-DROP"); n != 0 {
		t.Fatalf("FIN 正常关闭不应记 RELAY-STREAM-DROP：%d\n%s", n, f.logs.dump())
	}
}

// 同一异常 RST：旧端无 close_fin 声明按兼容 remote-rst（可限频）；
// 新端已声明 close_fin 却仍 RST，判为真异常 remote-reset，逐条可见且不抑制。
func TestCloseFINAwareResetClassification(t *testing.T) {
	cases := []struct {
		name      string
		closeFIN  bool
		wantClass string
		wantLog   string
	}{
		{"legacy-rst", false, "remote-rst", "class=remote-rst err=<nil>"},
		{"fin-peer-rst", true, "remote-reset", "class=remote-reset err=peer sent RST despite close_fin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, Config{})
			rawPeer(t, f, "run-"+tc.name, "key-"+tc.name, tc.closeFIN, func(st *tunnel.Stream) {
				buf := make([]byte, 1024)
				_, _ = st.Read(buf)
				st.RST() // 不发 FIN，直接异常复位
			})
			if got := f.rs.Agents()[0].CloseFIN; got != tc.closeFIN {
				t.Fatalf("close_fin=%v want %v", got, tc.closeFIN)
			}
			rawHTTPRequest(f.backend, t)
			st := waitStreamDrops(t, f, 1)
			if st.ByClass[tc.wantClass] != 1 || st.Total != 1 {
				t.Fatalf("drop stats=%+v want class=%s total=1\n%s", st, tc.wantClass, f.logs.dump())
			}
			if st.LogSuppressed != 0 {
				t.Fatalf("首条不应被抑制：%+v", st)
			}
			waitLogCount(t, f, tc.wantLog, 1)
			if !tc.closeFIN {
				// 旧端同一窗口内再来 10 次，仍按 remote-rst 限频，不撑爆日志。
				for i := 0; i < 10; i++ {
					f.rs.noteStreamDrop("remote-rst")
					f.rs.streamDrop("agent", nil, "remote-rst", nil)
				}
				if got := f.rs.StreamDropStats().LogSuppressed; got != 10 {
					t.Fatalf("旧端 remote-rst 应被窗口抑制 10 次，实际 %d", got)
				}
			}
		})
	}
}

// Dial 是真实执行端注册路径：必须声明 close_fin=true，且新端 http.Server
// 正常请求结束（Stream.Close 先 FIN）不应产生任何 STREAM-DROP。
func TestDialAdvertisesCloseFINAndNormalRequestsNoDrop(t *testing.T) {
	f := newFixture(t, Config{})
	f.executor(echoHandler())
	waitLogCount(t, f, "REGISTER OK name=agent", 1)
	ag := f.rs.Agents()
	if len(ag) != 1 || !ag[0].CloseFIN {
		t.Fatalf("Dial 注册应声明并透出 close_fin=true：%+v", ag)
	}
	for i := 0; i < 5; i++ {
		if code, body := f.get("/ping"); code != 200 || body != "pong" {
			t.Fatalf("GET /ping = %d %q", code, body)
		}
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if st := f.rs.StreamDropStats(); st.Total != 0 {
			t.Fatalf("正常请求完成不应产生 drop：%+v\n%s", st, f.logs.dump())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
