package main

// COOLDOWN-REPROBE-DEADLOCK 验收夹具（cmd/acp-remote 侧）。
//
// FAIL_TO_PASS：所有候选都只是 cooldown、且解冻点在迁移预算之外时，
// 终局不得直接 surfaceFatal/endTask（下游会读成 auth_required 并杀会话）。
// 应进入终局退避，等到解冻后重新选路并 resume 原会话。
//
// 本测试只断言「解冻后确实重新选路」与「有终局退避日志」；后续 prepare
// 失败仍可正常耗尽，不在本测试范围内。

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestMigrationTerminalCooldownBacksOffAndResumes(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "300ms")
	// 旧夹具验证终局退避后仍能解冻选路；显式关闭无替代挂起（默认 2h）。
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "20ms")

	// coolingRunner truncates the absolute deadline to whole seconds. With a
	// 1s duration the remaining cooldown can be milliseconds (when the wall
	// clock is near a second boundary), so the thaw lands inside the 300ms
	// budget and the terminal-backoff path is never exercised. 2s keeps the
	// truncated remainder in [1s,2s), always beyond the migration budget.
	r, lg := coolingRunner(t, map[string]time.Duration{"colab-x": 2 * time.Second})
	r.ctx = context.Background()

	target := migrateTargetFixture("colab-x", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	source := migrateTargetFixture("colab-src", sched.ColabLease{Status: "lost"}, "")
	// coolingRunner truncates CooldownUntil to whole seconds; derive the thaw
	// from the actual ledger value and leave a small margin so the post-backoff
	// admitFn observes an expired cooldown deterministically.
	thaw := time.Unix(r.mgr.Colab.Health["colab-x"].CooldownUntil, 0).Add(50 * time.Millisecond)
	var resumed atomic.Bool
	r.admitFn = func(preflight.Options) []preflight.Target {
		if !time.Now().Before(thaw) {
			resumed.Store(true)
			return nil
		}
		return []preflight.Target{target}
	}

	_, _, _, _ = r.migrateSessionRound(nil, migrateResult(), source, "colab-src")

	if !resumed.Load() {
		t.Fatalf("冷却解冻后应重新选路 resume，而不是终局杀会话；lines=%v", lg.lines)
	}
	if !lg.has("MIGRATE-TERMINAL-BACKOFF") {
		t.Fatalf("终局退避应留 MIGRATE-TERMINAL-BACKOFF 日志；lines=%v", lg.lines)
	}
	if strings.Contains(strings.Join(lg.lines, "\n"), "auth_required") {
		t.Fatalf("退避 resume 路径不得出现 auth_required：%v", lg.lines)
	}
}
