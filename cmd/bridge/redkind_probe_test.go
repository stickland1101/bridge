package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// Scenario table (frozen, change_kind=code, unit+regression):
// S1 happy: built-in fixtures classify assertion/compile/env/green, ok=true.
// S2 boundary: green fixture rc=0 wins over assertion text (rc0 not red).
// S3 error: compile/env fixtures are not freezable kinds (only assertion is);
//    probe line must not claim ok when any fixture kind drifts.
// S4 wiring: flag-audit redkind-probe branch prints the probe line.
// S5 regression: redkind Classify priority compile>env>assertion unchanged.
func TestRedkindProbeReport(t *testing.T) {
	want := "redkind-probe assertion=assertion compile=compile env=env green=green ok=true"
	if got := redkindProbeReport(); got != want {
		t.Fatalf("redkindProbeReport=%q want %q", got, want)
	}
}

func TestCmdFlagAuditRedkindProbeBranch(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	cmdFlagAudit([]string{"redkind-probe"})
	os.Stdout = old
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"flag-audit", "redkind-probe assertion=assertion", "ok=true"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("cmdFlagAudit redkind-probe missing %q in %q", want, out)
		}
	}
}
