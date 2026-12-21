package main

// D5 回归：`bridge sched why` 的默认配置路径必须跟随 $HOME（fakehome 可隔离），
// 而不是旧实现的 user.Current().HomeDir（root 下固定 /root，fakehome 与生产
// /home/collin 都失效 → 默认路径硬失败 rc=1）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeHome 造一个隔离 home：写入 .config/bridge/backends.json，并把调度状态
// （租约/亲和/冷却/健康）全部指到同一临时目录，保证测试不读宿主状态、不写租约。
func fakeHome(t *testing.T) (home, cfg, leasePath string) {
	t.Helper()
	home = t.TempDir()
	cfgDir := filepath.Join(home, ".config", "bridge")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(cfgDir, "backends.json")
	// 只放 local 后端：why 的 dry-run 不需要任何远端探活。
	raw := `{"backends":[{"name":"local","local":true}]}`
	if err := os.WriteFile(cfg, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_CONFIG", "")
	leasePath = filepath.Join(home, "colab-lease.json")
	t.Setenv("BRIDGE_AFFINITY", filepath.Join(home, "affinity.json"))
	t.Setenv("BRIDGE_COLAB_LEASE", leasePath)
	t.Setenv("BRIDGE_COLAB_CONTROL", filepath.Join(home, "colab-control.json"))
	t.Setenv("BRIDGE_COLAB_HEALTH", filepath.Join(home, "colab-health.json"))
	t.Setenv("BRIDGE_KAGGLE_LEASE", filepath.Join(home, "kaggle-lease.json"))
	t.Setenv("BRIDGE_MODELSCOPE_LEASE", filepath.Join(home, "modelscope-lease.json"))
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(home, "executor-dead.json"))
	t.Setenv("BRIDGE_SCHED", filepath.Join(home, "sched.json"))
	return home, cfg, leasePath
}

// 默认路径解析：$HOME 下有配置就必须用 $HOME 的（旧实现会返回 /root 下的路径）。
func TestDefaultConfigPathFollowsFakeHome(t *testing.T) {
	_, cfg, _ := fakeHome(t)
	if got := defaultConfigPath(); got != cfg {
		t.Fatalf("defaultConfigPath 应跟 $HOME 走: got=%q want=%q", got, cfg)
	}
	// 配置加载也要落在 fakehome 上（mustRouter 的可测形式）。
	rt, used, err := loadRouterConfig("")
	if err != nil || used != cfg {
		t.Fatalf("loadRouterConfig(\"\") = used=%q err=%v（期望 %q）", used, err, cfg)
	}
	if got := configuredBackends(rt); len(got) != 0 {
		t.Fatalf("local-only 配置不应有远端后端: %v", got)
	}
}

// BRIDGE_CONFIG 仍然优先于 $HOME 解析（与旧契约一致）。
func TestDefaultConfigPathEnvWinsOverFakeHome(t *testing.T) {
	_, _, _ = fakeHome(t)
	explicit := filepath.Join(t.TempDir(), "explicit.json")
	t.Setenv("BRIDGE_CONFIG", explicit)
	if got := defaultConfigPath(); got != explicit {
		t.Fatalf("BRIDGE_CONFIG 应优先: %q", got)
	}
}

// sched why 默认路径（不带 -config）在 fakehome 隔离下必须能跑完：
// 输出 why 面且不写租约（dry-run observe）。
func TestSchedWhyRunsUnderFakeHome(t *testing.T) {
	_, cfg, leasePath := fakeHome(t)
	if got := defaultConfigPath(); got != cfg {
		t.Fatalf("前置失败：默认路径没跟 fakehome 走: %q", got)
	}
	policy, mgr := loadSchedPolicy(&logger{})
	out := captureStdout(t, func() {
		whySched("", &policy, mgr, "sid:test-key", "claude", "", "", false, true)
	})
	for _, want := range []string{"key:        sid:test-key", "agent:      claude", "would be:", "wait_reason:", "local:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("sched why 输出缺少 %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(leasePath); !os.IsNotExist(err) {
		t.Fatalf("dry-run 不应写租约文件 %s（err=%v）", leasePath, err)
	}
}
