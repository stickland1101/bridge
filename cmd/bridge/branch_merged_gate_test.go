package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stickland1101/bridge/internal/branchdelete"
)

func TestBranchMergedGateShadowRunsWithTrueSwitchOff(t *testing.T) {
	t.Setenv(branchdelete.EnvTrueSwitch, "")
	var stdout, stderr bytes.Buffer
	rc := branchMain([]string{"merged-gate", "-input", writeGateInput(t, gateCLIFixture(t)), "-json"}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("merged-gate rc=%d stderr=%s stdout=%s", rc, stderr.String(), stdout.String())
	}
	var d branchdelete.MergedGateDecision
	if err := json.Unmarshal(stdout.Bytes(), &d); err != nil {
		t.Fatalf("merged-gate JSON: %v: %s", err, stdout.String())
	}
	if !d.Shadow || d.Execute || d.TrueSwitch || !d.Eligible || d.WouldDelete != 1 {
		t.Fatalf("unexpected shadow decision: %+v", d)
	}
	if len(d.Gates) != 6 {
		t.Fatalf("gates=%d want 6", len(d.Gates))
	}
}

func TestBranchMergedGateBlocksDeniedBranch(t *testing.T) {
	t.Setenv(branchdelete.EnvTrueSwitch, "1")
	in := gateCLIFixture(t)
	in.Denied = []branchdelete.DeniedRef{{Branch: "fix/merged", Status: 403, Reason: "delete-denied"}}
	var stdout, stderr bytes.Buffer
	rc := branchMain([]string{"merged-gate", "-input", writeGateInput(t, in), "-json"}, &stdout, &stderr)
	if rc != 3 {
		t.Fatalf("blocked merged-gate rc=%d want 3 stderr=%s stdout=%s", rc, stderr.String(), stdout.String())
	}
	var d branchdelete.MergedGateDecision
	if err := json.Unmarshal(stdout.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Eligible || d.Execute || d.WouldDelete != 0 {
		t.Fatalf("denied branch must not be eligible: %+v", d)
	}
}
