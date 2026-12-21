package sched

// COOLDOWN-REPROBE-DEADLOCK 验收夹具（internal/sched 侧）。
//
// 背景：池全灭后新实例被旧实例的 cooldown 挡住；cooldown 到期后的复探
// 失败又把旧的连续失败次数翻倍续期，形成“永远差一次”的死锁。
//
// 本文件只钉 cooldown 语义：
//  1. cooldown/失败账本按实例键控：旧实例（或无实例的遗留记录）不得
//     阻断新实例；同一实例仍按原语义阻断。
//  2. 冷却到期后的半开复探失败不得沿用旧 streak 指数续期，只从本次
//     探活重新起算。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeRawHealth(t *testing.T, path string, backends map[string]map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "backends": backends})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func rawHealthBackend(t *testing.T, path, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Backends map[string]map[string]any `json:"backends"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("解析 health: %v\n%s", err, raw)
	}
	return f.Backends[name]
}

// PASS_TO_PASS（实例键控已在 b4b0f72 落地，这里留作回归护栏）：旧实例的
// cooldown 不能挡新实例。
func TestCooldownOldInstanceDoesNotBlockNewInstance(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	c := testColabCandidate(t, now, 2*time.Hour)
	c.RuntimeID = "inst-new"

	writeRawHealth(t, m.Colab.HealthPath, map[string]map[string]any{
		"colab": {
			"instance_id":          "inst-old",
			"consecutive_failures": 4,
			"cooldown_until":       now.Add(20 * time.Minute).Unix(),
			"last_error":           "old instance dial failed",
		},
	})
	m.Colab.Reload()

	if adm := m.ColabAdmission(c, now); !adm.Admitted {
		t.Fatalf("旧实例 cooldown 不应阻断新实例：%+v", adm)
	}
}

// PASS_TO_PASS（回归护栏）：没有实例身份的遗留 cooldown 记录不能挡带实例的新会话；
// 但不带实例身份的旧调用方仍按原语义看到冷却（兼容旧调用方）。
func TestCooldownLegacyRecordWildcardOnlyForIdentitylessCaller(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	writeRawHealth(t, m.Colab.HealthPath, map[string]map[string]any{
		"colab": {
			"consecutive_failures": 2,
			"cooldown_until":       now.Add(10 * time.Minute).Unix(),
			"last_error":           "legacy backend-keyed cooldown",
		},
	})
	m.Colab.Reload()

	withInstance := testColabCandidate(t, now, 2*time.Hour)
	withInstance.RuntimeID = "inst-new"
	if adm := m.ColabAdmission(withInstance, now); !adm.Admitted {
		t.Fatalf("遗留 cooldown 不应阻断具体实例：%+v", adm)
	}
	identityless := testColabCandidate(t, now, 2*time.Hour)
	if adm := m.ColabAdmission(identityless, now); adm.Admitted || adm.Code != WaitReasonCooldown {
		t.Fatalf("无实例身份的旧调用方应保持冷却语义：%+v", adm)
	}
}

// PASS_TO_PASS：同一实例的 cooldown 仍然阻断。
func TestCooldownSameInstanceStillBlocks(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	c := testColabCandidate(t, now, 2*time.Hour)
	c.RuntimeID = "inst-same"
	writeRawHealth(t, m.Colab.HealthPath, map[string]map[string]any{
		"colab": {
			"instance_id":          "inst-same",
			"consecutive_failures": 2,
			"cooldown_until":       now.Add(10 * time.Minute).Unix(),
			"last_error":           "dial failed",
		},
	})
	m.Colab.Reload()
	if adm := m.ColabAdmission(c, now); adm.Admitted || adm.Code != WaitReasonCooldown {
		t.Fatalf("同一实例冷却中应拒绝：%+v", adm)
	}
}

// FAIL_TO_PASS：冷却到期后的复探失败不能把旧 streak 翻倍续期。
func TestCooldownExpiredReprobeDoesNotSelfRenew(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "colab-health.json")
	st := &ColabRuntimeState{HealthPath: path}
	now := time.Unix(1_800_000_000, 0)

	if err := st.NoteFailureFor("colab-a", "inst-1", "first dial failed", now, 1, 300); err != nil {
		t.Fatal(err)
	}
	if h := rawHealthBackend(t, path, "colab-a"); h == nil || int64(h["cooldown_until"].(float64)) != now.Add(300*time.Second).Unix() {
		t.Fatalf("首次失败应为 base 300s 冷却：%+v", h)
	}

	// 冷却已经过期，半开复探再次失败：只从本次探活起算，不得 600s。
	probeAt := now.Add(301 * time.Second)
	if err := st.NoteFailureFor("colab-a", "inst-1", "half-open probe failed", probeAt, 1, 300); err != nil {
		t.Fatal(err)
	}
	h := rawHealthBackend(t, path, "colab-a")
	until := int64(h["cooldown_until"].(float64))
	if want := probeAt.Add(300 * time.Second).Unix(); until != want {
		t.Fatalf("过期复探应重新按 base 冷却：until=%d want=%d（旧 streak 不得自我续期），record=%+v", until, want, h)
	}
	if failures := int(h["consecutive_failures"].(float64)); failures != 1 {
		t.Fatalf("过期复探应从 1 次失败重新起算，得到 %d", failures)
	}
}

// PASS_TO_PASS（回归护栏）：同一 backend 名下换成新实例时，失败账本归零后重新计数。
func TestCooldownFailureForNewInstanceResetsOldLedger(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "colab-health.json")
	st := &ColabRuntimeState{HealthPath: path}
	now := time.Unix(1_800_000_000, 0)
	writeRawHealth(t, path, map[string]map[string]any{
		"colab-a": {
			"instance_id":          "inst-old",
			"consecutive_failures": 5,
			"cooldown_until":       now.Add(30 * time.Minute).Unix(),
			"last_error":           "old",
		},
	})
	st.Reload()

	if err := st.NoteFailureFor("colab-a", "inst-new", "new instance dial failed", now, 2, 300); err != nil {
		t.Fatal(err)
	}
	h := rawHealthBackend(t, path, "colab-a")
	if failures := int(h["consecutive_failures"].(float64)); failures != 1 {
		t.Fatalf("新实例应从 1 次失败起算，得到 %d（record=%+v）", failures, h)
	}
}
