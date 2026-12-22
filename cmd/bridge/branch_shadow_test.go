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

func runShadowGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=shadow-test", "GIT_AUTHOR_EMAIL=shadow@example.invalid",
		"GIT_COMMITTER_NAME=shadow-test", "GIT_COMMITTER_EMAIL=shadow@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBranchShadowKillSwitchDefaultOff(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "")
	var stdout, stderr bytes.Buffer
	rc := branchMain([]string{"shadow", "-db", filepath.Join(t.TempDir(), "never.db")}, &stdout, &stderr)
	if rc != 4 {
		t.Fatalf("shadow with switch off rc=%d want 4 stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), branchdelete.EnvEnabled) {
		t.Fatalf("stderr does not name kill switch: %s", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("switch off wrote stdout: %s", stdout.String())
	}
}

func TestBranchShadowLocalBareRemotePersistsNoDelete(t *testing.T) {
	dir := t.TempDir()
	bare := filepath.Join(dir, "remote.git")
	runShadowGit(t, dir, "init", "--bare", "-q", bare)
	work := filepath.Join(dir, "work")
	runShadowGit(t, dir, "clone", "-q", bare, work)
	runShadowGit(t, work, "checkout", "-q", "-b", "beta")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runShadowGit(t, work, "add", "base.txt")
	runShadowGit(t, work, "commit", "-q", "-m", "base")
	runShadowGit(t, work, "push", "-q", "origin", "beta")

	runShadowGit(t, work, "checkout", "-q", "-b", "fix/merged", "beta")
	if err := os.WriteFile(filepath.Join(work, "merged.txt"), []byte("merged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runShadowGit(t, work, "add", "merged.txt")
	runShadowGit(t, work, "commit", "-q", "-m", "merged")
	mergedHead := runShadowGit(t, work, "rev-parse", "HEAD")
	runShadowGit(t, work, "push", "-q", "origin", "fix/merged")
	runShadowGit(t, work, "checkout", "-q", "beta")
	runShadowGit(t, work, "merge", "-q", "--no-ff", "fix/merged", "-m", "merge fix/merged")
	runShadowGit(t, work, "push", "-q", "origin", "beta")

	runShadowGit(t, work, "checkout", "-q", "-b", "fix/unmerged", "beta")
	if err := os.WriteFile(filepath.Join(work, "unmerged.txt"), []byte("unmerged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runShadowGit(t, work, "add", "unmerged.txt")
	runShadowGit(t, work, "commit", "-q", "-m", "unmerged")
	unmergedHead := runShadowGit(t, work, "rev-parse", "HEAD")
	runShadowGit(t, work, "push", "-q", "origin", "fix/unmerged")
	runShadowGit(t, work, "remote", "set-url", "origin", bare)

	dbPath := filepath.Join(dir, "bridge.db")
	t.Setenv(branchdelete.EnvEnabled, "on")
	var stdout, stderr bytes.Buffer
	rc := branchMain([]string{
		"shadow", "-dir", work, "-remote", "origin", "-repo", "owner/demo.git",
		"-target", "beta", "-db", dbPath, "-json",
	}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("shadow rc=%d stderr=%s stdout=%s", rc, stderr.String(), stdout.String())
	}
	var m branchdelete.Manifest
	if err := json.Unmarshal(stdout.Bytes(), &m); err != nil {
		t.Fatalf("shadow JSON: %v: %s", err, stdout.String())
	}
	if m.Execute || !m.Shadow {
		t.Fatalf("shadow manifest not read-only: %+v", m)
	}
	want := map[string]string{
		"fix/merged":   branchdelete.TierMerged,
		"fix/unmerged": branchdelete.TierUnmerged,
		"beta":         branchdelete.TierProtected,
	}
	for _, c := range m.Candidates {
		if tier, ok := want[c.Branch]; ok && c.Tier != tier {
			t.Fatalf("%s tier=%s want %s (%s)", c.Branch, c.Tier, tier, c.Reason)
		}
	}
	if m.HeadLock["refs/heads/fix/merged"] != mergedHead {
		t.Fatalf("head lock=%v", m.HeadLock)
	}
	if got := runShadowGit(t, bare, "rev-parse", "refs/heads/fix/merged"); got != mergedHead {
		t.Fatalf("fix/merged changed: got %q want %q", got, mergedHead)
	}
	if got := runShadowGit(t, bare, "rev-parse", "refs/heads/fix/unmerged"); got != unmergedHead {
		t.Fatalf("fix/unmerged changed: got %q want %q", got, unmergedHead)
	}
}
