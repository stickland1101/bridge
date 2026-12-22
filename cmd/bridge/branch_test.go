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

func TestBranchCleanupCLIUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"cleanup"},
		{"cleanup", "-source", ""},
		{"cleanup", "-source", "fix/x", "extra"},
		{"unknown"},
	}
	for _, args := range cases {
		var out, errb bytes.Buffer
		if code := branchMain(args, &out, &errb); code != 2 {
			t.Fatalf("args=%v code=%d want 2 stderr=%q", args, code, errb.String())
		}
	}
}

func TestBranchCleanupCLIProtectedBranchJSON(t *testing.T) {
	for _, src := range []string{"beta", "main", "backup/20261216", "live/prod", "crawl/full-20261126", "in-flight/lane-1"} {
		var out, errb bytes.Buffer
		code := branchMain([]string{"cleanup", "-dir", "/nonexistent", "-source", src, "-merged-into", "beta", "-json"}, &out, &errb)
		if code != 2 {
			t.Fatalf("source=%s code=%d want 2 stderr=%q", src, code, errb.String())
		}
		var res struct {
			Status    string `json:"status"`
			Protected bool   `json:"protected"`
			Marker    string `json:"report_marker"`
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("source=%s output not JSON: %v\n%s", src, err, out.String())
		}
		if res.Status != "skipped-protected" || !res.Protected || !strings.Contains(res.Marker, "BRANCH-DELETE-PROTECTED") {
			t.Fatalf("source=%s unexpected result: %+v", src, res)
		}
	}
}

func TestBranchCleanupCLIHumanProtectedOutput(t *testing.T) {
	var out, errb bytes.Buffer
	code := branchMain([]string{"cleanup", "-source", "live/prod"}, &out, &errb)
	if code != 2 {
		t.Fatalf("code=%d want 2 stderr=%q", code, errb.String())
	}
	text := out.String()
	for _, want := range []string{"status: skipped-protected", "source_ref: refs/heads/live/prod", "report_marker: BRANCH-DELETE-PROTECTED"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func TestBranchCleanupCLIInvalidSourceIsErrorWithJSON(t *testing.T) {
	var out, errb bytes.Buffer
	code := branchMain([]string{"cleanup", "-source", "../bad", "-json"}, &out, &errb)
	if code != 1 {
		t.Fatalf("code=%d want 1 stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	var body map[string]any
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if body["status"] != "error" || body["ok"] != false {
		t.Fatalf("unexpected body: %+v", body)
	}
}

func TestBranchCleanupCLIErrorJSONKeepsExplicitMarker(t *testing.T) {
	var out, errb bytes.Buffer
	code := branchMain([]string{"cleanup", "-dir", "/nonexistent", "-remote", "origin", "-source", "fix/topic", "-merged-into", "beta", "-json"}, &out, &errb)
	if code != 1 {
		t.Fatalf("code=%d want 1 stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	var body struct {
		Status       string `json:"status"`
		OK           bool   `json:"ok"`
		Error        string `json:"error"`
		ReportMarker string `json:"report_marker"`
	}
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if body.Status != "error" || body.OK || body.Error == "" {
		t.Fatalf("unexpected body: %+v", body)
	}
	if !strings.Contains(body.ReportMarker, "BRANCH-DELETE-FAILED") {
		t.Fatalf("json error must expose report_marker, got %+v", body)
	}
}

// TestBranchCleanupCLIRealGitBatchAndRecord drives the real CLI against a real
// bare remote: a multi-source merge batch deletes all merged sources and
// verifies them absent; a mixed batch keeps a broker-denied branch, refuses an
// unmerged branch, skips a protected branch, and appends pending/refused
// accounting records for the unresolved cleanup debt.
func TestBranchCleanupCLIRealGitBatchAndRecord(t *testing.T) {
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
	runGitPrecheckCLI(t, work, "config", "user.name", "cleanup-cli")
	runGitPrecheckCLI(t, work, "config", "user.email", "cleanup-cli@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitPrecheckCLI(t, work, "add", "base.txt")
	runGitPrecheckCLI(t, work, "commit", "-q", "-m", "base")
	runGitPrecheckCLI(t, work, "branch", "-M", "beta")
	runGitPrecheckCLI(t, work, "remote", "add", "origin", remote)
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "beta")

	makeBranch := func(name string) string {
		t.Helper()
		runGitPrecheckCLI(t, work, "checkout", "-q", "-b", name, "beta")
		if err := os.WriteFile(filepath.Join(work, strings.ReplaceAll(name, "/", "-")+".txt"), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGitPrecheckCLI(t, work, "add", ".")
		runGitPrecheckCLI(t, work, "commit", "-q", "-m", name)
		head := strings.TrimSpace(runGitPrecheckCLI(t, work, "rev-parse", "HEAD"))
		runGitPrecheckCLI(t, work, "push", "-q", "-u", "origin", name)
		return head
	}
	mergeIntoBeta := func(name string) {
		t.Helper()
		runGitPrecheckCLI(t, work, "checkout", "-q", "beta")
		runGitPrecheckCLI(t, work, "merge", "-q", "--no-ff", name, "-m", "merge "+name)
		runGitPrecheckCLI(t, work, "push", "-q", "origin", "beta")
	}

	makeBranch("fix/batch-a")
	mergeIntoBeta("fix/batch-a")
	makeBranch("fix/batch-b")
	mergeIntoBeta("fix/batch-b")
	deniedHead := makeBranch("fix/denied")
	mergeIntoBeta("fix/denied")
	makeBranch("fix/unmerged")
	makeBranch("crawl/topic")

	hook := filepath.Join(remote, "hooks", "pre-receive")
	hookBody := "#!/bin/sh\nwhile read old new ref; do\n  if [ \"$ref\" = \"refs/heads/fix/denied\" ] && [ \"$new\" = \"0000000000000000000000000000000000000000\" ]; then\n    echo \"remote: delete-denied refs/heads/fix/denied\" >&2\n    exit 1\n  fi\ndone\nexit 0\n"
	if err := os.WriteFile(hook, []byte(hookBody), 0o755); err != nil {
		t.Fatal(err)
	}

	runGitPrecheckCLI(t, work, "checkout", "-q", "beta")
	record := filepath.Join(root, "cleanup-record.jsonl")
	var out, errb bytes.Buffer
	code := branchMain([]string{
		"cleanup", "-dir", work, "-source", "fix/batch-a,fix/batch-b",
		"-merged-into", "beta", "-record", record,
		"-dispatch-id", "d-batch-1", "-lane-id", "lane-1", "-json",
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("batch cleanup code=%d want 0 stdout=%s stderr=%s", code, out.String(), errb.String())
	}
	var batch struct {
		OK      bool `json:"ok"`
		Exit    int  `json:"exit_code"`
		Results []struct {
			Status         string `json:"status"`
			SourceRef      string `json:"source_ref"`
			Deleted        bool   `json:"deleted"`
			VerifiedAbsent bool   `json:"verified_absent"`
		} `json:"results"`
	}
	if err := json.Unmarshal(out.Bytes(), &batch); err != nil {
		t.Fatalf("invalid batch JSON: %v\n%s", err, out.String())
	}
	if !batch.OK || batch.Exit != 0 || len(batch.Results) != 2 {
		t.Fatalf("unexpected batch result: %+v", batch)
	}
	for _, res := range batch.Results {
		if res.Status != "deleted" || !res.Deleted || !res.VerifiedAbsent {
			t.Fatalf("source not deleted+verified: %+v", res)
		}
	}
	for _, ref := range []string{"refs/heads/fix/batch-a", "refs/heads/fix/batch-b"} {
		if advertised := strings.TrimSpace(runGitPrecheckCLI(t, work, "ls-remote", "--heads", "origin", ref)); advertised != "" {
			t.Fatalf("%s still advertised after merge cleanup: %q", ref, advertised)
		}
	}
	if _, err := os.Stat(record); err == nil {
		b, _ := os.ReadFile(record)
		if strings.TrimSpace(string(b)) != "" {
			t.Fatalf("successful cleanup must not write failure ledger: %s", b)
		}
	}

	out.Reset()
	errb.Reset()
	code = branchMain([]string{
		"cleanup", "-dir", work,
		"-source", "fix/denied,fix/unmerged,crawl/topic",
		"-merged-into", "beta", "-record", record,
		"-dispatch-id", "d-batch-2", "-lane-id", "lane-2", "-json",
	}, &out, &errb)
	if code != 4 {
		t.Fatalf("mixed cleanup code=%d want 4 (pending dominates refused) stdout=%s stderr=%s", code, out.String(), errb.String())
	}
	var mixed struct {
		OK      bool `json:"ok"`
		Exit    int  `json:"exit_code"`
		Results []struct {
			Status        string `json:"status"`
			SourceRef     string `json:"source_ref"`
			DenialCode    string `json:"denial_code"`
			PostDeleteTip string `json:"post_delete_tip"`
			Protected     bool   `json:"protected"`
		} `json:"results"`
	}
	if err := json.Unmarshal(out.Bytes(), &mixed); err != nil {
		t.Fatalf("invalid mixed JSON: %v\n%s", err, out.String())
	}
	if mixed.OK || mixed.Exit != 4 || len(mixed.Results) != 3 {
		t.Fatalf("unexpected mixed result: %+v", mixed)
	}
	wantStatuses := []string{"pending-delete-denied", "skipped-not-merged", "skipped-protected"}
	for i, want := range wantStatuses {
		if mixed.Results[i].Status != want {
			t.Fatalf("result[%d] status=%s want %s (%+v)", i, mixed.Results[i].Status, want, mixed.Results[i])
		}
	}
	if mixed.Results[0].DenialCode != "delete-denied" || mixed.Results[0].PostDeleteTip != deniedHead {
		t.Fatalf("denied result evidence wrong: %+v", mixed.Results[0])
	}
	if got := strings.TrimSpace(runGitPrecheckCLI(t, work, "ls-remote", "--heads", "origin", "refs/heads/fix/denied")); !strings.HasPrefix(got, deniedHead) {
		t.Fatalf("denied branch must remain on remote: %q", got)
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("failure ledger missing: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("ledger lines=%d want 2 (pending+refused, protected excluded): %s", len(lines), raw)
	}
	for _, want := range []string{
		`"kind":"branch-delete-pending"`, `"dispatch_id":"d-batch-2"`, `"lane_id":"lane-2"`,
		`"source_ref":"refs/heads/fix/denied"`, `"denial_code":"delete-denied"`,
		`"post_delete_tip":"` + deniedHead + `"`, `"exit_code":4`,
	} {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("pending record missing %s: %s", want, lines[0])
		}
	}
	for _, want := range []string{
		`"kind":"branch-delete-refused"`, `"source_ref":"refs/heads/fix/unmerged"`,
		`"status":"skipped-not-merged"`, `"exit_code":2`,
	} {
		if !strings.Contains(lines[1], want) {
			t.Fatalf("refused record missing %s: %s", want, lines[1])
		}
	}
	if strings.Contains(string(raw), "refs/heads/crawl/topic") {
		t.Fatalf("protected branch must not enter failure ledger: %s", raw)
	}
}
