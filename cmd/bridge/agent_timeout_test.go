package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/agents"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
)

// TestCodegCLITimeout 回归 3m0s 被 codeg-cli 拒绝的问题：Go duration 的
// String() 会带 0 单位，必须换成纯秒数。
func TestCodegCLITimeout(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{3 * time.Minute, "180s"},
		{90 * time.Second, "90s"},
		{0, "180s"},
		{1500 * time.Millisecond, "1s"},
		{2 * time.Hour, "7200s"},
	}
	for _, c := range cases {
		got := codegCLITimeout(c.in)
		if got != c.want {
			t.Errorf("codegCLITimeout(%v) = %q, want %q", c.in, got, c.want)
		}
		if strings.Contains(got, "m0s") || strings.Contains(got, "h0m") {
			t.Errorf("codegCLITimeout(%v) = %q 含零值单位", c.in, got)
		}
	}
}

// 逐后端降级：单个/部分后端失败（503、超时、拒连）不能拖垮整张表，
// 可达后端照常出 exists，失败后端各自带 Failure/StatusCode。
func TestProbeRemoteAdaptersPerBackendDegrades(t *testing.T) {
	old := remoteProbeTimeout
	remoteProbeTimeout = 80 * time.Millisecond
	defer func() { remoteProbeTimeout = old }()

	backends := []client.Backend{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}
	boom := &client.HTTPStatusError{Status: "503 Service Unavailable", Code: http.StatusServiceUnavailable}
	refused := errors.New("dial tcp: connect: connection refused")

	rows := probeRemoteAdapters(context.Background(), "/work/x", backends, remoteProbeTimeout,
		func(ctx context.Context, b client.Backend, adapter string) (bool, error) {
			switch b.Name {
			case "a":
				return true, nil
			case "b":
				return false, boom
			case "c":
				<-ctx.Done() // 挂死：只等自己的超时
				return false, ctx.Err()
			default:
				return false, refused
			}
		})

	if len(rows) != len(backends) {
		t.Fatalf("rows = %d, want %d（一个后端失败不能少行）", len(rows), len(backends))
	}
	if rows[0].Backend != "a" || !rows[0].Exists || rows[0].Error != "" || rows[0].Failure != "" {
		t.Errorf("a 应正常: %+v", rows[0])
	}
	if rows[1].Exists || rows[1].Failure != client.FailHTTP || rows[1].StatusCode != http.StatusServiceUnavailable {
		t.Errorf("b 应标 http 503: %+v", rows[1])
	}
	if rows[2].Exists || rows[2].Failure != client.FailTimeout || !strings.Contains(rows[2].Error, "超时") {
		t.Errorf("c 应标超时: %+v", rows[2])
	}
	if rows[3].Failure != client.FailRefused || !strings.Contains(rows[3].Error, "refused") {
		t.Errorf("d 应标拒连: %+v", rows[3])
	}
}

// 全部后端都失败时也必须出满行，而不是退化成一个 error。
func TestProbeRemoteAdaptersAllFailStillReturnsRows(t *testing.T) {
	backends := []client.Backend{{Name: "a"}, {Name: "b"}}
	rows := probeRemoteAdapters(context.Background(), "/work/x", backends, time.Second,
		func(ctx context.Context, b client.Backend, adapter string) (bool, error) {
			return false, &client.HTTPStatusError{Status: "503 Service Unavailable", Code: 503}
		})
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, r := range rows {
		if r.Failure != client.FailHTTP || r.StatusCode != 503 || r.Error == "" {
			t.Errorf("每行都应单独标失败: %+v", r)
		}
	}
}

// adapter 探测成功但路径不存在：Error 有解释，且不算“探测失败”（Failure 空），
// 这样 load/reconcile 才能区分“后端连不上”和“后端在但没装 adapter”。
func TestProbeRemoteAdaptersMissingIsNotFailure(t *testing.T) {
	rows := probeRemoteAdapters(context.Background(), "/work/x", []client.Backend{{Name: "a"}}, time.Second,
		func(ctx context.Context, b client.Backend, adapter string) (bool, error) { return false, nil })
	if len(rows) != 1 || rows[0].Exists || rows[0].Error != "adapter 不存在" || rows[0].Failure != "" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestRemoteSummary(t *testing.T) {
	stats := []agents.RemoteStatus{
		{Backend: "ok", Exists: true},
		{Backend: "gone", Error: "adapter 不存在"},
		{Backend: "503", Error: "503 Service Unavailable", Failure: client.FailHTTP, StatusCode: 503},
		{Backend: "slow", Error: "探测超时: context deadline exceeded", Failure: client.FailTimeout},
	}
	s := summarizeRemote(stats)
	if s.Total != 4 || s.Present != 1 {
		t.Fatalf("summary = %+v", s)
	}
	if len(s.Failed) != 2 || len(s.Missing) != 1 || s.Missing[0] != "gone" {
		t.Fatalf("summary = %+v", s)
	}
	if txt := remoteSummaryText(stats); !strings.Contains(txt, "ok: ok") || !strings.Contains(txt, "503") {
		t.Fatalf("text = %q", txt)
	}
}

// configuredRemoteBackends 枚举配置里的全部远端后端（含预检会剔除的不健康后端），
// 并支持 -backend 收窄；本机后端/未知后端是配置层错误。
func TestConfiguredRemoteBackends(t *testing.T) {
	cfg := router.Config{Backends: []client.Backend{
		{Name: "remote-a", URL: "http://127.0.0.1:1"},
		{Name: "local", Local: true},
		{Name: "remote-b", URL: "http://127.0.0.1:2"},
	}}
	bs, err := configuredRemoteBackends(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 2 || bs[0].Name != "remote-a" || bs[1].Name != "remote-b" {
		t.Fatalf("bs = %+v（本机后端必须排除，顺序按配置）", bs)
	}
	if bs, err := configuredRemoteBackends(cfg, "remote-b"); err != nil || len(bs) != 1 || bs[0].Name != "remote-b" {
		t.Fatalf("bs = %+v err = %v", bs, err)
	}
	if _, err := configuredRemoteBackends(cfg, "local"); err == nil {
		t.Fatal("本机后端应报错：remote 只探远端")
	}
	if _, err := configuredRemoteBackends(cfg, "nope"); err == nil {
		t.Fatal("未知后端应报错")
	}
	if _, err := configuredRemoteBackends(router.Config{Backends: []client.Backend{{Name: "local", Local: true}}}, ""); err == nil {
		t.Fatal("只有本机后端时应报错：没有远端后端")
	}
}

// 端到端回归（本 lane 的主缺陷）：远端 503 不能让整次 status 变成一个 error。
// 三个后端：正常（adapter 存在）/ 503（relay 空载）/ 端口没人听，
// 必须出 3 行，可达后端照常 exists=true，503 与拒连各自标注、整体 err=nil。
func TestDefaultRemoteVerify503DoesNotCollapseWholeView(t *testing.T) {
	old := remoteProbeTimeout
	remoteProbeTimeout = 300 * time.Millisecond
	defer func() { remoteProbeTimeout = old }()

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/fs/stat" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"exists": true, "path": "/work/x"})
	}))
	defer okSrv.Close()

	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// relay 后端空载：最小 503、无 body。
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer emptySrv.Close()

	// 拿一个确定没人听的端口（打开再关掉）。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "backends.json")
	cfg := map[string]any{"backends": []map[string]any{
		{"name": "good", "url": okSrv.URL, "token": "t", "exec": true},
		{"name": "empty", "url": emptySrv.URL, "token": "t", "exec": true},
		{"name": "dead", "url": "http://" + deadAddr, "token": "t", "exec": true},
	}}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	verify := defaultRemoteVerify(cfgPath, "")
	stats, err := verify(context.Background(), "/work/x")
	if err != nil {
		t.Fatalf("部分后端失败不应返回整表错误: %v", err)
	}
	if len(stats) != 3 {
		t.Fatalf("stats = %d, want 3（每个后端一行）: %+v", len(stats), stats)
	}
	by := map[string]agents.RemoteStatus{}
	for _, s := range stats {
		by[s.Backend] = s
	}
	if g := by["good"]; !g.Exists || g.Error != "" || g.Failure != "" {
		t.Errorf("good = %+v", g)
	}
	if e := by["empty"]; e.Exists || e.Error == "" || e.Failure != client.FailHTTP || e.StatusCode != 503 {
		t.Errorf("empty 应单独标 503: %+v", e)
	}
	if d := by["dead"]; d.Exists || d.Error == "" || d.Failure != client.FailRefused {
		t.Errorf("dead 应单独标拒连: %+v", d)
	}
	if s := summarizeRemote(stats); s.Present != 1 || len(s.Failed) != 2 {
		t.Fatalf("summary = %+v", s)
	}
}
