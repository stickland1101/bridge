package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"net/http/httptest"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/server"
)

// captureStdout 运行 fn 并捕获其 os.Stdout 输出。
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	w.Close()
	os.Stdout = old
	return <-done
}

// 端到端：一个启用韧性配置的 server，bridge session status 应展示 R1/queue 字段。
func TestCmdSessionStatusShowsResilience(t *testing.T) {
	const token = "session-test-token-0123456789"
	srv := httptest.NewServer(server.New(server.Config{
		Token: token, Name: "agent-x", MaxJobs: 4, MaxSessions: 8, AllowSession: true,
		SessionDetachGrace: 90 * time.Second, SessionQueueWait: 2 * time.Minute,
	}).Handler())
	defer srv.Close()

	cfg := router.Config{Backends: []client.Backend{{Name: "agent-x", URL: srv.URL, Token: token}}}
	raw, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(t.TempDir(), "backends.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() { cmdSessionHealth(cfgPath, "status") })
	for _, want := range []string{"agent-x", "R1-enabled", "queue", "90", "120"} {
		if !strings.Contains(out, want) {
			t.Fatalf("session status 输出缺少 %q:\n%s", want, out)
		}
	}
}

func TestCmdSessionListShowsCapacity(t *testing.T) {
	const token = "session-test-token-0123456789"
	srv := httptest.NewServer(server.New(server.Config{
		Token: token, Name: "b1", MaxJobs: 4, MaxSessions: 8, AllowSession: true,
		SessionDetachGrace: 60 * time.Second,
	}).Handler())
	defer srv.Close()
	cfg := router.Config{Backends: []client.Backend{{Name: "b1", URL: srv.URL, Token: token}}}
	raw, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(t.TempDir(), "backends.json")
	os.WriteFile(cfgPath, raw, 0o600)

	out := captureStdout(t, func() { cmdSessionHealth(cfgPath, "list") })
	for _, want := range []string{"BACKEND", "b1", "SESSIONS", "RESUME"} {
		if !strings.Contains(out, want) {
			t.Fatalf("session list 输出缺少 %q:\n%s", want, out)
		}
	}
}

// 端到端：真实执行端上起两条会话，`session ps` 逐条列出状态，`session kill` 按前缀销毁。
func TestCmdSessionPSAndKill(t *testing.T) {
	const token = "session-test-token-0123456789"
	root := t.TempDir()
	core := server.New(server.Config{
		Token: token, Name: "exec-1", MaxJobs: 4, MaxSessions: 4, AllowSession: true,
		AllowedRoots: []string{root}, SessionDetachGrace: time.Minute,
	})
	srv := httptest.NewServer(core.Handler())
	defer srv.Close()
	defer core.Close()

	b := client.Backend{Name: "exec-1", URL: srv.URL, Token: token}
	raw, _ := json.Marshal(router.Config{Backends: []client.Backend{b, {Name: "local", Local: true}}})
	cfgPath := filepath.Join(t.TempDir(), "backends.json")
	os.WriteFile(cfgPath, raw, 0o600)

	// 一条保持连接（ACTIVE），一条建好就断开（SUSPENDED）。
	open := func(id string) *websocket.Conn {
		c, err := client.New(b).SessionResumable(context.Background(), root, []string{"sleep", "60"})
		if err != nil {
			t.Fatal(err)
		}
		c.WriteMessage(websocket.BinaryMessage, proto.HelloFrame(proto.Hello{SessionID: id, ResumeToken: "tok-" + id, Protocol: 2, CommandID: "c"}))
		if _, _, err := c.ReadMessage(); err != nil { // Welcome
			t.Fatal(err)
		}
		return c
	}
	keep := open("aaaa-keep")
	defer keep.Close()
	open("bbbb-drop").Close()

	var out string
	deadline := time.Now().Add(3 * time.Second)
	for {
		out = captureStdout(t, func() {
			if !cmdSessionPS(cfgPath, "") {
				t.Error("session ps 应成功")
			}
		})
		if strings.Contains(out, "SUSPENDED") || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"BACKEND", "exec-1", "aaaa-keep", "ACTIVE", "bbbb-drop", "SUSPENDED", "后回收", "sleep 60", root} {
		if !strings.Contains(out, want) {
			t.Fatalf("session ps 输出缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tok-") {
		t.Fatalf("session ps 不应出现恢复令牌:\n%s", out)
	}

	// 前缀唯一 → 销毁；不存在 → 报错；销毁后列表里消失。
	if err := cmdSessionKill(cfgPath, "", "zzzz"); err == nil {
		t.Fatal("不存在的 id 应报错")
	}
	out = captureStdout(t, func() {
		if err := cmdSessionKill(cfgPath, "", "bbbb"); err != nil {
			t.Errorf("按前缀销毁失败: %v", err)
		}
	})
	if !strings.Contains(out, "exec-1/bbbb-drop") {
		t.Fatalf("应报告销毁了哪条会话: %q", out)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		out = captureStdout(t, func() { cmdSessionPS(cfgPath, "exec-1") })
		if !strings.Contains(out, "bbbb-drop") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("销毁后会话仍在列表里:\n%s", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(out, "aaaa-keep") {
		t.Fatalf("另一条会话不应受影响:\n%s", out)
	}
}
