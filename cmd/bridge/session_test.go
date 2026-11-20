package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/server"
	"net/http/httptest"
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
