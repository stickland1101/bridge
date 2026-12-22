package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/branchdelete"
)

func gateCLIFixture(t *testing.T) branchdelete.GateInput {
	t.Helper()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	m := branchdelete.BuildManifest(branchdelete.Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "target1", Now: now,
		Compare: func(_, candidate string) (int, int, error) {
			if candidate == "merged1" {
				return 0, 1, nil
			}
			return 0, 0, nil
		},
	}, []branchdelete.CandidateInput{
		{Branch: "beta", ExpectedHead: "beta1", LiveHead: "beta1"},
		{Branch: "fix/merged", ExpectedHead: "merged1", LiveHead: "merged1"},
	})
	var rows []branchdelete.ManifestRow
	rollback := map[string]branchdelete.Restore{}
	for _, c := range m.Candidates {
		rows = append(rows, branchdelete.ManifestRow{
			ManifestID: m.ManifestID, Repo: m.Repo, TargetRef: m.TargetRef,
			TargetHead: m.TargetHead, Branch: c.Branch, Ref: c.Ref,
			ExpectedHead: c.ExpectedHead, LiveHead: c.LiveHead, Tier: c.Tier,
			State: branchdelete.ManifestStateShadow, CreatedAtMS: now.UnixMilli(),
			ExpiresAtMS: now.Add(branchdelete.DefaultTTL).UnixMilli(),
		})
		if c.Deletable {
			rollback[c.Branch] = c.Restore
		}
	}
	return branchdelete.GateInput{
		Manifest: m, ShadowRows: rows,
		Live: map[string]string{
			"refs/heads/beta": "beta1", "refs/heads/fix/merged": "merged1",
		},
		Ancestry: map[string]branchdelete.AncestryProof{
			"fix/merged": {TargetHead: "target1", CandidateHead: "merged1", Ahead: 0, Behind: 1, Verified: true},
		},
		Protected: []string{"main", "beta"},
		Denied:    []branchdelete.DeniedRef{},
		Rollback:  rollback,
		AuditRows: branchdelete.TrueGateAuditRows(m, now),
		Now:       now,
	}
}

func writeGateInput(t *testing.T, in branchdelete.GateInput) string {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "gate-input.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBranchGateTrueSwitchDefaultOff(t *testing.T) {
	t.Setenv(branchdelete.EnvTrueSwitch, "")
	var stdout, stderr bytes.Buffer
	rc := branchMain([]string{"gate", "-input", writeGateInput(t, gateCLIFixture(t)), "-json"}, &stdout, &stderr)
	if rc != 4 {
		t.Fatalf("gate with true switch off rc=%d want 4 stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), branchdelete.EnvTrueSwitch) {
		t.Fatalf("stderr does not name the true switch: %s", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("switch off wrote stdout: %s", stdout.String())
	}
}

func TestBranchGateEvaluatesSixGatesWithoutExecuting(t *testing.T) {
	t.Setenv(branchdelete.EnvTrueSwitch, "1")
	var stdout, stderr bytes.Buffer
	rc := branchMain([]string{"gate", "-input", writeGateInput(t, gateCLIFixture(t)), "-json"}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("gate rc=%d stderr=%s stdout=%s", rc, stderr.String(), stdout.String())
	}
	var d branchdelete.TrueSwitchDecision
	if err := json.Unmarshal(stdout.Bytes(), &d); err != nil {
		t.Fatalf("gate JSON: %v: %s", err, stdout.String())
	}
	if !d.Allowed || d.Execute {
		t.Fatalf("gate decision must allow without executing: %+v", d)
	}
	if len(d.Gates) != 6 {
		t.Fatalf("gates=%d want 6", len(d.Gates))
	}

	in := gateCLIFixture(t)
	in.Denied = []branchdelete.DeniedRef{{Branch: "fix/merged", Status: 403, Reason: "delete-denied"}}
	stdout.Reset()
	stderr.Reset()
	rc = branchMain([]string{"gate", "-input", writeGateInput(t, in), "-json"}, &stdout, &stderr)
	if rc != 3 {
		t.Fatalf("blocked gate rc=%d want 3 stderr=%s stdout=%s", rc, stderr.String(), stdout.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Allowed || d.Execute {
		t.Fatalf("blocked gate must not allow/execute: %+v", d)
	}
}
