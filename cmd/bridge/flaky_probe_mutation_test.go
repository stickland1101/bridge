package main

import "testing"

// Mutation hardening: exact full output kills word-swap, separator,
// ordering and label mutants that Contains checks survive.
func TestFlakyProbeReportExact(t *testing.T) {
	want := "flaky-probe registered_retry=pass unregistered_retry=red expired_retry=red first_pass=pass ledger=flakyledger"
	if got := flakyProbeReport(); got != want {
		t.Fatalf("flakyProbeReport()=%q want %q", got, want)
	}
	// Deterministic across calls (no time-boundary flake in verdicts).
	if a, b := flakyProbeReport(), flakyProbeReport(); a != b {
		t.Fatalf("non-deterministic: %q vs %q", a, b)
	}
}
