package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// 分类映射（RELAY-STREAMDROP-1808）：只有 remote-rst（执行端正常关流）
// 可抑制；tunnel-closed / local-overflow / local-abort 一律逐条可见。
// local-overflow 过去与 remote-rst 同为 err=nil 被抑制 5 分钟，是本
// 分类修复的核心回归点。
func TestStreamDropClassMapping(t *testing.T) {
	boom := errors.New("pong timeout")
	cases := []struct {
		name       string
		reason     tunnel.TermReason
		muxErr     error
		wantClass  string
		wantErrNil bool
		wantSupp   bool
	}{
		{"remote-rst", tunnel.TermRemoteRST, nil, "remote-rst", true, true},
		// RST 已先发生时隧道恰好也死了：按先因归类，不误报 tunnel-closed。
		{"remote-rst-wins-race", tunnel.TermRemoteRST, boom, "remote-rst", true, true},
		// 正常 FIN/本端正常 Close 不是故障；handleConn 在计数前就会跳过，
		// 这里只锁定分类函数不会把二者误报成 tunnel-closed。
		{"remote-close", tunnel.TermRemoteClose, nil, "remote-close", true, false},
		{"local-close", tunnel.TermLocalClose, nil, "local-close", true, false},
		{"tunnel-closed", tunnel.TermTunnelClosed, boom, "tunnel-closed", false, false},
		{"local-overflow", tunnel.TermLocalOverflow, nil, "local-overflow", true, false},
		{"local-abort", tunnel.TermLocalAbort, nil, "local-abort", true, false},
		{"accept-backlog", tunnel.TermAcceptBacklog, nil, "accept-backlog", true, false},
		{"unknown-with-muxerr", tunnel.TermNone, boom, "tunnel-closed", false, false},
		{"unknown", tunnel.TermNone, nil, "unknown", true, false},
	}
	for _, tc := range cases {
		class, err := streamDropClass(tc.reason, tc.muxErr)
		if class != tc.wantClass {
			t.Errorf("%s: class=%q want %q", tc.name, class, tc.wantClass)
		}
		if (err == nil) != tc.wantErrNil {
			t.Errorf("%s: err=%v wantNil=%v", tc.name, err, tc.wantErrNil)
		}
		if got := streamDropSuppressible(class); got != tc.wantSupp {
			t.Errorf("%s: suppressible=%v want %v", tc.name, got, tc.wantSupp)
		}
	}
}

// 对端能力维度：只有 FIN-capable 对端发 RST 才能判定为真异常，绝不能
// 套用旧端 remote-rst 的 5 分钟限频把它藏掉；旧端无能力声明时 RST 仍按
// 正常的兼容关闭噪音处理。
func TestStreamDropClassForPeerFINCapability(t *testing.T) {
	boom := errors.New("tunnel broken")
	cases := []struct {
		name      string
		reason    tunnel.TermReason
		muxErr    error
		peerFIN   bool
		wantClass string
		wantErr   bool
		wantSupp  bool
	}{
		{"legacy-rst", tunnel.TermRemoteRST, nil, false, "remote-rst", false, true},
		{"legacy-rst-tunnel-race", tunnel.TermRemoteRST, boom, false, "remote-rst", false, true},
		{"fin-peer-rst", tunnel.TermRemoteRST, nil, true, "remote-reset", true, false},
		{"fin-peer-rst-tunnel-race", tunnel.TermRemoteRST, boom, true, "remote-reset", true, false},
		{"fin-peer-normal-fin", tunnel.TermRemoteClose, nil, true, "remote-close", false, false},
		{"fin-peer-tunnel-closed", tunnel.TermTunnelClosed, boom, true, "tunnel-closed", true, false},
	}
	for _, tc := range cases {
		class, err := streamDropClassForPeer(tc.reason, tc.muxErr, tc.peerFIN)
		if class != tc.wantClass {
			t.Errorf("%s: class=%q want %q", tc.name, class, tc.wantClass)
		}
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err=%v wantErr=%v", tc.name, err, tc.wantErr)
		}
		if got := streamDropSuppressible(class); got != tc.wantSupp {
			t.Errorf("%s: suppressible=%v want %v", tc.name, got, tc.wantSupp)
		}
	}
}

// local-overflow 逐条可见，绝不进 remote-rst 的限频窗口（回归：过去
// err=nil 一律抑制，慢消费者打爆窗口的真故障 5 分钟只留一行）。
func TestStreamDropLocalOverflowNeverSuppressed(t *testing.T) {
	oldWindow := streamDropLogWindow()
	setStreamDropLogWindow(time.Hour)
	t.Cleanup(func() { setStreamDropLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	for i := 0; i < 20; i++ {
		f.rs.streamDrop("colab-g", nil, "local-overflow", nil)
	}
	if n := f.logs.count("class=local-overflow"); n != 20 {
		t.Fatalf("local-overflow 应逐条记 20 条，实际 %d\n%s", n, f.logs.dump())
	}
	// 同 backend 的 remote-rst 首条仍应放行（两类互不冲刷）。
	f.rs.streamDrop("colab-g", nil, "remote-rst", nil)
	if n := f.logs.count("class=remote-rst"); n != 1 {
		t.Fatalf("remote-rst 首条应放行，实际 %d\n%s", n, f.logs.dump())
	}
	for _, line := range strings.Split(f.logs.dump(), "\n") {
		if strings.Contains(line, "RELAY-STREAM-DROP") && !strings.Contains(line, "class=") {
			t.Fatalf("STREAM-DROP 行缺失 class 分类字段：%s", line)
		}
	}
}

// 计数透出（回测可观测面）：/v1/stats 必须给出与 StreamDrops 一致的总数、
// class 分项、被限频吞掉的日志条数，以及热加载轮次。日志行数不能单独当口径。
func TestStreamDropStatsSnapshotAndStatsEndpoint(t *testing.T) {
	oldWindow := streamDropLogWindow()
	setStreamDropLogWindow(time.Hour)
	t.Cleanup(func() { setStreamDropLogWindow(oldWindow) })

	f := newFixture(t, Config{BackendsSource: func() []BackendSpec { return nil }})
	// 两次 remote-rst：首条放行，第二条被 5 分钟窗口抑制（计入 LogSuppressed）。
	for i := 0; i < 2; i++ {
		f.rs.noteStreamDrop("remote-rst")
		f.rs.streamDrop("agent", nil, "remote-rst", nil)
	}
	f.rs.noteStreamDrop("tunnel-closed")
	f.rs.streamDrop("agent", nil, "tunnel-closed", io.ErrUnexpectedEOF)

	// 一次读不到真相源的 SyncBackends：轮询计数增长，并记 source_unavailable。
	f.rs.SyncBackends()

	resp, err := f.client().Get(f.httpURL + "/v1/stats")
	if err != nil {
		t.Fatalf("GET /v1/stats: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/stats status=%d", resp.StatusCode)
	}
	var got StatsView
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("解析 /v1/stats: %v", err)
	}
	if !got.OK || got.Role != "relay" || got.PID <= 0 {
		t.Fatalf("stats 基本字段异常：%+v", got)
	}
	if got.StreamDrops.Total != 3 {
		t.Fatalf("stream_drops.total=%d want 3", got.StreamDrops.Total)
	}
	if got.StreamDrops.ByClass["remote-rst"] != 2 || got.StreamDrops.ByClass["tunnel-closed"] != 1 {
		t.Fatalf("stream_drops.by_class=%v", got.StreamDrops.ByClass)
	}
	if got.StreamDrops.LogSuppressed != 1 {
		t.Fatalf("log_suppressed=%d want 1", got.StreamDrops.LogSuppressed)
	}
	if got.StreamDrops.LastAt == 0 {
		t.Fatal("stream_drops.last_at 应非 0")
	}
	if got.HotReload.Syncs != 1 || got.HotReload.SourceUnavailable != 1 {
		t.Fatalf("hot_reload=%+v", got.HotReload)
	}
	if len(got.Backends) != 1 || got.Backends[0] != "agent" {
		t.Fatalf("stats backends=%v", got.Backends)
	}
	// 日志行只有 remote-rst 首条 + tunnel-closed；计数总数仍是 3。
	if n := f.logs.count("RELAY-STREAM-DROP"); n != 2 {
		t.Fatalf("日志行数=%d want 2\n%s", n, f.logs.dump())
	}
}

func waitLogClass(t *testing.T, f *fixture, sub string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f.logs.count(sub) >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待日志 %q 达 %d 条超时，实际 %d\n%s", sub, want, f.logs.count(sub), f.logs.dump())
}

// 集成（ROOTCAUSE-0）：正常请求完成 → 执行端 http.Server 正常 Close 发 FIN
// → relay 直接收尾，既不记 RELAY-STREAM-DROP 也不计入 StreamDrops。正常流量
// 不再制造任何 drop，剩下只有真正的异常（隧道死/溢出/半开超时）才可见。
func TestStreamDropNormalCompletionIsGracefulClose(t *testing.T) {
	f := newFixture(t, Config{})
	f.executor(echoHandler())

	code, body := f.get("/ping")
	if code != 200 || body != "pong" {
		t.Fatalf("正常请求失败：code=%d body=%q", code, body)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		ag := f.rs.Agents()
		if len(ag) == 1 && ag[0].Streams == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("正常流未从隧道表清空，agents=%v", ag)
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // 给 handleConn 收尾日志一个落盘窗口
	if n := f.logs.count("RELAY-STREAM-DROP"); n != 0 {
		t.Fatalf("正常完成不应记 STREAM-DROP，实际 %d 条\n%s", n, f.logs.dump())
	}
	if got := f.rs.StreamDrops(); got != 0 {
		t.Fatalf("正常完成不应计入 StreamDrops，实际 %d", got)
	}
}

// 集成：隧道中途死亡（两条挂起流）→ 每条记 class=tunnel-closed 逐条可见，
// 不被限频吞掉。这正是池未断但连接抖动时要能数清死因的场景。
func TestStreamDropTunnelClosedPerStream(t *testing.T) {
	f := newFixture(t, Config{})
	m := f.executor(echoHandler())

	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			resp, err := f.client().Get("http://" + f.backend + "/hang")
			if err != nil {
				results <- err
				return
			}
			defer resp.Body.Close()
			_, err = io.ReadAll(resp.Body)
			results <- err
		}()
	}
	// 等两条流都已打开（hang 已 flush 响应头，流必然已建）。
	time.Sleep(300 * time.Millisecond)
	m.Close()

	for i := 0; i < 2; i++ {
		select {
		case <-results:
		case <-time.After(3 * time.Second):
			t.Fatal("隧道关闭后挂起请求未收尾")
		}
	}
	waitLogClass(t, f, "class=tunnel-closed", 2)
	if f.rs.StreamDrops() < 2 {
		t.Fatalf("两条被杀的流应计数 ≥2，实际 %d\n%s", f.rs.StreamDrops(), f.logs.dump())
	}
	st := f.rs.StreamDropStats()
	if st.Total < 2 || st.ByClass["tunnel-closed"] < 2 {
		t.Fatalf("计数分项未透出 tunnel-closed：%+v\n%s", st, f.logs.dump())
	}
}

// 集成：执行端只半关闭（EOF）不关流、控制面保持连接不关 → 上行等待必须
// 被 streamUpWaitTimeout 截断（half-open-timeout），handleConn 不再永久
// 占用连接配额槽。
func TestStreamDropHalfOpenUpWaitTimeout(t *testing.T) {
	old := streamUpWaitTimeout()
	setStreamUpWaitTimeout(200 * time.Millisecond)
	t.Cleanup(func() { setStreamUpWaitTimeout(old) })

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", 500)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		fmt.Fprint(buf, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nContent-Type: text/plain\r\n\r\nok")
		_ = buf.Flush()
		if sc, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = sc.CloseWrite()
		}
		started <- struct{}{}
		<-release // 只 EOF 不 RST：流保持打开
		conn.Close()
	})
	f := newFixture(t, Config{})
	f.executor(handler)

	conn, err := net.Dial("tcp", f.backend)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET /half HTTP/1.1\r\nHost: x\r\n\r\n")
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	body, err := io.ReadAll(conn)
	if err != nil || !strings.HasSuffix(string(body), "ok") || !strings.Contains(string(body), "200 OK") {
		t.Fatalf("半关闭响应应完整送达：body=%q err=%v", body, err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("执行端 handler 未运行（半关闭未发生）")
	}
	// 此时下行已 EOF、上行无数据、连接仍开着：等超时分类日志。
	waitLogClass(t, f, "class=half-open-timeout", 1)
	if !strings.Contains(f.logs.find("class=half-open-timeout"), "RELAY-STREAM-DROP") {
		t.Fatalf("半开超时应记 STREAM-DROP 分类行\n%s", f.logs.dump())
	}
}
