package main

// PI-110 migration regression (20261218): a cooling lease that also fails
// another admission gate must still surface its cooldown thaw to migration.
// Otherwise the ledger sees a reason that says "cooldown" but no structured
// thaw, falls back to 15s recheck, and sleeps the whole 10m budget with
// attempts=0 instead of applying the cooldown grace check.

import (
	"strings"
	"testing"
	"time"
)

func TestMigCoolCombinedGateCooldownFailsFastWithGrace(t *testing.T) {
	c := newVClock()
	r, _, _ := migrationPoolRunner(t, "colab", c.now(), "colab-a")
	r.nowFn, r.sleepFn = c.now, c.sleep
	// Keep session slots full for the whole budget while the lease is also
	// cooling; the scheduler reports cooldown precedence but must publish thaw.
	for i := 0; i < 10; i++ {
		if err := r.mgr.Colab.ReserveInflight("colab-a", time.Hour, c.now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.mgr.Colab.NoteFailure("colab-a", "cooling", c.now(), 1, 599); err != nil {
		t.Fatal(err)
	}

	cfg := migrationConfig{total: 10 * time.Minute, maxLeases: 3, leaseRetries: 3, recheck: 15 * time.Second}
	start := c.now()
	ledger := newMigrationLedger(start, cfg)
	got, ok, why := r.migrationTargetLedger(start.Add(cfg.total), &migrationTried{}, cfg.recheck, ledger)
	if ok {
		t.Fatalf("cooling+slots-full candidate must not be selected: %+v", got)
	}
	if spent := c.waited(); spent > 10*time.Second {
		t.Fatalf("attempts=0 cooldown wait ate the budget: waited=%s ledger=%s why=%q",
			spent, ledger.text(), why)
	}
	if ledger.attempts != 0 || ledger.cooldownWaits != 0 {
		t.Fatalf("grace rejection must not bill a wait/attempt: ledger=%s", ledger.text())
	}
	for _, want := range []string{"colab-a", "cooldown", "冷却等不起", "5s"} {
		if !strings.Contains(why, want) {
			t.Fatalf("termination reason must include %q, got %q", want, why)
		}
	}
}
