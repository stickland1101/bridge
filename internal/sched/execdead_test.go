package sched

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/execstate"
)

// deadReporter 在指定路径上造一份真实的死亡标记（走 relay 用的同一写入端）。
func deadReporter(t *testing.T, deadPath string) *execstate.Reporter {
	t.Helper()
	dir := filepath.Dir(deadPath)
	return execstate.NewReporter(execstate.Options{
		EventsPath: filepath.Join(dir, "executor-events.jsonl"),
		MirrorPath: "", DeadPath: deadPath,
	})
}

// relay 判死 → sched 新派发立刻停绑（不等健康轮询把候选标成 unhealthy）。
func TestAdmissionRejectsDeadExecutor(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.DeadPath = filepath.Join(t.TempDir(), "executor-dead.json")
	if err := deadReporter(t, m.Colab.DeadPath).MarkDead("agent", time.Now(),
		"abnormal: 1006 abnormal closure", 3*time.Minute); err != nil {
		t.Fatal(err)
	}

	d, err := m.Decide(Request{Key: "cwd:/work/dead", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode == DecisionRemote && d.Backend == "agent" {
		t.Fatalf("已判死的执行端不应被派发：%+v", d)
	}
	why := d.Rejected["agent"]
	if !strings.Contains(why, "executor dead") {
		t.Fatalf("拒绝原因应说明执行端死亡，实际 %q（全部：%+v）", why, d.Rejected)
	}
	if d.RejectedCode["agent"] != WaitReasonBackendUnhealthy {
		t.Fatalf("code=%q，期望 %q", d.RejectedCode["agent"], WaitReasonBackendUnhealthy)
	}
}

// 重新注册会清标记；这里直接验证“标记没了就恢复派发”。
func TestAdmissionRestoredAfterDeadCleared(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.DeadPath = filepath.Join(t.TempDir(), "executor-dead.json")
	rep := deadReporter(t, m.Colab.DeadPath)
	if err := rep.MarkDead("agent", time.Now(), "abnormal: 1006", time.Minute); err != nil {
		t.Fatal(err)
	}
	// 两次用不同的会话 key：第一次若落了本地（远端被死亡标记挡掉）会写
	// affinity，复用同一个 key 就测不到“重新派发到远端”。
	if d, _ := m.Decide(Request{Key: "cwd:/work/dead2", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}}); d.Backend == "agent" {
		t.Fatalf("标死期间不应派发：%+v", d)
	}
	if _, err := rep.ClearDead("agent"); err != nil {
		t.Fatal(err)
	}
	d, err := m.Decide(Request{Key: "cwd:/work/alive2", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" {
		t.Fatalf("清标记后应恢复派发：mode=%s backend=%s rejected=%+v", d.Mode, d.Backend, d.Rejected)
	}
}

// 超过 DeadMarkStaleAfter 的标记不生效：兜底复核，避免一次误杀永久停绑。
func TestStaleDeadMarkDoesNotBlockAdmission(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.DeadPath = filepath.Join(t.TempDir(), "executor-dead.json")
	if err := deadReporter(t, m.Colab.DeadPath).MarkDead("agent",
		time.Now().Add(-DeadMarkStaleAfter-time.Minute), "abnormal: 1006", time.Minute); err != nil {
		t.Fatal(err)
	}
	d, err := m.Decide(Request{Key: "cwd:/work/stale", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" {
		t.Fatalf("过期标记不应挡派发：%+v", d)
	}
}

// colab 候选：死亡标记按执行端名（relay 侧）生效，拒绝码走 backend_unhealthy。
func TestColabAdmissionRejectsDeadLeaseBackend(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.DeadPath = filepath.Join(t.TempDir(), "executor-dead.json")
	if err := deadReporter(t, m.Colab.DeadPath).MarkDead("colab-b", time.Now(),
		"abnormal: unexpected EOF", time.Minute); err != nil {
		t.Fatal(err)
	}
	c := colabCandidate("colab-b", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted {
		t.Fatalf("判死的 colab 租约不应准入：%+v", adm)
	}
	if adm.Code != WaitReasonBackendUnhealthy || !strings.Contains(adm.Reason, "executor dead") {
		t.Fatalf("adm=%+v", adm)
	}
	// 同池的另一台不受影响。
	if adm := m.ColabAdmission(colabCandidate("colab-c", 2*time.Hour), time.Now()); !adm.Admitted {
		t.Fatalf("未判死的租约应正常准入：%+v", adm)
	}
}

// 已有 affinity 的会话也不该继续撞已判死的执行端（接续必然失败）。
func TestFitForAffinityRejectsDeadExecutor(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.DeadPath = filepath.Join(t.TempDir(), "executor-dead.json")
	c := testCandidate("agent", 2600, 1800, 500)
	now := time.Now()
	if !m.fitForAffinity(c, 500, true, now) {
		t.Fatal("未标死时应允许接续")
	}
	if err := deadReporter(t, m.Colab.DeadPath).MarkDead("agent", now, "abnormal: 1006", time.Minute); err != nil {
		t.Fatal(err)
	}
	if m.fitForAffinity(c, 500, true, now) {
		t.Fatal("已判死时不应允许接续")
	}
}

// Manager.Colab 缺失（老测试/未初始化）时查询死亡标记必须安全返回 false。
func TestExecutorDeadWithoutColabState(t *testing.T) {
	m := &Manager{}
	if _, dead := m.ExecutorDead("agent", time.Now()); dead {
		t.Fatal("没有 Colab 状态时不应报 dead")
	}
	s := &ColabRuntimeState{DeadPath: ""}
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(t.TempDir(), "none.json"))
	if _, dead := s.ExecutorDead("agent", time.Now()); dead {
		t.Fatal("文件不存在不应报 dead")
	}
}
