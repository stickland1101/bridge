package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/tasklog"
)

func runnerWithColabState(t *testing.T, healthPath string) *acpRunner {
	t.Helper()
	return &acpRunner{
		f:   &acpFlags{},
		cfg: &acpConfig{trace: "cooldown-test"},
		mgr: &sched.Manager{
			Policy: sched.Policy{Colab: sched.ColabPolicy{
				FailureThreshold: 1, FailureCooldownS: 300,
			}},
			Colab: &sched.ColabRuntimeState{HealthPath: healthPath},
		},
		appendTask: func(tasklog.Record) {},
		errTail:    tasklog.NewTail(4096),
	}
}

func readColabHealth(t *testing.T, path string) map[string]sched.ColabHealth {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 health 文件: %v", err)
	}
	var f struct {
		Backends map[string]sched.ColabHealth `json:"backends"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("解析 health 文件: %v\n%s", err, raw)
	}
	return f.Backends
}

func stepTarget(name string) preflight.Target {
	return preflight.Target{Backend: client.Backend{Name: name}}
}

// adapter 缺失 / 清单未声明属于工件类错误，不能把整个 Colab 后端指数冷却：
// 冷却期间所有 agent 的新拨号都会被 preflight 0ms 拒掉。
func TestAdapterStepErrorDoesNotCoolBackend(t *testing.T) {
	dir := t.TempDir()
	health := filepath.Join(dir, "health.json")
	r := runnerWithColabState(t, health)

	target := stepTarget("colab")
	target.Lease.Backend = "colab-a"
	err := fmt.Errorf("远端 adapter /work/bin/pi 不存在，且清单 builtin 未声明它")
	s := r.handleStepError(target, err, "artifact_failed", 0, 1, artifactStep)
	if s.action != stepFatal {
		t.Fatalf("无本地回退时应致命，得到 action=%v", s.action)
	}
	if _, statErr := os.Stat(health); !os.IsNotExist(statErr) {
		t.Fatalf("adapter 类错误不应写 backend 冷却状态，文件却存在：%v", statErr)
	}

	// 对照：真正的连通类步骤（workspace push）失败仍应累计并冷却。
	_ = r.handleStepError(target, fmt.Errorf("dial tcp 10.0.0.1:443: connection refused"),
		"push_failed", 0, 1, pushStep)
	ledger := readColabHealth(t, health)
	if _, ok := ledger["colab"]; ok {
		t.Fatal("a preparation failure must not cool the router alias")
	}
	be, ok := ledger["colab-a"]
	if !ok {
		t.Fatal("连通类错误应记录 backend 失败")
	}
	if be.CooldownUntil == 0 {
		t.Fatalf("达到阈值后应进入冷却，实际 %+v", be)
	}
}
