package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/client"
)

const testToken = "0123456789abcdef0123456789abcdef"

// dialSession 用与 client 相同的方式签一个 WS 会话请求。
func dialSession(t *testing.T, srv *httptest.Server, cwd string, argv ...string) *websocket.Conn {
	t.Helper()
	q := url.Values{}
	q.Set("cwd", cwd)
	for _, a := range argv {
		q.Add("arg", a)
	}
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/session?" + q.Encode()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, err := auth.NewNonce()
	if err != nil {
		t.Fatalf("nonce: %v", err)
	}
	hdr := http.Header{}
	hdr.Set(auth.HeaderVer, auth.SigVersion)
	hdr.Set(auth.HeaderNonce, nonce)
	hdr.Set(auth.HeaderTs, ts)
	hdr.Set(auth.HeaderSig, auth.Sign(testToken, ts, nonce, http.MethodGet, "/v1/session", q.Encode(), ""))
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, resp, err := d.Dial(u, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("dial session: %v (http %d)", err, code)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func healthOf(t *testing.T, srv *httptest.Server) client.Health {
	t.Helper()
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})
	return c.Health(context.Background())
}

func newTestServer(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	cfg.Token = testToken
	cfg.Name = "t"
	if cfg.MaxOutput == 0 {
		cfg.MaxOutput = 1 << 20
	}
	srv := httptest.NewServer(New(cfg).Handler())
	t.Cleanup(srv.Close)
	return srv
}

// waitSessions 等会话计数收敛到 want（真实子进程有启动延迟）。
func waitSessions(t *testing.T, srv *httptest.Server, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h := healthOf(t, srv)
		if h.Sessions == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("会话计数未收敛到 %d: sessions=%d active=%d err=%s", want, h.Sessions, h.Active, h.ErrText)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 空闲会话必须被回收：客户端静默消失时 TCP 不会发 FIN，ReadMessage 会永挂，
// 槽位与子进程一起泄漏——曾因此长期 4/4 饱和、新会话被迫退回本机。
func TestSessionIdleReaped(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{
		MaxJobs:      2,
		MaxSessions:  2,
		SessionIdle:  400 * time.Millisecond,
		AllowSession: true,
		AllowedRoots: []string{root},
	})
	conn := dialSession(t, srv, root, "sleep", "30")
	waitSessions(t, srv, 1)

	// 不读不写，等服务端 ping 探测失败后主动打掉连接。
	_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}
	waitSessions(t, srv, 0)
}

// 静默长管道命令（timeout 1500 python ... | tail -30）在 idle 超时后不得被杀。
// 用文件标记证明命令自然跑完：被 SIGKILL 时标记不会出现。
func TestSessionIdleActiveNotKilled(t *testing.T) {
	root := t.TempDir()
	flag := filepath.Join(root, "TAIL_DONE")
	srv := newTestServer(t, Config{
		MaxJobs:      2,
		MaxSessions:  2,
		SessionIdle:  300 * time.Millisecond,
		AllowSession: true,
		AllowedRoots: []string{root},
	})
	// sh 是根进程，sleep 是它的子进程；sleep 期间零输出。
	conn := dialSession(t, srv, root, "sh", "-c", fmt.Sprintf("sleep 1; echo DONE > %s", flag))
	waitSessions(t, srv, 1)

	// 客户端不读不写：服务端发的 ping 收不到 pong，read deadline 会超时，
	// 触发 idle-active 判据（进程组仍有 sleep 子进程）——此时不得杀进程。
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}

	// 等标记文件出现——命令跑完才会写。
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(flag); err == nil {
			return // 命令自然完成，未被误杀
		}
		if time.Now().After(deadline) {
			t.Fatal("静默长命令被误杀：标记文件未出现")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 会话不占任务槽：4 个空闲 pi 不应让 exec 被判成饱和。
func TestSessionsDoNotConsumeJobSlots(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{
		MaxJobs:      1,
		MaxSessions:  4,
		AllowSession: true,
		AllowedRoots: []string{root},
	})
	cwd := root
	dialSession(t, srv, cwd, "sleep", "30")
	waitSessions(t, srv, 1)

	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out strings.Builder
	code, err := c.Exec(ctx, client.ExecReq{Argv: []string{"echo", "hi"}, Cwd: cwd}, func(ev client.Event) {
		if ev.T == "out" {
			out.Write(ev.Bytes())
		}
	})
	if err != nil {
		t.Fatalf("会话占槽时 exec 失败: %v", err)
	}
	if code != 0 || !strings.Contains(out.String(), "hi") {
		t.Fatalf("exec 结果异常: code=%d out=%q", code, out.String())
	}
	if h := healthOf(t, srv); h.Active != 0 {
		t.Fatalf("任务槽未归还: active=%d", h.Active)
	}
}

// 默认（未配 -max-sessions）不设自设会话上限；显式配置仍生效。
func TestMaxSessionsDefaultUnlimited(t *testing.T) {
	srv := newTestServer(t, Config{MaxJobs: 3, AllowSession: true})
	if h := healthOf(t, srv); h.MaxSessions != 0 || h.MaxJobs != 3 {
		t.Fatalf("默认会话上限应为 0（不限）: %+v", h)
	}
}

// 健康检查如实报会话容量，控制面才能区分「会话满」和「任务满」。
func TestHealthReportsSessionCapacity(t *testing.T) {
	srv := newTestServer(t, Config{MaxJobs: 3, MaxSessions: 7, AllowSession: true})
	h := healthOf(t, srv)
	if !h.OK {
		t.Fatalf("health 未返回 ok: %s", h.ErrText)
	}
	if h.MaxJobs != 3 || h.MaxSessions != 7 {
		t.Fatalf("容量字段不对: jobs=%d/%d sess=%d/%d", h.Active, h.MaxJobs, h.Sessions, h.MaxSessions)
	}
}

// health 应暴露会话韧性配置（P0 可观测），供 bridge session 子命令读取。
func TestHealthReportsResilienceFields(t *testing.T) {
	srv := newTestServer(t, Config{
		MaxJobs: 3, MaxSessions: 5, AllowSession: true,
		SessionDetachGrace: 90 * time.Second,
		SessionReplayCap:   256,
		SessionQueueWait:   2 * time.Minute,
	})
	h := healthOf(t, srv)
	if !h.SessionResume || h.SessionGraceS != 90 || h.SessionQueueWaitS != 120 {
		t.Fatalf("韧性字段不对: resume=%v grace=%d queue=%d", h.SessionResume, h.SessionGraceS, h.SessionQueueWaitS)
	}
}

// shim 必须能从 health 拿到 pi 的真实目录，否则 -child-home 改动后
// 会继续把 auth/models 推到 /tmp（2026-11-22 auth_required 事故）。
func TestHealthReportsChildHomeAndPiDirs(t *testing.T) {
	home := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowSession: true, ChildHome: home})
	h := healthOf(t, srv)
	if h.ChildHome != home {
		t.Fatalf("child_home=%q want %q", h.ChildHome, home)
	}
	if want := filepath.Join(home, ".pi", "agent"); h.PiAgentDir != want {
		t.Fatalf("pi_agent_dir=%q want %q", h.PiAgentDir, want)
	}
	if want := filepath.Join(home, ".pi", "agent", "sessions"); h.PiSessionDir != want {
		t.Fatalf("pi_session_dir=%q want %q", h.PiSessionDir, want)
	}
}

// 轮转后全新运行时缺 cwd 时，拨号应就地建目录后 101，而不是 400。
func TestHandleSessionCreatesMissingCwd(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, MaxSessions: 4, AllowSession: true, AllowedRoots: []string{root}})

	missing := filepath.Join(root, "new", "nested", "work")
	// 1. 缺失的 cwd：握手成功，且目录被建出来。
	u, hdr := signedSessionURL(srv, missing, []string{"sleep", "30"})
	conn, resp, err := websocket.DefaultDialer.Dial(u, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("缺失 cwd 握手失败: %v (http %d)", err, code)
	}
	conn.Close()
	if st, err := os.Stat(missing); err != nil || !st.IsDir() {
		t.Fatalf("缺失的 cwd 未被创建: %v", err)
	}
	// 2. 再拨一次同一 cwd：幂等，同样成功。
	u2, hdr2 := signedSessionURL(srv, missing, []string{"sleep", "30"})
	conn2, resp2, err := websocket.DefaultDialer.Dial(u2, hdr2)
	if err != nil {
		code := 0
		if resp2 != nil {
			code = resp2.StatusCode
		}
		t.Fatalf("已存在 cwd 二次握手失败: %v (http %d)", err, code)
	}
	conn2.Close()
	// 3. 越界 cwd：仍 403。
	other := t.TempDir()
	outside := filepath.Join(other, "work")
	u3, hdr3 := signedSessionURL(srv, outside, []string{"sleep", "30"})
	conn3, resp3, err := websocket.DefaultDialer.Dial(u3, hdr3)
	if err == nil {
		conn3.Close()
		t.Fatal("越界 cwd 握手竟然成功")
	}
	if resp3 == nil || resp3.StatusCode != http.StatusForbidden {
		got := 0
		if resp3 != nil {
			got = resp3.StatusCode
		}
		t.Fatalf("越界 cwd 期望 403，得到 %d (%v)", got, err)
	}
	// 4. 已存在文件作 cwd：仍 400。
	f := filepath.Join(root, "afile")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	u4, hdr4 := signedSessionURL(srv, f, []string{"sleep", "30"})
	conn4, resp4, err := websocket.DefaultDialer.Dial(u4, hdr4)
	if err == nil {
		conn4.Close()
		t.Fatal("文件作 cwd 握手竟然成功")
	}
	if resp4 == nil || resp4.StatusCode != http.StatusBadRequest {
		got := 0
		if resp4 != nil {
			got = resp4.StatusCode
		}
		t.Fatalf("文件作 cwd 期望 400，得到 %d (%v)", got, err)
	}
	// 5. 未签名：401，且目录不能被建出来（鉴权在建目录之前）。
	missing2 := filepath.Join(root, "noauth", "work")
	q := url.Values{}
	q.Set("cwd", missing2)
	q.Add("arg", "sleep")
	q.Add("arg", "30")
	plain := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/session?" + q.Encode()
	conn5, resp5, err := websocket.DefaultDialer.Dial(plain, nil)
	if err == nil {
		conn5.Close()
		t.Fatal("未签名握手竟然成功")
	}
	if resp5 == nil || resp5.StatusCode != http.StatusUnauthorized {
		got := 0
		if resp5 != nil {
			got = resp5.StatusCode
		}
		t.Fatalf("未签名期望 401，得到 %d (%v)", got, err)
	}
	if _, err := os.Stat(missing2); !os.IsNotExist(err) {
		t.Fatalf("未签名请求竟然建出了目录: %v", err)
	}
}

// exec 同款：缺失的 cwd 应就地建目录后执行，而不是 400。
func TestExecCreatesMissingCwd(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, MaxSessions: 4, AllowSession: true, AllowedRoots: []string{root}})
	missing := filepath.Join(root, "exec", "work")
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out strings.Builder
	code, err := c.Exec(ctx, client.ExecReq{Argv: []string{"echo", "hi"}, Cwd: missing}, func(ev client.Event) {
		if ev.T == "out" {
			out.Write(ev.Bytes())
		}
	})
	if err != nil {
		t.Fatalf("缺失 cwd 的 exec 失败: %v", err)
	}
	if code != 0 || !strings.Contains(out.String(), "hi") {
		t.Fatalf("exec 结果异常: code=%d out=%q", code, out.String())
	}
	if st, err := os.Stat(missing); err != nil || !st.IsDir() {
		t.Fatalf("缺失的 cwd 未被创建: %v", err)
	}
}
