package main

import (
	"strings"
	"testing"
)

// S1 happy: registered quarantine retry-green passes.
// S2 boundary: expired quarantine retry-green is red.
// S3 error: unregistered retry-green is red (never silent pass).
// S4 wiring: flag-audit flaky-probe is the production caller surface.
// S5 regression: first-pass stays pass regardless of registration.
func TestFlakyProbeReport(t *testing.T) {
	out := flakyProbeReport()
	for _, want := range []string{
		"flaky-probe",
		"registered_retry=pass",
		"unregistered_retry=red",
		"expired_retry=red",
		"first_pass=pass",
		"ledger=flakyledger",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("flakyProbeReport()=%q missing %q", out, want)
		}
	}
}
