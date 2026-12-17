package client

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/auth"
)

func TestExecSendsTraceHeader(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Bridge-Trace")
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"t":"exit","code":0,"trace":"tr-1"}` + "\n"))
	}))
	defer srv.Close()
	var echoed string
	code, err := New(Backend{Name: "t", URL: srv.URL}).Exec(context.Background(),
		ExecReq{Argv: []string{"true"}, Trace: "tr-1"}, func(ev Event) {
			echoed = ev.Trace
		})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if got != "tr-1" || echoed != "tr-1" {
		t.Fatalf("header=%q echoed=%q", got, echoed)
	}
}

func TestPutTarSendsStickyHeader(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Bridge-Sticky")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// 设了 StickyTrace：PutTar 带 X-Bridge-Sticky 头。
	c := New(Backend{Name: "t", URL: srv.URL})
	c.StickyTrace = "abc-123"
	if err := c.PutTar(context.Background(), "/tmp/.acp-env", bytes.NewReader([]byte("x"))); err != nil {
		t.Fatalf("PutTar: %v", err)
	}
	if got != "abc-123" {
		t.Fatalf("sticky header=%q, want %q", got, "abc-123")
	}

	// 未设 StickyTrace：不带头，行为与旧版一致。
	c2 := New(Backend{Name: "t", URL: srv.URL})
	got = ""
	if err := c2.PutTar(context.Background(), "/tmp/.acp-env", bytes.NewReader([]byte("x"))); err != nil {
		t.Fatalf("PutTar: %v", err)
	}
	if got != "" {
		t.Fatalf("sticky header=%q, want empty", got)
	}
}

func TestSessionSendsStickyHeader(t *testing.T) {
	var got string
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Bridge-Sticky")
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// 保持连接，让客户端完成 DialContext 后再关。
		time.Sleep(100 * time.Millisecond)
	}))
	defer srv.Close()

	c := New(Backend{Name: "t", URL: srv.URL})
	c.StickyTrace = "abc-123"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := c.SessionResumableTraced(ctx, "/tmp", []string{"true"}, "abc-123")
	if err != nil {
		t.Fatalf("SessionResumableTraced: %v", err)
	}
	defer conn.Close()
	if got != "abc-123" {
		t.Fatalf("sticky header=%q, want %q", got, "abc-123")
	}
}

func TestSignPathStripsBasePrefix(t *testing.T) {
	cases := []struct {
		name string
		base string
		path string
		want string
	}{
		{"无前缀", "https://host:7860", "/v1/exec", "/v1/exec"},
		{"根前缀", "https://host/", "/v1/exec", "/v1/exec"},
		{"gradio 前缀", "https://host/gradio", "/gradio/v1/exec", "/v1/exec"},
		{"gradio 尾斜杠", "https://host/gradio/", "/gradio/v1/session", "/v1/session"},
		{"多级前缀", "https://host/a/b", "/a/b/v1/exec", "/v1/exec"},
		{"路径不匹配前缀", "https://host/gradio", "/v1/exec", "/v1/exec"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cl := New(Backend{URL: c.base, Token: "x"})
			got := cl.signPath(c.path)
			if got != c.want {
				t.Fatalf("signPath(%q) base=%q = %q, want %q", c.path, c.base, got, c.want)
			}
		})
	}
}

// 非 200 时错误信息应带上状态码，而不是 JSON 解码报错。
func TestHealthReportsHTTPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "page not found", http.StatusNotFound)
	}))
	defer srv.Close()

	h := New(Backend{URL: srv.URL, Token: "x"}).Health(context.Background())
	if h.OK {
		t.Fatal("404 不应判为健康")
	}
	if !strings.Contains(h.ErrText, "http 404") {
		t.Fatalf("错误信息缺少状态码: %q", h.ErrText)
	}
}

func TestHealthOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"name":"n","active":1,"max_jobs":4,"sessions":2,"max_sessions":6}`))
	}))
	defer srv.Close()

	h := New(Backend{URL: srv.URL, Token: "x"}).Health(context.Background())
	if !h.OK || h.Name != "n" {
		t.Fatalf("health 解析错误: %+v", h)
	}
	if h.Active != 1 || h.MaxJobs != 4 || h.Sessions != 2 || h.MaxSessions != 6 {
		t.Fatalf("容量字段丢失: %+v", h)
	}
}

// SysInfo 必须走签名请求，且字段全部落到结构体上（漏 tag 会让 status -v 显示 0）。
func TestSysInfoOK(t *testing.T) {
	const token = "unit-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sysinfo" {
			http.NotFound(w, r)
			return
		}
		err := auth.Verify(token, r.Header.Get(auth.HeaderTs), r.Header.Get(auth.HeaderNonce), r.Method,
			r.URL.Path, r.URL.RawQuery, "", r.Header.Get(auth.HeaderSig), time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"name":"n","host":"h1","uptime_s":99,"load1":0.5,"load5":0.4,
			"load15":0.3,"cpu":2,"mem_total_mb":1806,"mem_avail_mb":546,"mem_used_pct":69.7,
			"swap_total_mb":2951,"swap_used_mb":380,"disk_path":"/work","disk_total_mb":40204,
			"disk_used_mb":20540,"disk_used_pct":51.1,"procs":151}`))
	}))
	defer srv.Close()

	si := New(Backend{URL: srv.URL, Token: token}).SysInfo(context.Background())
	if si.ErrText != "" {
		t.Fatalf("ErrText = %s", si.ErrText)
	}
	if !si.OK || si.Name != "n" || si.Host != "h1" || si.UptimeS != 99 {
		t.Fatalf("基本字段错误: %+v", si)
	}
	if si.MemAvailM != 546 || si.MemTotalM != 1806 || si.SwapUsedM != 380 {
		t.Fatalf("内存字段错误: %+v", si)
	}
	if si.Load1 != 0.5 || si.CPU != 2 || si.DiskUsed != 20540 || si.Procs != 151 {
		t.Fatalf("负载/磁盘字段错误: %+v", si)
	}
}

func TestSysInfoReportsHTTPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "404 page not found", http.StatusNotFound)
	}))
	defer srv.Close()

	si := New(Backend{URL: srv.URL, Token: "x"}).SysInfo(context.Background())
	if si.ErrText == "" || !strings.Contains(si.ErrText, "http 404") {
		t.Fatalf("错误信息应带状态码: %q", si.ErrText)
	}
}

func TestPushPullDirRoundTrip(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	var uploaded []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/fs/put":
			uploaded, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		case "/v1/fs/get":
			w.Header().Set("Content-Type", "application/gzip")
			_ = archive.TarGz(w, src, archive.Options{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(Backend{Name: "t", URL: srv.URL})
	if _, err := c.PushDir(context.Background(), src, "/work/x"); err != nil {
		t.Fatal(err)
	}
	if len(uploaded) == 0 {
		t.Fatal("push 没有上传内容")
	}
	got := t.TempDir()
	if _, err := archive.ExtractTarGz(bytes.NewReader(uploaded), got); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(got, "a.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("push 内容错误: %q err=%v", b, err)
	}

	dst := t.TempDir()
	n, err := c.PullDir(context.Background(), "/work/x", dst)
	if err != nil || n != 1 {
		t.Fatalf("pull n=%d err=%v", n, err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "a.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("pull 内容错误: %q err=%v", b, err)
	}
}

// relay 后端空载时按设计回最小 503（无 body）：错误文案必须是人话，
// 同时保留状态码/失败分类给上层判断，不能再是 "http 503: empty body"。
func TestHealthEmptyBody503IsReadable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	h := New(Backend{URL: srv.URL, Token: "x"}).Health(context.Background())
	if h.OK {
		t.Fatal("503 不应判为健康")
	}
	if h.ErrText != "relay 503（后端空载）" {
		t.Fatalf("空 body 503 应映射成可读文案，得到 %q", h.ErrText)
	}
	if strings.Contains(h.ErrText, "empty body") {
		t.Fatalf("不应再暴露 empty body：%q", h.ErrText)
	}
	if h.StatusCode != http.StatusServiceUnavailable || h.Failure != FailHTTP {
		t.Fatalf("状态码/失败分类丢失：%+v", h)
	}
}

// 连接被拒绝要归到 refused，而不是笼统的 unreachable：运维排查路径不同。
func TestHealthRefusedClassification(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // 端口已释放：连接会立即被拒

	h := New(Backend{URL: "http://" + addr, Token: "x"}).Health(context.Background())
	if h.OK {
		t.Fatal("连接被拒不应判为健康")
	}
	if h.Failure != FailRefused {
		t.Fatalf("Failure = %q，期望 %q（err=%q）", h.Failure, FailRefused, h.ErrText)
	}
}

func TestExecMergesBackendAndRequestEnv(t *testing.T) {
	cases := []struct {
		name string
		skip bool
		want map[string]string
	}{
		{"request-overrides-backend", false, map[string]string{"A": "backend", "B": "request", "C": "request"}},
		{"maintenance-exec-skips-backend", true, map[string]string{"B": "request", "C": "request"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req ExecReq
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				got = req.Env
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write([]byte(`{"t":"exit","code":0}` + "\n"))
			}))
			defer srv.Close()
			c := New(Backend{Name: "t", URL: srv.URL, Env: map[string]string{"A": "backend", "B": "backend"}})
			code, err := c.Exec(context.Background(), ExecReq{
				Argv: []string{"true"}, Env: map[string]string{"B": "request", "C": "request"}, SkipBackendEnv: tc.skip,
			}, nil)
			if err != nil || code != 0 {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("child env = %v, want %v", got, tc.want)
			}
		})
	}
}
