package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGitPrecheckCLI(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=precheck-cli", "GIT_AUTHOR_EMAIL=precheck-cli@example.invalid",
		"GIT_COMMITTER_NAME=precheck-cli", "GIT_COMMITTER_EMAIL=precheck-cli@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// TestBranchPrecheckCLIRealGitUnpushed drives the real CLI against a real bare
// remote: a local-only branch must exit 3, be labelled unpushed, and append an
// accounting record; after pushing, the same command exits 0.
func TestBranchPrecheckCLIRealGitUnpushed(t *testing.T) {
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
	runGitPrecheckCLI(t, remote, "init", "--bare", "-q")
	runGitPrecheckCLI(t, work, "init", "-q")
	runGitPrecheckCLI(t, work, "config", "user.name", "precheck-cli")
	runGitPrecheckCLI(t, work, "config", "user.email", "precheck-cli@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitPrecheckCLI(t, work, "add", "base.txt")
	runGitPrecheckCLI(t, work, "commit", "-q", "-m", "base")
	runGitPrecheckCLI(t, work, "branch", "-M", "beta")
	runGitPrecheckCLI(t, work, "remote", "add", "origin", remote)
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "beta")
	runGitPrecheckCLI(t, work, "checkout", "-q", "-b", "fix/cli-local-only")
	runGitPrecheckCLI(t, work, "commit", "-q", "--allow-empty", "-m", "local only")
	localHead := strings.TrimSpace(runGitPrecheckCLI(t, work, "rev-parse", "HEAD"))
	record := filepath.Join(root, "dispatch-accounting.jsonl")

	var out, errb bytes.Buffer
	code := branchMain([]string{
		"precheck", "-dir", work, "-source", "fix/cli-local-only",
		"-record", record, "-dispatch-id", "d-cli-1", "-lane-id", "lane-cli-1", "-json",
	}, &out, &errb)
	if code != 3 {
		t.Fatalf("code=%d want 3 (do not dispatch) stdout=%s stderr=%s", code, out.String(), errb.String())
	}
	var body struct {
		Status       string   `json:"status"`
		Dispatchable bool     `json:"dispatchable"`
		Unpushed     []string `json:"unpushed"`
		Sources      []struct {
			Status    string `json:"status"`
			Unpushed  bool   `json:"unpushed"`
			LocalHead string `json:"local_head"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if body.Status != "blocked" || body.Dispatchable || len(body.Unpushed) != 1 ||
		len(body.Sources) != 1 || !body.Sources[0].Unpushed ||
		body.Sources[0].Status != "unpushed" || body.Sources[0].LocalHead != localHead {
		t.Fatalf("unexpected precheck body: %+v", body)
	}
	rec, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"kind":"merge-source-blocked"`, `"dispatch_id":"d-cli-1"`, `"lane_id":"lane-cli-1"`,
		`"source_ref":"refs/heads/fix/cli-local-only"`, `"status":"unpushed"`,
		`"local_head":"` + localHead + `"`, "unpushed branch",
	} {
		if !strings.Contains(string(rec), want) {
			t.Fatalf("record missing %s:\n%s", want, rec)
		}
	}

	runGitPrecheckCLI(t, work, "push", "-q", "-u", "origin", "fix/cli-local-only")
	out.Reset()
	errb.Reset()
	code = branchMain([]string{
		"precheck", "-dir", work, "-source", "fix/cli-local-only",
		"-record", record, "-dispatch-id", "d-cli-2", "-json",
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("pushed branch code=%d want 0 stdout=%s stderr=%s", code, out.String(), errb.String())
	}
	if strings.Count(string(mustReadPrecheckRecord(t, record)), "\n") != 1 {
		t.Fatalf("dispatchable precheck must not append a record:\n%s", mustReadPrecheckRecord(t, record))
	}
}

func mustReadPrecheckRecord(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
