package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runHeadCLI(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=head-cli", "GIT_AUTHOR_EMAIL=head-cli@example.invalid",
		"GIT_COMMITTER_NAME=head-cli", "GIT_COMMITTER_EMAIL=head-cli@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// Real CLI fixture: enqueue with a branch that has zero unique commits over
// main must be rejected before the queue DB is opened (no ticket row), while a
// branch with a unique commit is enqueued.
func TestLaneqEnqueueHeadRejectsZeroUniqueBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	bin := buildBridgeBinary(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	for _, d := range []string{remote, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runHeadCLI(t, remote, "init", "--bare", "-q")
	runHeadCLI(t, work, "init", "-q")
	runHeadCLI(t, work, "config", "user.name", "head-cli")
	runHeadCLI(t, work, "config", "user.email", "head-cli@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHeadCLI(t, work, "add", "base.txt")
	runHeadCLI(t, work, "commit", "-q", "-m", "base")
	runHeadCLI(t, work, "branch", "-M", "main")
	runHeadCLI(t, work, "remote", "add", "origin", remote)
	runHeadCLI(t, work, "push", "-q", "origin", "main")

	runHeadCLI(t, work, "checkout", "-q", "-b", "fix/zero-unique", "main")
	runHeadCLI(t, work, "push", "-q", "origin", "fix/zero-unique")
	qdb := filepath.Join(root, "queue.db")
	record := filepath.Join(root, "dispatch-accounting.jsonl")

	run := func(args ...string) (int, string) {
		cmd := exec.Command(bin, args...)
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("run bridge: %v", err)
			}
		}
		return code, string(out)
	}
	code, output := run("laneq", "-db", qdb, "enqueue", "-dispatch-id", "d-zero", "-agent", "pi", "-dir", work,
		"-prompt", "zero", "-merge-source", "fix/zero-unique", "-merge-source-record", record,
		"-head-ref", "fix/zero-unique", "-base-ref", "main", "-json")
	if code != 3 {
		t.Fatalf("zero-unique enqueue code=%d want 3 output=%s", code, output)
	}
	if _, err := os.Stat(qdb); !os.IsNotExist(err) {
		t.Fatalf("rejected enqueue must not create queue DB %s (err=%v)", qdb, err)
	}
	if !strings.Contains(output, `"status": "blocked"`) || !strings.Contains(output, `"unique_commits": 0`) {
		t.Fatalf("blocked JSON missing reason: %s", output)
	}

	runHeadCLI(t, work, "checkout", "-q", "-b", "fix/unique", "main")
	if err := os.WriteFile(filepath.Join(work, "unique.txt"), []byte("unique\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHeadCLI(t, work, "add", "unique.txt")
	runHeadCLI(t, work, "commit", "-q", "-m", "unique")
	runHeadCLI(t, work, "push", "-q", "origin", "fix/unique")
	code, output = run("laneq", "-db", qdb, "enqueue", "-dispatch-id", "d-unique", "-agent", "pi", "-dir", work,
		"-prompt", "unique", "-merge-source", "fix/unique", "-merge-source-record", record,
		"-head-ref", "fix/unique", "-base-ref", "main", "-json")
	if code != 0 {
		t.Fatalf("unique enqueue code=%d want 0 output=%s", code, output)
	}
	if _, err := os.Stat(qdb); err != nil {
		t.Fatalf("accepted enqueue must create queue DB: %v", err)
	}
}
