package main

// POOL-COLLAPSE-COLABA-20261222 acceptance fixture (red before fix).
//
// 事故：2026-12-22 ~00:55 colab-a 死亡后 4 路会话同分钟 migration_exhausted。
// terminal4 载荷已把 legacy MIGRATE_BUDGET 从挂起上限映射中移除；但本夹具
// 复核发现还有一个残余塌缩口：当 BRIDGE_DISPATCH_WAIT（队列等待预算，默认
// 语义 10m）或显式短 SUSPEND_TTL 与尝试预算相等/更短时，
// migrationConfigFromEnv 仍得到 suspendCap == total，挂起窗口再次塌成 0。
//
// 这里按 4 路并发会话的生产环境读取方式并发调用 migrationConfigFromEnv，
// 断言挂起上限必须严格大于尝试预算（默认回落到 2h，不再被 DISPATCH_WAIT 压塌）。

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestColabaFourWayExhaustionDoesNotCollapseSuspendCap(t *testing.T) {
	cases := []struct {
		name         string
		budget       string
		dispatchWait string
		suspendTTL   string
		wantCap      time.Duration
	}{
		{name: "legacy_budget_only", budget: "10m", dispatchWait: "", wantCap: 2 * time.Hour},
		{name: "legacy_budget_and_dispatch_wait_equal", budget: "10m", dispatchWait: "10m", wantCap: 2 * time.Hour},
		{name: "explicit_short_suspend_ttl", budget: "10m", suspendTTL: "5m", wantCap: 15 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "1")
			t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", tc.suspendTTL)
			t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", tc.budget)
			t.Setenv("BRIDGE_DISPATCH_WAIT", tc.dispatchWait)

			const sessions = 4
			errs := make(chan string, sessions)
			var wg sync.WaitGroup
			for i := 0; i < sessions; i++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					cfg := migrationConfigFromEnv()
					if cfg.total != 10*time.Minute {
						errs <- fmt.Sprintf("session %d: attempt budget=%s want 10m", idx, cfg.total)
						return
					}
					if cfg.suspendCap <= cfg.total {
						errs <- fmt.Sprintf("session %d: suspendCap=%s collapsed to attempt budget total=%s; want default 2h0m0s suspend window",
							idx, cfg.suspendCap, cfg.total)
						return
					}
					if cfg.suspendCap != tc.wantCap {
						errs <- fmt.Sprintf("session %d: suspendCap=%s want %s (legacy budgets must not cap suspend)",
							idx, cfg.suspendCap, tc.wantCap)
					}
				}(i)
			}
			wg.Wait()
			close(errs)
			for msg := range errs {
				t.Error(msg)
			}
		})
	}
}
