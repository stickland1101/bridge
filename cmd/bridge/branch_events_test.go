package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/branchdelete"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

// TestBranchEventAndPollCLI drives the real CLI against a real bare remote and
// a real unified DB: webhook retries dedupe, and one poll snapshot emits
// create/delete/recreate without ever touching a ref.
func TestBranchEventAndPollCLI(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	dbPath := filepath.Join(root, "bridge.db")
	for _, d := range []string{remote, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGitPrecheckCLI(t, remote, "init", "--bare", "-q")
	runGitPrecheckCLI(t, work, "init", "-q")
	runGitPrecheckCLI(t, work, "config", "user.name", "events-cli")
	runGitPrecheckCLI(t, work, "config", "user.email", "events-cli@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitPrecheckCLI(t, work, "add", "base.txt")
	runGitPrecheckCLI(t, work, "commit", "-q", "-m", "base")
	runGitPrecheckCLI(t, work, "branch", "-M", "beta")
	runGitPrecheckCLI(t, work, "remote", "add", "origin", remote)
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "beta")
	betaHead := strings.TrimSpace(runGitPrecheckCLI(t, work, "rev-parse", "HEAD"))

	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := branchMain(args, &out, &errb)
		return code, out.String(), errb.String()
	}
	eventArgs := []string{"event", "-db", dbPath, "-repo", "owner/demo.git", "-branch", "fix/x",
		"-head", betaHead, "-kind", "create", "-source", "webhook", "-external-id", "delivery-1", "-json"}
	if code, out, errb := run(eventArgs...); code != 0 {
		t.Fatalf("event code=%d out=%s err=%s", code, out, errb)
	}
	if code, out, errb := run(eventArgs...); code != 0 || !strings.Contains(out, `"inserted": false`) {
		t.Fatalf("retry not deduped: code=%d out=%s err=%s", code, out, errb)
	}

	if code, out, errb := run("poll", "-db", dbPath, "-dir", work, "-remote", "origin", "-repo", "owner/demo.git", "-json"); code != 0 {
		t.Fatalf("poll1 code=%d out=%s err=%s", code, out, errb)
	}
	// New branch appears upstream.
	runGitPrecheckCLI(t, work, "checkout", "-q", "-b", "fix/new")
	if err := os.WriteFile(filepath.Join(work, "new.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitPrecheckCLI(t, work, "add", "new.txt")
	runGitPrecheckCLI(t, work, "commit", "-q", "-m", "new")
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "fix/new")
	if code, out, errb := run("poll", "-db", dbPath, "-dir", work, "-remote", "origin", "-repo", "owner/demo.git", "-json"); code != 0 {
		t.Fatalf("poll2 code=%d out=%s err=%s", code, out, errb)
	}
	// Delete then recreate the same name.
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "--delete", "fix/new")
	if code, out, errb := run("poll", "-db", dbPath, "-dir", work, "-remote", "origin", "-repo", "owner/demo.git", "-json"); code != 0 {
		t.Fatalf("poll3 code=%d out=%s err=%s", code, out, errb)
	}
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "fix/new")
	if code, out, errb := run("poll", "-db", dbPath, "-dir", work, "-remote", "origin", "-repo", "owner/demo.git", "-json"); code != 0 {
		t.Fatalf("poll4 code=%d out=%s err=%s", code, out, errb)
	}

	store, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: dbPath, Role: "branch-delete", ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	events, err := branchdelete.NewSQLStore(store.SQL()).Events(context.Background(), "owner/demo.git")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, e := range events {
		kinds[e.Branch+":"+e.Kind]++
	}
	for _, want := range []string{"beta:create", "fix/new:create", "fix/new:delete", "fix/new:recreate", "fix/x:create"} {
		if kinds[want] != 1 {
			t.Fatalf("%s count=%d want 1 (all=%v)", want, kinds[want], kinds)
		}
	}
	if kinds["fix/x:create"] != 1 {
		t.Fatalf("webhook event duplicated by poll: %v", kinds)
	}
}

// TestBranchShadowCLI runs the A-H classifier against a real bare remote and
// reconciles the manifest rows with ls-remote. It also proves the default-off
// kill switch refuses before any write.
func TestBranchShadowCLI(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	dbPath := filepath.Join(root, "bridge.db")
	for _, d := range []string{remote, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGitPrecheckCLI(t, remote, "init", "--bare", "-q")
	runGitPrecheckCLI(t, work, "init", "-q")
	runGitPrecheckCLI(t, work, "config", "user.name", "shadow-cli")
	runGitPrecheckCLI(t, work, "config", "user.email", "shadow-cli@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitPrecheckCLI(t, work, "add", "base.txt")
	runGitPrecheckCLI(t, work, "commit", "-q", "-m", "base")
	runGitPrecheckCLI(t, work, "branch", "-M", "beta")
	runGitPrecheckCLI(t, work, "remote", "add", "origin", remote)
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "beta")
	runGitPrecheckCLI(t, work, "branch", "main", "beta")
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "main")
	runGitPrecheckCLI(t, work, "checkout", "-q", "-b", "fix/merged")
	runGitPrecheckCLI(t, work, "commit", "-q", "--allow-empty", "-m", "merged")
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "fix/merged")
	runGitPrecheckCLI(t, work, "checkout", "-q", "beta")
	runGitPrecheckCLI(t, work, "merge", "-q", "--no-ff", "-m", "merge fix/merged", "fix/merged")
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "beta")
	runGitPrecheckCLI(t, work, "checkout", "-q", "-b", "fix/unmerged", "beta")
	if err := os.WriteFile(filepath.Join(work, "ahead.txt"), []byte("ahead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitPrecheckCLI(t, work, "add", "ahead.txt")
	runGitPrecheckCLI(t, work, "commit", "-q", "-m", "ahead")
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "fix/unmerged")
	runGitPrecheckCLI(t, work, "checkout", "-q", "-b", "backup/2026", "beta")
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "backup/2026")
	runGitPrecheckCLI(t, work, "checkout", "-q", "beta")

	shadowArgs := []string{"shadow", "-dir", work, "-remote", "origin", "-repo", "owner/demo.git",
		"-target", "beta", "-db", dbPath, "-json"}
	var out, errb bytes.Buffer
	if code := branchMain(shadowArgs, &out, &errb); code != 4 {
		t.Fatalf("kill switch off: code=%d want 4 out=%s err=%s", code, out.String(), errb.String())
	}
	t.Setenv(branchdelete.EnvEnabled, "on")
	out.Reset()
	errb.Reset()
	if code := branchMain(shadowArgs, &out, &errb); code != 0 {
		t.Fatalf("shadow code=%d out=%s err=%s", code, out.String(), errb.String())
	}
	var m branchdelete.Manifest
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatalf("shadow output not a manifest: %v\n%s", err, out.String())
	}
	ls := strings.Fields(runGitPrecheckCLI(t, work, "ls-remote", "--heads", "origin"))
	if len(m.Candidates) != len(ls)/2 {
		t.Fatalf("rows=%d ls-remote heads=%d", len(m.Candidates), len(ls)/2)
	}
	want := map[string]string{"beta": "A", "main": "A", "backup/2026": "A", "fix/merged": "B", "fix/unmerged": "D"}
	for _, c := range m.Candidates {
		if want[c.Branch] != c.Tier {
			t.Fatalf("%s tier=%s want %s (%s)", c.Branch, c.Tier, want[c.Branch], c.Reason)
		}
	}
	if !m.Shadow || m.Execute {
		t.Fatalf("shadow manifest is not shadow-only: %+v", m)
	}
}
