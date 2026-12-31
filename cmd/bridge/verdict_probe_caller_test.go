package main

import (
	"strings"
	"testing"
)

// S1 happy: L2+L3 handles sign deliverable through kernel.JudgeClaim.
// S2 boundary: report-only claim never signs deliverable.
// S3 error: empty claim is unverified with missing reasons, no panic.
// S4 wiring: verdictProbeReport is the production caller shape used by
// `bridge flag-audit verdict-probe`.
// S5 regression: same evidence => same fingerprint (judged once).
func TestVerdictProbeReport(t *testing.T) {
	out := verdictProbeReport()
	for _, want := range []string{
		"verdict-probe state=deliverable",
		"report_state=unverified",
		"fingerprint=",
		"judgeclaim=kernel",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("verdictProbeReport()=%q missing %q", out, want)
		}
	}
	if verdictProbeReport() != out {
		t.Fatalf("same evidence must give same fingerprint: %q vs %q", out, verdictProbeReport())
	}
}
