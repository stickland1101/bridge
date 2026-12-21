package sched

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func writeCheckoutHealthFixture(t *testing.T, st *ColabRuntimeState, health map[string]map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "backends": health})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.HealthPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st.Reload()
}

// FAIL_TO_PASS fixture 1: same backend name, quarantine recorded for an old
// instance must not block a newly online instance on that backend.
func TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	writeCheckoutHealthFixture(t, st, map[string]map[string]any{
		"colab-a": {
			"consecutive_failures": 0,
			"cooldown_until":       0,
			"updated_at":           now.Unix(),
			"checkout_quarantined": true,
			"checkout_path":        "/work/colab-lab",
			"checkout_reason":      "缺 .git（不是 git checkout）",
			"checkout_since":       now.Unix(),
			"checkout_instance_id": "instance-old",
			"checkout_repo":        "/work/colab-lab",
			"checkout_expires_at":  now.Add(time.Hour).Unix(),
		},
	})
	m := &Manager{Policy: testPolicy(), Colab: st}
	c := checkoutTestCandidate("colab-a", now)
	c.RuntimeID = "instance-new"
	if adm := m.ColabAdmission(c, now); !adm.Admitted {
		t.Fatalf("new instance on same backend must not be blocked by old instance quarantine: code=%s reason=%s health=%+v",
			adm.Code, adm.Reason, adm.Health)
	}
}

// FAIL_TO_PASS fixture 2: a quarantine for /work/colab-lab must not block
// dispatch of a different repo on the same backend+instance.
func TestAcceptanceCheckoutQuarantineOtherRepoDoesNotBlockBackend(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	writeCheckoutHealthFixture(t, st, map[string]map[string]any{
		"colab-a": {
			"consecutive_failures": 0,
			"cooldown_until":       0,
			"updated_at":           now.Unix(),
			"checkout_quarantined": true,
			"checkout_path":        "/work/colab-lab",
			"checkout_reason":      "缺 .git（不是 git checkout）",
			"checkout_since":       now.Unix(),
			"checkout_instance_id": "instance-1",
			"checkout_repo":        "/work/colab-lab",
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
		Key: "cwd:/work/other", Cwd: "/work/other", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{c}, Now: now,
	}
	d, err := m.Decide(req)
	if err != nil {
		t.Fatal(err)
	}
	if d.Backend != "colab-a" || d.Mode == DecisionQueue {
		t.Fatalf("other repo must not be blocked by /work/colab-lab quarantine: mode=%s backend=%s reason=%s code=%s",
			d.Mode, d.Backend, d.Reason, d.RejectedCode["colab-a"])
	}
}

// FAIL_TO_PASS old-format health fixture: backend-name-keyed quarantine with
// no instance/repo identity must be treated as UNKNOWN (not block a concrete
// new instance), with a migration note persisted.
func TestAcceptanceLegacyCheckoutQuarantineDoesNotBlockConcreteInstance(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	writeCheckoutHealthFixture(t, st, map[string]map[string]any{
		"colab-a": {
			"consecutive_failures": 0,
			"cooldown_until":       0,
			"updated_at":           now.Unix(),
			"checkout_quarantined": true,
			"checkout_path":        "/work/colab-lab",
			"checkout_reason":      "缺 .git（不是 git checkout）",
			"checkout_since":       now.Unix(),
		},
	})
	m := &Manager{Policy: testPolicy(), Colab: st}
	c := checkoutTestCandidate("colab-a", now)
	c.RuntimeID = "instance-new"
	if adm := m.ColabAdmission(c, now); !adm.Admitted {
		t.Fatalf("legacy backend-keyed quarantine must not block concrete instance: code=%s reason=%s health=%+v",
			adm.Code, adm.Reason, adm.Health)
	}
	raw, err := os.ReadFile(st.HealthPath)
	if err != nil {
		t.Fatal(err)
	}
	var disk struct {
		Backends map[string]map[string]any `json:"backends"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	h := disk.Backends["colab-a"]
	if h["checkout_instance_id"] != "UNKNOWN" || h["checkout_note"] == nil || h["checkout_note"] == "" {
		t.Fatalf("legacy quarantine should be marked UNKNOWN with note: %+v", h)
	}
}
