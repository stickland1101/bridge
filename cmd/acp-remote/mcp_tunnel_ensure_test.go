package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// lane0428FakeTunnelExec 模拟执行端 sh：区分非 bridge 检查、安装与 test -x。
type lane0428FakeTunnelExec struct {
	installFail map[string]bool
	verifyFail  map[string]bool
	nonBridge   map[string]bool
}

func (f *lane0428FakeTunnelExec) find(joined string) string {
	for _, p := range []string{"/usr/local/bin/codeg-mcp", mcpWrapperFallbackPath} {
		if strings.Contains(joined, p) {
			return p
		}
	}
	return ""
}

func (f *lane0428FakeTunnelExec) run(_ context.Context, req client.ExecReq, _ func(client.Event)) (int, error) {
	joined := strings.Join(req.Argv, " ")
	if len(req.Argv) > 0 && req.Argv[0] == "/bin/chmod" {
		return 0, nil
	}
	p := f.find(joined)
	if strings.Contains(joined, "grep -q bridge-ws-mcp-client") {
		if f.nonBridge[p] {
			return 3, nil
		}
		return 0, nil
	}
	if strings.Contains(joined, "base64 -d >") {
		if f.installFail[p] {
			return 1, nil
		}
		return 0, nil
	}
	if strings.Contains(joined, "test -x") {
		if f.verifyFail[p] {
			return 1, nil
		}
		return 0, nil
	}
	return 0, nil
}

func lane0428TunnelOps(f *lane0428FakeTunnelExec, putErr error) mcpTunnelOps {
	return mcpTunnelOps{
		putFile: func(context.Context, string, string, []byte, int64) error { return putErr },
		exec:    f.run,
	}
}

func lane0428Secret(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mcp-secret")
	if err := os.WriteFile(p, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLane0428EnsureMCPTunnelFallbackAndVerify(t *testing.T) {
	cases := []struct {
		name string
		f    *lane0428FakeTunnelExec
	}{
		{"primary-install-fail", &lane0428FakeTunnelExec{installFail: map[string]bool{"/usr/local/bin/codeg-mcp": true}}},
		{"primary-verify-fail", &lane0428FakeTunnelExec{verifyFail: map[string]bool{"/usr/local/bin/codeg-mcp": true}}},
		{"primary-non-bridge", &lane0428FakeTunnelExec{nonBridge: map[string]bool{"/usr/local/bin/codeg-mcp": true}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eff, err := ensureMCPTunnelWithOps(context.Background(), lane0428TunnelOps(tc.f, nil),
				"wss://example.test/v1/mcp", lane0428Secret(t), "/usr/local/bin/codeg-mcp", false)
			if err != nil {
				t.Fatalf("应回退成功：%v", err)
			}
			if eff != mcpWrapperFallbackPath {
				t.Fatalf("eff = %q，应回退到 %q", eff, mcpWrapperFallbackPath)
			}
		})
	}
}

func TestLane0428EnsureMCPTunnelBothFailExplicit(t *testing.T) {
	f := &lane0428FakeTunnelExec{installFail: map[string]bool{
		"/usr/local/bin/codeg-mcp": true,
		mcpWrapperFallbackPath:     true,
	}}
	eff, err := ensureMCPTunnelWithOps(context.Background(), lane0428TunnelOps(f, nil),
		"wss://example.test/v1/mcp", lane0428Secret(t), "/usr/local/bin/codeg-mcp", false)
	if err == nil || eff != "" {
		t.Fatalf("两头都失败应显式报错：eff=%q err=%v", eff, err)
	}
	for _, want := range []string{"MCP tunnel wrapper unavailable", "/usr/local/bin/codeg-mcp", mcpWrapperFallbackPath, "refusing silent degrade"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误缺 %q：%v", want, err)
		}
	}
}

func TestLane0428EnsureMCPTunnelSecretUploadFail(t *testing.T) {
	f := &lane0428FakeTunnelExec{}
	eff, err := ensureMCPTunnelWithOps(context.Background(), lane0428TunnelOps(f, errors.New("dial refused")),
		"wss://example.test/v1/mcp", lane0428Secret(t), "/usr/local/bin/codeg-mcp", false)
	if err == nil || eff != "" || !strings.Contains(err.Error(), "上传 secret") {
		t.Fatalf("secret 上传失败应显式报错：eff=%q err=%v", eff, err)
	}
}

func TestLane0428EnsureMCPTunnelMissingSecretLegacy(t *testing.T) {
	f := &lane0428FakeTunnelExec{}
	eff, err := ensureMCPTunnelWithOps(context.Background(), lane0428TunnelOps(f, nil),
		"wss://example.test/v1/mcp", filepath.Join(t.TempDir(), "missing"), "/usr/local/bin/codeg-mcp", false)
	if err != nil || eff != "" {
		t.Fatalf("未配置密钥保持旧行为：eff=%q err=%v", eff, err)
	}
}
