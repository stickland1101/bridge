package sched

import (
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// FAIL_TO_PASS: when an overflow cooldown expires, the backend is half-open.
// Repeated synthetic health polls (idle main-resident memory pressure with no
// new OOM kills) must not count as probe failures, must not extend the expired
// cooldown, and must leave the live backend admissible for a real probe.
func TestOverflowHalfOpenIdleHealthPollDoesNotRenew(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	mgr := &Manager{Policy: p, Colab: m.Colab}

	expired := now.Add(-5 * time.Second).Unix()
	writeRawHealth(t, m.Colab.HealthPath, map[string]map[string]any{
		"res-a": {
			"instance_id":             "inst-a",
			"overflow_failures":       2,
			"overflow_cooldown_until": expired,
			"cooldown_until":          expired,
			"overflow_last_error":     "exit_code=137 memory_overflow: oom_killed",
		},
	})
	m.Colab.Reload()
	before := rawHealthBackend(t, m.Colab.HealthPath, "res-a")

	// Idle pressure snapshot: memory is tight but no new OOM kill occurred.
	// This is a synthetic observation, not a real half-open dispatch probe.
	pressure := client.Health{
		MemOOMKills: 0, MemTotalMB: 8000, MemAvailMB: 400, PressureFull10: 95,
	}
	for i := 0; i < 3; i++ {
		st := mgr.ObserveOverflowHealth("res-a", "inst-a", pressure, now.Add(time.Duration(i)*time.Second))
		if st.State != OverflowStateHalfOpen {
			t.Fatalf("idle poll %d: state=%q want half-open (failures=%d cooldown=%d)", i, st.State, st.Failures, st.CooldownUntil)
		}
		if st.Failures != 2 {
			t.Fatalf("idle poll %d must not add failures: got %d want 2", i, st.Failures)
		}
	}
	after := rawHealthBackend(t, m.Colab.HealthPath, "res-a")
	if got := int64(after["overflow_cooldown_until"].(float64)); got != expired {
		t.Fatalf("idle poll must not renew overflow cooldown: got=%d want expired=%d (before=%+v after=%+v)", got, expired, before, after)
	}
	if got := int64(after["cooldown_until"].(float64)); got != expired {
		t.Fatalf("idle poll must not renew shared cooldown: got=%d want expired=%d", got, expired)
	}
	if got := int(after["overflow_failures"].(float64)); got != 2 {
		t.Fatalf("idle poll must not increment overflow failures: got=%d want 2", got)
	}
	if got := mgr.OverflowStatusFor("res-a", "inst-a", now.Add(3*time.Second)); got.State != OverflowStateHalfOpen {
		t.Fatalf("status after idle polls=%q want half-open", got.State)
	}
}

// PASS_TO_PASS: a real half-open probe failure still renews cooldown, with the
// exponential backoff strictly capped at 3600s.
func TestOverflowHalfOpenProbeFailureRenewsCapped(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	mgr := &Manager{Policy: p, Colab: m.Colab}
	writeRawHealth(t, m.Colab.HealthPath, map[string]map[string]any{
		"res-a": {
			"instance_id":             "inst-a",
			"overflow_failures":       20,
			"overflow_cooldown_until": now.Add(-time.Second).Unix(),
			"cooldown_until":          now.Add(-time.Second).Unix(),
			"overflow_last_error":     "exit_code=137 memory_overflow: oom_killed",
		},
	})
	m.Colab.Reload()
	mgr.NoteRemoteFailureFor("res-a", "inst-a", "exit_code=137 memory_overflow: oom_killed")
	row := rawHealthBackend(t, m.Colab.HealthPath, "res-a")
	until := int64(row["overflow_cooldown_until"].(float64))
	if until <= now.Unix() {
		t.Fatalf("real probe failure must renew cooldown: until=%d now=%d", until, now.Unix())
	}
	if until > now.Add(3600*time.Second).Unix()+2 {
		t.Fatalf("renewed cooldown must be capped at 3600s: until=%d now=%d delta=%d", until, now.Unix(), until-now.Unix())
	}
	if failures := int(row["overflow_failures"].(float64)); failures != 21 {
		t.Fatalf("probe failure should advance overflow failures to 21, got %d", failures)
	}
	if got := mgr.OverflowStatusFor("res-a", "inst-a", now); got.State != OverflowStateOpen {
		t.Fatalf("after failed probe state=%q want open", got.State)
	}
}

// PASS_TO_PASS: overflow half-open/open cooldown is instance-keyed: an old
// instance record never blocks the new instance, and observing the new
// instance clears the old instance's overflow ledger.
func TestOverflowCooldownOldInstanceDoesNotBlockNewInstance(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	writeRawHealth(t, m.Colab.HealthPath, map[string]map[string]any{
		"res-a": {
			"instance_id":             "inst-old",
			"overflow_failures":       4,
			"overflow_cooldown_until": now.Add(20 * time.Minute).Unix(),
			"cooldown_until":          now.Add(20 * time.Minute).Unix(),
			"overflow_last_error":     "exit_code=137 memory_overflow: oom_killed",
		},
	})
	m.Colab.Reload()
	mgr := &Manager{Policy: p, Colab: m.Colab}
	if got := mgr.OverflowStatusFor("res-a", "inst-new", now); got.State != OverflowStateNone || got.Failures != 0 {
		t.Fatalf("old instance overflow cooldown leaked to new instance: %+v", got)
	}
	c := testCandidate("res-a", 4000, 1000, 100)
	c.RuntimeID = "inst-new"
	if code, reason := mgr.residentBlockedReason(c, now); code != "" || reason != "" {
		t.Fatalf("old instance overflow blocked new instance: code=%s reason=%s", code, reason)
	}
	// A fresh non-overflow failure on the new instance must start a new streak
	// and must not carry the old instance's overflow failures/cooldown.
	mgr.NoteRemoteFailureFor("res-a", "inst-new", "first dial failed")
	row := rawHealthBackend(t, m.Colab.HealthPath, "res-a")
	if got := row["instance_id"]; got != "inst-new" {
		t.Fatalf("new instance failure record not keyed to new instance: %+v", row)
	}
	if got := int(row["consecutive_failures"].(float64)); got != 1 {
		t.Fatalf("old failure streak carried into new instance: got=%d want 1 row=%+v", got, row)
	}
	if got, _ := row["overflow_failures"].(float64); got != 0 {
		t.Fatalf("old instance overflow failures carried into new instance: got=%v want 0 row=%+v", got, row)
	}
	if got, _ := row["overflow_cooldown_until"].(float64); got != 0 {
		t.Fatalf("old instance overflow cooldown carried into new instance: got=%v want 0 row=%+v", got, row)
	}
}
