package a2aacp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/a2aserver"
)

func TestAdapterStderrCapturedAndRedactedOnFailure(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "adapter.sh")
	body := "#!/bin/sh\n" +
		"cat >&2 <<'EOF'\n" +
		"HTTP 503 model overloaded\n" +
		"ANTHROPIC_AUTH_TOKEN=sk-a2a-super-secret\n" +
		"EOF\n" +
		"exit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := New(Config{Command: script, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = r.EnsureSession(ctx, a2aserver.SessionRequest{ContextID: "ctx-stderr", Backend: "claude"})
	if err == nil {
		t.Fatal("adapter 初始化失败应返回 error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "HTTP 503 model overloaded") {
		t.Fatalf("错误中应带 adapter stderr 尾部以便定位 Initialize 失败: %q", msg)
	}
	if strings.Contains(msg, "sk-a2a-super-secret") {
		t.Fatalf("错误中泄露 adapter 明文密钥: %q", msg)
	}
	if !strings.Contains(msg, "<redacted>") {
		t.Fatalf("错误中应保留脱敏标记: %q", msg)
	}
}
