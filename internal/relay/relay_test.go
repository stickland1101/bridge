package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/tunnel"
	"github.com/stickland1101/bridge/internal/v1ref"
)

const testToken = "relay-test-token-0123456789abcdef"

type fixture struct {
	t       *testing.T
	rs      *Server
	regURL  string // ws://.../v1/tunnel/register
	httpURL string // 注册端点所在的 http 基址
	backend string // 后端端口 host:port
	logs    *logBuf
}

type logBuf struct {
	mu sync.Mutex
	b  []string
}

func (l *logBuf) logf(f string, a ...any) {
	l.mu.Lock()
	l.b = append(l.b, fmt.Sprintf(f, a...))
	l.mu.Unlock()
}

func (l *logBuf) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.b {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

// find 返回第一行包含 sub 的日志，找不到返回 ""。
func (l *logBuf) find(sub string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.b {
		if strings.Contains(s, sub) {
			return s
		}
	}
	return ""
}

// dump 返回全部日志行（加锁快照，供失败信息打印）。
func (l *logBuf) dump() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.b, "\n")
}

// fastPingOptions 缩短心跳让测试跑得快；pong 超时放宽到 2s，
// 避免 CI 调度抖动把健康测试隧道判死。
func fastPingOptions() tunnel.Options {
	return tunnel.Options{PingInterval: 50 * time.Millisecond, PongTimeout: 2 * time.Second}
}

func newFixture(t *testing.T, cfg Config) *fixture {
	t.Helper()
	lb := &logBuf{}
	cfg.Token = testToken
	if cfg.Backends == nil {
		cfg.Backends = []string{"agent"}
	}
	cfg.Logf = lb.logf
	if cfg.Tunnel.PingInterval == 0 {
		cfg.Tunnel.PingInterval = 50 * time.Millisecond
	}
	if cfg.Tunnel.PongTimeout == 0 {
		cfg.Tunnel.PongTimeout = 2 * time.Second
	}
	rs := New(cfg)
	reg := httptest.NewServer(rs.Handler())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go rs.ServeBackend(ln, "agent")
	t.Cleanup(func() { ln.Close(); rs.Close(); reg.Close() })
	return &fixture{
		t: t, rs: rs, logs: lb,
		httpURL: reg.URL,
		regURL:  "ws" + strings.TrimPrefix(reg.URL, "http") + RegisterPath,
		backend: ln.Addr().String(),
	}
}

// executor 模拟一个新版执行端：注册后在隧道上跑 handler。
func (f *fixture) executor(h http.Handler) *tunnel.Mux {
	f.t.Helper()
	m, err := Dial(context.Background(), f.regURL, "agent", testToken, fastPingOptions())
	if err != nil {
		f.t.Fatalf("执行端注册失败：%v", err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(tunnel.NewListener(m, "tunnel://agent"))
	f.t.Cleanup(func() { srv.Close(); m.Close() })
	f.waitAgents(1)
	return m
}

func (f *fixture) waitAgents(n int) {
	f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.rs.Agents()) == n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("等待 agents=%d 超时，当前 %d", n, len(f.rs.Agents()))
}

func (f *fixture) client() *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
}

func (f *fixture) get(path string) (int, string) {
	f.t.Helper()
	resp, err := f.client().Get("http://" + f.backend + path)
	if err != nil {
		f.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func echoHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "pong") })
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	mux.HandleFunc("/hang", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	up := websocket.Upgrader{}
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			mt, d, err := c.ReadMessage()
			if err != nil {
				return
			}
			if c.WriteMessage(mt, d) != nil {
				return
			}
		}
	})
	return mux
}

// P2：空载即失效 —— 没有执行端时后端端口必须立刻 503，且日志限频。
func TestEmptyBackendReturns503(t *testing.T) {
	f := newFixture(t, Config{})
	for i := 0; i < 20; i++ {
		if code, _ := f.get("/v1/health"); code != 503 {
			t.Fatalf("空载应 503，得到 %d", code)
		}
	}
	if n := f.logs.count("空载"); n != 1 {
		t.Fatalf("20 次空载拒绝应只记 1 行日志，实际 %d", n)
	}
}

func TestForwardHTTPAndWebSocket(t *testing.T) {
	f := newFixture(t, Config{})
	m := f.executor(echoHandler())
	if !m.V2() {
		t.Fatal("新 relay + 新执行端应协商出 v2")
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("got %d %q", code, body)
	}

	// 大请求体 + 大响应体：覆盖流控下的双向转发。
	payload := make([]byte, 3<<20)
	rand.Read(payload)
	resp, err := f.client().Post("http://"+f.backend+"/echo", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("3MiB 回显不一致：got %d bytes", len(got))
	}

	ws, _, err := websocket.DefaultDialer.Dial("ws://"+f.backend+"/ws", nil)
	if err != nil {
		t.Fatalf("WS 经 relay 握手失败：%v", err)
	}
	defer ws.Close()
	for i := 0; i < 5; i++ {
		msg := []byte(strings.Repeat("x", 1+i*20000))
		if err := ws.WriteMessage(websocket.BinaryMessage, msg); err != nil {
			t.Fatal(err)
		}
		_, d, err := ws.ReadMessage()
		if err != nil || !bytes.Equal(d, msg) {
			t.Fatalf("ws echo %d 失败：%v", i, err)
		}
	}
}

// /v1/agents 是看门狗依赖的契约：旧字段必须在，v2 字段是增量。
func TestAgentsContract(t *testing.T) {
	f := newFixture(t, Config{})
	f.executor(echoHandler())
	f.get("/ping")

	resp, err := http.Get(f.httpURL + "/v1/agents")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		Agents []map[string]any `json:"agents"`
		Count  int              `json:"count"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || len(out.Agents) != 1 {
		t.Fatalf("count=%d agents=%d", out.Count, len(out.Agents))
	}
	a := out.Agents[0]
	for _, k := range []string{"name", "remote", "since", "uptime_s", "mux", "streams", "rtt_ms", "bytes_in", "bytes_out"} {
		if _, ok := a[k]; !ok {
			t.Errorf("/v1/agents 缺字段 %q：%s", k, raw)
		}
	}
	if a["name"] != "agent" || a["mux"].(float64) != 2 {
		t.Fatalf("unexpected agent: %s", raw)
	}
	if _, err := time.Parse(time.RFC3339, a["since"].(string)); err != nil {
		t.Fatalf("since 应为 RFC3339：%v", err)
	}
}

// 注册握手的四种拒绝：未知名、错签名、重放、过期时间戳。
func TestRegisterRejections(t *testing.T) {
	f := newFixture(t, Config{})
	register := func(name, token, ts, nonce string) (string, error) {
		ws, _, err := websocket.DefaultDialer.Dial(f.regURL, nil)
		if err != nil {
			return "", err
		}
		defer ws.Close()
		msg, _ := json.Marshal(registerMsg{Name: name, TS: ts, Nonce: nonce, Sig: auth.Sign(token, ts, nonce, "REGISTER", name, "", "")})
		ws.WriteMessage(websocket.TextMessage, msg)
		ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, err := ws.ReadMessage()
		return string(data), err
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	old := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	rejected := func(ack string, err error) bool {
		// 新 relay 会先回 "ERR <code>" 再关闭；老 relay 直接关闭。
		return err != nil || strings.HasPrefix(ack, "ERR ")
	}

	if ack, err := register("intruder", testToken, now, "n1"); !rejected(ack, err) {
		t.Fatalf("未在 -backend 列表里的名字应被拒绝，却收到 %q", ack)
	}
	if ack, err := register("agent", "wrong-token-wrong-token-wrong", now, "n2"); !rejected(ack, err) {
		t.Fatalf("错误密钥应被拒绝，却收到 %q", ack)
	}
	if ack, err := register("agent", testToken, old, "n3"); !rejected(ack, err) {
		t.Fatalf("过期时间戳应被拒绝，却收到 %q", ack)
	}
	if ack, err := register("agent", testToken, now, "n4"); err != nil || !strings.HasPrefix(ack, "OK agent") {
		t.Fatalf("合法注册应成功：%q %v", ack, err)
	}
	if ack, err := register("agent", testToken, now, "n4"); !rejected(ack, err) {
		t.Fatalf("同一 nonce 重放应被拒绝，却收到 %q", ack)
	}
	f.waitAgents(0)
}

// 执行端掉线：挂起的请求必须立刻失败，后端回到 503。
func TestAgentDisconnectAbortsInflight(t *testing.T) {
	f := newFixture(t, Config{})
	m := f.executor(echoHandler())

	conn, err := net.Dial("tcp", f.backend)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET /hang HTTP/1.1\r\nHost: x\r\n\r\n")
	buf := make([]byte, 256)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := conn.Read(buf); err != nil || !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 200") {
		t.Fatalf("应先收到响应头：%q %v", buf[:n], err)
	}

	m.Close() // 执行端掉线
	start := time.Now()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatalf("断联后挂起的连接应被 relay 关闭（EOF），得到 %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("断联感知耗时 %v，应为即时", d)
	}
	f.waitAgents(0)
	if code, _ := f.get("/ping"); code != 503 {
		t.Fatalf("断联后应回到 503，得到 %d", code)
	}
}

// 同名重连：新隧道顶替旧隧道，旧隧道被关闭，流量走新隧道。
func TestSameNameReconnectReplacesOld(t *testing.T) {
	f := newFixture(t, Config{})
	tag := func(s string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, s) })
	}
	old := f.executor(tag("old"))
	if _, body := f.get("/"); body != "old" {
		t.Fatalf("got %q", body)
	}
	f.executor(tag("new"))
	select {
	case <-old.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("旧隧道应被顶替关闭")
	}
	// 旧隧道的 DISCONNECT 不能把新注册从表里删掉。
	time.Sleep(50 * time.Millisecond)
	f.waitAgents(1)
	if _, body := f.get("/"); body != "new" {
		t.Fatalf("顶替后流量应走新隧道，得到 %q", body)
	}
}

// 连接上限：超出即 503，释放后恢复。
func TestMaxConnsLimit(t *testing.T) {
	f := newFixture(t, Config{MaxConns: 2})
	f.executor(echoHandler())
	var held []net.Conn
	for i := 0; i < 2; i++ {
		c, err := net.Dial("tcp", f.backend)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(c, "GET /hang HTTP/1.1\r\nHost: x\r\n\r\n")
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(make([]byte, 64)); err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	if code, _ := f.get("/ping"); code != 503 {
		t.Fatalf("超出上限应 503，得到 %d", code)
	}
	for _, c := range held {
		c.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if code, _ := f.get("/ping"); code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("释放连接后配额未恢复")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// 流也必须跟着回收，否则执行端那头会越积越多。
	deadline = time.Now().Add(2 * time.Second)
	for f.rs.Agents()[0].Streams != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("连接全部关闭后隧道上仍有 %d 条流", f.rs.Agents()[0].Streams)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 滚动升级：旧执行端（v1 握手 + v1 隧道）挂到新 relay 上必须照常工作。
func TestOldExecutorAgainstNewRelay(t *testing.T) {
	f := newFixture(t, Config{})
	ws, _, err := websocket.DefaultDialer.Dial(f.regURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	// 旧执行端的注册帧：没有 mux 字段。
	msg, _ := json.Marshal(map[string]string{"name": "agent", "ts": ts, "nonce": "old-1",
		"sig": auth.Sign(testToken, ts, "old-1", "REGISTER", "agent", "", "")})
	ws.WriteMessage(websocket.TextMessage, msg)
	_, ack, err := ws.ReadMessage()
	if err != nil || string(ack) != "OK agent" {
		t.Fatalf("对旧执行端的应答必须与旧 relay 完全一致，得到 %q %v", ack, err)
	}
	old := v1ref.New(ws, true)
	defer old.Close()
	srv := &http.Server{Handler: echoHandler()}
	go func() {
		for {
			s, err := old.Accept()
			if err != nil {
				return
			}
			go srv.Serve(&oneConnListener{c: s})
		}
	}()
	defer srv.Close()
	f.waitAgents(1)

	if v := f.rs.Agents()[0].Mux; v != 1 {
		t.Fatalf("旧执行端应以 v1 运行，得到 mux=%d", v)
	}
	for i := 0; i < 3; i++ {
		if code, body := f.get("/ping"); code != 200 || body != "pong" {
			t.Fatalf("新 relay→旧执行端第 %d 次请求失败：%d %q", i, code, body)
		}
	}
}

// 滚动升级：新执行端挂到旧 relay 上（旧 relay 回 "OK name"，不带 mux=2）。
func TestNewExecutorAgainstOldRelayAck(t *testing.T) {
	up := websocket.Upgrader{}
	got := make(chan *v1ref.Mux, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_, data, _ := ws.ReadMessage()
		var msg struct{ Name string }
		json.Unmarshal(data, &msg) // 旧 relay 的结构体里没有 mux 字段，自然忽略
		ws.WriteMessage(websocket.TextMessage, []byte("OK "+msg.Name))
		got <- v1ref.New(ws, false)
	}))
	defer srv.Close()

	m, err := Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), "agent", testToken, tunnel.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.V2() {
		t.Fatal("旧 relay 未声明 mux=2，执行端必须退回 v1")
	}
	oldRelay := <-got
	defer oldRelay.Close()
	hs := &http.Server{Handler: echoHandler()}
	go hs.Serve(tunnel.NewListener(m, "t"))
	defer hs.Close()

	hc := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		Dial: func(string, string) (net.Conn, error) { return oldRelay.Open() }}}
	resp, err := hc.Get("http://tunnel/ping")
	if err != nil {
		t.Fatalf("旧 relay→新执行端请求失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "pong" {
		t.Fatalf("got %q", body)
	}
}

type oneConnListener struct {
	c    net.Conn
	once sync.Once
	done chan struct{}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.c; l.done = make(chan struct{}) })
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *oneConnListener) Close() error {
	l.once.Do(func() { l.done = make(chan struct{}) })
	select {
	case <-l.done:
	default:
		close(l.done)
	}
	return nil
}
func (l *oneConnListener) Addr() net.Addr { return l.c.LocalAddr() }

// 密钥文件轮换后必须立刻生效：relay 是常驻进程，只读一次就会永久 401。
func TestTokenSourceFromFileFollowsRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := os.WriteFile(path, []byte("aaaaaaaaaaaaaaaaaaaaaaaa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := TokenSourceFromFile(path)
	if got := src(); got != "aaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("首次读取 = %q", got)
	}
	// 同秒内重写也要能被识别（mtime 精度不够，靠 size 变化兜住）。
	if err := os.WriteFile(path, []byte("bbbbbbbbbbbbbbbbbbbbbbbb"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := src(); got != "bbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("轮换后读取 = %q", got)
	}
	// 文件暂时读不到时沿用上一次的值：瞬时 IO 错误不该踢掉在线执行端。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := src(); got != "bbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("文件消失后读取 = %q", got)
	}
}

// ---- 热加载 ----

// 新策略出现后 relay 应该自己把这个后端的端口开出来，不用重启、不用改 -backend。
func TestSyncBackendsAddsListenerAndAllowsRegister(t *testing.T) {
	port := freePort(t)
	var mu sync.Mutex
	specs := []BackendSpec{}
	src := func() []BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		// 注意：空集合要返回非 nil 的空切片，nil 的语义是“这次读不到真相源”。
		out := make([]BackendSpec, 0, len(specs))
		return append(out, specs...)
	}
	s := New(Config{Token: testToken, BackendsSource: src, Logf: func(string, ...any) {}})
	defer s.CloseBackends()

	// 还没有策略：同步是空操作，端口不该被占用。
	s.SyncBackends()
	if dialOK(fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Fatal("没有策略时不应开监听")
	}

	mu.Lock()
	specs = []BackendSpec{{Name: "colab-b", Addr: fmt.Sprintf("127.0.0.1:%d", port)}}
	mu.Unlock()
	added, removed := s.SyncBackends()
	if len(added) != 1 || added[0] != "colab-b" || len(removed) != 0 {
		t.Fatalf("热加载结果不符合预期: +%v -%v", added, removed)
	}
	if !s.allowedName("colab-b") {
		t.Fatal("新后端名应被允许注册")
	}
	if got := s.BackendNames(); len(got) != 1 || got[0] != "colab-b" {
		t.Fatalf("BackendNames 应反映热加载结果：%v", got)
	}
	if !dialOK(fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Fatal("新后端的端口没开")
	}

	// 再同步一次必须是幂等的：不能把已经在听的端口关掉重开。
	if added, removed := s.SyncBackends(); len(added) != 0 || len(removed) != 0 {
		t.Fatalf("重复同步不应有变化: +%v -%v", added, removed)
	}

	// 同名策略改端口也要热生效：新端口开出来、旧端口关掉，执行端无需重新注册。
	port2 := freePort(t)
	mu.Lock()
	specs = []BackendSpec{{Name: "colab-b", Addr: fmt.Sprintf("127.0.0.1:%d", port2)}}
	mu.Unlock()
	added, removed = s.SyncBackends()
	if len(added) != 1 || added[0] != "colab-b" || len(removed) != 0 {
		t.Fatalf("改端口结果不符合预期: +%v -%v", added, removed)
	}
	if !dialOK(fmt.Sprintf("127.0.0.1:%d", port2)) {
		t.Fatal("改端口后新监听没打开")
	}
	if dialOK(fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Fatal("改端口后旧监听应关闭")
	}
	if !s.allowedName("colab-b") {
		t.Fatal("改端口不应撤销注册白名单")
	}

	// 读不到真相源（nil）时保持现状，不能把在线后端全清掉。
	keep := s.cfg.BackendsSource
	s.cfg.BackendsSource = func() []BackendSpec { return nil }
	if added, removed := s.SyncBackends(); len(added) != 0 || len(removed) != 0 {
		t.Fatalf("nil 源不应产生变更: +%v -%v", added, removed)
	}
	if !s.allowedName("colab-b") {
		t.Fatal("nil 源不应撤销已有后端")
	}
	s.cfg.BackendsSource = keep

	// 策略删掉：端口关掉、名字不再放行。
	mu.Lock()
	specs = nil
	mu.Unlock()
	added, removed = s.SyncBackends()
	if len(removed) != 1 || removed[0] != "colab-b" || len(added) != 0 {
		t.Fatalf("删除后端结果不符合预期: +%v -%v", added, removed)
	}
	if s.allowedName("colab-b") {
		t.Fatal("删掉的后端名不应继续放行")
	}
	if got := s.BackendNames(); len(got) != 0 {
		t.Fatalf("删除后 BackendNames 应为空：%v", got)
	}
	if dialOK(fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Fatal("删掉的后端端口应关闭")
	}
}

// 端口被占时只跳过这一个后端，其它后端照常服务（一个坏策略不能拖垮 relay）。
func TestSyncBackendsSkipsBusyPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	good := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	s := New(Config{Token: testToken, Logf: func(string, ...any) {},
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{
				{Name: "busy", Addr: busy.Addr().String()},
				{Name: "good", Addr: good},
			}
		}})
	defer s.CloseBackends()

	added, _ := s.SyncBackends()
	if len(added) != 1 || added[0] != "good" {
		t.Fatalf("应只挂上 good，实际 +%v", added)
	}
	if s.allowedName("busy") {
		t.Fatal("端口起不来的后端不应放行注册")
	}
	if !dialOK(good) {
		t.Fatal("其它后端的端口应按预期打开")
	}
}

// 两个后端争同一个地址：只绑一次，第二个复用，不再 net.Listen 报错；
// 重复同步保持幂等。
func TestSyncBackendsSharedAddrNotRebound(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	lb := &logBuf{}
	s := New(Config{Token: testToken, Logf: lb.logf,
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{
				{Name: "group", Addr: addr},
				{Name: "colab-a", Addr: addr},
			}
		}})
	defer s.CloseBackends()

	added, removed := s.SyncBackends()
	if len(added) != 2 || len(removed) != 0 {
		t.Fatalf("两个后端都应挂上: +%v -%v", added, removed)
	}
	if !s.allowedName("group") || !s.allowedName("colab-a") {
		t.Fatal("复用同一地址的两个后端都应放行注册")
	}
	if n := lb.count("address already in use"); n != 0 {
		t.Fatalf("同址不应再报 address already in use，实际 %d 行\n%s", n, lb.dump())
	}
	if len(s.listeners) != 2 {
		t.Fatalf("两个名字都应有 listener 条目，实际 %d", len(s.listeners))
	}

	// 二次同步必须幂等：不重复绑定、不报错。
	if a, r := s.SyncBackends(); len(a) != 0 || len(r) != 0 {
		t.Fatalf("重复同步不应有变化: +%v -%v", a, r)
	}
	if n := lb.count("listen "); n != 0 {
		t.Fatalf("不应出现绑端口失败日志，实际 %d 行\n%s", n, lb.dump())
	}
	if !dialOK(addr) {
		t.Fatal("共享地址应处于监听状态")
	}
}

// 模拟 19002 双绑：group 的注册端口先被本进程占住并 ReserveAddr，策略里
// 再出现同址后端时应静默跳过（不 net.Listen、不报错、连续多轮都不刷日志）。
func TestSyncBackendsSkipsReservedAddr(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()
	lb := &logBuf{}
	s := New(Config{Token: testToken, Logf: lb.logf,
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{{Name: "colab-a", Addr: addr}}
		}})
	defer s.CloseBackends()

	s.ReserveAddr(addr)
	for i := 0; i < 3; i++ {
		if a, r := s.SyncBackends(); len(a) != 0 || len(r) != 0 {
			t.Fatalf("第 %d 轮不应有变更: +%v -%v", i, a, r)
		}
	}
	if s.allowedName("colab-a") {
		t.Fatal("落在保留地址上的后端没有可用 listener，不应放行注册")
	}
	if n := lb.count("listen "); n != 0 {
		t.Fatalf("保留地址不应触发绑端口失败日志，实际 %d 行\n%s", n, lb.dump())
	}
	if n := lb.count("地址缺少端口"); n != 0 {
		t.Fatalf("不应有其它告警：\n%s", lb.dump())
	}
	if !dialOK(addr) {
		t.Fatal("被保留的 listener 不应被关掉")
	}
}

// 绑端口失败后退避：30 秒内重复同步不再重试、不再刷日志；期望地址变了
// 则立即重试。
func TestSyncBackendsListenFailureBackoff(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busy2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy2.Close()

	var mu sync.Mutex
	addr := busy.Addr().String()
	lb := &logBuf{}
	s := New(Config{Token: testToken, Logf: lb.logf,
		BackendsSource: func() []BackendSpec {
			mu.Lock()
			defer mu.Unlock()
			return []BackendSpec{{Name: "colab-a", Addr: addr}}
		}})
	defer s.CloseBackends()

	for i := 0; i < 4; i++ {
		s.SyncBackends()
	}
	if n := lb.count("listen "); n != 1 {
		t.Fatalf("退避期内应只记 1 次失败，实际 %d 行\n%s", n, lb.dump())
	}

	// 期望地址变化（仍被占）应立即重试并记一次新失败。
	mu.Lock()
	addr = busy2.Addr().String()
	mu.Unlock()
	s.SyncBackends()
	if n := lb.count("listen "); n != 2 {
		t.Fatalf("地址变化后应立即重试，失败日志应为 2 行，实际 %d\n%s", n, lb.dump())
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func dialOK(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// 停用一个 relay group：新注册被拒、已挂载执行端被断开，但注册端点仍能
// 报告 enabled=false；重新启用后执行端可以重新挂上。
func TestDisableRejectsRegistrationsAndClosesAgents(t *testing.T) {
	f := newFixture(t, Config{})
	f.executor(echoHandler())

	f.rs.SetEnabled(false)
	f.waitAgents(0)
	if code, _ := f.get("/ping"); code != 503 {
		t.Fatalf("停用后后端应为空载 503，得到 %d", code)
	}
	if _, err := Dial(context.Background(), f.regURL, "agent", testToken,
		fastPingOptions()); err == nil {
		t.Fatal("停用后新注册应被拒绝")
	}

	resp, err := f.client().Get(f.httpURL + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var h map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		t.Fatal(err)
	}
	if h["enabled"] != false {
		t.Fatalf("health 应报告 enabled=false，得到 %v", h["enabled"])
	}

	f.rs.SetEnabled(true)
	m, err := Dial(context.Background(), f.regURL, "agent", testToken,
		fastPingOptions())
	if err != nil {
		t.Fatalf("重新启用后注册应成功：%v", err)
	}
	t.Cleanup(m.Close)
	f.waitAgents(1)
}

// P2 -> P0：同名执行端重注册时，REGISTER-REPLACED 必须记下旧隧道死时的
// 流数，但**不能再无条件 RST 旧隧道上的活流**。现在新隧道接管新连接，
// 旧隧道 drain 到 Streams==0 才关；顶替期间 RELAY-STREAM-DROP 必须为 0。
func TestRelayDisconnectLogsLiveStreams(t *testing.T) {
	oldPoll := retirePollInterval
	retirePollInterval = 10 * time.Millisecond
	t.Cleanup(func() { retirePollInterval = oldPoll })

	f := newFixture(t, Config{})
	m1 := f.executor(echoHandler())
	_ = m1

	// 挂两条 /hang 连接，占住旧隧道的两条流。
	var held []net.Conn
	for i := 0; i < 2; i++ {
		c, err := net.Dial("tcp", f.backend)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(c, "GET /hang HTTP/1.1\r\nHost: x\r\n\r\n")
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(make([]byte, 64)); err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	defer func() {
		for _, c := range held {
			c.Close()
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	var oldRemote string
	for {
		if ag := f.rs.Agents(); len(ag) == 1 && ag[0].Streams == 2 {
			// 记下持有活流那条旧隧道的地址：后面的断言只针对它。
			oldRemote = ag[0].Remote
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("两条流未挂上隧道，当前 agents=%v", f.rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 第二个执行端同名注册：旧隧道上的两条流必须活着。
	m2 := f.executor(echoHandler())
	_ = m2
	deadline = time.Now().Add(3 * time.Second)
	for {
		if f.logs.count("REGISTER-REPLACED") == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("缺少 REGISTER-REPLACED\n%s", f.logs.dump())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if drops := f.logs.count("RELAY-STREAM-DROP"); drops != 0 {
		t.Fatalf("健康隧道顶替期间不应杀流，实际 STREAM-DROP=%d\n%s", drops, f.logs.dump())
	}
	if drops := f.rs.StreamDrops(); drops != 0 {
		t.Fatalf("健康隧道顶替期间杀流计数应为 0，实际 %d", drops)
	}
	// 连续多次同名重注册（顶替风暴）仍不得杀掉首条隧道上的活流。
	for i := 0; i < 4; i++ {
		f.executor(echoHandler())
	}
	if drops := f.rs.StreamDrops(); drops != 0 {
		t.Fatalf("多次顶替后杀流计数应为 0，实际 %d\n%s", drops, f.logs.dump())
	}
	if drops := f.logs.count("RELAY-STREAM-DROP"); drops != 0 {
		t.Fatalf("多次顶替后不应有 STREAM-DROP，实际 %d\n%s", drops, f.logs.dump())
	}
	// 中间那几条 0 流的旧隧道排空后会立即关闭（记 DISCONNECT），这是预期
	// 行为，不能当成“杀了活流”。真正要守的是：**持有 2 条活流的那条旧
	// 隧道**在流结束前不能被回收。旧断言数所有 “DISCONNECT name=agent”，
	// 机器一慢、注册循环跨过 drain 轮询（10ms）就误报。
	if line := f.logs.find("REGISTER-RETIRE name=agent old_remote=" + oldRemote); line != "" {
		t.Fatalf("持有活流的旧隧道不应在流结束前回收：%q\n%s", line, f.logs.dump())
	}
	if d := f.logs.count("DISCONNECT name=agent remote=" + oldRemote); d != 0 {
		t.Fatalf("持有活流的旧隧道不应在流结束前断开：%d\n%s", d, f.logs.dump())
	}
	if line := f.logs.find("REGISTER-REPLACED"); !strings.Contains(line, "old_streams=2") ||
		!strings.Contains(line, "action=drain") {
		t.Fatalf("REGISTER-REPLACED 应记 old_streams=2 action=drain，实际：%q", line)
	}
	// 新连接必须走新隧道。
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("顶替后新隧道应正常服务，得到 %d %q", code, body)
	}

	// 客户端释放旧流，旧隧道排空后才关闭，且归为计划内断开。
	for _, c := range held {
		c.Close()
	}
	held = nil
	deadline = time.Now().Add(3 * time.Second)
	for {
		// 必须是**那条持流的旧隧道**排空后退出；只看 REGISTER-RETIRE>=1 会被
		// 中间零流隧道的正常回收提前满足，等于没验到 drain 路径。
		if f.logs.count("REGISTER-RETIRE name=agent old_remote="+oldRemote) >= 1 &&
			f.logs.count("DISCONNECT name=agent remote="+oldRemote) >= 1 &&
			f.logs.count("DISCONNECT-CLASS name=agent kind=planned") >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("旧隧道未在流排空后退出\n%s", f.logs.dump())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// 共享端口上死后端不应吃掉流量：名义持有者（先绑定的）无执行端时，
// 连接应解析到共用该 listener 且已挂载执行端的后端；
// 都无执行端时回落到名义持有者（handleConn 再按空载拒绝）。
func TestSharedAddrResolvesToLiveBackend(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	s := New(Config{Token: testToken, Logf: func(string, ...any) {},
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{
				{Name: "colab", Addr: addr},   // 先绑定，成为名义持有者
				{Name: "colab-a", Addr: addr}, // 复用同一 listener
			}
		}})
	defer s.CloseBackends()
	if added, _ := s.SyncBackends(); len(added) != 2 {
		t.Fatalf("两个后端都应挂上: +%v", added)
	}
	s.specMu.Lock()
	ln := s.listeners["colab"]
	if ln == nil || s.listeners["colab-a"] != ln {
		s.specMu.Unlock()
		t.Fatal("两个后端应共用同一个 listener")
	}
	s.specMu.Unlock()
	// 只有 colab-a 挂了执行端（用非空 agent 占位；解析只看有没有）。
	s.mu.Lock()
	s.agents["colab-a"] = &agent{name: "colab-a"}
	s.mu.Unlock()
	if got := s.backendForListener(ln, "colab"); got != "colab-a" {
		t.Fatalf("共享端口应解析到已挂载的 colab-a，实际 %q", got)
	}
	// colab-a 下线后回落到名义持有者。
	s.mu.Lock()
	delete(s.agents, "colab-a")
	s.mu.Unlock()
	if got := s.backendForListener(ln, "colab"); got != "colab" {
		t.Fatalf("都无执行端时应回落到名义持有者，实际 %q", got)
	}
}

// 绑端口失败过去只写日志：状态快照必须带上该后端的 error 与失败时间，
// 面板才能把“端口被占用”和“没有执行端挂载”分开。
func TestBackendStatusesExposeListenFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	good := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	s := New(Config{Token: testToken, Logf: func(string, ...any) {},
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{
				{Name: "busy", Addr: busy.Addr().String()},
				{Name: "good", Addr: good},
			}
		}})
	defer s.CloseBackends()

	s.SyncBackends()
	byName := map[string]BackendStatus{}
	for _, bs := range s.BackendStatuses() {
		byName[bs.Name] = bs
	}
	busySt, ok := byName["busy"]
	if !ok {
		t.Fatalf("绑端口失败的后端应出现在状态里：%+v", byName)
	}
	if busySt.Listen {
		t.Fatalf("busy 不应报告为已监听：%+v", busySt)
	}
	if !strings.Contains(busySt.Error, "address already in use") {
		t.Fatalf("状态里应带绑端口失败原因，得到 %q", busySt.Error)
	}
	if busySt.FailedAt == 0 || busySt.Addr != busy.Addr().String() {
		t.Fatalf("失败时间/地址丢失：%+v", busySt)
	}
	goodSt, ok := byName["good"]
	if !ok || !goodSt.Listen || goodSt.Error != "" {
		t.Fatalf("正常后端应报告 listen=true 且无错误：%+v", goodSt)
	}
}

// REGISTER 被拒的最近原因要落到状态里；同名成功注册后清掉旧失败。
func TestRegisterRejectRecordedInBackendStatus(t *testing.T) {
	f := newFixture(t, Config{})
	register := func(name, token, nonce string) (string, error) {
		ws, _, err := websocket.DefaultDialer.Dial(f.regURL, nil)
		if err != nil {
			return "", err
		}
		defer ws.Close()
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		msg, _ := json.Marshal(registerMsg{Name: name, TS: ts, Nonce: nonce,
			Sig: auth.Sign(token, ts, nonce, "REGISTER", name, "", "")})
		ws.WriteMessage(websocket.TextMessage, msg)
		ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, err := ws.ReadMessage()
		return string(data), err
	}
	rejected := func(ack string, err error) bool { return err != nil || strings.HasPrefix(ack, "ERR ") }
	statuses := func() map[string]BackendStatus {
		out := map[string]BackendStatus{}
		for _, bs := range f.rs.BackendStatuses() {
			out[bs.Name] = bs
		}
		return out
	}

	if ack, err := register("intruder", testToken, "s1"); !rejected(ack, err) {
		t.Fatal("白名单外的名字应被拒绝")
	}
	intruder := statuses()["intruder"]
	if intruder.Reject == "" || intruder.RejectAt == 0 {
		t.Fatalf("REGISTER 被拒原因没进状态：%+v", statuses())
	}
	if !strings.Contains(intruder.Reject, "白名单") {
		t.Fatalf("拒绝原因应说明不在白名单：%q", intruder.Reject)
	}
	if r, ok := f.rs.LastReject(); !ok || r.Name != "intruder" || !strings.Contains(r.Reason, "白名单") {
		t.Fatalf("LastReject 不对：%+v ok=%v", r, ok)
	}

	// 同名后端一次验签失败留记录，随后合法注册必须清掉它。
	if ack, err := register("agent", "wrong-token-wrong-token-wrong", "s2"); !rejected(ack, err) {
		t.Fatal("错误密钥应被拒绝")
	}
	if got := statuses()["agent"]; !strings.Contains(got.Reject, "验签失败") {
		t.Fatalf("验签失败原因没进状态：%+v", got)
	}
	f.executor(echoHandler())
	if got := statuses()["agent"]; got.Reject != "" || got.RejectAt != 0 {
		t.Fatalf("成功注册后应清掉旧拒绝记录：%+v", got)
	}
}

// 设备 enrollment：同一 relay 实例按注册名取各自 token，互不串钥匙。
func TestRegisterTokenSourceForPerName(t *testing.T) {
	const ta = "aaaaaaaaaaaaaaaaaaaaaaaa-token-a"
	const tb = "bbbbbbbbbbbbbbbbbbbbbbbb-token-b"
	f := newFixture(t, Config{Backends: []string{"dev-a", "dev-b"}, TokenSourceFor: func(name string) string {
		switch name {
		case "dev-a":
			return ta
		case "dev-b":
			return tb
		}
		return ""
	}})
	register := func(name, token, nonce string) (string, error) {
		ws, _, err := websocket.DefaultDialer.Dial(f.regURL, nil)
		if err != nil {
			return "", err
		}
		defer ws.Close()
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		msg, _ := json.Marshal(registerMsg{Name: name, TS: ts, Nonce: nonce,
			Sig: auth.Sign(token, ts, nonce, "REGISTER", name, "", "")})
		ws.WriteMessage(websocket.TextMessage, msg)
		ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, err := ws.ReadMessage()
		return string(data), err
	}
	if ack, err := register("dev-a", ta, "p1"); err != nil || !strings.HasPrefix(ack, "OK dev-a") {
		t.Fatalf("dev-a 应通过自己的 token: %q %v", ack, err)
	}
	if ack, err := register("dev-b", tb, "p2"); err != nil || !strings.HasPrefix(ack, "OK dev-b") {
		t.Fatalf("dev-b 应通过自己的 token: %q %v", ack, err)
	}
	if ack, err := register("dev-b", ta, "p3"); err == nil && !strings.HasPrefix(ack, "ERR ") {
		t.Fatalf("dev-b 不得接受 dev-a 的 token: %q", ack)
	}
	if ack, err := register("unknown", ta, "p4"); err == nil && !strings.HasPrefix(ack, "ERR ") {
		t.Fatalf("未知名字应被白名单拒绝: %q", ack)
	}
}

// 运行中新增 provider 的注册别名必须无需重启即可用；非法后缀仍 404。
func TestRegisterPathDynamicProviderAlias(t *testing.T) {
	f := newFixture(t, Config{})
	h := f.rs.Handler()
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/v1/tunnel/register-newprov", http.StatusBadRequest},
		{"/v1/tunnel/register-UPPER", http.StatusNotFound},
		{"/v1/tunnel/register-x/../etc", http.StatusTemporaryRedirect},
		{"/v1/tunnel/other", http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.code {
			t.Fatalf("%s: status=%d want %d", tc.path, w.Code, tc.code)
		}
	}
}
