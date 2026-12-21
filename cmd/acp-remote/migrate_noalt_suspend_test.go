package main

// LANE-SESSION-SUSPEND-NOALT-DONE (2026-12-18) 验收夹具。
//
// P0-a：无替代租约时挂起（suspend）而非终局；挂起期按有界退避 15s->60s
// 观察新租约，每 60s 发心跳（tasks phase=noalt-wait + $/progress
// kind=bridge/noalt-suspend + MIGRATE-NOALT-HB）；新租约出现后自动
// session/load 续跑原会话；耗尽 2h 也是结构化 blocked（不是 auth_required）。
// 「无租约可试」不烧迁移租约名额（attempts=0）。

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

type noAltFixture struct {
	r         *acpRunner
	lg        *logRecorder
	out       *streamSink
	inW       io.WriteCloser
	leaseA    *fakeLease
	leaseB    *fakeLease
	remote    string
	local     string
	tasksPath string
	done      chan struct{}
	mu        sync.Mutex
	code      int
	fatal     string
}

func newNoAltFixture(t *testing.T, trace string) *noAltFixture {
	t.Helper()
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	leaseA := newFakeLease(t, "lease-a", root)
	leaseB := newFakeLease(t, "lease-b", root)
	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := adapterScript(t, root)
	tasksPath := filepath.Join(root, "tasks.jsonl")
	cfg := &acpConfig{
		trace: trace, tasksPath: tasksPath, agent: "pi",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none"}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	return &noAltFixture{
		r: r, lg: lg, out: out, inW: inW,
		leaseA: leaseA, leaseB: leaseB,
		remote: remote, local: local, tasksPath: tasksPath,
		done: make(chan struct{}),
	}
}

func (f *noAltFixture) start(admit func(preflight.Options) []preflight.Target) {
	f.r.admitFn = admit
	go func() {
		defer close(f.done)
		code, fatal := f.r.runTargets([]preflight.Target{f.leaseA.target}, "")
		f.mu.Lock()
		f.code, f.fatal = code, fatal
		f.mu.Unlock()
	}()
}

func (f *noAltFixture) write(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(f.inW, line+"\n"); err != nil {
		t.Fatalf("写 stdin 失败: %v", err)
	}
}

func (f *noAltFixture) beginSession(t *testing.T) {
	t.Helper()
	f.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	f.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+f.remote+`","mcpServers":[]}}`)
	if !f.out.waitFor(t, `"sessionId":"sid-int"`, 30*time.Second) {
		t.Fatalf("session/new 没有应答: %s", f.out.String())
	}
	sid := "sid-int"
	syncer := f.r.currentSyncer()
	if syncer == nil {
		t.Fatal("没有同步器")
	}
	seed := filepath.Join(f.local, fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), sid))
	content := "{\"type\":\"session\",\"id\":\"" + sid + "\",\"cwd\":\"" + f.remote + "\",\"timestamp\":\"2026-12-02T00:00:00Z\"}\n" +
		"{\"type\":\"message\",\"id\":\"m1\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n"
	if err := os.WriteFile(seed, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer.mu.Lock()
	syncer.localPath = seed
	syncer.puller.LocalPath = seed
	syncer.mu.Unlock()
	f.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"one"}]}}`)
	if !f.out.waitFor(t, "from-home-lease-a", 30*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", f.out.String())
	}
	if !f.lg.waitFor(t, "SESSION-SYNC-START", 10*time.Second) {
		t.Fatalf("首个 prompt 后应启动持续同步: %v", f.lg.lines)
	}
}

func (f *noAltFixture) stop(t *testing.T) {
	t.Helper()
	t.Setenv("BRIDGE_SESSION_MIGRATE", "0")
	f.leaseB.kill()
	select {
	case <-f.done:
	case <-time.After(30 * time.Second):
		t.Fatalf("runTargets 没有结束: %v", f.lg.lines)
	}
}

func (f *noAltFixture) result() (int, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.code, f.fatal
}

// FAIL_TO_PASS：#1 缩小参数（总预算 500ms、挂起上限 2h、心跳 200ms），
// 替代租约 Δ=1.2s 后出现；旧实现 500ms 就耗尽终局，新实现仍需挂起+心跳，
// 租约出现后自动 resume 同一会话。
func TestNoAltSuspendShrunkBudgetResumesWhenLeaseAppears(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "500ms")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "2h")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "30ms")
	t.Setenv("BRIDGE_SESSION_NOALT_HEARTBEAT", "200ms")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "1")
	t.Setenv("BRIDGE_STATE_DIR", t.TempDir())

	fx := newNoAltFixture(t, "t-noalt-shrunk")
	dead := migrateTargetFixture("colab-dead", sched.ColabLease{Status: "lost"}, "")
	var started atomic.Int64
	const delta = 1200 * time.Millisecond
	fx.start(func(preflight.Options) []preflight.Target {
		now := time.Now()
		if started.Load() == 0 {
			started.CompareAndSwap(0, now.UnixNano())
		}
		if now.Sub(time.Unix(0, started.Load())) < delta {
			return []preflight.Target{dead}
		}
		return []preflight.Target{fx.leaseB.target}
	})
	fx.beginSession(t)
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-NOALT-WAIT", 10*time.Second) {
		t.Fatalf("无替代租约应进入挂起退避: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-NOALT-HB", 5*time.Second) {
		t.Fatalf("挂起期应发心跳: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 30*time.Second) {
		t.Fatalf("替代租约出现后应自动 resume 原会话: %v", fx.lg.lines)
	}
	fx.write(t, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"sid-int","prompt":[{"type":"text","text":"two"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-b", 20*time.Second) {
		t.Fatalf("恢复后应在 lease-b 继续输出: %s | %v", fx.out.String(), fx.lg.lines)
	}
	rawOut := fx.out.String()
	if strings.Contains(rawOut, "auth_required") {
		t.Fatalf("租约扰动恢复路径不得出现 auth_required: %s", rawOut)
	}
	if !strings.Contains(rawOut, `"kind":"bridge/noalt-suspend"`) {
		t.Fatalf("挂起心跳应发 $/progress 帧 kind=bridge/noalt-suspend: %s", rawOut)
	}
	if _, fatal := fx.result(); fatal != "" {
		t.Fatalf("恢复路径不应 fatal: %s", fatal)
	}
	fx.stop(t)
	recs := readTaskPhases(t, fx.tasksPath)
	hb := 0
	for _, rec := range recs {
		if rec["phase"] != "noalt-wait" {
			continue
		}
		reason := fmt.Sprint(rec["reason"])
		if strings.Contains(reason, "reason=") && strings.Contains(reason, "suspend=true") {
			hb++
		}
	}
	if hb == 0 {
		t.Fatalf("tasks 应记录 phase=noalt-wait 心跳（含 reason=/suspend=true）: %+v", recs)
	}
}

// FAIL_TO_PASS：#2 虚拟时钟跑满 15 分钟挂起，每 60s 至少一次心跳，期间不烧
// 租约名额；15 分钟时替代租约出现，自动继续迁移并 resume。
func TestNoAltSuspendVirtual15MinHeartbeatAndResume(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "")
	t.Setenv("BRIDGE_DISPATCH_WAIT", "")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "15s")
	t.Setenv("BRIDGE_SESSION_NOALT_HEARTBEAT", "")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "1")
	t.Setenv("BRIDGE_STATE_DIR", t.TempDir())

	fx := newNoAltFixture(t, "t-noalt-v15")
	vc := newVClock()
	fx.r.nowFn = vc.now
	fx.r.sleepFn = vc.sleep
	start := vc.now()
	dead := migrateTargetFixture("colab-dead", sched.ColabLease{Status: "lost"}, "")
	fx.start(func(preflight.Options) []preflight.Target {
		if vc.now().Sub(start) < 15*time.Minute {
			return []preflight.Target{dead}
		}
		return []preflight.Target{fx.leaseB.target}
	})
	fx.beginSession(t)
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 30*time.Second) {
		t.Fatalf("虚拟 15 分钟后替代租约出现应自动 resume: %v", fx.lg.lines)
	}
	if strings.Contains(fx.out.String(), "auth_required") {
		t.Fatalf("恢复路径不得出现 auth_required: %s", fx.out.String())
	}
	fx.stop(t)
	recs := readTaskPhases(t, fx.tasksPath)
	hb := 0
	for _, rec := range recs {
		if rec["phase"] == "noalt-wait" {
			reason := fmt.Sprint(rec["reason"])
			if strings.Contains(reason, "elapsed=") && strings.Contains(reason, "suspend=true") {
				hb++
			}
		}
	}
	if hb < 14 {
		t.Fatalf("虚拟 15 分钟挂起应至少 14 次 noalt-wait 心跳，实得 %d", hb)
	}
	// 不能烧租约名额：结束后没有任何一轮因 lease-failed/attempts 增长。
	for _, line := range fx.lg.snapshot() {
		if strings.Contains(line, "attempts=1") {
			t.Fatalf("无租约可试不应占用租约名额: %v", fx.lg.snapshot())
		}
	}
}

// FAIL_TO_PASS：#3 虚拟时钟耗尽 2h 上限：仍是结构化 blocked
// （error_code=no_alternative_lease，非 auth_required），且 attempts=0。
func TestNoAltSuspendVirtualCapExhaustedStructuredBlocked(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "")
	t.Setenv("BRIDGE_DISPATCH_WAIT", "")
	t.Setenv("BRIDGE_SESSION_NOALT_HEARTBEAT", "")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "1")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "15s")
	t.Setenv("BRIDGE_LANE_ID", "lane-noalt-suspend-cap")
	state := t.TempDir()
	t.Setenv("BRIDGE_STATE_DIR", state)
	t.Setenv("HOME", t.TempDir())

	r, tasksFile := testRunner(t, nil)
	r.cfg.localCwd = t.TempDir()
	r.ctx = context.Background()
	r.dispatchExternalID = "sid-noalt"
	r.notePromptRequest([]byte(`{"jsonrpc":"2.0","id":"p-noalt","method":"session/prompt","params":{"sessionId":"sid-noalt"}}`))
	var out bytes.Buffer
	r.rawOutWriter = &out
	vc := newVClock()
	r.nowFn = vc.now
	r.sleepFn = vc.sleep
	dead := migrateTargetFixture("colab-e", sched.ColabLease{Status: "lost"}, "")
	r.admitFn = func(preflight.Options) []preflight.Target { return []preflight.Target{dead} }

	_, _, _, fatal := r.migrateSession(nil, migrateResult(), []preflight.Target{dead}, 0)
	if fatal == nil || fatal.action != stepFatal {
		t.Fatalf("挂起上限耗尽应 fatal: %+v", fatal)
	}
	_ = fatal
	if got := vc.waited(); got != 2*time.Hour {
		t.Fatalf("虚拟挂起应恰好等待 2h，实际 %s", got)
	}
	raw := out.String()
	if strings.Contains(raw, "auth_required") || strings.Contains(raw, `"recoverable":true`) {
		t.Fatalf("耗尽必须是结构化 blocked，不得伪装 auth_required/recoverable: %s", raw)
	}
	if !strings.Contains(raw, `"error_code":"no_alternative_lease"`) {
		t.Fatalf("错误帧应带 error_code=no_alternative_lease: %s", raw)
	}
	recs := readTaskPhases(t, tasksFile)
	hb := 0
	for _, rec := range recs {
		if rec["phase"] == "noalt-wait" {
			hb++
		}
	}
	if hb < 118 {
		t.Fatalf("2h 挂起应至少 118 次 noalt-wait 心跳，实得 %d", hb)
	}
	last := recs[len(recs)-1]
	if last["phase"] != "end" || last["error_code"] != "no_alternative_lease" {
		t.Fatalf("终局任务记录应为 end/no_alternative_lease: %+v", last)
	}
	if !strings.Contains(strings.Join(fxTaskReasons(recs), " | "), "attempts=0") {
		t.Fatalf("无租约挂起不应烧租约名额（应出现 attempts=0）: %v", fxTaskReasons(recs))
	}
	matches, err := filepath.Glob(filepath.Join(state, "lane-inbox", "lane-noalt-suspend-cap", "*-blocked-*.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("应写入恰好一条 inbox blocked: matches=%v err=%v", matches, err)
	}
	rawEvent, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawEvent), `"marker":"no_alternative_lease_blocked"`) {
		t.Fatalf("blocked marker 不对: %s", rawEvent)
	}
}

func fxTaskReasons(recs []map[string]any) []string {
	out := make([]string, 0, len(recs))
	for _, rec := range recs {
		for _, k := range []string{"reason", "error"} {
			if v, ok := rec[k]; ok && v != nil {
				out = append(out, fmt.Sprint(v))
			}
		}
	}
	return out
}

// 配置映射与挂起阈值登记/新派发 gate。
func TestNoAltSuspendEnvMappingAndCapRegistry(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "")
	t.Setenv("BRIDGE_DISPATCH_WAIT", "")
	if got := noAltSuspendTTL(); got != 2*time.Hour {
		t.Fatalf("默认挂起上限应为 2h，得到 %s", got)
	}
	// POOL-COLLAPSE-COLABA：DISPATCH_WAIT 是队列等待预算，不得映射为挂起上限。
	t.Setenv("BRIDGE_DISPATCH_WAIT", "10m")
	if got := noAltSuspendTTL(); got != 2*time.Hour {
		t.Fatalf("BRIDGE_DISPATCH_WAIT=10m 不得压塌挂起上限，应保持默认 2h，得到 %s", got)
	}
	// P0 池塌根治：legacy MIGRATE_BUDGET 是尝试预算，不得压塌挂起窗口。
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "10m")
	if got := noAltSuspendTTL(); got != 2*time.Hour {
		t.Fatalf("旧 BUDGET=10m 不得映射为挂起上限（应保持默认 2h），得到 %s", got)
	}
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "0")
	if got := noAltSuspendTTL(); got != 0 {
		t.Fatalf("SUSPEND_TTL=0 应表示不限（0），得到 %s", got)
	}
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "3h")
	if got := noAltSuspendTTL(); got != 3*time.Hour {
		t.Fatalf("SUSPEND_TTL=3h 应最高优先级，得到 %s", got)
	}
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	if got := noAltSuspendTTL(); got != 0 {
		t.Fatalf("NOALT_SUSPEND=off 应关闭挂起，得到 %s", got)
	}
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "1")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "3h")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "1")
	state := t.TempDir()
	t.Setenv("BRIDGE_STATE_DIR", state)
	t.Setenv("BRIDGE_SUSPEND_MAX_SESSIONS", "1")
	release := registerNoAltSuspend("trace-reg-a", "no lease")
	defer release()
	if got := liveSuspendedCount(); got != 1 {
		t.Fatalf("登记后 liveSuspendedCount=%d，期望 1", got)
	}
	if !suspendCapReached() {
		t.Fatal("达到阈值后 suspendCapReached 应为 true")
	}
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	if !r.gateSuspendCap(time.Now().Add(-time.Second)) {
		t.Fatal("超阈值且预算已过时 gateSuspendCap 应返回 true")
	}
	release()
	if got := liveSuspendedCount(); got != 0 {
		t.Fatalf("释放后 liveSuspendedCount=%d，期望 0", got)
	}
	if suspendCapReached() {
		t.Fatal("释放后不应超阈值")
	}
	t.Setenv("BRIDGE_SUSPEND_MAX_SESSIONS", "0")
	rel2 := registerNoAltSuspend("trace-reg-b", "no lease")
	defer rel2()
	if suspendCapReached() {
		t.Fatal("BRIDGE_SUSPEND_MAX_SESSIONS=0 应关闭阈值")
	}
}

// 真实 router 健康探测失败会带 "failure cooldown until ..." 文案；它只是
// 候选整池不可达的原因，不是选路器的“冷却等不起”终局边界，必须继续挂起。
func TestNoAltRouterFailureCooldownTextStillSuspends(t *testing.T) {
	why := `colab: Get "http://127.0.0.1:1/v1/health": dial tcp: connect: connection refused (failure cooldown until 2026-12-18T12:00:00Z); lease-b: http 503: lease-b not yet available (failure cooldown until 2026-12-18T12:00:00Z)`
	if noAltCooldownUnwaitable(why) {
		t.Fatalf("router failure cooldown 文本不应被当成不可等冷却: %q", why)
	}
	if !noAltCooldownUnwaitable("colab-x: 全部候选不可用: colab-x: cooldown 1s left; 冷却等不起: colab-x 解冻后只剩 0s") {
		t.Fatal("真正的冷却等不起终局原因应保持终局语义")
	}
	if !noAltCooldownUnwaitable("冷却没有随等待缩短: colab-x 已等 1s，解冻点后移；继续等只会吃满预算") {
		t.Fatal("滚动冷却终局原因应保持终局语义")
	}
}

// 真实 preflight 路径（无 admitFn、候选被拒导致 plan.Ordered 为空）下，
// migrationTargetLedgerHB 会在内部等待循环里一直等到 deadline；挂起心跳
// 必须能从该循环回调出去。回归烟雾测试踩到的缺口：只在 freeze 外层循环
// 发心跳时，真实二进制挂起 6s 后整个 2h 窗口没有任何 MIGRATE-NOALT-HB。
func TestNoAltHeartbeatCallbackInsidePreflightWaitLoop(t *testing.T) {
	c := newVClock()
	r, _, _ := migrationPoolRunner(t, "colab", c.now(), "colab-a")
	r.nowFn = c.now
	r.sleepFn = c.sleep
	// 估算远超租约内存，迫使 preflight 拒绝所有候选（Ordered 为空），
	// 走真实二进制里会长时间等待的内部循环。
	r.opts.EstMB = 999999
	calls := 0
	whySeen := ""
	ledger := newMigrationLedger(c.now(), migrationConfig{total: 10 * time.Second, maxLeases: 3, leaseRetries: 3, recheck: 200 * time.Millisecond})
	start := c.now()
	_, ok, why := r.migrationTargetLedgerHB(start.Add(2*time.Second), &migrationTried{}, 200*time.Millisecond, ledger, func(now time.Time, why string) {
		calls++
		whySeen = why
	})
	if ok {
		t.Fatalf("不存在的 kind 不应选中租约: %s", why)
	}
	if calls < 2 {
		t.Fatalf("内部等待循环至少应回调 2 次，实得 %d (why=%s)", calls, why)
	}
	if whySeen == "" {
		t.Fatal("onWait 应带出无替代租约原因")
	}
	if got := c.waited(); got < 1800*time.Millisecond {
		t.Fatalf("应虚拟等待到 deadline 附近，实得 %s", got)
	}
}
