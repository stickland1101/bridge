package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/proto"
)

// newResumableTestServer 构造一个启用可恢复会话的测试服务，并同时返回内部 *Server 便于断言。
func newResumableTestServer(t *testing.T, cfg Config) (*httptest.Server, *Server) {
	t.Helper()
	cfg.Token = testToken
	cfg.Name = "t"
	if cfg.MaxOutput == 0 {
		cfg.MaxOutput = 1 << 20
	}
	srv := New(cfg)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv
}

// websocketHeaders 为 /v1/session 握手生成 v2 签名头：签名必须覆盖实际 query，
// 否则新 auth（query 纳入签名 + nonce 防重放）会拒绝握手。
func websocketHeaders(t *testing.T, rawURL, ts string) http.Header {
	t.Helper()
	nonce, err := auth.NewNonce()
	if err != nil {
		t.Fatalf("nonce: %v", err)
	}
	q := ""
	if i := strings.IndexByte(rawURL, '?'); i >= 0 {
		q = rawURL[i+1:]
	}
	h := http.Header{}
	h.Set(auth.HeaderVer, auth.SigVersion)
	h.Set(auth.HeaderNonce, nonce)
	h.Set(auth.HeaderTs, ts)
	h.Set(auth.HeaderSig, auth.Sign(testToken, ts, nonce, http.MethodGet, "/v1/session", q, ""))
	return h
}

func dialResumable(t *testing.T, tsURL, cwd, sessionID, token string, lastSeen uint64) *websocket.Conn {
	t.Helper()
	return dialResumableCmd(t, tsURL, cwd, sessionID, token, lastSeen, "printf A; sleep 1.2; printf B; sleep 30")
}

// dialResumableCmd 与 dialResumable 同款，但允许指定会话命令
// （destroy 测试用它起一个带 setsid 逃逸子进程的会话）。
func dialResumableCmd(t *testing.T, tsURL, cwd, sessionID, token string, lastSeen uint64, script string) *websocket.Conn {
	t.Helper()
	u := "ws" + tsURL[len("http"):] + "/v1/session?resume=1&cwd=" + url.QueryEscape(cwd) +
		"&arg=" + url.QueryEscape("sh") + "&arg=" + url.QueryEscape("-c") +
		"&arg=" + url.QueryEscape(script)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	h := websocketHeaders(t, u, ts)
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, _, err := d.Dial(u, h)
	if err != nil {
		t.Fatalf("dial resume: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.WriteMessage(websocket.BinaryMessage, proto.HelloFrame(proto.Hello{
		SessionID: sessionID, ResumeToken: token, LastSeen: lastSeen, Protocol: proto.ProtocolVersion,
	}))
	return conn
}

func readWelcome(t *testing.T, conn *websocket.Conn) proto.Welcome {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read welcome: %v", err)
	}
	f, _ := proto.Parse(data)
	if f.Type != proto.TypeWelcome {
		t.Fatalf("首帧应为 Welcome, got 0x%02x", f.Type)
	}
	w, err := proto.ParseWelcome(f.Data)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func collectUntil(conn *websocket.Conn, until time.Duration) (text string, seqs []uint64, exit bool) {
	_ = conn.SetReadDeadline(time.Now().Add(until))
	defer conn.SetReadDeadline(time.Time{})
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		f, err := proto.Parse(data)
		if err != nil {
			continue
		}
		switch f.Type {
		case proto.TypeSeq:
			if s, ok := proto.ParseSeq(f.Data); ok {
				seqs = append(seqs, s)
			}
		case proto.TypeStdout, proto.TypeStderr:
			text += string(f.Data)
		case proto.TypeExit:
			exit = true
			return
		}
	}
}

func waitManagerCount(t *testing.T, srv *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if srv.smgr.count() == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("manager 会话数未到 %d, got %d", want, srv.smgr.count())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 核心场景：新建 -> 输出(A)带 seq -> 断开 -> 进程保活产生 B 进 replay -> 重连(last_seen) -> 收到 B 续传。
func TestResumableDetachAndResume(t *testing.T) {
	root := t.TempDir()
	ts, srv := newResumableTestServer(t, Config{
		MaxJobs: 2, MaxSessions: 4, AllowSession: true, AllowedRoots: []string{root},
		SessionDetachGrace: 10 * time.Second, SessionReplayCap: 128,
	})

	c1 := dialResumable(t, ts.URL, root, "sess-A", "", 0)
	w1 := readWelcome(t, c1)
	if w1.Resumed || w1.ResumeToken == "" {
		t.Fatalf("首次连接应返回新会话 token: %+v", w1)
	}
	text1, seqs1, _ := collectUntil(c1, 400*time.Millisecond) // 只拿到 A；B 在 1.2s 后才输出
	if text1 == "" || len(seqs1) == 0 {
		t.Fatalf("首次连接应收到带 seq 的输出: text=%q seqs=%v", text1, seqs1)
	}
	lastSeen := seqs1[len(seqs1)-1]

	c1.Close()
	time.Sleep(1100 * time.Millisecond) // 断开期间 sh 在 1.2s 输出 B，无 attachment，应进 replay

	c2 := dialResumable(t, ts.URL, root, "sess-A", w1.ResumeToken, lastSeen)
	w2 := readWelcome(t, c2)
	if !w2.Resumed {
		t.Fatalf("重连应 Resumed=true: %+v", w2)
	}
	text2, seqs2, _ := collectUntil(c2, 700*time.Millisecond)
	if text2 == "" {
		t.Fatalf("重连应收到断开期间的输出 B: %q", text2)
	}
	for _, s := range seqs2 {
		if s <= lastSeen {
			t.Fatalf("回放了已收到的帧 seq=%d lastSeen=%d", s, lastSeen)
		}
	}
	waitManagerCount(t, srv, 1) // grace 内会话仍存活
}

// 客户端超前 last_seen -> replay_gap resync。
func TestResumableReplayGapForcesResync(t *testing.T) {
	root := t.TempDir()
	ts, srv := newResumableTestServer(t, Config{
		MaxJobs: 2, MaxSessions: 4, AllowSession: true, AllowedRoots: []string{root},
		SessionDetachGrace: 10 * time.Second, SessionReplayCap: 4,
	})
	c1 := dialResumable(t, ts.URL, root, "sess-gap", "", 0)
	w1 := readWelcome(t, c1)
	_, _, _ = collectUntil(c1, 400*time.Millisecond)
	c1.Close()

	ls := srv.smgr.get("sess-gap")
	if ls == nil {
		t.Fatal("会话应仍在 manager")
	}
	ls.mu.Lock()
	ahead := ls.head + 100
	ls.mu.Unlock()
	c2 := dialResumable(t, ts.URL, root, "sess-gap", w1.ResumeToken, ahead)
	w2 := readWelcome(t, c2)
	if !w2.Resync || w2.Reason != "replay_gap" {
		t.Fatalf("超前 last_seen 应触发 replay_gap: %+v", w2)
	}
}

// 错误 token -> resync。
func TestResumableBadTokenForcesResync(t *testing.T) {
	root := t.TempDir()
	ts, _ := newResumableTestServer(t, Config{
		MaxJobs: 2, MaxSessions: 4, AllowSession: true, AllowedRoots: []string{root},
		SessionDetachGrace: 10 * time.Second,
	})
	c1 := dialResumable(t, ts.URL, root, "sess-tok", "", 0)
	_ = readWelcome(t, c1)
	c1.Close()

	c2 := dialResumable(t, ts.URL, root, "sess-tok", "WRONGTOKEN", 0)
	w2 := readWelcome(t, c2)
	if !w2.Resync || w2.Reason != "bad_resume_token" {
		t.Fatalf("错误 token 应触发 resync: %+v", w2)
	}
}

// 未启用 grace 时 resume=1 仍走旧路径（首帧 Meta）。
func TestResumeDisabledUsesLegacyPath(t *testing.T) {
	root := t.TempDir()
	ts, _ := newResumableTestServer(t, Config{MaxJobs: 2, MaxSessions: 4, AllowSession: true, AllowedRoots: []string{root}})
	u := "ws" + ts.URL[len("http"):] + "/v1/session?resume=1&cwd=" + url.QueryEscape(root) +
		"&arg=" + url.QueryEscape("sh") + "&arg=" + url.QueryEscape("-c") + "&arg=" + url.QueryEscape("echo LEGACY")
	conn, _, err := websocket.DefaultDialer.Dial(u, websocketHeaders(t, u, strconv.FormatInt(time.Now().Unix(), 10)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	f, _ := proto.Parse(data)
	if f.Type != proto.TypeMeta {
		t.Fatalf("未启用 grace 应走旧路径(Meta), got 0x%02x", f.Type)
	}
}

// grace 到期后进程被杀、会话从 manager 清理。
func TestResumableGraceReapsSession(t *testing.T) {
	root := t.TempDir()
	ts, srv := newResumableTestServer(t, Config{
		MaxJobs: 2, MaxSessions: 4, AllowSession: true, AllowedRoots: []string{root},
		SessionDetachGrace: 300 * time.Millisecond, SessionReplayCap: 64,
	})
	c1 := dialResumable(t, ts.URL, root, "sess-reap", "", 0)
	_ = readWelcome(t, c1)
	c1.Close()
	waitManagerCount(t, srv, 0) // grace + cleanup 后清理
}
