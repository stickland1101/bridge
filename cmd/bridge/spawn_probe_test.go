package main

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/artifact"
)

// S1 happy: source==embedded -> ready_to_delete
// S2 boundary: source==override(old) -> keep_override
// S3 error: invalid source -> unknown, never delete
// S4 wiring: flag-audit spawn-probe report carries keywords
// S5 regression: ensure embedded spec ok, can_delete only ready
func TestSpawnProbeReport(t *testing.T) {
	out := spawnProbeReport()
	for _, want := range []string{
		"spawn-probe",
		"override_exit=ready_to_delete",
		"keep=keep_override",
		"unknown=unknown",
		"ensure=embedded_spec_ok",
		"can_delete=true",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("spawnProbeReport missing %q in %q", want, out)
		}
	}
}

// S6 regression (mutation kill): embedded override sha == 64 zeros is
// exactly the synthetic oldSHA default, so spawnProbeStates must switch
// oldSHA to 64 ones; otherwise keep collapses to ready_to_delete and the
// keep_override state is never exercised. Direct call, no real manifest.
func TestSpawnProbeStatesZeroEmbeddedSHA(t *testing.T) {
	embedded := &artifact.Manifest{Artifacts: []artifact.Spec{
		{Name: artifact.OverrideArtifactName, SHA256: strings.Repeat("0", 64)},
	}}
	ready, keep, unknown := spawnProbeStates(embedded)
	if ready.State != artifact.OverrideReadyToDelete || !ready.CanDelete {
		t.Fatalf("ready=%+v want ready_to_delete can_delete=true", ready)
	}
	if keep.State != artifact.OverrideKeep || keep.CanDelete {
		t.Fatalf("keep=%+v want keep_override can_delete=false", keep)
	}
	if unknown.State != artifact.OverrideUnknown || unknown.CanDelete {
		t.Fatalf("unknown=%+v want unknown can_delete=false", unknown)
	}
}

// S4 wiring: cmdFlagAudit spawn-probe branch (flag_audit.go) must print
// the probe line through the production caller, not only the helper.
func TestCmdFlagAuditSpawnProbeBranch(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	cmdFlagAudit([]string{"spawn-probe"})
	os.Stdout = old
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"flag-audit", "spawn-probe", "keep=keep_override"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("cmdFlagAudit spawn-probe missing %q in %q", want, out)
		}
	}
}
