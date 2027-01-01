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
