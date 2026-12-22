package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/branchdelete"
)

func r2Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// r2TestRepo creates a disposable repo with main, one merged and one
// unmerged branch, plus a built-in protected branch.
func r2TestRepo(t *testing.T) (dir, merged, unmerged string) {
	t.Helper()
	dir = t.TempDir()
	r2Git(t, dir, "init", "-q", "-b", "main")
	r2Git(t, dir, "config", "user.email", "r2@example.invalid")
	r2Git(t, dir, "config", "user.name", "r2 test")
	r2Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	base := r2Git(t, dir, "rev-parse", "HEAD")
	r2Git(t, dir, "branch", "fix/merged", base)
	r2Git(t, dir, "branch", "live/prod", base)
	r2Git(t, dir, "commit", "-q", "--allow-empty", "-m", "main advance")
	r2Git(t, dir, "checkout", "-q", "-b", "fix/unmerged")
	r2Git(t, dir, "commit", "-q", "--allow-empty", "-m", "unmerged work")
	unmerged = r2Git(t, dir, "rev-parse", "HEAD")
	r2Git(t, dir, "checkout", "-q", "main")
	return dir, base, unmerged
}

func writeR2Input(t *testing.T, in branchdelete.R2Input) string {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "r2-input.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func runR2CLI(t *testing.T, args ...string) (int, branchdelete.R2Decision, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	rc := branchMain(append([]string{"shadow-r2"}, args...), &stdout, &stderr)
	var got branchdelete.R2Decision
	if stdout.Len() > 0 && strings.Contains(strings.Join(args, " "), "-json") {
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatalf("shadow-r2 JSON: %v: %s", err, stdout.String())
		}
	}
	return rc, got, stdout.String(), stderr.String()
}

func TestBranchShadowR2SwitchDefaultOff(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "")
	rc, _, stdout, stderr := runR2CLI(t, "-input", filepath.Join(t.TempDir(), "never.json"))
	if rc != 4 {
		t.Fatalf("shadow-r2 with switch off rc=%d want 4 stderr=%s", rc, stderr)
	}
	if !strings.Contains(stderr, branchdelete.EnvEnabled) {
		t.Fatalf("stderr does not name kill switch: %s", stderr)
	}
	if stdout != "" {
		t.Fatalf("switch off wrote stdout: %s", stdout)
	}
}

func TestBranchShadowR2RealGitAncestryAndProtected(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	t.Setenv(branchdelete.EnvTrueSwitch, "1")
	dir, merged, unmerged := r2TestRepo(t)
	path := writeR2Input(t, branchdelete.R2Input{
		TargetRef: "refs/heads/main",
		Candidates: []branchdelete.R2Candidate{
			{Branch: "fix/merged", ExpectedHead: merged, LiveHead: merged},
			{Branch: "fix/unmerged", ExpectedHead: unmerged, LiveHead: unmerged},
			{Branch: "live/prod", ExpectedHead: merged, LiveHead: merged},
		},
	})
	rc, got, _, stderr := runR2CLI(t, "-input", path, "-dir", dir, "-json")
	if rc != 3 {
		t.Fatalf("mixed list rc=%d want 3 stderr=%s", rc, stderr)
	}
	if !got.Shadow || got.Execute || !got.TrueSwitch {
		t.Fatalf("r2 must record the true switch and never execute: %+v", got)
	}
	if got.WouldDelete != 1 || got.Held != 2 || got.Eligible {
		t.Fatalf("r2 counts wrong: %+v", got)
	}
	byBranch := map[string]branchdelete.R2Item{}
	for _, it := range got.Items {
		byBranch[it.Branch] = it
	}
	if it := byBranch["fix/merged"]; it.Action != branchdelete.R2ActionWouldDelete || it.Ahead != 0 || it.Behind != 1 {
		t.Fatalf("merged item wrong: %+v", it)
	}
	if it := byBranch["fix/unmerged"]; it.Action != branchdelete.R2ActionHold || it.BlockedBy != branchdelete.GateAncestry || it.Ahead != 1 {
		t.Fatalf("unmerged item wrong: %+v", it)
	}
	if it := byBranch["live/prod"]; it.Action != branchdelete.R2ActionHold || it.BlockedBy != branchdelete.GateProtected {
		t.Fatalf("protected item wrong: %+v", it)
	}
}

func TestBranchShadowR2AllMergedEligibleButNoExecute(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	t.Setenv(branchdelete.EnvTrueSwitch, "")
	dir, merged, _ := r2TestRepo(t)
	path := writeR2Input(t, branchdelete.R2Input{
		TargetRef: "refs/heads/main",
		Candidates: []branchdelete.R2Candidate{
			{Branch: "fix/merged", ExpectedHead: merged, LiveHead: merged},
		},
	})
	rc, got, _, stderr := runR2CLI(t, "-input", path, "-dir", dir, "-json")
	if rc != 0 {
		t.Fatalf("all-merged rc=%d want 0 stderr=%s", rc, stderr)
	}
	if !got.Eligible || got.WouldDelete != 1 || got.Execute || got.TrueSwitch {
		t.Fatalf("unexpected eligible plan: %+v", got)
	}
}

func TestBranchShadowR2RejectsBadInput(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"candidates":[]} trailing`), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, _, stderr := runR2CLI(t, "-input", path)
	if rc != 2 {
		t.Fatalf("trailing JSON rc=%d want 2 stderr=%s", rc, stderr)
	}
}
