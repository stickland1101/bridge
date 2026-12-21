package main

// MIGRATION-EXHAUSTED-TERMINAL3 acceptance fixture.
//
// P0 池塌根治续（7604 terminal2 21:36 migration_exhausted colab-h trace 4380da6f
// wall 10m58，payload 未推送）：迁移耗尽（租约名额/墙钟预算）曾经直接走
// terminal fatal，下游记成 cancelled/auth_required 并杀会话。
// 新契约：只要挂起窗口还可用，耗尽必须挂起（suspend）并保持可 resume；
// 新租约出现后自动 session/load 续跑原会话，绝不输出终局错误帧/end。

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "300ms")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "2h")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "30ms")
	t.Setenv("BRIDGE_SESSION_NOALT_HEARTBEAT", "100ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_LEASES", "1")
	t.Setenv("BRIDGE_STATE_DIR", t.TempDir())

	fx := newNoAltFixture(t, "t-exhaust3")
	failTarget := migrateTargetFixture("colab-e", sched.ColabLease{Status: "active"}, failingBackend(t))
	var started atomic.Int64
	const delta = 800 * time.Millisecond
	fx.start(func(preflight.Options) []preflight.Target {
		now := time.Now()
		if started.Load() == 0 {
			started.CompareAndSwap(0, now.UnixNano())
		}
		if now.Sub(time.Unix(0, started.Load())) < delta {
			return []preflight.Target{failTarget}
		}
		return []preflight.Target{fx.leaseB.target}
	})
	fx.beginSession(t)
	fx.leaseA.kill()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && !fx.lg.has("MIGRATE-EXHAUSTED-SUSPEND") {
		select {
		case <-fx.done:
			code, fatal := fx.result()
			t.Fatalf("迁移耗尽被终结为 terminal（下游 cancelled/auth_required）: code=%d fatal=%q out=%s logs=%v",
				code, fatal, fx.out.String(), fx.lg.snapshot())
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !fx.lg.has("MIGRATE-EXHAUSTED-SUSPEND") {
		t.Fatalf("租约名额耗尽后应进入挂起而不是终局: logs=%v", fx.lg.snapshot())
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 20*time.Second) {
		t.Fatalf("新租约出现后应自动 resume 原会话: logs=%v", fx.lg.snapshot())
	}
	rawOut := fx.out.String()
	if strings.Contains(rawOut, "auth_required") || strings.Contains(rawOut, "会话中断") {
		t.Fatalf("耗尽挂起/resume 路径不得回终局错误帧: %s", rawOut)
	}
	fx.write(t, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"sid-int","prompt":[{"type":"text","text":"two"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-b", 20*time.Second) {
		t.Fatalf("恢复后应在 lease-b 继续输出: %s | %v", fx.out.String(), fx.lg.snapshot())
	}
	fx.stop(t)
	if code, fatal := fx.result(); fatal != "" || code != 0 {
		t.Fatalf("恢复路径不应以 fatal 结束: code=%d fatal=%q", code, fatal)
	}
	for _, rec := range readTaskPhases(t, fx.tasksPath) {
		if rec["phase"] == "end" {
			t.Fatalf("耗尽挂起路径不得写终局 end 记录: %+v", rec)
		}
	}
}
