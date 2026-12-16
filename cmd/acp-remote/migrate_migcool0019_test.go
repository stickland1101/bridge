package main

// MIGRATION-COOLDOWN-0019 单测：整段预算被一次冷却等待吃掉、attempts=0。
//
// 现场（2026-12-16 10:07，trace=efe75720，用户报障）：
//
//	migration budget exhausted 10m/3 leases
//	attempts=0 retries=0 cooldown_waits=1 cooldown=9m50.151s wall=9m58s
//	candidate colab-h cooldown 2s left at expiry
//
// 一次冷却等待吃掉 9m50/10m 的预算，实际一次迁移尝试都没做。本组测试用
// 虚拟时钟（r.nowFn/r.sleepFn）按现场分钟级数值确定性复现，覆盖：
//  1. 现场原值（10m 预算 / colab-h 9m50.151s 冷却）：必须分段等、在冷却
//     解冻时醒来，并留下 ≥ minCooldownMargin 的尝试窗口 —— 选中即意味着
//     调用方必定 bumpLease（migrateSessionRound 里每个选中目标都会记账），
//     即「attempts>=1 before exhaustion」。
//  2. 单次冷却等待不得超过 maxMigrationCooldownWait（缓存 30s），否则新
//     租约入池/健康翻转/会话取消都会被长睡错过。
//  3. 冷却解冻后剩不下尝试窗口（10m 预算 / 9m59.5s 冷却）：不能立刻判死，
//     也不能把 10 分钟预算整段睡掉；有界观察 successor 后按明细终止
//     （MIGRATION-EXHAUSTED-1918）。
//  4. 观察窗内 successor 入池：新租约必须被选中，不得继续等旧冷却。
//  5. 观察窗受剩余预算硬约束：预算只剩 1m 时最多等到 deadline 前余量。
//  6. 余量刚好够等（10m 预算 / 9m55s 冷却）仍要等。
//  7. 护栏：候选都已试过、只是 recheck 等新租约时，不得因无关后端在长
//     冷却而提前终止。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// vclock 是迁移选路用的虚拟时钟：sleep 只推进 elapsed，不真睡。
type vclock struct {
	mu      sync.Mutex
	base    time.Time
	elapsed time.Duration
	waits   []time.Duration
}

func newVClock() *vclock {
	// 截到整秒：sched 健康账本按 Unix 秒存 CooldownUntil。
	return &vclock{base: time.Now().Truncate(time.Second)}
}

func (c *vclock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base.Add(c.elapsed)
}

func (c *vclock) sleep(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d > 0 {
		c.waits = append(c.waits, d)
		c.elapsed += d
	}
	return true
}

func (c *vclock) waited() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.elapsed
}

func (c *vclock) maxWait() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var best time.Duration
	for _, d := range c.waits {
		if d > best {
			best = d
		}
	}
	return best
}

func (c *vclock) waitCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waits)
}

// vclockRunner 造一个带虚拟时钟、只在健康账本里有冷却的 runner。
func vclockRunner(t *testing.T, c *vclock, cooldown map[string]time.Duration) (*acpRunner, *logRecorder) {
	t.Helper()
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	r.nowFn = c.now
	r.sleepFn = c.sleep
	health := map[string]sched.ColabHealth{}
	for name, d := range cooldown {
		health[name] = sched.ColabHealth{CooldownUntil: c.now().Add(d).Unix(), ConsecutiveFailures: 15}
	}
	r.mgr = &sched.Manager{Colab: &sched.ColabRuntimeState{Health: health}}
	lg := &logRecorder{}
	r.logf = lg.logf
	return r, lg
}

// 现场原值复现：10m 预算、唯一候选 colab-h 冷却 9m50.151s。
// 修复前会在预算耗尽时 attempts=0；修复后必须在冷却解冻时醒来、留下
// 有效尝试窗口（选中即调用方 bumpLease ⇒ attempts>=1）。
func TestMigCoolAttempts0TraceWaitsOutCooldownThenSelects(t *testing.T) {
	c := newVClock()
	cool := 9*time.Minute + 50*time.Second + 151*time.Millisecond
	r, lg := vclockRunner(t, c, map[string]time.Duration{"colab-h": cool})
	target := migrateTargetFixture("colab-h", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")

	// 线上预检会把冷却中的候选直接过滤掉：targets 为空，只剩健康账本。
	r.admitFn = func(preflight.Options) []preflight.Target {
		if r.migrationCooldownLeft(target, r.migrationNow()) > 0 {
			return nil
		}
		return []preflight.Target{target}
	}
	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	deadline := start.Add(cfg.total)

	got, ok, why := r.migrationTargetLedger(deadline, &migrationTried{}, cfg.recheck, ledger)
	if !ok || got.Backend.Name != "colab-h" {
		t.Fatalf("冷却解冻后应选中 colab-h（选中即调用方 bumpLease，attempts>=1），得到 ok=%v got=%+v why=%s ledger=%s",
			ok, got, why, ledger.text())
	}
	// 「在冷却结束时醒来」：等待总时长 ≈ 剩余冷却，而不是整段预算。
	grace := deadline.Sub(c.now())
	if grace < minCooldownMargin {
		t.Fatalf("解冻后应留下 ≥ %s 的尝试窗口，只剩 %s（ledger=%s）", minCooldownMargin, grace, ledger.text())
	}
	if c.waited() > cool+time.Second {
		t.Fatalf("等待时长 %s 不应超过冷却剩余 %s（ledger=%s）", c.waited(), cool, ledger.text())
	}
	if ledger.cooldownWaits == 0 {
		t.Fatalf("应记录冷却等待，ledger=%s", ledger.text())
	}
	if ledger.attempts != 0 {
		t.Fatalf("选路阶段不该自行记名额（attempts 由调用方记账），ledger=%s", ledger.text())
	}
	if !lg.has("MIGRATE-COOLDOWN-WAIT") || !lg.has("colab-h") {
		t.Fatalf("等待日志应带候选与剩余冷却明细: %v", lg.snapshot())
	}
}

// 单次冷却等待必须分段（≤ maxMigrationCooldownWait）：线上一次长睡 9m50
// 会错过新租约入池、健康翻转与会话取消。
func TestMigCoolSingleWaitNeverExceedsChunkCap(t *testing.T) {
	c := newVClock()
	r, _ := vclockRunner(t, c, map[string]time.Duration{"colab-h": 9*time.Minute + 50*time.Second})
	target := migrateTargetFixture("colab-h", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = func(preflight.Options) []preflight.Target {
		if r.migrationCooldownLeft(target, r.migrationNow()) > 0 {
			return nil
		}
		return []preflight.Target{target}
	}
	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	if _, ok, why := r.migrationTargetLedger(start.Add(cfg.total), &migrationTried{}, cfg.recheck, ledger); !ok {
		t.Fatalf("应等冷却解冻后选中，得到 why=%s", why)
	}
	if got := c.maxWait(); got > maxMigrationCooldownWait {
		t.Fatalf("单次冷却等待 %s 超过上限 %s（waits=%d）", got, maxMigrationCooldownWait, c.waitCount())
	}
	if c.waitCount() < 2 {
		t.Fatalf("长冷却应分段等待，实际只有 %d 次", c.waitCount())
	}
}

// 冷却解冻后剩不下有效尝试窗口：不能立刻判死，也不能睡穿整段预算。
// 9m59.5s 冷却 vs 10m 预算，解冻后只剩 0.5s < 5s 余量；MIGRATION-EXHAUSTED-1918
// 要求有界观察 successor（maxMigrationSuccessorWait）后带明细终止。
func TestMigCoolFutileWaitObservesSuccessorThenExits(t *testing.T) {
	c := newVClock()
	cool := 9*time.Minute + 59*time.Second + 500*time.Millisecond
	r, lg := vclockRunner(t, c, map[string]time.Duration{"colab-h": cool})
	r.admitFn = func(preflight.Options) []preflight.Target { return nil }
	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)

	got, ok, why := r.migrationTargetLedger(start.Add(cfg.total), &migrationTried{}, cfg.recheck, ledger)
	if ok {
		t.Fatalf("解冻后无尝试窗口且无 successor 不该选出目标，得到 %+v", got)
	}
	if spent := c.waited(); spent < maxMigrationSuccessorWait || spent > maxMigrationSuccessorWait+maxMigrationCooldownWait {
		t.Fatalf("应观察 successor 至上限 %s，实际 %s（ledger=%s）", maxMigrationSuccessorWait, spent, ledger.text())
	}
	if ledger.cooldownWaits == 0 {
		t.Fatalf("观察 successor 的等待应记账，ledger=%s", ledger.text())
	}
	for _, want := range []string{"colab-h", "cooldown", "left", "冷却等不起", "successor"} {
		if !strings.Contains(why, want) {
			t.Fatalf("终止原因应带候选/剩余冷却/等不起/successor 明细 %q，得到 %q", want, why)
		}
	}
	if !lg.has("MIGRATE-BRINGUP-WAIT") {
		t.Fatalf("应有 successor 观察日志: %v", lg.snapshot())
	}
}

// 观察窗内 successor 入池：新租约不在旧冷却里，必须立刻选中它，
// 而不是继续等 colab-h 的 9m59.5s 冷却。
func TestMigCoolSuccessorAppearsDuringBoundedWait(t *testing.T) {
	c := newVClock()
	r, lg := vclockRunner(t, c, map[string]time.Duration{"colab-h": 9*time.Minute + 59*time.Second + 500*time.Millisecond})
	successor := migrateTargetFixture("colab-new", sched.ColabLease{Status: "active"}, "http://127.0.0.1:2")
	appearAfter := 45 * time.Second
	r.admitFn = func(preflight.Options) []preflight.Target {
		if c.now().Sub(c.base) < appearAfter {
			return nil
		}
		return []preflight.Target{successor}
	}
	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)

	got, ok, why := r.migrationTargetLedger(start.Add(cfg.total), &migrationTried{}, cfg.recheck, ledger)
	if !ok || got.Backend.Name != "colab-new" {
		t.Fatalf("successor 入池后应选中 colab-new，得到 ok=%v got=%+v why=%s ledger=%s", ok, got, why, ledger.text())
	}
	if spent := c.waited(); spent > appearAfter+maxMigrationCooldownWait {
		t.Fatalf("successor 在 %s 入池，不该等 %s（账本只按 30s 分段观察）", appearAfter, spent)
	}
	if ledger.attempts != 0 {
		t.Fatalf("选路阶段不该自行记名额，ledger=%s", ledger.text())
	}
	if ledger.cooldownWaits == 0 {
		t.Fatalf("应记录 successor 观察等待，ledger=%s", ledger.text())
	}
	if !lg.has("MIGRATE-BRINGUP-WAIT") || !lg.has("MIGRATE-BRINGUP-READY") || !lg.has("colab-new") {
		t.Fatalf("日志应带 successor 等待/就绪与租约名: %v", lg.snapshot())
	}
}

// successor 观察窗受剩余预算硬约束：1m 预算 + 9m 冷却时，最多等到
// deadline 前 cooldownReserve，绝不睡过 deadline。
func TestMigCoolSuccessorWaitBoundedByRemainingBudget(t *testing.T) {
	c := newVClock()
	r, _ := vclockRunner(t, c, map[string]time.Duration{"colab-h": 9 * time.Minute})
	r.admitFn = func(preflight.Options) []preflight.Target { return nil }
	cfg := migrationConfig{total: time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	deadline := start.Add(cfg.total)

	_, ok, why := r.migrationTargetLedger(deadline, &migrationTried{}, cfg.recheck, ledger)
	if ok {
		t.Fatal("无 successor 时不该选出目标")
	}
	if spent := c.waited(); spent == 0 || spent > cfg.total {
		t.Fatalf("等待应 >0 且不超过剩余预算 %s，实际 %s", cfg.total, spent)
	}
	if !c.now().Before(deadline) {
		t.Fatalf("不得睡过 deadline：now=%s deadline=%s", c.now(), deadline)
	}
	if !strings.Contains(why, "successor") {
		t.Fatalf("预算受限的终止原因应带 successor 明细，得到 %q", why)
	}
}

// 冷却勉强够等（10m 预算 / 9m55s 冷却，解冻后 5s 余量）：仍然要等，
// 不能因为余量贴边就把冷却候选直接判死。
func TestMigCoolWaitJustFitsReserveStillWaits(t *testing.T) {
	c := newVClock()
	r, _ := vclockRunner(t, c, map[string]time.Duration{"colab-h": 9*time.Minute + 55*time.Second})
	target := migrateTargetFixture("colab-h", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = func(preflight.Options) []preflight.Target {
		if r.migrationCooldownLeft(target, r.migrationNow()) > 0 {
			return nil
		}
		return []preflight.Target{target}
	}
	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	deadline := start.Add(cfg.total)
	got, ok, why := r.migrationTargetLedger(deadline, &migrationTried{}, cfg.recheck, ledger)
	if !ok || got.Backend.Name != "colab-h" {
		t.Fatalf("余量刚好够等时应等解冻并选中，得到 ok=%v got=%+v why=%s", ok, got, why)
	}
	if grace := deadline.Sub(c.now()); grace < minCooldownMargin {
		t.Fatalf("解冻后应留下 ≥ %s 的尝试窗口，只剩 %s", minCooldownMargin, grace)
	}
}

// 回归护栏：「候选都已试过、只是 recheck 等新租约」不是冷却阻塞。即便
// 健康账本里另有无关后端在长冷却（等不起），也不能按冷却立即终止。
func TestMigCoolAllTriedNotFastFailedByUnrelatedCooldown(t *testing.T) {
	c := newVClock()
	r, _ := vclockRunner(t, c, map[string]time.Duration{"colab-other": 9*time.Minute + 59*time.Second})
	a := migrateTargetFixture("colab-a", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	b := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active"}, "http://127.0.0.1:2")
	r.admitFn = func(preflight.Options) []preflight.Target { return []preflight.Target{a, b} }
	tried := &migrationTried{}
	tried.mark(a)
	tried.mark(b)
	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	_, ok, why := r.migrationTargetLedger(start.Add(cfg.total), tried, cfg.recheck, ledger)
	if ok {
		t.Fatal("全部候选已试过不该选出目标")
	}
	if c.waited() == 0 {
		t.Fatalf("已试过候选应走 recheck 观察，而不是 t=0 按无关冷却终止: why=%q", why)
	}
}
