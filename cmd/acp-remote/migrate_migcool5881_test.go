package main

// MIGRATION-COOLDOWN-5881 单测：全候选冷却时的结构化原因与 half-open 探活。
//
// 5881 重派：bridge 侧此前只把全冷却压成一句
// "no_alternative_lease: ... cooldown Ns left"，看不出冷却档位/状态/根因，
// 冷却到期但仍有连续失败的候选也没有显式探活语义。参照 colab 侧
// fix/colab-migration-cooldown-20261218@2482e6c：
//   - open：按剩余时间分 short/medium/long，原因带 tier/state/reason；
//   - half-open：冷却已到期但连续失败未清零，允许一次探活，健康候选优先；
//   - 全冷却耗尽时用 migration_cooldown 结构化原因码，不再无差别
//     no_alternative_lease。

import (
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

// segmentFor 取 why 里某个候选名对应的那一段（以 "; " 分隔）。
func segmentFor(why, name string) string {
	for _, seg := range strings.Split(why, "; ") {
		if strings.Contains(seg, name+":") {
			return strings.TrimSpace(seg)
		}
	}
	return ""
}

// 全候选冷却：每个候选都要带自己的 tier/state/reason，耗尽原因是
// migration_cooldown，而不是无差别 no_alternative_lease。
func TestMigCool5881AllCoolingStructuredTiers(t *testing.T) {
	r, _ := coolingRunner(t, map[string]time.Duration{
		"colab-short":  10 * time.Second,
		"colab-medium": 120 * time.Second,
		"colab-long":   3600 * time.Second,
	})
	short := migrateTargetFixture("colab-short", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	medium := migrateTargetFixture("colab-medium", sched.ColabLease{Status: "active"}, "http://127.0.0.1:2")
	long := migrateTargetFixture("colab-long", sched.ColabLease{Status: "active"}, "http://127.0.0.1:3")
	r.admitFn = fixtureAdmit(short, medium, long)

	_, ok, why := r.migrationTargetLedger(time.Now().Add(500*time.Millisecond), &migrationTried{}, 50*time.Millisecond, nil)
	if ok {
		t.Fatalf("全部候选冷却时不应选出目标: %s", why)
	}
	for _, tc := range []struct{ name, tier string }{
		{"colab-short", "short"},
		{"colab-medium", "medium"},
		{"colab-long", "long"},
	} {
		seg := segmentFor(why, tc.name)
		if seg == "" {
			t.Fatalf("原因缺少候选 %s: %q", tc.name, why)
		}
		for _, want := range []string{"cooldown", "tier=" + tc.tier, "state=open", "reason=consecutive_failures=12"} {
			if !strings.Contains(seg, want) {
				t.Fatalf("候选 %s 原因 %q 缺少 %q", tc.name, seg, want)
			}
		}
	}
	reason := exhaustedReason(why)
	if !strings.HasPrefix(reason, "migration_cooldown:") {
		t.Fatalf("全冷却耗尽应为结构化 migration_cooldown，得到 %q", reason)
	}
	if strings.Contains(reason, "no_alternative_lease") {
		t.Fatalf("全冷却不应再无差别套 no_alternative_lease: %q", reason)
	}
}

// 冷却到期但连续失败未清零：half-open 显式探活，日志可对账。
func TestMigCool5881ExpiredCooldownHalfOpenProbe(t *testing.T) {
	r, lg := coolingRunner(t, map[string]time.Duration{"colab-probe": -time.Second})
	r.mgr.Colab.Health["colab-probe"] = sched.ColabHealth{
		CooldownUntil:       time.Now().Add(-time.Second).Unix(),
		ConsecutiveFailures: 2,
	}
	probe := migrateTargetFixture("colab-probe", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = fixtureAdmit(probe)

	got, ok, why := r.migrationTargetLedger(time.Now().Add(2*time.Second), &migrationTried{}, 50*time.Millisecond, nil)
	if !ok || got.Backend.Name != "colab-probe" {
		t.Fatalf("half-open 应允许一次探活，得到 ok=%v got=%+v why=%s", ok, got, why)
	}
	if !lg.has("MIGRATE-HALF-OPEN") || !lg.has("colab-probe") || !lg.has("state=half-open") {
		t.Fatalf("half-open 探活应留结构化日志: %v", lg.snapshot())
	}
}

// 健康候选必须优先于 half-open 探活候选，即便探活候选排在前面。
func TestMigCool5881HealthyPreferredOverHalfOpen(t *testing.T) {
	r, _ := coolingRunner(t, map[string]time.Duration{"colab-probe": -time.Second})
	r.mgr.Colab.Health["colab-probe"] = sched.ColabHealth{
		CooldownUntil:       time.Now().Add(-time.Second).Unix(),
		ConsecutiveFailures: 1,
	}
	probe := migrateTargetFixture("colab-probe", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	healthy := migrateTargetFixture("colab-healthy", sched.ColabLease{Status: "active"}, "http://127.0.0.1:2")
	r.admitFn = fixtureAdmit(probe, healthy)

	got, ok, why := r.migrationTargetLedger(time.Now().Add(2*time.Second), &migrationTried{}, 50*time.Millisecond, nil)
	if !ok || got.Backend.Name != "colab-healthy" {
		t.Fatalf("健康候选应优先于 half-open 探活，得到 ok=%v got=%+v why=%s", ok, got, why)
	}
}

// 探活失败后重新进入 open：下一次原因必须重新给出 tier/state/reason。
func TestMigCool5881ReopenedCooldownStructured(t *testing.T) {
	r, _ := coolingRunner(t, map[string]time.Duration{"colab-probe": 30 * time.Second})
	r.mgr.Colab.Health["colab-probe"] = sched.ColabHealth{
		CooldownUntil:       time.Now().Add(30 * time.Second).Unix(),
		ConsecutiveFailures: 3,
	}
	probe := migrateTargetFixture("colab-probe", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = fixtureAdmit(probe)

	_, ok, why := r.migrationTargetLedger(time.Now().Add(300*time.Millisecond), &migrationTried{}, 50*time.Millisecond, nil)
	if ok {
		t.Fatalf("重新 open 的冷却不应选出目标: %s", why)
	}
	seg := segmentFor(why, "colab-probe")
	for _, want := range []string{"tier=short", "state=open", "reason=consecutive_failures=3"} {
		if !strings.Contains(seg, want) {
			t.Fatalf("重新 open 的原因 %q 缺少 %q", seg, want)
		}
	}
}

// Smoke：按调用方形态（migrateSessionRound 的 ledger/deadline/tried）真跑一轮
// 迁移选路，打印结构化结果供结算报告对账；不依赖真实远端租约。
func TestMigCool5881SmokeCallerShape(t *testing.T) {
	r, _ := coolingRunner(t, map[string]time.Duration{
		"colab-short": 15 * time.Second,
		"colab-long":  20 * time.Minute,
	})
	r.mgr.Colab.Health["colab-probe"] = sched.ColabHealth{
		CooldownUntil:       time.Now().Add(-2 * time.Second).Unix(),
		ConsecutiveFailures: 2,
	}
	short := migrateTargetFixture("colab-short", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	long := migrateTargetFixture("colab-long", sched.ColabLease{Status: "active"}, "http://127.0.0.1:2")
	probe := migrateTargetFixture("colab-probe", sched.ColabLease{Status: "active"}, "http://127.0.0.1:3")

	// 1) 两个 open + 一个 half-open：探活候选仍可选，健康候选不存在。
	r.admitFn = fixtureAdmit(short, long, probe)
	ledger := newMigrationLedger(time.Now(), migrationConfig{total: time.Minute, maxLeases: 3, leaseRetries: 3})
	got, ok, why := r.migrationTargetLedger(time.Now().Add(10*time.Second), &migrationTried{}, 100*time.Millisecond, ledger)
	t.Logf("half-open: ok=%v target=%s why=%q ledger=%s", ok, got.Backend.Name, why, ledger.text())
	if !ok || got.Backend.Name != "colab-probe" {
		t.Fatalf("half-open 探活应被选中: ok=%v got=%s why=%s", ok, got.Backend.Name, why)
	}

	// 2) 只剩 open：结构化原因 + migration_cooldown 码。
	r.admitFn = fixtureAdmit(short, long)
	_, ok2, why2 := r.migrationTargetLedger(time.Now().Add(500*time.Millisecond), &migrationTried{}, 50*time.Millisecond, nil)
	t.Logf("all-cooling: ok=%v why=%q exhausted=%q code=%q", ok2, why2, exhaustedReason(why2), exhaustedCode(why2))
	if ok2 || !strings.Contains(why2, "tier=") || exhaustedCode(why2) != migrationCooldownCode {
		t.Fatalf("全冷却应结构化收场: ok=%v why=%s code=%s", ok2, why2, exhaustedCode(why2))
	}
}
