package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/auth"
)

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
