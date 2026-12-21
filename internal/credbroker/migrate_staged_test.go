package credbroker

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeStagedPAT is a synthetic value: never a real token, and shaped so the
// audit sanitiser would catch it if it ever leaked.
const fakeStagedPAT = "ghp_FAKEstagedPAT0123456789abcdefghij"

// stagedTree builds the mock control-plane layout: a 0600 staged file, a HOME
// copy, and a decoy copy holding a different token.
type stagedTree struct {
	root   string
	staged string
	home   string
	decoy  string
}

func newStagedTree(t *testing.T) *stagedTree {
	t.Helper()
	root := t.TempDir()
	tr := &stagedTree{
		root:   root,
		staged: filepath.Join(root, "gitcred-stage", ".git-credentials"),
		home:   filepath.Join(root, "home", ".git-credentials"),
		decoy:  filepath.Join(root, "other", ".git-credentials"),
	}
	line := "https://x-access-token:" + fakeStagedPAT + "@github.com\n"
	for path, body := range map[string]string{
		tr.staged: line,
		tr.home:   line,
		tr.decoy:  "https://x-access-token:ghp_FAKEdecoyPAT0123456789abcdefgh@github.com\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return tr
}

func migrateOpts(tr *stagedTree, name string, deleteRoots ...string) MigrateOptions {
	return MigrateOptions{
		StagedPath:  tr.staged,
		EntryName:   name,
		Actor:       "admin",
		SearchRoots: []string{tr.root},
		DeleteRoots: deleteRoots,
	}
}

func TestMigrateStagedPATHappyPath(t *testing.T) {
	f := newKeyFixture(t)
	tr := newStagedTree(t)

	rep, err := MigrateStagedGitCredential(f.ks, migrateOpts(tr, "git/github", tr.root))
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if !rep.Usable || rep.Version != 1 || rep.Entry != "git/github" {
		t.Fatalf("report = %+v", rep)
	}
	if rep.Username != "x-access-token" || rep.Upstream != "https://github.com" {
		t.Fatalf("metadata = %q %q", rep.Username, rep.Upstream)
	}
	// The entry is usable and holds exactly the staged value.
	got, err := f.ks.ResolveEntrySecret("git/github")
	if err != nil || got != fakeStagedPAT {
		t.Fatalf("resolve = %q, %v", got, err)
	}
	// Both copies of the value are gone; the decoy survives.
	if _, err := os.Lstat(tr.staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged file still present: %v", err)
	}
	if _, err := os.Lstat(tr.home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home copy still present: %v", err)
	}
	if _, err := os.Lstat(tr.decoy); err != nil {
		t.Fatalf("decoy was deleted: %v", err)
	}
	if len(rep.Deleted) != 2 {
		t.Fatalf("deleted = %v, want the staged file and the home copy", rep.Deleted)
	}
	// The report lists the decoy as a non-matching copy.
	var sawDecoy bool
	for _, c := range rep.Copies {
		if c.Path == tr.decoy {
			sawDecoy = true
			if c.MatchesEntry {
				t.Fatal("decoy copy was reported as matching the entry")
			}
		}
	}
	if !sawDecoy {
		t.Fatalf("decoy not listed: %+v", rep.Copies)
	}
	// No plaintext anywhere: keystore, audit, or the report itself.
	f.assertNoPlaintext(fakeStagedPAT)
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(fakeStagedPAT)) {
		t.Fatal("report contains the credential")
	}
	// The migration itself is audited.
	if !bytes.Contains(f.rawAudit(), []byte("key.migrate")) {
		t.Fatal("migration was not audited")
	}
}

func TestMigrateStagedReportOnlyWhenNoDeleteRoots(t *testing.T) {
	f := newKeyFixture(t)
	tr := newStagedTree(t)
	rep, err := MigrateStagedGitCredential(f.ks, migrateOpts(tr, "git/github"))
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(rep.Deleted) != 0 {
		t.Fatalf("deleted without a delete root: %v", rep.Deleted)
	}
	if len(rep.Warnings) == 0 {
		t.Fatal("no warning about report-only mode")
	}
	if _, err := os.Lstat(tr.staged); err != nil {
		t.Fatalf("staged file was removed in report-only mode: %v", err)
	}
	if _, err := f.ks.ResolveEntrySecret("git/github"); err != nil {
		t.Fatalf("entry not usable: %v", err)
	}
	// Exactly one copy (the staged file) is flagged removable=false with a
	// reason, so the operator knows to delete it by hand.
	for _, c := range rep.Copies {
		if c.Path == tr.staged && (c.Removable || c.Reason == "") {
			t.Fatalf("staged copy not explained: %+v", c)
		}
	}
}

func TestMigrateStagedDeleteRootsAreABoundary(t *testing.T) {
	f := newKeyFixture(t)
	tr := newStagedTree(t)
	// Only the staging dir may be deleted; the HOME copy must survive.
	rep, err := MigrateStagedGitCredential(f.ks, migrateOpts(tr, "git/github", filepath.Join(tr.root, "gitcred-stage")))
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := os.Lstat(tr.staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staged file was not deleted inside the allowed root")
	}
	if _, err := os.Lstat(tr.home); err != nil {
		t.Fatalf("home copy outside the delete root was deleted: %v", err)
	}
	for _, p := range rep.Deleted {
		if p == tr.home {
			t.Fatal("deleted list contains a path outside the roots")
		}
	}
	// A sibling directory whose name merely shares a prefix must not be
	// treated as inside the root.
	if underRoots(filepath.Join(tr.root, "gitcred-stage-evil", "x"), []string{tr.staged}) {
		t.Fatal("prefix-sibling path treated as inside the root")
	}
}

func TestMigrateStagedNegatives(t *testing.T) {
	t.Run("missing staged file", func(t *testing.T) {
		f := newKeyFixture(t)
		_, err := MigrateStagedGitCredential(f.ks, MigrateOptions{StagedPath: filepath.Join(t.TempDir(), "nope"), EntryName: "git/x"})
		if err == nil {
			t.Fatal("missing staged file accepted")
		}
	})
	t.Run("staged file group readable", func(t *testing.T) {
		f := newKeyFixture(t)
		dir := t.TempDir()
		path := filepath.Join(dir, ".git-credentials")
		if err := os.WriteFile(path, []byte("https://u:"+fakeStagedPAT+"@github.com\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := MigrateStagedGitCredential(f.ks, MigrateOptions{StagedPath: path, EntryName: "git/x"})
		if err == nil || !strings.Contains(err.Error(), "group/other") {
			t.Fatalf("0644 staged file err = %v", err)
		}
	})
	t.Run("staged symlink", func(t *testing.T) {
		f := newKeyFixture(t)
		dir := t.TempDir()
		real := filepath.Join(dir, "real")
		if err := os.WriteFile(real, []byte("https://u:"+fakeStagedPAT+"@github.com\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, ".git-credentials")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if _, err := MigrateStagedGitCredential(f.ks, MigrateOptions{StagedPath: link, EntryName: "git/x"}); err == nil {
			t.Fatal("symlinked staged file accepted")
		}
	})
	t.Run("two different credentials", func(t *testing.T) {
		f := newKeyFixture(t)
		dir := t.TempDir()
		path := filepath.Join(dir, ".git-credentials")
		body := "https://u:" + fakeStagedPAT + "@github.com\nhttps://u:ghp_other_0123456789abcdefghij@github.com\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := MigrateStagedGitCredential(f.ks, MigrateOptions{StagedPath: path, EntryName: "git/x"}); err == nil {
			t.Fatal("mixed credential file accepted")
		}
		if len(f.ks.List()) != 0 {
			t.Fatal("a failed migration left an entry behind")
		}
	})
	t.Run("duplicate entry without replace", func(t *testing.T) {
		f := newKeyFixture(t)
		tr := newStagedTree(t)
		if _, err := MigrateStagedGitCredential(f.ks, migrateOpts(tr, "git/github")); err != nil {
			t.Fatal(err)
		}
		if _, err := MigrateStagedGitCredential(f.ks, migrateOpts(tr, "git/github")); !errors.Is(err, ErrKeyExists) {
			t.Fatalf("duplicate migrate err = %v, want ErrKeyExists", err)
		}
		opt := migrateOpts(tr, "git/github")
		opt.Replace = true
		rep, err := MigrateStagedGitCredential(f.ks, opt)
		if err != nil {
			t.Fatalf("replace migrate: %v", err)
		}
		if rep.Version != 2 {
			t.Fatalf("replace version = %d", rep.Version)
		}
	})
	t.Run("parse rejects a non-http line", func(t *testing.T) {
		if _, err := ParseGitCredentials([]byte("ssh://git@github.com/x\n")); err == nil {
			t.Fatal("ssh line accepted")
		}
		if _, err := ParseGitCredentials([]byte("# comment\n\nhttps://u:tok@github.com\n")); err != nil {
			t.Fatalf("comment handling: %v", err)
		}
	})
}

func TestMigrateStagedUpstreamOverrideAndPolicy(t *testing.T) {
	f := newKeyFixture(t)
	tr := newStagedTree(t)
	opt := migrateOpts(tr, "git/github")
	opt.Upstream = "https://github.example.com"
	opt.Policy = KeyPolicy{Ops: []string{OpFetch}, Repos: []string{"acme/demo"}, Refs: []string{"refs/heads/fix/*"}}
	rep, err := MigrateStagedGitCredential(f.ks, opt)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if rep.Upstream != "https://github.example.com" {
		t.Fatalf("upstream = %q", rep.Upstream)
	}
	e, err := f.ks.Get("git/github")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Policy.Ops) != 1 || e.Policy.Ops[0] != OpFetch {
		t.Fatalf("policy ops = %v", e.Policy.Ops)
	}
	// The narrowed policy really is the ceiling.
	if err := f.ks.CheckGrant("git/github", KindGit, "acme/demo", Grant{Entry: "git/github", Ops: []string{OpPush}}); err == nil {
		t.Fatal("push allowed by a fetch-only migration policy")
	}
}
