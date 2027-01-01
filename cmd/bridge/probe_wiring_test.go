package main

import (
	"strings"
	"testing"
	"time"
)

// 场景表 (change_kind=code, 必需 unit+regression):
// S1 happy: startup probe lines exercise landed packages, keywords present
// S2 boundary: zero time still emits deterministic lines, no secret leak
// S3 error: flag-audit failure degrades to a named line, never panics
// S4 wiring: relay/serve startup logs these lines (production caller)
// S5 regression: probe keywords match task-table true_row_keywords
func TestStartupProbeLinesCoverProbeRows(t *testing.T) {
	out := strings.Join(startupProbeLines(time.Unix(1700000000, 0)), "\n")
	for _, want := range []string{
		"flag-audit", "deletable=", "delete-candidate=", "register-flag=",
		"caller_wiring=ok", "clamp=100", "name=bridge",
		"redkind kind=", "freezable=",
		"flaky-rigor", "sleep-lint=hit", "quarantine=expired", "stable-pass",
		"accesskey", "masked_link=", "keypool_drain=",
		"event_dispatch delivered=",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("startup probe missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "sk-") {
		t.Errorf("secret-like key leaked in probe output:\n%s", out)
	}
}

func TestStartupProbeLinesExactValues(t *testing.T) {
	lines := startupProbeLines(time.Unix(1700000000, 0))
	if len(lines) != 6 {
		t.Fatalf("lines=%d want 6: %v", len(lines), lines)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"flag-audit date=2023-11-14", "deletable=0",
		"delete-candidate=5", "register-flag=6",
		"redkind kind=assertion freezable=true",
		"flaky-rigor verdict=stable-pass sleep-lint=hit quarantine=expired stable-pass=true",
		"keypool_drain=acquired:true,after_drain:false",
		"event_dispatch delivered=probe-1",
		"masked_link=https://example.invalid/cb?key=abcd***6789",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing exact %q in:\n%s", want, joined)
		}
	}
	// After gate date, delete-candidates become deletable.
	later := strings.Join(startupProbeLines(time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)), "\n")
	if !strings.Contains(later, "deletable=5") {
		t.Errorf("2027-01-04 deletable want 5:\n%s", later)
	}
}

func TestLogStartupProbesRuns(t *testing.T) { logStartupProbes() }

func TestProbeWord(t *testing.T) {
	if probeWord(true, "hit", "clean") != "hit" || probeWord(false, "hit", "clean") != "clean" {
		t.Fatal("probeWord mismatch")
	}
}

func TestWiringCheckExact(t *testing.T) {
	got := wiringCheck(time.Unix(1700000000, 0))
	want := "caller_wiring=ok clamp=100 name=bridge ledger_retry_green=true ledger_unregistered=false rigor=flaky sleep_lint=true redacted=token=<redacted> wip_push=true watchdog=true"
	if got != want {
		t.Fatalf("wiringCheck=%q want %q", got, want)
	}
}
