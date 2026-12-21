package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/executor"
)

func TestExecutorOnboardDryRunPrized(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "executors")
	out := captureStdout(t, func() {
		cmdExecutor([]string{"onboard", "-provider", "prized", "-name", "prized", "-dir", dir, "-dry-run"})
	})
	for _, want := range []string{
		"19021", "18883", "/v1/tunnel/register-prized",
		"max_concurrent 0", "priority 100", "pi,claude,qoder,codex", "/work,/tmp",
		"location = /v1/tunnel/register-prized", "[dry-run] 未写入任何文件",
		// 契约对齐：生命周期日志行 + 状态快照段。
		"生命周期日志:", `"event":"onboard"`, `"provider":"prized"`, `"kind":"resident"`,
		"状态快照:", `"state": "planned"`, `"lease": null`, `"balance": null`, `"health_ok": false`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("onboard dry-run 输出缺 %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("dry-run 不应创建策略目录，stat err=%v", err)
	}
}

func TestExecutorOnboardOffboardRoundTrip(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	polDir := filepath.Join(root, "executors")
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_CONFIG", filepath.Join(root, "backends.json"))
	t.Setenv("BRIDGE_SCHED", filepath.Join(root, "sched.json"))
	t.Setenv("BRIDGE_EXECUTOR_STATE", filepath.Join(root, "executors.json"))
	t.Setenv("BRIDGE_COLAB_CONTROL", filepath.Join(root, "colab-control.json"))

	out := captureStdout(t, func() {
		cmdExecutor([]string{"onboard", "-provider", "prized", "-name", "prized", "-dir", polDir})
	})
	if !strings.Contains(out, "已生成 token 文件") {
		t.Fatalf("onboard 应生成 token:\n%s", out)
	}
	if !strings.Contains(out, `"state": "onboarded"`) || !strings.Contains(out, "executed: token+policy written") {
		t.Fatalf("真实 onboard 应回填 executed 事件与 onboarded 状态:\n%s", out)
	}
	tokPath := filepath.Join(home, ".config", "bridge", "prized.token")
	fi, err := os.Stat(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("token 模式 %o want 600", fi.Mode().Perm())
	}
	if tokVal := strings.TrimSpace(string(mustRead(t, tokPath))); strings.Contains(out, tokVal) {
		t.Fatal("输出不应包含 token 值")
	}
	if _, err := executor.Load(filepath.Join(polDir, "prized.json")); err != nil {
		t.Fatal(err)
	}

	// offboard dry-run：不删任何东西。
	out = captureStdout(t, func() {
		cmdExecutor([]string{"offboard", "-name", "prized", "-dir", polDir, "-dry-run", "-timeout", "1s"})
	})
	if !strings.Contains(out, "[dry-run]") || !strings.Contains(out, "排空") || !strings.Contains(out, "吊销") {
		t.Fatalf("offboard dry-run 输出:\n%s", out)
	}
	// 契约对齐：三事件 drain→migrate→offboard 有序、状态 draining。
	iDrain := strings.Index(out, `"event":"drain"`)
	iMigrate := strings.Index(out, `"event":"migrate"`)
	iOff := strings.Index(out, `"event":"offboard"`)
	if !(iDrain >= 0 && iDrain < iMigrate && iMigrate < iOff) || !strings.Contains(out, `"state": "draining"`) {
		t.Fatalf("offboard 状态/事件序不对:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(polDir, "prized.json")); err != nil {
		t.Fatal("offboard dry-run 不应删策略")
	}
	if _, err := os.Stat(tokPath); err != nil {
		t.Fatal("offboard dry-run 不应吊销 token")
	}

	// offboard 真实执行：策略/token 消失，backends 清空，relay 组停用。
	control := filepath.Join(root, "relay-control.json")
	out = captureStdout(t, func() {
		cmdExecutor([]string{"offboard", "-name", "prized", "-dir", polDir, "-control", control, "-timeout", "1s"})
	})
	if !strings.Contains(out, "已吊销 token") {
		t.Fatalf("offboard 应吊销 token:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(polDir, "prized.json")); !os.IsNotExist(err) {
		t.Fatal("策略应已删除")
	}
	if _, err := os.Stat(tokPath); !os.IsNotExist(err) {
		t.Fatal("token 应已吊销")
	}
	raw := mustRead(t, filepath.Join(root, "backends.json"))
	if strings.Contains(string(raw), "prized") {
		t.Fatalf("backends 应已摘掉 prized: %s", raw)
	}
	raw = mustRead(t, control)
	if !strings.Contains(string(raw), `"18883"`) || !strings.Contains(string(raw), `"enabled": false`) {
		t.Fatalf("relay 组应停用:\n%s", raw)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
