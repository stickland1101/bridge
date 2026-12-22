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

func cutoverNow() time.Time {
	return time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
}

// cutoverGateInput builds the same fully reconciled GateInput shape used by
// the branchdelete unit fixture, using only exported package API.
func cutoverGateInput(t *testing.T) branchdelete.GateInput {
	t.Helper()
	now := cutoverNow()
	compare := func(_, candidate string) (int, int, error) {
		switch candidate {
		case "merged1":
			return 0, 2, nil
		case "unmerged1":
			return 1, 0, nil
		default:
			return 0, 0, nil
		}
	}
	m := branchdelete.BuildManifest(branchdelete.Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "target1",
		Now: now, Compare: compare,
	}, []branchdelete.CandidateInput{
		{Branch: "main", ExpectedHead: "main1", LiveHead: "main1"},
		{Branch: "beta", ExpectedHead: "beta1", LiveHead: "beta1"},
		{Branch: "fix/merged", ExpectedHead: "merged1", LiveHead: "merged1"},
		{Branch: "fix/unmerged", ExpectedHead: "unmerged1", LiveHead: "unmerged1"},
	})
	rows := make([]branchdelete.ManifestRow, 0, len(m.Candidates))
	for _, c := range m.Candidates {
		rows = append(rows, branchdelete.ManifestRow{
			ManifestID: m.ManifestID, Repo: m.Repo, TargetRef: m.TargetRef,
			TargetHead: m.TargetHead, Branch: c.Branch, Ref: c.Ref,
			ExpectedHead: c.ExpectedHead, LiveHead: c.LiveHead, Tier: c.Tier,
			State: branchdelete.ManifestStateShadow, CreatedAtMS: now.UnixMilli(),
			ExpiresAtMS: now.Add(branchdelete.DefaultTTL).UnixMilli(),
		})
	}
	rollback := map[string]branchdelete.Restore{}
	for _, c := range m.Candidates {
		if c.Deletable {
			rollback[c.Branch] = c.Restore
		}
	}
	return branchdelete.GateInput{
		Enabled:    true,
		Manifest:   m,
		ShadowRows: rows,
		Live: map[string]string{
			"refs/heads/main":         "main1",
			"refs/heads/beta":         "beta1",
			"refs/heads/fix/merged":   "merged1",
			"refs/heads/fix/unmerged": "unmerged1",
		},
		Ancestry: map[string]branchdelete.AncestryProof{
			"fix/merged":   {TargetHead: "target1", CandidateHead: "merged1", Ahead: 0, Behind: 2, Verified: true},
			"fix/unmerged": {TargetHead: "target1", CandidateHead: "unmerged1", Ahead: 1, Behind: 0, Verified: true},
		},
		Protected: []string{},
		Denied:    []branchdelete.DeniedRef{},
		Rollback:  rollback,
		AuditRows: []branchdelete.AuditRow{{
			Op: branchdelete.AuditOpTrueGate, Result: branchdelete.AuditResultTrue,
			ManifestID: m.ManifestID, Branch: "fix/merged",
			ExpectedHead: "merged1", At: now,
		}},
		Now: now,
	}
}

func cutoverInput(t *testing.T) branchdelete.ShadowCutoverInput {
	t.Helper()
	g := cutoverGateInput(t)
	return branchdelete.ShadowCutoverInput{
		GateInput:                 g,
		MergedNotDeleted:          1,
		InventoryMergedNotDeleted: 1,
		ShadowExitAt:              g.Now.Add(time.Hour),
	}
}

func writeCutoverInput(t *testing.T, in branchdelete.ShadowCutoverInput) string {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cutover-input.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCutoverCLI(t *testing.T, args ...string) (int, branchdelete.ShadowCutoverDecision, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	rc := branchMain(append([]string{"shadow-cutover"}, args...), &stdout, &stderr)
	var got branchdelete.ShadowCutoverDecision
	if stdout.Len() > 0 && strings.Contains(strings.Join(args, " "), "-json") {
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatalf("shadow-cutover JSON: %v: %s", err, stdout.String())
		}
	}
	return rc, got, stdout.String(), stderr.String()
}

func TestBranchShadowCutoverSwitchDefaultOff(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "")
	rc, _, stdout, stderr := runCutoverCLI(t, "-input", filepath.Join(t.TempDir(), "never.json"))
	if rc != 4 {
		t.Fatalf("shadow-cutover with switch off rc=%d want 4 stderr=%s", rc, stderr)
	}
	if !strings.Contains(stderr, branchdelete.EnvEnabled) {
		t.Fatalf("stderr does not name kill switch: %s", stderr)
	}
	if stdout != "" {
		t.Fatalf("switch off wrote stdout: %s", stdout)
	}
}

func TestBranchShadowCutoverReadyAndBlocked(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	t.Setenv(branchdelete.EnvTrueSwitch, "1")
	in := cutoverInput(t)
	path := writeCutoverInput(t, in)
	rc, got, _, stderr := runCutoverCLI(t, "-input", path, "-json")
	if rc != 0 {
		t.Fatalf("ready rc=%d want 0 stderr=%s", rc, stderr)
	}
	if !got.Ready || !got.Shadow || got.Execute || !got.TrueSwitch {
		t.Fatalf("unexpected ready decision: %+v", got)
	}
	if got.MergedNotDeleted != 1 || got.ManifestMerged != 1 || len(got.Conditions) != 3 {
		t.Fatalf("ready decision counts wrong: %+v", got)
	}

	in.MergedNotDeleted = 2
	path = writeCutoverInput(t, in)
	rc, got, _, stderr = runCutoverCLI(t, "-input", path, "-json")
	if rc != 3 {
		t.Fatalf("drifted rc=%d want 3 stderr=%s", rc, stderr)
	}
	if got.Ready {
		t.Fatalf("drifted count must not be ready: %+v", got)
	}
}

func TestBranchShadowCutoverRejectsBadInput(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"merged_not_deleted":1} trailing`), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, _, stderr := runCutoverCLI(t, "-input", path)
	if rc != 2 {
		t.Fatalf("trailing JSON rc=%d want 2 stderr=%s", rc, stderr)
	}
}
