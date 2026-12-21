package main

// MIGRATION-COOLDOWN-0018 单测：秒级冷却预算根因修复。
//
// 5294/5300 同分钟 migration_exhausted：候选全冷却（colab-g 只剩 1s），
// 墙钟 9m59s/3 租约预算耗尽，未推工作丢失；5271/5236 同族。
//
// 根因（线上路径）：remoteTargets 的预检用现开 Manager 读盘健康快照，
// 冷却候选被直接过滤，targets 为空时根本进不了「等 targets 里冷却候选」
// 的分支，只能按 15s recheck 空转，并在 now+recheck>deadline 时把
// 「1s 后就解冻」的候选判耗尽。固定 5s 余量同样会把秒级冷却挡在门外。
//
// 本组测试覆盖真实预检和显式候选的冷却等待：
//   1. 1s cooldown 场景（recheck 大于剩余预算也不能直接判耗尽）；
//   2. 全冷却时等最短冷却解冻后成功（不长睡、不烧租约名额）；
//   3. 预算边缘（剩 3s、冷却 1s）仍等解冻重试；
//   4. 真无候选 / 冷却等不起时仍按墙钟预算终止且原因带候选明细。

import (
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// Keep test candidates explicit even when cooling. Production gets exact
// candidate cooldowns from the preflight plan, not a global health scan.
func fixtureAdmit(targets ...preflight.Target) func(preflight.Options) []preflight.Target {
	return func(preflight.Options) []preflight.Target { return targets }
}

// 1s cooldown + recheck(15s) 大于剩余预算：必须等 1s 解冻后选中，
// 不得像旧代码那样因 now+recheck>deadline 立即判 no_alternative_lease。
func TestMigCool1sCooldownNearRecheckEdgeWaitedNotExhausted(t *testing.T) {
	c := newVClock()
	r, _, _ := migrationPoolRunner(t, "colab", c.now(), "colab-g")
	r.nowFn, r.sleepFn = c.now, c.sleep
	lg := &logRecorder{}
	r.logf = lg.logf
	if err := r.mgr.Colab.NoteFailure("colab-g", "cooling", c.now(), 1, 1); err != nil {
		t.Fatal(err)
	}
	ledger := newMigrationLedger(c.now(), migrationConfig{total: 3 * time.Second, maxLeases: 3, leaseRetries: 3})
	got, ok, why := r.migrationTargetLedger(ledger.deadline, &migrationTried{}, 15*time.Second, ledger)
	r.inflight.holdTarget(got)
	if !ok || got.Lease.Backend != "colab-g" || got.Inflight != "colab-g" {
		t.Fatalf("1s 冷却解冻后应选中并认领 colab-g，得到 ok=%v got=%+v why=%s", ok, got, why)
	}
	if elapsed := c.waited(); elapsed != time.Second {
		t.Fatalf("应等到 1s 的解冻点，耗时 %s", elapsed)
	}
	if ledger.cooldownWaits != 1 || ledger.attempts != 0 {
		t.Fatalf("冷却等待不得烧租约名额: %+v", ledger)
	}
	if !lg.has("MIGRATE-COOLDOWN-WAIT") || !lg.has("colab-g") || !lg.has("cooldown") {
		t.Fatalf("等待日志应带候选与剩余冷却明细: %v", lg.lines)
	}
}

// 候选全冷却（30s 与 1s 并存）：必须等最短的 1s 解冻并选中它，
// 不能长睡到 30s，也不能判全冷却耗尽。
func TestMigCoolAllCoolingWaitsShortestThenSucceeds(t *testing.T) {
	r, lg := coolingRunner(t, map[string]time.Duration{
		"colab-a": 30 * time.Second,
		"colab-b": 1 * time.Second,
	})
	a := migrateTargetFixture("colab-a", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	b := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active"}, "http://127.0.0.1:2")
	r.admitFn = fixtureAdmit(a, b)
	ledger := newMigrationLedger(time.Now(), migrationConfig{total: 10 * time.Second, maxLeases: 3, leaseRetries: 3})
	start := time.Now()
	got, ok, why := r.migrationTargetLedger(time.Now().Add(9*time.Second), &migrationTried{}, 15*time.Second, ledger)
	elapsed := time.Since(start)
	if !ok || got.Backend.Name != "colab-b" {
		t.Fatalf("应等最短冷却后选中 colab-b，得到 ok=%v got=%+v why=%s", ok, got, why)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("不该等 30s 长冷却，耗时 %s", elapsed)
	}
	if ledger.attempts != 0 {
		t.Fatalf("全冷却等待不得烧租约名额: %+v", ledger)
	}
	if !lg.has("colab-b: cooldown") || !lg.has("colab-a: cooldown") {
		t.Fatalf("等待/原因明细应同时带两条候选与剩余冷却: %v", lg.lines)
	}
}

// 预算边缘：剩余 3s、冷却 1s。固定 5s 余量（旧逻辑）下等待窗为负、
// 直接耗尽；秒级冷却缩放余量后必须等解冻重试。
func TestMigCool1sCooldownAtBudgetEdgeWaited(t *testing.T) {
	r, _ := coolingRunner(t, map[string]time.Duration{"colab-g": 1 * time.Second})
	target := migrateTargetFixture("colab-g", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = fixtureAdmit(target)
	ledger := newMigrationLedger(time.Now(), migrationConfig{total: 3 * time.Second, maxLeases: 3, leaseRetries: 3})
	got, ok, why := r.migrationTargetLedger(time.Now().Add(3*time.Second), &migrationTried{}, 15*time.Second, ledger)
	if !ok || got.Backend.Name != "colab-g" {
		t.Fatalf("预算边缘 1s 冷却应等解冻选中，得到 ok=%v got=%+v why=%s", ok, got, why)
	}
}

// 真无候选：没有目标也没有冷却时，仍按墙钟预算终止，原因非空。
func TestMigCoolTrueNoCandidateTerminatesByBudget(t *testing.T) {
	r, lg := coolingRunner(t, nil)
	r.admitFn = func(preflight.Options) []preflight.Target { return nil }
	ledger := newMigrationLedger(time.Now(), migrationConfig{total: 300 * time.Millisecond, maxLeases: 3, leaseRetries: 3})
	start := time.Now()
	_, ok, why := r.migrationTargetLedger(time.Now().Add(300*time.Millisecond), &migrationTried{}, 50*time.Millisecond, ledger)
	elapsed := time.Since(start)
	if ok {
		t.Fatal("真无候选不应选出目标")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("真无候选应按预算终止，耗时 %s", elapsed)
	}
	if strings.TrimSpace(why) == "" {
		t.Fatal("终止原因不应为空")
	}
	if ledger.cooldownWaits != 0 {
		t.Fatalf("无冷却时不该记冷却等待: %+v", ledger)
	}
	_ = lg
}

// 冷却远超预算（60s 冷却、0.5s 预算）：等不起就按预算终止，
// 且终止原因必须带候选名与剩余冷却明细，不得静默 budget_exhausted。
func TestMigCoolCooldownBeyondBudgetTerminatesWithDetail(t *testing.T) {
	r, _ := coolingRunner(t, map[string]time.Duration{"colab-x": 60 * time.Second})
	target := migrateTargetFixture("colab-x", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = fixtureAdmit(target)
	start := time.Now()
	_, ok, why := r.migrationTargetLedger(time.Now().Add(500*time.Millisecond), &migrationTried{}, 50*time.Millisecond, nil)
	elapsed := time.Since(start)
	if ok {
		t.Fatal("冷却远超预算不应选出目标")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("冷却等不起时应按预算终止，耗时 %s", elapsed)
	}
	if !strings.Contains(why, "colab-x") || !strings.Contains(why, "cooldown") || !strings.Contains(why, "left") {
		t.Fatalf("终止原因应带候选与剩余冷却明细，得到 %q", why)
	}
}

// 余量缩放的纯逻辑钉子。
func TestMigCoolReserveScalesForSecondLevelCooldown(t *testing.T) {
	if got := cooldownReserve(1 * time.Second); got != 1*time.Second {
		t.Fatalf("1s 冷却余量应缩放为 1s，得到 %s", got)
	}
	if got := cooldownReserve(30 * time.Second); got != minCooldownMargin {
		t.Fatalf("长冷却余量应保持 %s，得到 %s", minCooldownMargin, got)
	}
}
