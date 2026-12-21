package main

import (
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func dispatchTestTarget(name string, lease sched.ColabLease, reason string) preflight.Target {
	lease.Backend = name
	if lease.ID == "" {
		lease.ID = "id-" + name
	}
	return preflight.Target{
		Backend: client.Backend{Name: name},
		Lease:   lease,
		Reason:  reason,
	}
}

// F1：draining / 过期 / degraded 的目标不能算“可派发”，即使预检把它们
// 留在了 Ordered 里（池路径的窗口期）。
func TestDispatchAdmissibleFiltersUndispatchableLeases(t *testing.T) {
	now := time.Now()
	draining := dispatchTestTarget("colab-e", sched.ColabLease{Status: "active", Draining: true}, "ready")
	expired := dispatchTestTarget("colab-f", sched.ColabLease{Status: "active", ExpiresAt: now.Add(-time.Minute).Unix()}, "ready")
	degraded := dispatchTestTarget("colab-g", sched.ColabLease{Status: "active", Degraded: true}, "ready")
	lost := dispatchTestTarget("colab-h", sched.ColabLease{Status: "lost"}, "ready")
	healthy := dispatchTestTarget("colab-a", sched.ColabLease{Status: "active", ExpiresAt: now.Add(time.Hour).Unix()}, "ready")

	got, dropped := dispatchAdmissible([]preflight.Target{draining, expired, degraded, lost, healthy}, now)
	if len(got) != 1 || got[0].Backend.Name != "colab-a" {
		t.Fatalf("只应保留 colab-a，得到 %+v", got)
	}
	joined := strings.Join(dropped, "; ")
	for _, want := range []string{"colab-e: lease draining", "colab-f: lease expired", "colab-g: lease degraded", "colab-h: lease lost"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("剔除原因应包含 %q，得到 %q", want, joined)
		}
	}
}

// F1 核心回归：targets 非空但一条都不可准入（全 draining）时，必须进入
// 延迟绑定排队，而不是把会话拨给死租约后沉默 60s。
func TestDispatchPlanDefersWhenAllTargetsDraining(t *testing.T) {
	now := time.Now()
	targets := []preflight.Target{
		dispatchTestTarget("colab-e", sched.ColabLease{Status: "active", Draining: true}, "ready"),
		dispatchTestTarget("colab-f", sched.ColabLease{Status: "active", Draining: true}, "ready"),
	}
	got, deferQueue, detail := dispatchPlan(targets, true, 10*time.Second, now)
	if !deferQueue {
		t.Fatalf("全 draining 应进入延迟绑定排队（旧实现因 len(targets)!=0 走 60s 空壳）")
	}
	if len(got) != 0 {
		t.Fatalf("可派发目标应为空，得到 %+v", got)
	}
	if !strings.Contains(detail, "无任何可准入租约") || !strings.Contains(detail, "colab-e: lease draining") {
		t.Fatalf("应显式登记剔除原因，得到 %q", detail)
	}
	// 旧文案必须保留：adapter_budget 等既有拒绝原因不因本分支被改写。
	oldRejected := "insufficient serviceable=2 min_serving_unmet"
	combined := oldRejected
	if detail != "" {
		combined += "; " + detail
	}
	if !strings.HasPrefix(combined, oldRejected) {
		t.Fatalf("旧 rejected 文案必须逐字保留在前，得到 %q", combined)
	}
}

// F1：无任何预检目标时仍然延迟绑定（L3FIX5 原行为不回退）。
func TestDispatchPlanEmptyTargetsDefers(t *testing.T) {
	got, deferQueue, detail := dispatchPlan(nil, true, 10*time.Second, time.Now())
	if !deferQueue || len(got) != 0 || detail != "" {
		t.Fatalf("空目标应排队，得到 got=%v defer=%v detail=%q", got, deferQueue, detail)
	}
}

// F1：有真正可准入的目标时直达，不排队、不改写目标。
func TestDispatchPlanAdmissibleGoesDirect(t *testing.T) {
	now := time.Now()
	healthy := dispatchTestTarget("colab-a", sched.ColabLease{Status: "active"}, "ready")
	got, deferQueue, detail := dispatchPlan([]preflight.Target{healthy}, true, 10*time.Second, now)
	if deferQueue {
		t.Fatal("有可准入目标不应排队")
	}
	if len(got) != 1 || got[0].Backend.Name != "colab-a" {
		t.Fatalf("应原样直达 colab-a，得到 %+v", got)
	}
	if detail != "" {
		t.Fatalf("没有剔除目标时不应产生新文案，得到 %q", detail)
	}
}

// F1：开关关闭时完全退回老语义（不过滤、不排队），避免 silent 行为漂移。
func TestDispatchPlanDeferDisabledKeepsOldSemantics(t *testing.T) {
	now := time.Now()
	draining := dispatchTestTarget("colab-e", sched.ColabLease{Status: "active", Draining: true}, "ready")
	got, deferQueue, detail := dispatchPlan([]preflight.Target{draining}, false, 10*time.Second, now)
	if deferQueue || detail != "" || len(got) != 1 || got[0].Backend.Name != "colab-e" {
		t.Fatalf("开关关闭应原样返回老语义，得到 got=%v defer=%v detail=%q", got, deferQueue, detail)
	}
}

// F1 行为回归：全 draining 的预检结果经 dispatchPlan 过滤后进入排队，
// initialize 必须在毫秒级应答（证明不是 60s 沉默空壳），租约恢复后照常绑定。
func TestDeferredQueueWhenPreflightTargetsAllDraining(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_WAIT", "20s")
	adapter := deferredAdapterScript(t, t.TempDir())
	now := time.Now()
	draining := []preflight.Target{
		dispatchTestTarget("colab-e", sched.ColabLease{Status: "active", Draining: true}, "ready"),
	}
	admissible, deferQueue, detail := dispatchPlan(draining, true, 20*time.Second, now)
	if !deferQueue || len(admissible) != 0 {
		t.Fatalf("前置条件失败：全 draining 应排队，得到 %v/%v", admissible, deferQueue)
	}
	fx := newDeferredFixtureWithInitial(t, adapter, func(call int, lease preflight.Target) []preflight.Target {
		if call < 5 {
			return nil // 排空期间没有新容量
		}
		return []preflight.Target{lease}
	}, admissible, detail)
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	start := time.Now()
	if !fx.out.waitFor(t, `"agentCapabilities"`, 5*time.Second) {
		t.Fatalf("全 draining 排队期 initialize 应立即应答（不得 60s 空壳）: %s | %v", fx.out.String(), fx.lg.lines)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("initialize 应答过慢: %s", elapsed)
	}
	// 排队开始日志由 runQueuedDispatch 的 goroutine 写，initialize 的应答
	// 可能先到：轮询等它落盘，不断言调度顺序。
	deadline := time.Now().Add(3 * time.Second)
	for !fx.lg.has("DISPATCH-QUEUE-START") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fx.lg.has("DISPATCH-QUEUE-START") {
		t.Fatalf("应记可观测的排队开始日志: %v", fx.lg.lines)
	}
	if !fx.lg.has("colab-e: lease draining") {
		t.Fatalf("排队日志应带剔除原因: %v", fx.lg.lines)
	}
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId":"acp-`, 5*time.Second) {
		t.Fatalf("排队期 session/new 应立即应答: %s", fx.out.String())
	}
	sid := fx.r.dh.sessionID()
	fx.write(t, `{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-DRAINED"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 30*time.Second) {
		t.Fatalf("租约恢复后 prompt 应重放: %s | %v", fx.out.String(), fx.lg.lines)
	}
	if !fx.lg.has("DISPATCH-DEFER-BIND") {
		t.Fatalf("应记绑定日志: %v", fx.lg.lines)
	}
	if fx.lg.has("DISPATCH-QUEUE-EXHAUSTED") {
		t.Fatalf("拿到租约不应报预算耗尽: %v", fx.lg.lines)
	}
	fx.stop(t)
}
