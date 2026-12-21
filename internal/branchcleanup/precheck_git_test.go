package branchcleanup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestPrecheckGitFixtureUnpushedVsMissing is the real-git fixture for the
// dispatch gate: a branch that exists only locally is reported as unpushed
// (and blocked), a pushed branch is dispatchable, and a branch that exists
// neither remotely nor locally is a plain missing ref. No fake runner and no
// shared checkout are involved.
func TestPrecheckGitFixtureUnpushedVsMissing(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	for _, d := range []string{remote, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, remote, "init", "--bare", "-q")
	runGitTest(t, work, "init", "-q")
	runGitTest(t, work, "config", "user.name", "precheck-test")
	runGitTest(t, work, "config", "user.email", "precheck@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "base.txt")
	runGitTest(t, work, "commit", "-q", "-m", "base")
	runGitTest(t, work, "branch", "-M", "beta")
	runGitTest(t, work, "remote", "add", "origin", remote)
	runGitTest(t, work, "push", "-q", "origin", "beta")

	// Local-only branch: remote miss must be determined as unpushed.
	runGitTest(t, work, "checkout", "-q", "-b", "fix/local-only")
	runGitTest(t, work, "commit", "-q", "--allow-empty", "-m", "local only")
	localHead := strings.TrimSpace(runGitTest(t, work, "rev-parse", "HEAD"))

	res, err := Precheck(context.Background(), PrecheckOptions{
		Dir: work, Remote: "origin", SourceBranches: []string{"fix/local-only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || res.ExitCode() != ExitBlocked || res.Status != StatusPrecheckBlocked {
		t.Fatalf("unpushed source must block dispatch: %+v", res)
	}
	if len(res.Sources) != 1 || !res.Sources[0].Unpushed || res.Sources[0].LocalHead != localHead ||
		res.Sources[0].Status != StatusSourceUnpushed || res.Sources[0].Exists {
		t.Fatalf("unpushed determination: %+v", res.Sources)
	}
	recs := RecordsFor(res, "merge-fixture", "lane-fixture")
	if len(recs) != 1 || recs[0].LocalHead != localHead || !strings.Contains(recs[0].Reason, "unpushed") {
		t.Fatalf("accounting record: %+v", recs)
	}

	// Push it: now dispatch is allowed and the remote head is recorded.
	runGitTest(t, work, "push", "-q", "-u", "origin", "fix/local-only")
	remoteHead := strings.TrimSpace(runGitTest(t, work, "ls-remote", "--heads", "origin", "refs/heads/fix/local-only"))
	remoteHead = strings.Fields(remoteHead)[0]
	res, err = Precheck(context.Background(), PrecheckOptions{
		Dir: work, Remote: "origin", SourceBranches: []string{"fix/local-only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatchable || res.ExitCode() != ExitOK || len(res.Sources) != 1 ||
		!res.Sources[0].Exists || res.Sources[0].Head != remoteHead || res.Sources[0].Unpushed {
		t.Fatalf("pushed source must dispatch: %+v", res)
	}

	// Deleting only the remote ref leaves the local branch: still unpushed.
	runGitTest(t, work, "push", "-q", "origin", "--delete", "fix/local-only")
	res, err = Precheck(context.Background(), PrecheckOptions{
		Dir: work, Remote: "origin", SourceBranches: []string{"fix/local-only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || !res.Sources[0].Unpushed || res.Sources[0].Status != StatusSourceUnpushed {
		t.Fatalf("remote deletion with local ref must stay unpushed: %+v", res)
	}

	// Remove the local ref too: now it is a plain missing branch.
	runGitTest(t, work, "checkout", "-q", "beta")
	runGitTest(t, work, "branch", "-D", "fix/local-only")
	res, err = Precheck(context.Background(), PrecheckOptions{
		Dir: work, Remote: "origin", SourceBranches: []string{"fix/local-only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || res.Sources[0].Unpushed || res.Sources[0].Status != StatusSourceMissing || len(res.Unpushed) != 0 {
		t.Fatalf("absent source must be missing, not unpushed: %+v", res)
	}
}
