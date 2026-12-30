package main

import (
	"strings"
	"testing"
	"time"
)

func TestWiringCheckCallsAllPackages(t *testing.T) {
	out := wiringCheck(time.Unix(1700000000, 0))
	for _, want := range []string{
		"caller_wiring=ok", "clamp=100", "name=bridge",
		"ledger_retry_green=true", "ledger_unregistered=false",
		"rigor=flaky", "sleep_lint=true", "redacted=token=[REDACTED]",
		"wip_push=true", "watchdog=true",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("wiringCheck missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "abc123") {
		t.Errorf("secret leaked: %q", out)
	}
}
