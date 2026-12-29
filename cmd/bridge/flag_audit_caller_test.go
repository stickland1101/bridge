package main

import (
	"strings"
	"testing"
)

// Scenario table (frozen, change_kind=code):
// S1 Given seed knobs, When flagAuditReport(env,date), Then counts+
//    deletable list reflect gate (none deletable before 2027-01-03).
// S2 Given BRIDGE_PIN_MODE=" shadow " via policy table, Then mode=shadow
//    (TrimSpace unified); invalid mode errors, never silent.
// S3 Given harness probe, Then native adapter used, events source-stamped.
func TestFlagAuditCallerReport(t *testing.T) {
	out, err := flagAuditReport(map[string]string{"BRIDGE_PIN_MODE": " shadow "}, "2026-12-28")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mode=shadow", "deletable=0", "delete-candidate=5"} {
		if !strings.Contains(out, want) {
			t.Fatalf("report missing %q:\n%s", want, out)
		}
	}
	if _, err := flagAuditReport(map[string]string{"BRIDGE_PIN_MODE": "bogus"}, "2026-12-28"); err == nil {
		t.Fatal("invalid mode must error")
	}
	out2, err := flagAuditReport(nil, "2027-01-03")
	if err != nil || !strings.Contains(out2, "deletable=5") {
		t.Fatalf("gate date deletable: %v\n%s", err, out2)
	}
}

func TestHarnessProbeCaller(t *testing.T) {
	used, events, err := harnessProbe("ping")
	if err != nil || used != "native-echo" || len(events) != 2 || events[0].Source != "native-echo" {
		t.Fatalf("used=%q events=%v err=%v", used, events, err)
	}
}

// S4 (mutation hardening): report carries both gate cohorts.
func TestFlagAuditReportCohorts(t *testing.T) {
	out, err := flagAuditReport(nil, "2027-01-10")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"date=2027-01-10", "mode=off", "deletable=5", "delete-candidate=5", "register-flag=6"} {
		if !strings.Contains(out, want) {
			t.Fatalf("report missing %q:\n%s", want, out)
		}
	}
}
