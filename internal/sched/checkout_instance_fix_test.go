package sched

import (
	"testing"
	"time"
)

// A real quarantine for the matching (instance, repo) must still block that
// exact dispatch while its TTL is active.
func TestCheckoutQuarantineBlocksMatchingInstanceAndRepo(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	writeCheckoutHealthFixture(t, st, map[string]map[string]any{
		"colab-a": {
			"checkout_quarantined": true,
			"checkout_path":        "/work/colab-lab",
			"checkout_repo":        "/work/colab-lab",
			"checkout_reason":      "缺 .git（不是 git checkout）",
			"checkout_since":       now.Unix(),
			"checkout_instance_id": "instance-1",
			"checkout_expires_at":  now.Add(time.Hour).Unix(),
		},
	})
	m, _ := newTestManager(t, testPolicy(), testUsage(500, 400, 0, 0))
	m.Colab = st
	c := testColabCandidate(t, now, 2*time.Hour)
	c.Name = "colab-a"
	c.RuntimeID = "instance-1"
	c.LeaseStarted = now.Add(-time.Hour).Unix()
	req := Request{
		Key: "cwd:/work/colab-lab", Cwd: "/work/colab-lab", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{c}, Now: now,
	}
	d, err := m.Decide(req)
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || d.RejectedCode["colab-a"] != WaitReasonCheckoutNotReady {
		t.Fatalf("matching instance+repo quarantine must block: mode=%s backend=%s code=%s reason=%s",
			d.Mode, d.Backend, d.RejectedCode["colab-a"], d.Reason)
	}
}

func TestQuarantineCheckoutForScopesRepoInstanceAndTTL(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	if err := st.QuarantineCheckoutFor("colab-a", "inst-1", "/work/a", "bad a", now); err != nil {
		t.Fatal(err)
	}
	if err := st.QuarantineCheckoutFor("colab-a", "inst-1", "/work/b", "bad b", now); err != nil {
		t.Fatal(err)
	}
	h := st.Health["colab-a"]
	if len(h.CheckoutQuarantines) != 2 {
		t.Fatalf("expected repo-scoped list of 2, got %+v", h)
	}
	if _, blocked := ActiveCheckoutQuarantine(h, "inst-1", "/work/a", now); !blocked {
		t.Fatal("matching repo+instance should be blocked")
	}
	if _, blocked := ActiveCheckoutQuarantine(h, "inst-2", "/work/a", now); blocked {
		t.Fatal("new instance must not be blocked")
	}
	if _, blocked := ActiveCheckoutQuarantine(h, "inst-1", "/work/c", now); blocked {
		t.Fatal("other repo must not be blocked")
	}
	if _, blocked := ActiveCheckoutQuarantine(h, "inst-1", "/work/a", now.Add(CheckoutQuarantineTTL+time.Second)); blocked {
		t.Fatal("expired quarantine must not block (placement gate self-heals)")
	}
	if err := st.ClearCheckoutQuarantineFor("colab-a", "inst-1", "/work/a"); err != nil {
		t.Fatal(err)
	}
	h = st.Health["colab-a"]
	if _, blocked := ActiveCheckoutQuarantine(h, "inst-1", "/work/a", now); blocked {
		t.Fatal("/work/a should be cleared")
	}
	if _, blocked := ActiveCheckoutQuarantine(h, "inst-1", "/work/b", now); !blocked {
		t.Fatal("clearing /work/a must preserve /work/b quarantine")
	}
}

func TestLegacyCooldownAndOldInstanceCooldownDoNotBlockNewInstance(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)

	// Legacy backend-name-keyed cooldown gets migrated to UNKNOWN and ignored
	// for a concrete new instance.
	writeCheckoutHealthFixture(t, st, map[string]map[string]any{
		"colab-a": {
			"consecutive_failures": 2,
			"cooldown_until":       now.Add(20 * time.Minute).Unix(),
			"last_error":           "unknown_session",
			"updated_at":           now.Unix(),
		},
	})
	c := checkoutTestCandidate("colab-a", now)
	c.RuntimeID = "instance-new"
	m := &Manager{Policy: testPolicy(), Colab: st}
	if adm := m.ColabAdmission(c, now); !adm.Admitted {
		t.Fatalf("legacy backend-keyed cooldown must not block concrete new instance: %s %s", adm.Code, adm.Reason)
	}

	// Instance-keyed cooldown blocks that instance but not a newer one.
	if err := st.NoteFailureFor("colab-a", "instance-old", "unknown_session", now, 1, 600); err != nil {
		t.Fatal(err)
	}
	cOld := checkoutTestCandidate("colab-a", now)
	cOld.RuntimeID = "instance-old"
	if adm := m.ColabAdmission(cOld, now); adm.Admitted {
		t.Fatal("matching old instance should still observe its cooldown")
	}
	cNew := checkoutTestCandidate("colab-a", now)
	cNew.RuntimeID = "instance-newer"
	if adm := m.ColabAdmission(cNew, now); !adm.Admitted {
		t.Fatalf("cooldown for instance-old must not block instance-newer: %s %s", adm.Code, adm.Reason)
	}
}
