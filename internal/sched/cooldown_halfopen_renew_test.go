package sched

import (
	"testing"
	"time"
)

// FAIL_TO_PASS: at threshold > 1, a failed half-open probe after cooldown
// expiry must still renew the cooldown, but from the base duration rather than
// an old exponential streak.
func TestCooldownHalfOpenProbeFailureRenewsAtBase(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/colab-health.json"
	st := &ColabRuntimeState{HealthPath: path}
	now := time.Unix(1_800_000_000, 0)
	expired := now.Add(-5 * time.Second).Unix()
	writeRawHealth(t, path, map[string]map[string]any{
		"colab-a": {
			"instance_id":          "inst-1",
			"consecutive_failures": 5,
			"cooldown_until":       expired,
			"last_error":           "old",
		},
	})
	st.Reload()

	if err := st.NoteFailureFor("colab-a", "inst-1", "half-open probe failed", now, 2, 300); err != nil {
		t.Fatal(err)
	}
	h := rawHealthBackend(t, path, "colab-a")
	if got := int(h["consecutive_failures"].(float64)); got != 2 {
		t.Fatalf("half-open failed probe should restart at threshold: got=%d want=2 row=%+v", got, h)
	}
	if got, want := int64(h["cooldown_until"].(float64)), now.Add(300*time.Second).Unix(); got != want {
		t.Fatalf("half-open failed probe must renew at base cooldown: got=%d want=%d row=%+v", got, want, h)
	}
}

// PASS_TO_PASS: renewing (instance, repo) quarantine must not extend another
// instance's same-repo quarantine mirror on the backend.
func TestRenewCheckoutQuarantineForDoesNotExtendOtherInstance(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	old := now.Add(-time.Minute).Unix()
	writeRawHealth(t, st.HealthPath, map[string]map[string]any{
		"colab-a": {
			"checkout_quarantined": true,
			"checkout_path":        "/work/a",
			"checkout_reason":      "old-instance-a",
			"checkout_since":       old,
			"checkout_until":       old,
			"checkout_expires_at":  old,
			"checkout_instance_id": "inst-a",
			"checkout_quarantines": []map[string]any{
				{"repo": "/work/a", "instance_id": "inst-a", "reason": "a", "since": old, "expires_at": old},
				{"repo": "/work/a", "instance_id": "inst-b", "reason": "b", "since": old, "expires_at": old},
			},
		},
	})
	st.Reload()
	if err := st.RenewCheckoutQuarantineFor("colab-a", "inst-b", "/work/a", now); err != nil {
		t.Fatal(err)
	}
	h := st.Health["colab-a"]
	if h.CheckoutInstanceID != "inst-a" || h.CheckoutUntil != old || h.CheckoutExpiresAt != old {
		t.Fatalf("renewing inst-b must not extend inst-a top-level quarantine: %+v", h)
	}
	if len(h.CheckoutQuarantines) != 2 {
		t.Fatalf("expected both instance records preserved: %+v", h.CheckoutQuarantines)
	}
	want := now.Add(DefaultCheckoutQuarantineTTL).Unix()
	for _, rec := range h.CheckoutQuarantines {
		switch rec.InstanceID {
		case "inst-a":
			if rec.ExpiresAt != old {
				t.Fatalf("inst-a record must stay expired: %+v", rec)
			}
		case "inst-b":
			if rec.ExpiresAt != want {
				t.Fatalf("inst-b record must renew: got=%d want=%d", rec.ExpiresAt, want)
			}
		}
	}
}
