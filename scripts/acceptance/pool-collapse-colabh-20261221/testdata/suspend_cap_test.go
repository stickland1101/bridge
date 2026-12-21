package main

// POOL-COLLAPSE-COLABH-20261221 F2P-1:
//
// Observed incident shape: 10m migration budget, sessions end at
// migration_exhausted without ever entering the no-alternative suspend window.
//
// Hypothesis: migrationConfigFromEnv derives suspendCap from noAltSuspendTTL().
// When BRIDGE_SESSION_SUSPEND_TTL is absent but the legacy
// BRIDGE_SESSION_MIGRATE_BUDGET=10m is set, noAltSuspendTTL() falls back to the
// 10m budget, and migrationConfigFromEnv then clamps suspendCap >= total.
// migrateSessionRound computes suspendDeadline = start + suspendCap ==
// attemptDeadline, so the suspend extension is a no-op.
//
// Desired invariant: the legacy BUDGET knob must bound attempts, not silently
// collapse the suspend cap below the default 2h suspend window.

import (
	"os"
	"testing"
	"time"
)

func TestAcceptanceLegacyBudgetDoesNotCollapseSuspendCap(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "1")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "10m")
	t.Setenv("BRIDGE_DISPATCH_WAIT", "")
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")

	cfg := migrationConfigFromEnv()
	if cfg.total != 10*time.Minute {
		t.Fatalf("precondition: total=%s want 10m", cfg.total)
	}
	if cfg.suspendCap <= cfg.total {
		t.Fatalf("suspendCap=%s collapsed to attempt budget total=%s; want default %s suspend window (legacy BUDGET must not silently disable suspend)",
			cfg.suspendCap, cfg.total, defaultNoAltSuspendTTL)
	}
	os.Unsetenv("BRIDGE_SESSION_NOALT_SUSPEND")
}
