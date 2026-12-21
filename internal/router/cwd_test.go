package router

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// TestCwdFitsLocalBackend 覆盖本地后端 allowed_roots 白名单：白名单内放行、
// 白名单外拒绝；远程后端未配置 roots 时 fail-open（保持不动）。
func TestCwdFitsLocalBackend(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "proj", "x")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// t.TempDir() 的兄弟目录，必在 root 之外。
	outside := t.TempDir()

	rt := &Router{cfg: Config{AllowedRoots: map[string][]string{
		"local": {root},
	}}}
	local := client.Backend{Name: "local", Local: true}

	for _, p := range []string{root, sub} {
		if !rt.CwdFits(local, p) {
			t.Errorf("白名单内应放行：%q", p)
		}
	}
	for _, p := range []string{outside, "/etc", "/"} {
		if rt.CwdFits(local, p) {
			t.Errorf("白名单外应拒绝：%q", p)
		}
	}
	// 空 cwd（调用方未提供）fail-open，保持旧行为。
	if !rt.CwdFits(local, "") {
		t.Error("空 cwd 应放行（fail-open）")
	}
	// 远端后端（colab/agent）未配置 roots：不检查，不受本地白名单影响。
	colab := client.Backend{Name: "colab"}
	if !rt.CwdFits(colab, outside) {
		t.Error("未配置 roots 的远端后端应 fail-open")
	}
}

// TestCwdFitsProductionWhitelist 用线上白名单字面值验证语义：项目目录内放行，
// 项目目录外（如密钥目录）拒绝，/tmp 放行。目录不必真实存在（前缀判断按字面）。
func TestCwdFitsProductionWhitelist(t *testing.T) {
	roots := []string{
		"/home/collin/bridge", "/home/collin/colab-lab", "/home/collin/newapi",
		"/home/collin/okx", "/home/collin/one-agent", "/home/collin/management", "/tmp",
	}
	rt := &Router{cfg: Config{AllowedRoots: map[string][]string{"local": roots}}}
	local := client.Backend{Name: "local", Local: true}

	in := []string{
		"/home/collin/bridge/internal/server",
		"/home/collin/colab-lab/harness",
		"/home/collin/newapi/x",
		"/home/collin/okx/y",
		"/home/collin/one-agent/z",
		"/home/collin/management",
		"/tmp/anything",
	}
	for _, p := range in {
		if !rt.CwdFits(local, p) {
			t.Errorf("白名单内应放行：%q", p)
		}
	}
	out := []string{
		"/home/collin/.ssh",
		"/home/collin/.config/bridge",
		"/home/collin/bridgex", // 字符串前缀陷阱：不是 /home/collin/bridge 之下
		"/etc",
		"/root",
		"/home/collin",
	}
	for _, p := range out {
		if rt.CwdFits(local, p) {
			t.Errorf("白名单外应拒绝：%q", p)
		}
	}
}
