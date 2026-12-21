package relay

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// RELAY-STREAMDROP-BACKTEST-1433 回测硬化：已有用例只断言“重注册风暴后没有
// STREAM-DROP 日志、旧流被 drain”，从未让在飞流在重注册/热加载之后真正跑完
// 并核对字节。本文件补三条可复现的回归：
//  1. 断流重连（同名重注册风暴）期间在飞流不丢帧、不重复，完成后精确收尾；
//  2. 热加载（no-op 同步 / 新增其他后端 / 同名改地址）不中断在飞流；
//  3. 并发 SyncBackends + noteStreamDrop + stats 快照在 -race 下计数不丢不重；
//  4. fence 快照竞态：ServeBackend 旧实现 accept 时快照旧 fence，顶替提交
//     在 handleConn 运行前落地时，生产连接被误判 stale 而 503（真实 bug，
//     本支修复：生产路径传零凭证、Open 时采用当前持有者）。显式 fence 的
//     直接调用仍严格拒绝旧凭证（不静默迁移），已 Open 的流走 drain。

const backtestPart1 = "part1-"
const backtestPart2 = "part2-tail"

// delayedStreamHandler 先发 part1 并 flush，再等 release 放行写 part2 后返回。
// Content-Length 预先声明，客户端可按精确字节核对收尾。
// started 收到 part1 已发出（流确已在飞）的信号，缓冲区 1。
func delayedStreamHandler(started chan<- struct{}, release <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "pong") })
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		body := backtestPart1 + backtestPart2
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, backtestPart1)
		w.(http.Flusher).Flush()
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		_, _ = io.WriteString(w, backtestPart2)
	})
	return mux
}

// startDelayedStream 发起一条 /stream 原始 TCP 请求，等 part1 到达后返回 conn。
// 此后整条响应由调用方继续读（断言精确字节）。
func startDelayedStream(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	// Connection: close 让执行端 http.Server 在响应后关流（FIN），relay
	// 随即关控制面 conn，客户端读到 EOF；否则 keep-alive 会让两端互等。
	fmt.Fprint(c, "GET /stream HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	// 读到 part1 为止（表头 + 第一截一起到）。
	buf := make([]byte, 4096)
	got := ""
	for !strings.Contains(got, backtestPart1) {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatalf("读 part1 失败：%q err=%v", got, err)
		}
		got += string(buf[:n])
	}
	return c
}

// readAllRest 读到 EOF 返回剩余字节（不含已读走的首截）。
func readAllRest(t *testing.T, c net.Conn) string {
	t.Helper()
	rest, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("续读响应失败： %v（部分=%q）", err, rest)
	}
	return string(rest)
}

func TestBacktestInFlightSurvivesReregisterStormExactlyOnce(t *testing.T) {
	setFastRetire(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var relOnce sync.Once
	releaseNow := func() { relOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseNow)

	f := newFixture(t, Config{})
	f.executor(delayedStreamHandler(started, release))

	conn := startDelayedStream(t, f.backend)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("执行端未发出 part1（流未在飞）")
	}

	// 在飞期间同名重注册风暴：旧流只能 drain，绝不能被 RST/丢帧/重放。
	for i := 0; i < 10; i++ {
		f.executor(delayedStreamHandler(make(chan struct{}, 1), release))
	}

	// 先排空已到字节里可能含有的 part2（此刻 release 未放，不应有）：
	// 直接放行，续读到 EOF，核对收尾字节。
	releaseNow()
	rest := readAllRest(t, conn)
	if !strings.Contains(rest, backtestPart2) {
		t.Fatalf("续读应含完整 %q，实际剩余 %q\n%s", backtestPart2, rest, f.logs.dump())
	}
	if n := strings.Count(rest, backtestPart1); n != 0 {
		t.Fatalf("part1 不应在续读中重复出现（%d 次），剩余 %q", n, rest)
	}
	if n := strings.Count(rest, backtestPart2); n != 1 {
		t.Fatalf("part2 应恰出现 1 次（%d），剩余 %q", n, rest)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.rs.StreamDrops() == 0 && f.logs.count("RELAY-STREAM-DROP") == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := f.rs.StreamDrops(); n != 0 {
		t.Fatalf("健康 drain 不应计 STREAM-DROP，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.logs.count("RELAY-STREAM-DROP"); n != 0 {
		t.Fatalf("健康 drain 不应记 STREAM-DROP 日志，实际 %d\n%s", n, f.logs.dump())
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("风暴后当前隧道应正常服务，得到 %d %q", code, body)
	}
	st := f.rs.StreamDropStats()
	if st.Total != 0 || len(st.ByClass) != 0 {
		t.Fatalf("StreamDropStats 应全零，实际 %+v", st)
	}
}

// 热加载三种形态（no-op 同步、加别的后端、同名改监听地址）都不得中断已在飞
// 的流；改地址后在飞流走老连接跑完，新连接走新端口，无需执行端重注册。
func TestBacktestHotReloadDoesNotInterruptInFlight(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var relOnce sync.Once
	releaseNow := func() { relOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseNow)

	addr1 := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	addr2 := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	addr3 := fmt.Sprintf("127.0.0.1:%d", freePort(t))

	lb := &logBuf{}
	var mu sync.Mutex
	specs := []BackendSpec{{Name: "agent", Addr: addr1}}
	src := func() []BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		out := make([]BackendSpec, len(specs))
		copy(out, specs)
		return out
	}
	rs := New(Config{
		Token:          testToken,
		BackendsSource: src,
		Tunnel:         fastPingOptions(),
		Logf:           lb.logf,
	})
	reg := httptest.NewServer(rs.Handler())
	t.Cleanup(func() { reg.Close(); rs.Close(); rs.CloseBackends() })
	if added, _ := rs.SyncBackends(); len(added) != 1 || added[0] != "agent" {
		t.Fatalf("首次同步应开 agent：%v", added)
	}

	// 执行端注册到 addr1 对应的后端（名字 agent，与 fixture 同一 Dial 路径）。
	regURL := "ws" + strings.TrimPrefix(reg.URL, "http") + RegisterPath
	mux, err := Dial(context.Background(), regURL, "agent", testToken, fastPingOptions())
	if err != nil {
		t.Fatalf("执行端注册失败：%v", err)
	}
	srv := &http.Server{Handler: delayedStreamHandler(started, release)}
	go srv.Serve(tunnel.NewListener(mux, "tunnel://agent"))
	t.Cleanup(func() { srv.Close(); mux.Close() })
	// Dial 在 ack 写出后即返回，commitRegister 在服务端其后落地；必须等
	// Agents 表里出现持有者再发流，否则会撞上注册竞态的空载 503。
	deadline := time.Now().Add(3 * time.Second)
	for len(rs.Agents()) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("等待执行端提交注册超时，agents=%v", rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}

	conn := startDelayedStream(t, addr1)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("执行端未发出 part1（流未在飞）")
	}

	// 形态 1：no-op 同步（真相源不变）——端口不重绑、流不动。
	for i := 0; i < 3; i++ {
		if a, r := rs.SyncBackends(); len(a) != 0 || len(r) != 0 {
			t.Fatalf("no-op 同步第 %d 轮不应有变更：+%v -%v", i, a, r)
		}
	}
	// 形态 2：加一个无关后端。
	mu.Lock()
	specs = []BackendSpec{{Name: "agent", Addr: addr1}, {Name: "other", Addr: addr2}}
	mu.Unlock()
	if a, r := rs.SyncBackends(); len(a) != 1 || a[0] != "other" || len(r) != 0 {
		t.Fatalf("加 other 应只记 +other：+%v -%v", a, r)
	}
	if !dialOK(addr2) {
		t.Fatal("other 端口应打开")
	}
	// 形态 3：agent 改地址 addr1 -> addr3（旧监听关、新监听开、agent 不踢）。
	mu.Lock()
	specs = []BackendSpec{{Name: "agent", Addr: addr3}, {Name: "other", Addr: addr2}}
	mu.Unlock()
	if a, r := rs.SyncBackends(); len(a) != 1 || a[0] != "agent" || len(r) != 0 {
		t.Fatalf("改地址应记 +agent（地址变更）：+%v -%v", a, r)
	}
	if !dialOK(addr3) {
		t.Fatal("新地址应打开")
	}
	if dialOK(addr1) {
		t.Fatal("旧地址应关闭")
	}
	if len(rs.Agents()) != 1 {
		t.Fatalf("改地址不应踢执行端，agents=%v", rs.Agents())
	}

	// 在飞流在全部热加载之后跑完，字节精确一次。
	releaseNow()
	rest := readAllRest(t, conn)
	if n := strings.Count(rest, backtestPart2); n != 1 {
		t.Fatalf("part2 应恰 1 次（%d），剩余 %q\n%s", n, rest, lb.dump())
	}
	if n := strings.Count(rest, backtestPart1); n != 0 {
		t.Fatalf("part1 不应重复，剩余 %q", rest)
	}

	// 新连接走新地址、同一执行端（未重注册）正常服务。
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + addr3 + "/ping")
	if err != nil {
		t.Fatalf("GET 新地址 /ping：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "pong" {
		t.Fatalf("新地址应由同一执行端应答，得到 %d %q", resp.StatusCode, body)
	}

	if n := rs.StreamDrops(); n != 0 {
		t.Fatalf("热加载全程不应产生 STREAM-DROP 计数，实际 %d\n%s", n, lb.dump())
	}
	if n := lb.count("RELAY-STREAM-DROP"); n != 0 {
		t.Fatalf("热加载全程不应记 STREAM-DROP，实际 %d\n%s", n, lb.dump())
	}
	hr := rs.HotReloadStats()
	// 同步轮次：首轮 1 + no-op 3 + 加 other 1 + 改地址 1 = 6。
	if hr.Syncs != 6 {
		t.Fatalf("hot_reload.syncs=%d want 6（%+v）", hr.Syncs, hr)
	}
	// Added 累计：首轮 agent(1) + other(1) + 改地址 agent(1) = 3。
	if hr.Added != 3 || hr.Removed != 0 {
		t.Fatalf("hot_reload added/removed=%d/%d want 3/0（%+v）", hr.Added, hr.Removed, hr)
	}
	if len(hr.LastAdded) != 1 || hr.LastAdded[0] != "agent" {
		t.Fatalf("最近一次变更应为改地址的 agent，实际 %v", hr.LastAdded)
	}
	st := rs.StreamDropStats()
	if st.Total != 0 || st.LogSuppressed != 0 {
		t.Fatalf("计数应全零，实际 %+v", st)
	}
}

// -race 硬化：并发 SyncBackends（稳定真相源）与并发 drop 计数/快照读取。
// 不变量（静默后）：Total == sum(ByClass) == 计数调用总数；Syncs == 同步
// 调用总数；稳定源只应 Added 一次（specMu 串行化对账，绝不重复绑端口）。
func TestBacktestConcurrentSyncAndDropCountersRace(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	lb := &logBuf{}
	rs := New(Config{
		Token: testToken,
		Logf:  lb.logf,
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{{Name: "agent", Addr: addr}}
		},
	})
	defer rs.CloseBackends()
	defer rs.Close()

	const syncers = 8
	const syncsPer = 25
	const counters = 8
	const notesPer = 100

	var wg sync.WaitGroup
	for g := 0; g < syncers; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < syncsPer; i++ {
				rs.SyncBackends()
			}
		}()
	}
	for g := 0; g < counters; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			class := "remote-rst"
			if g%2 == 1 {
				class = "tunnel-closed"
			}
			for i := 0; i < notesPer; i++ {
				rs.noteStreamDrop(class)
				// 并发读快照：只要求不竞争崩溃，静默后才断言相等。
				_ = rs.StreamDropStats()
				_ = rs.HotReloadStats()
				_ = rs.BackendStatuses()
			}
		}(g)
	}
	wg.Wait()

	st := rs.StreamDropStats()
	wantTotal := uint64(counters * notesPer)
	if st.Total != wantTotal {
		t.Fatalf("total=%d want %d（计数丢失/重复）", st.Total, wantTotal)
	}
	var sum uint64
	for _, n := range st.ByClass {
		sum += n
	}
	if sum != st.Total {
		t.Fatalf("sum(by_class)=%d != total=%d（%+v）", sum, st.Total, st.ByClass)
	}
	half := uint64(counters / 2 * notesPer)
	if st.ByClass["remote-rst"] != half || st.ByClass["tunnel-closed"] != half {
		t.Fatalf("分项计数错误：%v want 各 %d", st.ByClass, half)
	}
	if rs.StreamDrops() != wantTotal {
		t.Fatalf("StreamDrops()=%d want %d", rs.StreamDrops(), wantTotal)
	}

	hr := rs.HotReloadStats()
	if hr.Syncs != uint64(syncers*syncsPer) {
		t.Fatalf("syncs=%d want %d", hr.Syncs, syncers*syncsPer)
	}
	if hr.Added != 1 || hr.Removed != 0 || hr.SourceUnavailable != 0 {
		t.Fatalf("稳定源并发同步应只 Added 一次：%+v", hr)
	}
	if !dialOK(addr) {
		t.Fatal("并发同步后端口应仍在监听")
	}
}

// fence 快照竞态边界（ServeBackend accept 时快照 → 顶替提交 → handleConn 才跑）：
// 连接还没 Open 就证明它还没在旧实例上执行过任何字节，此时 fencing 语义是
// “旧凭证不得写回新隧道”——拿旧 fence 开流必须 503 + FENCE-REJECT，绝不能
// 静默改投新实例（新实例可能是另一个 runID，会话粘性/状态可能不同，静默
// 迁移等于把未执行的请求换了个执行者）。这条与用例 1 的 drain 形成完整边界：
// 已 Open 的流 drain 跑完，未 Open 的连接快速拒绝由 shim 回落/重试。
// 与 relay_fencing_test 的区别：这里专测“快照竞态延迟运行”形态，并锁定
// 拒绝后当前持有者健康、drop 计数零增长。
func TestBacktestStaleSnapshotForwardRefusedNotMigrated(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	f.executor(echoHandler())

	// 这是 ServeBackend 在“顶替前 accept”那一瞬间快照到的 fence。
	oldGen, oldTok, ok := f.rs.Fence("agent")
	if !ok || oldGen == 0 {
		t.Fatal("首位持有者应有 fence")
	}
	oldFence := fence{generation: oldGen, token: oldTok}

	// 同名重注册顶替；用 waitFenceGen 等提交真正落地（fixture.waitAgents(1)
	// 对“已有一位持有者”的替换是立即返回的，拿它判提交完成会 flake）。
	f.executor(echoHandler())
	waitFenceGen(t, f, oldGen)

	// 此刻才运行“accept 时已快照旧 fence”的那条连接（调度晚了一拍）。
	client, server := net.Pipe()
	defer client.Close()
	go f.rs.handleConn(server, "agent", oldFence)
	fmt.Fprint(client, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
	buf := make([]byte, 256)
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := client.Read(buf)
	if err != nil {
		t.Fatalf("旧 fence 连接应得到快速 503 而非挂死：err=%v（日志：\n%s）", err, f.logs.dump())
	}
	resp := string(buf[:n])
	if !strings.HasPrefix(resp, "HTTP/1.1 503") {
		t.Fatalf("旧快照连接不得静默迁移到新实例执行，应 503，得到 %q\n%s", resp, f.logs.dump())
	}
	if strings.Contains(resp, "pong") {
		t.Fatalf("旧快照连接不应在新实例上执行出响应，得到 %q", resp)
	}
	if got := f.logs.count("FENCE-REJECT op=forward"); got != 1 {
		t.Fatalf("旧快照转发应记 1 条 FENCE-REJECT，实际 %d\n%s", got, f.logs.dump())
	}
	if got := f.rs.StreamDrops(); got != 0 {
		t.Fatalf("被拒的未开流连接不应计 STREAM-DROP，实际 %d", got)
	}
	// 当前持有者不受影响，新连接正常服务。
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("拒绝旧快照后当前隧道应正常服务，得到 %d %q", code, body)
	}
}

// 生产路径回归（ServeBackend）：每轮同名重注册后立刻发新连接（不等提交
// 完成信号），连接必须总能被当前（或正在被顶替的）持有者服务，绝不因
// accept 时快照到旧 fence 而 503。修复前该竞态偶发失败（完整套件跑
// TestRelayDisconnectLogsLiveStreams 时观测到 1 次 503 flake）；修复后
// 无论连接落在顶替窗口哪一侧都应 200。
func TestBacktestNewConnectionsDuringReplaceNever503(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	f.executor(echoHandler())
	for i := 0; i < 30; i++ {
		f.executor(echoHandler())
		code, body := f.get("/ping")
		if code != 200 || body != "pong" {
			t.Fatalf("第 %d 轮顶替竞态新连接应 200，得到 %d %q\n%s", i, code, body, f.logs.dump())
		}
	}
	if n := f.logs.count("FENCE-REJECT op=forward"); n != 0 {
		t.Fatalf("生产路径不应出现 FENCE-REJECT op=forward，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.rs.StreamDrops(); n != 0 {
		t.Fatalf("不应计 STREAM-DROP，实际 %d", n)
	}
}
