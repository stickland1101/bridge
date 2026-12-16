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

// pinPoolFixture 搭一套两个 colab 租约的池夹具：colab-a / colab-d 各一个直探
// 健康服务器 + executors 目录 + 租约文件（colab-d 的代次/到期由参数控制）。
func pinPoolFixture(t *testing.T, leaseDExpires time.Time, leaseDGen int64) (*router.Router, *sched.Manager, string) {
	t.Helper()
	now := time.Now()
	aSrv := healthServer(t, client.Health{OK: true, Name: "colab-a", Session: true,
		Sessions: 0, MaxSessions: 4, MemTotalMB: 12000, MemAvailMB: 10000,
		Load1: 0.2, CPU: 4, RuntimeKind: "colab", RuntimeID: "lease-a",
		LeaseStatus: "active", LeaseExpiresAt: now.Add(3 * time.Hour).Unix()})
	dSrv := healthServer(t, client.Health{OK: true, Name: "colab-d", Session: true,
		Sessions: 0, MaxSessions: 4, MemTotalMB: 12000, MemAvailMB: 10000,
		Load1: 3.0, CPU: 4, RuntimeKind: "colab", RuntimeID: "lease-d",
		LeaseStatus: "active", LeaseExpiresAt: leaseDExpires.Unix()})

	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "colab", "url": aSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi", "claude"}},
	}))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{
		map[string]any{"backend": "colab-a", "id": "lease-a", "status": "active",
			"role": "pool", "expires_at": now.Add(3 * time.Hour).Unix(), "generation": 1},
		map[string]any{"backend": "colab-d", "id": "lease-d", "status": "active",
			"role": "pool", "expires_at": leaseDExpires.Unix(), "generation": leaseDGen},
	}})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeKindExecutor(t, execDir, "colab-a", "colab", aSrv.URL, token, leasePath)
	writeKindExecutor(t, execDir, "colab-d", "colab", dSrv.URL, token, leasePath)

	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFromSources([]sched.LeaseSource{
		{Kind: sched.LeaseKindColab, Path: leasePath},
	}, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	return rt, mgr, execDir
}

func pinOpts(execDir string, pin sched.PinLease, mode string) Options {
	return Options{NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
		PinLease: pin, PinMode: mode}
}

// pin 命中：strict pin 到 colab-d，尽管 colab-a 负载更低，落点仍是 colab-d 且
// runtime_id 断言一致（落点实证）。
func TestChooseStrictPinHit(t *testing.T) {
	rt, mgr, execDir := pinPoolFixture(t, time.Now().Add(3*time.Hour), 5)
	pin := sched.PinLease{Backend: "colab-d", RuntimeID: "lease-d", Generation: 5}
	plan, err := Choose(context.Background(), rt, mgr, pinOpts(execDir, pin, sched.PinModeStrict))
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("strict pin 应命中 colab-d，rejected=%s pin=%s", plan.RejectedText(), plan.PinReason)
	}
	if plan.Target.Lease.Backend != "colab-d" {
		t.Fatalf("落点应为 colab-d，实际 %s", plan.Target.Lease.Backend)
	}
	if plan.Target.Lease.ID != "lease-d" || plan.Target.Health.RuntimeID != "lease-d" {
		t.Fatalf("runtime_id 断言失败: lease=%s health=%s",
			plan.Target.Lease.ID, plan.Target.Health.RuntimeID)
	}
	if !strings.Contains(plan.PinReason, "pin") {
		t.Fatalf("PinReason 应带 pin: %q", plan.PinReason)
	}
}

// pin 目标硬门不过（租约临期 < MinRemainingS）：strict 不准入，拒绝原因带
// pin 且 RejectedCode 保留硬门码（排队等待时 WaitReason 可见该码）。
func TestChooseStrictPinGateFailQueuesWithPinReason(t *testing.T) {
	rt, mgr, execDir := pinPoolFixture(t, time.Now().Add(5*time.Minute), 5) // < 900s 临期
	pin := sched.PinLease{Backend: "colab-d", RuntimeID: "lease-d", Generation: 5}
	plan, err := Choose(context.Background(), rt, mgr, pinOpts(execDir, pin, sched.PinModeStrict))
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("pin 目标临期不应准入")
	}
	reason := plan.RejectedText()
	if !strings.Contains(reason, "pin") {
		t.Fatalf("拒绝原因应带 pin: %q", reason)
	}
	code := plan.RejectedCode["colab"]
	if code != sched.WaitReasonLeaseExpiring && code != sched.WaitReasonLeaseDraining {
		t.Fatalf("硬门码应保留（lease_expiring/draining），实际 %q；完整=%s", code, plan.RejectedTextWithCodes())
	}
}

// 代次不符：strict 失败（pin_generation_mismatch），prefer 降级池选（落到负载
// 更低的 colab-a，且日志原因带失效说明）。
func TestChoosePinGenerationMismatch(t *testing.T) {
	rt, mgr, execDir := pinPoolFixture(t, time.Now().Add(3*time.Hour), 5)
	pin := sched.PinLease{Backend: "colab-d", RuntimeID: "lease-d", Generation: 99} // 实际 5

	plan, err := Choose(context.Background(), rt, mgr, pinOpts(execDir, pin, sched.PinModeStrict))
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("strict 代次不符必须失败")
	}
	if !strings.Contains(plan.RejectedTextWithCodes(), sched.WaitReasonPinGeneration) {
		t.Fatalf("strict 代次不符应带 pin_generation_mismatch: %s", plan.RejectedTextWithCodes())
	}

	plan, err = Choose(context.Background(), rt, mgr, pinOpts(execDir, pin, sched.PinModePrefer))
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Lease.Backend != "colab-a" {
		t.Fatalf("prefer 代次不符应降级池选（colab-a 更空闲），实际 %+v rejected=%s",
			plan.Target.Lease.Backend, plan.RejectedText())
	}
	if !strings.Contains(plan.Target.Reason, "失效") {
		t.Fatalf("prefer 降级原因应记录 pin 失效: %q", plan.Target.Reason)
	}
}

// strict 超时：Wait 排队到超时仍失败，TimedOut=true 且 PinReason 带 pin_timeout。
func TestWaitStrictPinTimeout(t *testing.T) {
	rt, mgr, execDir := pinPoolFixture(t, time.Now().Add(5*time.Minute), 5) // pin 目标临期，永远不过门
	pin := sched.PinLease{Backend: "colab-d", RuntimeID: "lease-d", Generation: 5}
	plan, err := Wait(context.Background(), rt, mgr, pinOpts(execDir, pin, sched.PinModeStrict),
		300*time.Millisecond, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("pin 目标一直不过门，超时应失败")
	}
	if !plan.TimedOut {
		t.Fatal("应标记 TimedOut")
	}
	if !strings.Contains(plan.PinReason, sched.WaitReasonPinTimeout) {
		t.Fatalf("超时失败应报 pin 原因（pin_timeout）: %q", plan.PinReason)
	}
}

// prefer 正常命中：pin 目标拿奖励，即使负载更高也胜出。
func TestChoosePreferPinHit(t *testing.T) {
	rt, mgr, execDir := pinPoolFixture(t, time.Now().Add(3*time.Hour), 5)
	pin := sched.PinLease{Backend: "colab-d", RuntimeID: "lease-d", Generation: 5}
	plan, err := Choose(context.Background(), rt, mgr, pinOpts(execDir, pin, sched.PinModePrefer))
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Lease.Backend != "colab-d" {
		t.Fatalf("prefer 应亲和到 colab-d（负载更高但有奖励），实际 %s rejected=%s",
			plan.Target.Lease.Backend, plan.RejectedText())
	}
}

func TestChooseExcludesFailedWinnerBeforePoolClaim(t *testing.T) {
	now := time.Now()
	rt, mgr, execDir := pinPoolFixture(t, now.Add(3*time.Hour), 5)
	ctx := context.Background()
	opts := pinOpts(execDir, sched.PinLease{}, "")
	first, err := Choose(ctx, rt, mgr, opts)
	if err != nil || first.Target.Lease.ID != "lease-a" || first.Target.Inflight == "" {
		t.Fatalf("expected initial lease-a claim: %s, %v", first.RejectedText(), err)
	}
	mgr.ReleaseColabInflight(first.Target.Inflight)
	opts.SkipLease = func(l sched.ColabLease) bool { return l.ID == first.Target.Lease.ID }
	next, err := Choose(ctx, rt, mgr, opts)
	if err != nil || next.Target.Lease.ID != "lease-d" || next.Target.Inflight == "" {
		t.Fatalf("excluded winner hid alternate: %s, %v", next.RejectedText(), err)
	}
	mgr.ReleaseColabInflight(next.Target.Inflight)

	opts.PinLease = sched.PinLease{Backend: "colab-a", RuntimeID: "lease-a", Generation: 1}
	opts.PinMode = sched.PinModeStrict
	strict, err := Choose(ctx, rt, mgr, opts)
	if err != nil || strict.OK() || !strings.Contains(strict.RejectedText(), "already attempted") {
		t.Fatalf("retry moved away from strict pin: %s, %v", strict.RejectedText(), err)
	}

	opts.PinMode = sched.PinModePrefer
	mgr.Colab.Health["colab-d"] = sched.ColabHealth{CooldownUntil: now.Add(time.Minute).Unix()}
	cool, err := Choose(ctx, rt, mgr, opts)
	if err != nil || cool.OK() || cool.RejectedCode["colab"] != sched.WaitReasonCooldown {
		t.Fatalf("retry bypassed cooldown: %s, %v", cool.RejectedTextWithCodes(), err)
	}
	if claims := mgr.Colab.InflightCounts(time.Now()); len(claims) != 0 {
		t.Fatalf("rejected attempts must not claim capacity: %v", claims)
	}
}
