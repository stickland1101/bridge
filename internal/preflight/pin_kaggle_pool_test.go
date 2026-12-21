package preflight

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

// PIN-1 Kaggle 池落点修复（2026-12-09）：生产形态是 backends.json 一行通用名
// "kaggle"（kind=kaggle），executors 目录只有 kaggle.json（kind=kaggle，隧道
// 端口 19020）一份策略；租约名是 kaggle-balsercamps-N，没有同名 executor
// 策略/端口。池直探按租约名全跳过、池路径 undecided 退回单租约路径后，旧行级
// 过滤要求行名==pin.Backend（kaggle != kaggle-balsercamps-5）永拒，strict pin
// 对 Kaggle 租约不可达。本文件的夹具逐项复刻该形态：
//   - 后端行：只有一行 kaggle，健康服务器自报当前隧道执行端的 runtime_id；
//   - executors 目录：只有 kaggle.json（名字是行名，不是租约名）；
//   - 租约文件：kaggle-balsercamps-4 / -5 两条活租约，代次走 updated 回退
//     （EffectiveGeneration），与现网 pin 的 <updated> 口径一致。

const (
	kagglePinLease5ID = "balsercamps/bridge-kaggle-balsercamps-5-20261209T023733"
	kagglePinLease4ID = "balsercamps/bridge-kaggle-balsercamps-4-20261209T023733"
	kagglePinUpdated5 = int64(1765261200)
	kagglePinUpdated4 = int64(1765261100)
	kagglePinBackend5 = "kaggle-balsercamps-5"
	kagglePinBackend4 = "kaggle-balsercamps-4"
)

// kagglePinFixture 搭生产形态夹具。sampledRuntimeID 是健康服务器自报的
// runtime_id（隧道当前执行端身份，空串=不自报）；lease5Updated 控制 -5 租约的
// updated（代次），便于测代次不符。
func kagglePinFixture(t *testing.T, sampledRuntimeID string, lease5Updated int64) (*router.Router, *sched.Manager, string) {
	t.Helper()
	now := time.Now()
	srv := healthServer(t, client.Health{OK: true, Name: "kaggle", Session: true,
		Sessions: 0, MaxSessions: 10, MemTotalMB: 12000, MemAvailMB: 10000,
		Load1: 0.2, CPU: 2, RuntimeKind: "kaggle", RuntimeID: sampledRuntimeID,
		LeaseStatus: "active", LeaseExpiresAt: now.Add(3 * time.Hour).Unix()})

	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "kaggle", "url": srv.URL, "kind": "kaggle", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi", "claude"}},
	}))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "kaggle-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{
		map[string]any{"backend": kagglePinBackend4, "id": kagglePinLease4ID, "status": "active",
			"role": "pool", "expires_at": now.Add(3 * time.Hour).Unix(), "updated": kagglePinUpdated4},
		map[string]any{"backend": kagglePinBackend5, "id": kagglePinLease5ID, "status": "active",
			"role": "pool", "expires_at": now.Add(3 * time.Hour).Unix(), "updated": lease5Updated},
	}})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "kaggle.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 只有通用行名一份 executor 策略（名称 kaggle，不是租约名）——池直探按
	// 租约名找不到端口，这正是池路径 undecided 的现网形态。
	writeKindExecutor(t, execDir, "kaggle", "kaggle", srv.URL, token, leasePath)

	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFromSources([]sched.LeaseSource{
		{Kind: sched.LeaseKindKaggle, Path: leasePath},
	}, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	return rt, mgr, execDir
}

func kagglePinOpts(execDir string, pin sched.PinLease) Options {
	return Options{NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
		PinLease: pin, PinMode: sched.PinModeStrict}
}

// strict pin 命中 Kaggle 租约：后端行 kaggle + 租约 kaggle-balsercamps-5 +
// 代次=updated 被准入，落点租约是 -5 本人（不是同池的 -4）。
func TestChooseStrictPinKaggleHit(t *testing.T) {
	rt, mgr, execDir := kagglePinFixture(t, kagglePinLease5ID, kagglePinUpdated5)
	pin := sched.PinLease{Backend: kagglePinBackend5, RuntimeID: kagglePinLease5ID, Generation: kagglePinUpdated5}
	plan, err := Choose(context.Background(), rt, mgr, kagglePinOpts(execDir, pin))
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("strict pin 应命中 kaggle-balsercamps-5，rejected=%s pin=%s",
			plan.RejectedText(), plan.PinReason)
	}
	if plan.Target.Backend.Name != "kaggle" {
		t.Fatalf("后端行应是 kaggle 通用行，实际 %s", plan.Target.Backend.Name)
	}
	if plan.Target.Lease.Backend != kagglePinBackend5 {
		t.Fatalf("落点租约应为 %s，实际 %s", kagglePinBackend5, plan.Target.Lease.Backend)
	}
	if plan.Target.Lease.ID != kagglePinLease5ID || plan.Target.Health.RuntimeID != kagglePinLease5ID {
		t.Fatalf("runtime_id 断言失败: lease=%s health=%s",
			plan.Target.Lease.ID, plan.Target.Health.RuntimeID)
	}
}

// 显式 -backend kaggle + strict pin 到池内租约同样应准入（want 只选行，
// pin 选租约，两者不矛盾）。
func TestChooseStrictPinKaggleHitWithWant(t *testing.T) {
	rt, mgr, execDir := kagglePinFixture(t, kagglePinLease5ID, kagglePinUpdated5)
	pin := sched.PinLease{Backend: kagglePinBackend5, RuntimeID: kagglePinLease5ID, Generation: kagglePinUpdated5}
	opts := kagglePinOpts(execDir, pin)
	opts.Want = "kaggle"
	plan, err := Choose(context.Background(), rt, mgr, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Lease.Backend != kagglePinBackend5 {
		t.Fatalf("want=kaggle + pin -5 应准入 -5，实际 OK=%v lease=%s rejected=%s",
			plan.OK(), plan.Target.Lease.Backend, plan.RejectedText())
	}
}

// 代次不符（pin generation != 租约 updated）：被拒且带 pin 代次原因码。
func TestChooseStrictPinKaggleGenerationMismatch(t *testing.T) {
	rt, mgr, execDir := kagglePinFixture(t, kagglePinLease5ID, kagglePinUpdated5)
	pin := sched.PinLease{Backend: kagglePinBackend5, RuntimeID: kagglePinLease5ID, Generation: kagglePinUpdated5 + 999}
	plan, err := Choose(context.Background(), rt, mgr, kagglePinOpts(execDir, pin))
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("strict 代次不符必须被拒")
	}
	txt := plan.RejectedTextWithCodes()
	if !strings.Contains(txt, sched.WaitReasonPinGeneration) {
		t.Fatalf("应带 pin_generation_mismatch，实际 %s", txt)
	}
	if !strings.Contains(plan.RejectedText(), "generation") {
		t.Fatalf("拒绝原因应写明 generation 不符，实际 %s", plan.RejectedText())
	}
}

// 隧道当前执行端是同池另一条租约（-4）时，pin 到 -5 不得假准入：采样
// runtime_id 与 pin 矛盾，strict 以 pin_mismatch 拒绝（排队等 -5 上隧道）。
func TestChooseStrictPinKaggleSampledOtherLeaseRejected(t *testing.T) {
	rt, mgr, execDir := kagglePinFixture(t, kagglePinLease4ID, kagglePinUpdated5)
	pin := sched.PinLease{Backend: kagglePinBackend5, RuntimeID: kagglePinLease5ID, Generation: kagglePinUpdated5}
	plan, err := Choose(context.Background(), rt, mgr, kagglePinOpts(execDir, pin))
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatalf("隧道是 -4 时 pin -5 不得准入，实际 lease=%s", plan.Target.Lease.Backend)
	}
	txt := plan.RejectedTextWithCodes()
	if !strings.Contains(txt, sched.WaitReasonPinMismatch) {
		t.Fatalf("应带 pin_mismatch，实际 %s", txt)
	}
	if !strings.Contains(plan.RejectedText(), "pin") {
		t.Fatalf("拒绝原因应带 pin，实际 %s", plan.RejectedText())
	}
}

// 通用行健康不自报 runtime_id（合成租约）时，池内目标租约代次相符即认
// 池内租约：Target.Lease 升级为 -5 本人。
func TestChooseStrictPinKaggleGenericSampledNoRuntimeID(t *testing.T) {
	rt, mgr, execDir := kagglePinFixture(t, "", kagglePinUpdated5)
	pin := sched.PinLease{Backend: kagglePinBackend5, RuntimeID: kagglePinLease5ID, Generation: kagglePinUpdated5}
	plan, err := Choose(context.Background(), rt, mgr, kagglePinOpts(execDir, pin))
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("通用行无 runtime_id 时应按池内租约准入，rejected=%s", plan.RejectedText())
	}
	if plan.Target.Lease.Backend != kagglePinBackend5 || plan.Target.Lease.ID != kagglePinLease5ID {
		t.Fatalf("落点应升级为池内目标租约 -5，实际 %+v", plan.Target.Lease)
	}
}

// 无 pin 时行为不变：同一夹具直接选中通用行，落点租约与改动前一致
// （健康自报 -5 的 runtime_id，单租约路径按 runtime_id 解析到 -5）。
func TestChooseNoPinKaggleRowUnchanged(t *testing.T) {
	rt, mgr, execDir := kagglePinFixture(t, kagglePinLease5ID, kagglePinUpdated5)
	plan, err := Choose(context.Background(), rt, mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Backend.Name != "kaggle" || plan.Target.Lease.Backend != kagglePinBackend5 {
		t.Fatalf("无 pin 应照常选中 kaggle 行/-5 租约，实际 OK=%v backend=%s lease=%s rejected=%s",
			plan.OK(), plan.Target.Backend.Name, plan.Target.Lease.Backend, plan.RejectedText())
	}
}
