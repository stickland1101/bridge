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
)

// signedSessionURL 按客户端的方式签一条会话请求，返回可直接 Dial 的 URL 与头。
func signedSessionURL(srv *httptest.Server, cwd string, argv []string) (string, http.Header) {
	q := url.Values{}
	q.Set("cwd", cwd)
	for _, a := range argv {
		q.Add("arg", a)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, _ := auth.NewNonce()
	hdr := http.Header{}
	hdr.Set(auth.HeaderVer, auth.SigVersion)
	hdr.Set(auth.HeaderNonce, nonce)
	hdr.Set(auth.HeaderTs, ts)
	hdr.Set(auth.HeaderSig, auth.Sign(testToken, ts, nonce, http.MethodGet, "/v1/session", q.Encode(), ""))
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/session?" + q.Encode(), hdr
}

// query 里的 argv/cwd 是执行内容，必须一起入签：
// 拿一条「echo hi」的合法签名改成「sh -c echo PWNED」，握手必须 401。
func TestSessionRejectsTamperedQuery(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowSession: true, AllowedRoots: []string{root}})

	u, hdr := signedSessionURL(srv, root, []string{"/bin/echo", "hi"})
	// 保持 path 与头不变，只改 query。
	q := url.Values{}
	q.Set("cwd", root)
	q.Add("arg", "/bin/sh")
	q.Add("arg", "-c")
	q.Add("arg", "echo PWNED")
	evil := u[:strings.Index(u, "?")+1] + q.Encode()

	conn, resp, err := websocket.DefaultDialer.Dial(evil, hdr)
	if err == nil {
		conn.Close()
		t.Fatal("篡改 query 后握手竟然成功")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		got := 0
		if resp != nil {
			got = resp.StatusCode
		}
		t.Fatalf("期望 401，得到 %d (%v)", got, err)
	}
}

// 同一份签名只能提交一次，300s 窗口内重放必须 401。
func TestReplayRejected(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowedRoots: []string{root}})

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, _ := auth.NewNonce()
	q := "path=" + url.QueryEscape(root)
	sig := auth.Sign(testToken, ts, nonce, http.MethodGet, "/v1/fs/stat", q, "")
	u := srv.URL + "/v1/fs/stat?" + q

	send := func() int {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		req.Header.Set(auth.HeaderVer, auth.SigVersion)
		req.Header.Set(auth.HeaderNonce, nonce)
		req.Header.Set(auth.HeaderTs, ts)
		req.Header.Set(auth.HeaderSig, sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	if code := send(); code != http.StatusOK {
		t.Fatalf("首次请求应 200，得到 %d", code)
	}
	if code := send(); code != http.StatusUnauthorized {
		t.Fatalf("重放应 401，得到 %d", code)
	}
}

// 旧版（v1）客户端没有 nonce，签名格式也不再匹配，必须明确拒绝而不是静默降级。
func TestRejectsV1Signature(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowedRoots: []string{root}})

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/fs/stat?path="+url.QueryEscape(root), nil)
	req.Header.Set(auth.HeaderTs, ts)
	req.Header.Set(auth.HeaderSig, "deadbeef")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("v1 签名应 401，得到 %d", resp.StatusCode)
	}
}

// 只读模式必须拒绝会话，否则 -read-only 等于没开。
func TestReadOnlyRejectsSession(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowSession: true, ReadOnly: true, AllowedRoots: []string{root}})

	u, hdr := signedSessionURL(srv, root, []string{"echo", "PWNED"})
	conn, resp, err := websocket.DefaultDialer.Dial(u, hdr)
	if err == nil {
		conn.Close()
		t.Fatal("只读模式下会话握手竟然成功")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		got := 0
		if resp != nil {
			got = resp.StatusCode
		}
		t.Fatalf("期望 403，得到 %d (%v)", got, err)
	}
}
