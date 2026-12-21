package branchcleanup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func headFixtureRepo(t *testing.T) (remote, work string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	work = filepath.Join(root, "work")
	for _, d := range []string{remote, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, remote, "init", "--bare", "-q")
	runGitTest(t, work, "init", "-q")
	runGitTest(t, work, "config", "user.name", "enqueue-head-test")
	runGitTest(t, work, "config", "user.email", "enqueue-head@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "base.txt")
	runGitTest(t, work, "commit", "-q", "-m", "base")
	runGitTest(t, work, "branch", "-M", "main")
	runGitTest(t, work, "remote", "add", "origin", remote)
	runGitTest(t, work, "push", "-q", "origin", "main")
	return remote, work
}

// Red fixture: a branch pointing at the baseline carries zero unique commits
// and must be rejected by the enqueue-head check. A branch with its own commit
// is accepted.
func TestPrecheckHeadRejectsZeroUniqueCommitBranch(t *testing.T) {
	_, work := headFixtureRepo(t)
	runGitTest(t, work, "checkout", "-q", "-b", "fix/zero-unique", "main")

	res, err := PrecheckHead(context.Background(), HeadPrecheckOptions{
		Dir: work, BaseRef: "main", HeadRef: "fix/zero-unique",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Status != StatusHeadBlocked || res.UniqueCommits != 0 ||
		res.ExitCode() != ExitBlocked {
		t.Fatalf("zero-unique branch must be blocked: %+v", res)
	}

	runGitTest(t, work, "checkout", "-q", "-b", "fix/unique", "main")
	if err := os.WriteFile(filepath.Join(work, "unique.txt"), []byte("unique\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "unique.txt")
	runGitTest(t, work, "commit", "-q", "-m", "unique commit")
	res, err = PrecheckHead(context.Background(), HeadPrecheckOptions{
		Dir: work, BaseRef: "main", HeadRef: "fix/unique",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Status != StatusHeadOK || res.UniqueCommits != 1 ||
		res.ExitCode() != ExitOK {
		t.Fatalf("unique branch must pass enqueue-head: %+v", res)
	}
}

func TestPrecheckHeadMissingRefIsErrorNotPass(t *testing.T) {
	_, work := headFixtureRepo(t)
	res, err := PrecheckHead(context.Background(), HeadPrecheckOptions{
		Dir: work, BaseRef: "main", HeadRef: "fix/does-not-exist",
	})
	if err == nil {
		t.Fatal("missing head ref must return an error")
	}
	if res.OK || res.Status != StatusHeadError || res.ExitCode() != ExitError {
		t.Fatalf("missing head ref must be an error: %+v", res)
	}
}
