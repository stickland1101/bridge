package sched

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func loadBak1600HealthFixture(t *testing.T, st *ColabRuntimeState) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "bak_1600_health.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.HealthPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st.Reload()
}

// FAIL_TO_PASS: synthetic bak-1600 health shape (legacy backend-name-keyed,
// no instance_id, future cooldown_until + quarantine). On old main code a
// concrete new instance on colab-b/d/i is blocked; fixed code must admit it
// and persist UNKNOWN migration markers.
func TestBak1600LegacyHealthAdmitsColabBDINewInstances(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	loadBak1600HealthFixture(t, st)
	m := &Manager{Policy: testPolicy(), Colab: st}
	for _, tc := range []struct {
		backend string
		inst    string
	}{
		{"colab-b", "instance-b-20261218"},
		{"colab-d", "instance-d-20261218"},
		{"colab-i", "instance-i-20261218"},
	} {
		c := checkoutTestCandidate(tc.backend, now)
		c.RuntimeID = tc.inst
		adm := m.ColabAdmission(c, now)
		if !adm.Admitted {
			t.Fatalf("new instance %s on %s must not be blocked by legacy cooldown/quarantine: admitted=%v code=%s reason=%s health=%+v",
				tc.inst, tc.backend, adm.Admitted, adm.Code, adm.Reason, adm.Health)
		}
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
	for _, backend := range []string{"colab-b", "colab-d", "colab-i"} {
		h := disk.Backends[backend]
		if h["instance_id"] != CheckoutQuarantineInstanceUnknown {
			t.Fatalf("%s legacy cooldown must be migrated UNKNOWN: %+v", backend, h)
		}
		if h["checkout_instance_id"] != CheckoutQuarantineInstanceUnknown || h["checkout_note"] == nil || h["checkout_note"] == "" {
			t.Fatalf("%s legacy quarantine must be migrated UNKNOWN with note: %+v", backend, h)
		}
	}
}

// An old concrete instance's cooldown blocks that same instance but never a
// newer instance on the same backend name.
func TestBak1600OldInstanceCooldownBlocksSelfNotNewInstance(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	loadBak1600HealthFixture(t, st)
	if err := st.NoteFailureFor("colab-b", "instance-b-old", "unknown_session", now, 1, 1800); err != nil {
		t.Fatal(err)
	}
	m := &Manager{Policy: testPolicy(), Colab: st}

	cOld := checkoutTestCandidate("colab-b", now)
	cOld.RuntimeID = "instance-b-old"
	if adm := m.ColabAdmission(cOld, now); adm.Admitted || adm.Code != WaitReasonCooldown {
		t.Fatalf("old instance should observe its own cooldown: admitted=%v code=%s reason=%s", adm.Admitted, adm.Code, adm.Reason)
	}
	cNew := checkoutTestCandidate("colab-b", now)
	cNew.RuntimeID = "instance-b-new"
	if adm := m.ColabAdmission(cNew, now); !adm.Admitted {
		t.Fatalf("cooldown for instance-b-old must not block instance-b-new: admitted=%v code=%s reason=%s health=%+v",
			adm.Admitted, adm.Code, adm.Reason, adm.Health)
	}
}
