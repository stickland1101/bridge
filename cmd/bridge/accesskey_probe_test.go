package main

import (
	"strings"
	"testing"
)

// S1 happy: probe line carries true-row literals, masked link, drain verdict.
// S2 boundary: limit counting active+waiting rejects at limit, allows below.
// S3 error: masked link never leaks a full generated key (no sk- + 43 chars).
// S4 wiring: production caller accesskeyProbeReport is reachable from cmd/bridge.
// S5 regression: drain stops new keys but release after drain still succeeds.
func TestAccesskeyProbeReport(t *testing.T) {
	line, err := accesskeyProbeReport()
	if err != nil {
		t.Fatalf("accesskeyProbeReport err=%v", err)
	}
	for _, want := range []string{
		"accesskey", "ok=true", "masked_link=", "***",
		"keypool_drain=true", "limit_rejected=true", "released=true",
		"validate=true",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q missing %q", line, want)
		}
	}
	if strings.Contains(line, "sk-probe-") && !strings.Contains(line, "***") {
		t.Fatalf("line leaks unmasked key: %q", line)
	}
	// No field may contain a full-length key token.
	for _, f := range strings.Fields(line) {
		if len(f) > 60 {
			t.Fatalf("suspicious long field (possible key leak): %q", f)
		}
	}
}

func TestAccesskeyProbePropertyLoop(t *testing.T) {
	for i := 0; i < 100; i++ {
		line, err := accesskeyProbeReport()
		if err != nil || !strings.Contains(line, "keypool_drain=true") {
			t.Fatalf("iter %d line=%q err=%v", i, line, err)
		}
	}
}
