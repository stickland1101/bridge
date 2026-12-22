package relay

// 阶段 3 验收：
//   - 注册分配 (monotonic generation, random token)，旧持有者写回被拒；
//   - frp runID：不同实例同名拒绝、健康隧道同实例重注册无操作；
//   - NATS 幂等键：2 分钟窗口内 80 次重注册 = 1 次顶替 + 79 次去重。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/tunnel"
)

var rawNonce atomic.Uint64

// executorIdentity 用带实例身份的执行端注册，并在隧道上跑 echo handler。
// 心跳参数与 executor() 保持一致：PingInterval 50ms 时若 PongTimeout 留空会
// 退化成 50ms，-race 下注册风暴一多就会把健康隧道判成 pong 超时死掉。
func (f *fixture) executorIdentity(id Identity) *tunnel.Mux {
	f.t.Helper()
	m, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, "", id,
		fastPingOptions())
	if err != nil {
		f.t.Fatalf("带身份注册失败：%v", err)
	}
	srv := &http.Server{Handler: echoHandler()}
	go srv.Serve(tunnel.NewListener(m, "tunnel://agent"))
	f.t.Cleanup(func() { srv.Close(); m.Close() })
	f.waitAgents(1)
	return m
}

// registerRaw 发一次带身份的首帧并读回 ack。调用方负责关闭返回的 WS。
func registerRaw(t *testing.T, f *fixture, runID, idKey string) (string, *websocket.Conn) {
	t.Helper()
	return registerRawCloseFIN(t, f, runID, idKey, false)
}

// registerRawCloseFIN 与 registerRaw 相同，可显式声明对端是否 FIN-capable。
func registerRawCloseFIN(t *testing.T, f *fixture, runID, idKey string, closeFIN bool) (string, *websocket.Conn) {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(f.regURL, nil)
	if err != nil {
		t.Fatalf("dial register: %v", err)
	}
	nonce := "raw-" + strconv.FormatUint(rawNonce.Add(1), 10) + "-" + authNonceSuffix(t)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	msg, _ := json.Marshal(registerMsg{
		Name: "agent", TS: ts, Nonce: nonce,
		Sig: auth.Sign(testToken, ts, nonce, "REGISTER", "agent", "", ""),
		Mux: 2, CloseFIN: closeFIN,
		RunID: runID, IDKey: idKey,
	})
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatalf("write register: %v", err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := ws.ReadMessage()
	_ = ws.SetReadDeadline(time.Time{})
	if err != nil {
		ws.Close()
		t.Fatalf("read ack: %v", err)
	}
	return string(data), ws
}

func authNonceSuffix(t *testing.T) string {
	t.Helper()
	n, err := auth.NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	return n[:8]
}

// waitFenceGen 等到当前持有者 generation 变化（ack 先于 commit 写，Dial 返回后
// 需要给 commit 一点时间；fixture.waitAgents 看到旧 agent 时会提前返回）。
func waitFenceGen(t *testing.T, f *fixture, before uint64) (uint64, string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if gen, tok, ok := f.rs.Fence("agent"); ok && gen > before {
			return gen, tok
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fence generation 未从 %d 前进", before)
	return 0, ""
}

func waitLogCount(t *testing.T, f *fixture, sub string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.logs.count(sub) >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待日志 %q 达到 %d 次超时，实际 %d\n%s", sub, want, f.logs.count(sub), f.logs.dump())
}

func waitNoAgents(t *testing.T, f *fixture) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.rs.Agents()) == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待旧隧道摘牌超时：%v", f.rs.Agents())
}

// 旧持有者（旧 token + 旧 generation）的关闭、注销、转发都必须被拒。
func TestFencingRejectsStaleHolderWrites(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	f.executor(echoHandler())
	gen1, tok1, ok := f.rs.Fence("agent")
	if !ok || gen1 == 0 || tok1 == "" {
		t.Fatalf("注册未分配 fencing 凭证：gen=%d token=%q", gen1, tok1)
	}

	// 同名新注册：旧隧道进入 drain，fence 必须单调前进且 token 换掉。
	f.executor(echoHandler())
	gen2, tok2, ok := f.rs.Fence("agent")
	if ok && gen2 == gen1 {
		gen2, tok2 = waitFenceGen(t, f, gen1)
	}
	if !ok || gen2 <= gen1 || tok2 == tok1 {
		t.Fatalf("新注册未换 fence：old=(%d,%s) new=(%d,%s)", gen1, tok1, gen2, tok2)
	}

	if f.rs.CloseTunnel("agent", tok1, gen1) {
		t.Fatal("旧持有者不应能关闭当前隧道")
	}
	if f.rs.Unregister("agent", tok1, gen1) {
		t.Fatal("旧持有者不应能注销当前名字")
	}
	if n := f.logs.count("FENCE-REJECT op=close"); n != 1 {
		t.Fatalf("旧关闭应记一条 FENCE-REJECT，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.logs.count("FENCE-REJECT op=unregister"); n != 1 {
		t.Fatalf("旧注销应记一条 FENCE-REJECT，实际 %d\n%s", n, f.logs.dump())
	}
	if g, tk, _ := f.rs.Fence("agent"); g != gen2 || tk != tok2 {
		t.Fatalf("旧持有者写回竟改了当前 fence：(%d,%s)", g, tk)
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("旧写回被拒后当前隧道仍应服务，得到 %d %q", code, body)
	}

	// 转发流也要带 fence：拿旧凭证开流只能得到 503，不能落到新隧道。
	client, server := net.Pipe()
	defer client.Close()
	go f.rs.handleConn(server, "agent", fence{generation: gen1, token: tok1})
	fmt.Fprint(client, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
	buf := make([]byte, 64)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := client.Read(buf)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 503") {
		t.Fatalf("旧凭证转发应被 503 拒绝，得到 %q err=%v", buf[:n], err)
	}
	if n := f.logs.count("FENCE-REJECT op=forward"); n != 1 {
		t.Fatalf("旧凭证转发应记 FENCE-REJECT，实际 %d\n%s", n, f.logs.dump())
	}

	// 正确凭证仍然可以 compare-and-delete。
	if !f.rs.Unregister("agent", tok2, gen2) {
		t.Fatal("当前持有者应能注销名字")
	}
	waitNoAgents(t, f)
	if code, _ := f.get("/ping"); code != 503 {
		t.Fatalf("注销后应空载 503，得到 %d", code)
	}
}

// frp runID：不同实例同名拒绝；健康隧道上同实例重注册是 no-op。
func TestRunIDIdentityRejectsForeignInstanceAndNoopsHealthy(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	m1 := f.executorIdentity(Identity{RunID: "run-A", IDKey: "key-a"})
	gen1, tok1, _ := f.rs.Fence("agent")

	// 不同实例想顶替健康隧道：拒绝，健康隧道不动。
	if _, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, "",
		Identity{RunID: "run-B", IDKey: "key-b"}, tunnel.Options{}); err == nil {
		t.Fatal("不同实例同名应被拒绝，却注册成功")
	}
	waitLogCount(t, f, "REGISTER-ID-REJECT", 1)
	if n := f.logs.count("REGISTER-ID-REJECT"); n != 1 {
		t.Fatalf("应记一条实例身份拒绝，实际 %d\n%s", n, f.logs.dump())
	}
	if g, tk, _ := f.rs.Fence("agent"); g != gen1 || tk != tok1 {
		t.Fatalf("拒绝后 fence 不应变化：(%d,%s)", g, tk)
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("被拒后原隧道仍应服务：%d %q", code, body)
	}

	// 同实例在健康隧道上重注册：zrok 模式 no-op，key 不同也不会顶替。
	_, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, "",
		Identity{RunID: "run-A", IDKey: "key-a-2"}, tunnel.Options{})
	if err == nil || !strings.Contains(err.Error(), ErrRegisterNoop.Error()) {
		t.Fatalf("健康隧道同实例重注册应 no-op，得到 err=%v", err)
	}
	waitLogCount(t, f, "REGISTER-NOOP", 1)
	if n := f.logs.count("REGISTER-NOOP"); n != 1 {
		t.Fatalf("应记一条 no-op，实际 %d\n%s", n, f.logs.dump())
	}
	if g, tk, _ := f.rs.Fence("agent"); g != gen1 || tk != tok1 {
		t.Fatalf("no-op 不应换 fence：(%d,%s)", g, tk)
	}
	if len(f.rs.Agents()) != 1 {
		t.Fatalf("no-op 不应增减 agent：%v", f.rs.Agents())
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("no-op 后原隧道仍应服务：%d %q", code, body)
	}
	_ = m1
}

// NATS 模式：80 次同名重注册（同一个幂等键）= 1 次顶替 + 79 次去重；
// 期间没有任何 REPLACE 杀流。
func TestRegisterDedupeWindow80Reregistrations(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{RegisterDedupeWindow: 2 * time.Minute})

	first := f.executorIdentity(Identity{RunID: "run-A", IDKey: "key-init"})
	first.Close()
	waitNoAgents(t, f)

	// 旧隧道已摘牌，同一新实例的第一次注册是真正的顶替。
	m2 := f.executorIdentity(Identity{RunID: "run-B", IDKey: "retry-key"})
	gen2, tok2, ok := f.rs.Fence("agent")
	if !ok || gen2 == 0 || tok2 == "" {
		t.Fatal("顶替后应有新的 fence")
	}

	for i := 0; i < 79; i++ {
		ack, ws := registerRaw(t, f, "run-B", "retry-key")
		ws.Close() // 去重 ack 之后 relay 已经关掉这条 WS
		if !strings.Contains(ack, "dedupe=1") || !strings.Contains(ack, "noop=1") {
			t.Fatalf("第 %d 次重注册应命中去重，得到 %q", i+2, ack)
		}
	}

	waitLogCount(t, f, "REGISTER-REPLACE", 1)
	waitLogCount(t, f, "REGISTER-DEDUP", 79)
	if n := f.logs.count("REGISTER-REPLACE"); n != 1 {
		t.Fatalf("80 次重注册应只有 1 次顶替，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.logs.count("REGISTER-DEDUP"); n != 79 {
		t.Fatalf("80 次重注册应有 79 次去重命中，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.logs.count("REGISTER-NOOP"); n != 0 {
		t.Fatalf("去重窗口内不应走健康 no-op 分支，实际 %d", n)
	}
	if g, tk, _ := f.rs.Fence("agent"); g != gen2 || tk != tok2 {
		t.Fatalf("去重不应换 fence：(%d,%s)", g, tk)
	}
	if drops := f.rs.StreamDrops(); drops != 0 {
		t.Fatalf("去重风暴不应杀流，StreamDrops=%d", drops)
	}
	if n := f.logs.count("RELAY-STREAM-DROP"); n != 0 {
		t.Fatalf("去重风暴不应杀流，STREAM-DROP=%d\n%s", n, f.logs.dump())
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("风暴后当前隧道仍应服务：%d %q\n%s", code, body, f.logs.dump())
	}
	_ = m2
}

// 问题清单 #48：空载后端被探活方反复 forward、被 fence 拒绝，FENCE-REJECT
// 日志 12 小时刷了 3 万多行。按 (op,name) 复用 rateLog 抑制：首条立即记，
// 60 秒窗口内只累加，窗口过期后记一条并带上抑制数；不同 name/op 互不影响。
func TestFenceRejectLogRateLimited(t *testing.T) {
	oldWindow := fenceRejectLogWindow()
	setFenceRejectLogWindow(60 * time.Second)
	t.Cleanup(func() { setFenceRejectLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	f.rs.fenceReject("forward", "colab-a", fence{generation: 1, token: "tok-1"})

	if n := f.logs.count("FENCE-REJECT op=forward name=colab-a"); n != 1 {
		t.Fatalf("首条 FENCE-REJECT 应立即记，实际 %d 条\n%s", n, f.logs.dump())
	}
	if line := f.logs.find("FENCE-REJECT op=forward name=colab-a"); strings.Contains(line, "此前") {
		t.Fatalf("首条不应带抑制计数：%s", line)
	}

	// 同一 (op,name) 在窗口内重复：全部抑制，只累加计数。
	for i := 0; i < 100; i++ {
		f.rs.fenceReject("forward", "colab-a", fence{generation: uint64(i + 2), token: "tok-x"})
	}
	if n := f.logs.count("FENCE-REJECT op=forward name=colab-a"); n != 1 {
		t.Fatalf("窗口内同一后端只应记 1 条，实际 %d 条\n%s", n, f.logs.dump())
	}

	// 不同 name 不受影响，各自首条立即记。
	f.rs.fenceReject("forward", "colab-b", fence{generation: 1, token: "tok-b"})
	if n := f.logs.count("FENCE-REJECT op=forward name=colab-b"); n != 1 {
		t.Fatalf("不同 name 应立即记，实际 %d 条\n%s", n, f.logs.dump())
	}

	// 同一 name 的 close/unregister 是真错误，不能被 forward 噪音吃掉。
	f.rs.fenceReject("close", "colab-a", fence{generation: 1, token: "tok-1"})
	if n := f.logs.count("FENCE-REJECT op=close name=colab-a"); n != 1 {
		t.Fatalf("不同 op 应立即记，实际 %d 条\n%s", n, f.logs.dump())
	}

	// 窗口过期：把 last 拨回 61 秒前，下一次放行必须带出抑制数。
	v, ok := f.rs.fenceRejectLog.Load("forward\x00colab-a")
	if !ok {
		t.Fatal("fenceRejectLog 未记录 colab-a 的限频状态")
	}
	v.(*rateLog).last.Store(time.Now().Unix() - 61)
	f.rs.fenceReject("forward", "colab-a", fence{generation: 200, token: "tok-2"})

	if n := f.logs.count("FENCE-REJECT op=forward name=colab-a"); n != 2 {
		t.Fatalf("窗口过期后应再记 1 条，实际 %d 条\n%s", n, f.logs.dump())
	}
	line := f.logs.find("此前 100 次未记录")
	if line == "" || !strings.Contains(line, "name=colab-a") {
		t.Fatalf("放行时应带出 100 次抑制计数，实际日志：\n%s", f.logs.dump())
	}
}

// 并发下每个窗口仍只放行一条，且被抑制的次数一条不丢。
func TestFenceRejectLogConcurrentNoLostCount(t *testing.T) {
	oldWindow := fenceRejectLogWindow()
	setFenceRejectLogWindow(time.Hour)
	t.Cleanup(func() { setFenceRejectLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	const goroutines, per = 32, 50

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				f.rs.fenceReject("forward", "kaggle", fence{generation: uint64(g*per + i + 1), token: "tok"})
			}
		}(g)
	}
	wg.Wait()

	if n := f.logs.count("FENCE-REJECT op=forward name=kaggle"); n != 1 {
		t.Fatalf("并发下同一窗口只应记 1 条，实际 %d 条\n%s", n, f.logs.dump())
	}
	v, ok := f.rs.fenceRejectLog.Load("forward\x00kaggle")
	if !ok {
		t.Fatal("fenceRejectLog 未记录 kaggle 的限频状态")
	}
	if got, want := v.(*rateLog).skipped.Load(), int64(goroutines*per-1); got != want {
		t.Fatalf("并发抑制计数丢数：want %d got %d", want, got)
	}
}

// 并发跨窗口滚动时，每个窗口只放行一次；每个窗口累积的抑制数要么由下一次
// 放行的注记带出，要么留在最终 skipped 里，合计必须刚好等于全部抑制次数。
// 这是 20261216 丢计数竞态的确定性夹具：若放行判定与 skipped 取走不在同
// 一把锁内，并发下会多放行或把下一窗口计数提前抽走。
func TestRateLogConcurrentRolloverConservesCount(t *testing.T) {
	const goroutines, perWindow, windows = 32, 50, 4
	window := time.Minute
	base := int64(1_700_000_000)
	rl := &rateLog{}

	var wg sync.WaitGroup
	var noteds int64
	var totalCalls int64
	for w := 0; w < windows; w++ {
		now := base + int64(w*int(window/time.Second))
		var allowed atomic.Int64
		noteCh := make(chan int, goroutines*perWindow)
		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < perWindow; i++ {
					ok, note := rl.allow(now, window)
					if !ok {
						continue
					}
					allowed.Add(1)
					if note == "" {
						continue
					}
					var n int
					if _, err := fmt.Sscanf(note, "（此前 %d 次未记录）", &n); err != nil {
						t.Errorf("注记格式不可解析: %q err=%v", note, err)
						continue
					}
					noteCh <- n
				}
			}()
		}
		wg.Wait()
		close(noteCh)
		if got := allowed.Load(); got != 1 {
			t.Fatalf("window %d 放行次数 want 1 got %d", w, got)
		}
		for n := range noteCh {
			noteds += int64(n)
		}
		totalCalls += goroutines * perWindow
	}

	wantSuppressed := totalCalls - int64(windows)
	if got := noteds + rl.skipped.Load(); got != wantSuppressed {
		t.Fatalf("跨窗口并发抑制计数丢数：want %d got %d (noteds=%d final_skipped=%d)",
			wantSuppressed, got, noteds, rl.skipped.Load())
	}
}
