package main

// PI-110 迁移回归：pi 升到 1.10.0 后，租约启动/健康失败的冷却会滚动刷新，
// 而迁移选路仍可能把「与候选无关的冷却」当成等待对象，导致
// attempts=0 却把整段迁移预算睡光。本组用虚拟时钟确定性覆盖三条路径：
//  1. 源租约自己的冷却不得驱动等待（源已排除，等它没有任何意义）；
//  2. targets 非空但都已试过时，健康账本里其他后端的冷却不得驱动等待，
//     应落回 recheck 观察新租约；
//  3. 同一来源的冷却若被反复刷新（解冻点后移），必须及时收场，不能在
//     剩余预算里一秒一秒地滚到 deadline。

import (
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// 源租约的冷却与本次迁移无关：即使它还有 9m50s，也不能睡掉 10m 预算。
func TestMigCoolSourceCooldownDoesNotDriveWait(t *testing.T) {
	c := newVClock()
	r, _ := vclockRunner(t, c, map[string]time.Duration{"colab-src": 9*time.Minute + 50*time.Second})
	source := migrateTargetFixture("colab-src", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = fixtureAdmit(source)

	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	_, ok, why := r.migrationTargetLedger(start.Add(cfg.total), newMigrationTried(source), cfg.recheck, ledger)
	if ok {
		t.Fatal("没有可用租约时不该选出目标")
	}
	if ledger.cooldownWaits != 0 {
		t.Fatalf("源租约冷却不该记成迁移冷却等待: ledger=%s why=%q", ledger.text(), why)
	}
	if got := c.maxWait(); got > cfg.recheck {
		t.Fatalf("源租约冷却不该驱动长睡，最长单次等待 %s > recheck %s（waited=%s ledger=%s）",
			got, cfg.recheck, c.waited(), ledger.text())
	}
}

// targets 非空但全部已试过：此时只是等新租约入池，健康账本里无关后端的
// 长冷却不能把 recheck 变成冷却长睡，更不能吃满预算。
func TestMigCoolUnrelatedCooldownDoesNotDriveRecheckWait(t *testing.T) {
	c := newVClock()
	r, _ := vclockRunner(t, c, map[string]time.Duration{"colab-other": 9*time.Minute + 59*time.Second})
	a := migrateTargetFixture("colab-a", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = func(preflight.Options) []preflight.Target { return []preflight.Target{a} }
	tried := &migrationTried{}
	tried.mark(a)

	cfg := migrationConfig{total: 2 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	_, ok, why := r.migrationTargetLedger(start.Add(cfg.total), tried, cfg.recheck, ledger)
	if ok {
		t.Fatal("全部候选已试过不该选出目标")
	}
	if ledger.cooldownWaits != 0 {
		t.Fatalf("无关后端冷却不该记成迁移冷却等待: ledger=%s why=%q", ledger.text(), why)
	}
	if got := c.maxWait(); got > cfg.recheck {
		t.Fatalf("无关冷却不该驱动长睡，最长单次等待 %s > recheck %s（waited=%s ledger=%s）",
			got, cfg.recheck, c.waited(), ledger.text())
	}
}

// 冷却被其他失败反复刷新时，剩余时间不会随等待缩短；继续睡只会
// attempts=0 吃满预算。必须在观察到「解冻点后移」后立刻终止并带明细。
func TestMigCoolRollingCooldownStopsBeforeEatingBudget(t *testing.T) {
	c := newVClock()
	r, _ := vclockRunner(t, c, map[string]time.Duration{
		"colab-h": 9*time.Minute + 50*time.Second,
		"colab-x": 2 * time.Second,
	})
	r.admitFn = fixtureAdmit(migrateTargetFixture("colab-x", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1"))
	// 模拟另一个失败会话每次等待都把 colab-x 的冷却又推后 2s。
	r.sleepFn = func(d time.Duration) bool {
		if !c.sleep(d) {
			return false
		}
		h := r.mgr.Colab.Health["colab-x"]
		h.CooldownUntil = c.now().Add(2 * time.Second).Unix()
		r.mgr.Colab.Health["colab-x"] = h
		return true
	}

	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	_, ok, why := r.migrationTargetLedger(start.Add(cfg.total), &migrationTried{}, cfg.recheck, ledger)
	if ok {
		t.Fatal("冷却持续后移时不该选出目标")
	}
	if spent := c.waited(); spent > 10*time.Second {
		t.Fatalf("冷却持续后移时必须及时收场，实际睡掉 %s（ledger=%s why=%q）", spent, ledger.text(), why)
	}
	if ledger.cooldownWaits > 5 {
		t.Fatalf("不应反复记账滚动冷却: ledger=%s", ledger.text())
	}
	for _, want := range []string{"colab-x", "冷却没有随等待缩短", "吃满预算"} {
		if !strings.Contains(why, want) {
			t.Fatalf("终止原因应含 %q，得到 %q", want, why)
		}
	}
}
