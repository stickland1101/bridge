package main

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// S2 wiring: flag-audit shadow-exit-probe feeds the registered surfaces
// into the tdd-4 exit judge; unadjudicated surfaces must block, never pass.
func TestShadowExitProbeReportBlocksUnadjudicated(t *testing.T) {
	now := time.Date(2027, 1, 1, 16, 30, 0, 0, time.UTC)
	line := shadowExitProbeReport(now)
	for _, want := range []string{
		"shadow-exit-probe", "shadow_exit_ok=false",
		"caller:verdict=shadow", "instabox:verdict=shadow",
		"trunk:verdict=shadow", "laneqshadow:verdict=shadow",
		"samples=0/20", "deadline=2027-01-03",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q missing %q", line, want)
		}
	}
}

func TestShadowExitProbeSeedCoversRequiredSurfaces(t *testing.T) {
	seed := shadowSurfaceSeed()
	if len(seed) != 4 {
		t.Fatalf("seed=%d want 4", len(seed))
	}
	for _, e := range seed {
		if e.Owner == "" || e.Deadline.IsZero() || e.Threshold != 20 {
			t.Fatalf("seed entry incomplete: %+v", e)
		}
	}
}

// S4 wiring branch: cmdFlagAudit shadow-exit-probe prints through caller.
func TestCmdFlagAuditShadowExitProbeBranch(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	cmdFlagAudit([]string{"shadow-exit-probe"})
	os.Stdout = old
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"flag-audit", "shadow-exit-probe", "shadow_exit_ok=false"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("cmdFlagAudit shadow-exit-probe missing %q in %q", want, out)
		}
	}
	// Negative: other args must not print the probe line.
	r2, w2, _ := os.Pipe()
	os.Stdout = w2
	cmdFlagAudit([]string{"spawn-probe"})
	os.Stdout = old
	_ = w2.Close()
	out2, _ := io.ReadAll(r2)
	if strings.Contains(string(out2), "shadow-exit-probe") {
		t.Fatalf("spawn-probe must not print shadow-exit-probe: %q", out2)
	}
}

// Boundary: empty args must not print probe nor panic (len>0 guard).
func TestCmdFlagAuditEmptyArgsNoProbe(t *testing.T) {
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	cmdFlagAudit(nil)
	os.Stdout = old
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if strings.Contains(string(out), "shadow-exit-probe") {
		t.Fatalf("empty args must not print probe: %q", out)
	}
}
