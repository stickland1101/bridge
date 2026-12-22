package branchcleanup

import (
	"path"
	"strings"
	"testing"
)

// TestNameClassesIsClosedSet pins the exact members and order of the naming
// closed set. Adding/removing a class must be a deliberate edit here, and the
// SLA policy must cover exactly the same set (see sla_test.go).
func TestNameClassesIsClosedSet(t *testing.T) {
	want := []NameClass{
		NameClassIntegration,
		NameClassProtected,
		NameClassCheckpoint,
		NameClassFix,
		NameClassFeat,
		NameClassInvestigate,
		NameClassCrawl,
		NameClassUnknown,
	}
	got := NameClasses()
	if len(got) != len(want) {
		t.Fatalf("NameClasses()=%v want %v", got, want)
	}
	seen := map[NameClass]bool{}
	for i, c := range got {
		if c != want[i] {
			t.Fatalf("NameClasses()[%d]=%q want %q", i, c, want[i])
		}
		if !IsNameClass(c) {
			t.Fatalf("IsNameClass(%q)=false for a declared member", c)
		}
		if seen[c] {
			t.Fatalf("duplicate class %q", c)
		}
		seen[c] = true
	}
	if IsNameClass("") || IsNameClass("bogus") {
		t.Fatal("IsNameClass must reject names outside the closed set")
	}
}

func TestClassifyBranchNameTable(t *testing.T) {
	cases := []struct {
		in          string
		class       NameClass
		protected   bool
		integration bool
	}{
		{"main", NameClassIntegration, true, true},
		{"master", NameClassIntegration, true, true},
		{"beta", NameClassIntegration, true, true},
		{"refs/heads/beta", NameClassIntegration, true, true},
		{"backup", NameClassProtected, true, false},
		{"backup/20261216", NameClassProtected, true, false},
		{"backup-old", NameClassProtected, true, false},
		{"live", NameClassProtected, true, false},
		{"live/prod", NameClassProtected, true, false},
		{"live-prod", NameClassProtected, true, false},
		{"wip/lane-1", NameClassCheckpoint, false, false},
		{"wip/lane/sub", NameClassCheckpoint, false, false},
		{"fix/topic-20261222", NameClassFix, false, false},
		{"fix/merge-bridge-batch-20261222-1418", NameClassFix, false, false},
		{"fix/canary-6e16c99-verify-20261221", NameClassFix, false, false},
		{"feat/deploy-version-handshake-20261217", NameClassFeat, false, false},
		{"investigate/bridge-image-ready-49b66bb-20261215", NameClassInvestigate, false, false},
		{"crawl/full-20261126", NameClassCrawl, false, false},
		{"release/v1", NameClassUnknown, false, false},
		{"hotfix/urgent", NameClassUnknown, false, false},
		{"fix", NameClassUnknown, false, false}, // namespace needs the slash
		{"canary/x", NameClassUnknown, false, false},
	}
	for _, tc := range cases {
		got, err := ClassifyBranchName(tc.in)
		if err != nil {
			t.Fatalf("ClassifyBranchName(%q): %v", tc.in, err)
		}
		if got.Class != tc.class || got.Protected != tc.protected || got.Integration != tc.integration {
			t.Fatalf("ClassifyBranchName(%q)=%+v want class=%s protected=%v integration=%v",
				tc.in, got, tc.class, tc.protected, tc.integration)
		}
		if !strings.HasPrefix(got.Ref, "refs/heads/") || got.Branch == "" {
			t.Fatalf("ClassifyBranchName(%q) ref/branch not normalized: %+v", tc.in, got)
		}
		if !IsNameClass(got.Class) {
			t.Fatalf("ClassifyBranchName(%q) returned class outside closed set: %q", tc.in, got.Class)
		}
	}
}

func TestClassifyBranchNameRejectsInvalid(t *testing.T) {
	for _, in := range []string{
		"", "HEAD", "@", "-bad", "a..b", "a b", "refs/tags/v1", "fix/",
		"fix//x", "fix/x.lock", "fix/x@{1}", "fix/x~1",
	} {
		if got, err := ClassifyBranchName(in); err == nil {
			t.Fatalf("ClassifyBranchName(%q) must fail closed, got %+v", in, got)
		}
	}
}

// TestClassifyBranchNameAlwaysReturnsDeclaredClass is the totality check: the
// classifier is a function into the closed set, with unknown as a declared
// member instead of an empty/implicit result.
func TestClassifyBranchNameAlwaysReturnsDeclaredClass(t *testing.T) {
	names := []string{
		"main", "beta", "backup/x", "live/y", "wip/a", "fix/a", "feat/a",
		"investigate/a", "crawl/a", "release/a", "a", "a/b/c", "fix/a/b/c",
	}
	for _, n := range names {
		got, err := ClassifyBranchName(n)
		if err != nil {
			t.Fatalf("ClassifyBranchName(%q): %v", n, err)
		}
		if !IsNameClass(got.Class) {
			t.Fatalf("ClassifyBranchName(%q) class %q not declared", n, got.Class)
		}
	}
}

// TestProtectedClassMatchesCleanupKeepPatterns keeps naming protection and
// cleanup protection on one truth: every name the cleanup refuses to delete is
// either integration or protected in the naming closed set.
func TestProtectedClassMatchesCleanupKeepPatterns(t *testing.T) {
	for _, name := range []string{
		"main", "master", "beta", "backup", "backup/20261216", "backup-old",
		"old-backup", "old-backup-2", "old-backup.1", "old_backup", "old_backup-2",
		"live", "live/prod", "live-prod", "live_x",
	} {
		if !protectedBranch(name, "refs/heads/"+name, nil) {
			t.Fatalf("fixture %q is not protected by cleanup keep patterns", name)
		}
		got, err := ClassifyBranchName(name)
		if err != nil {
			t.Fatalf("ClassifyBranchName(%q): %v", name, err)
		}
		if !got.Protected {
			t.Fatalf("cleanup-protected %q classified as %q with protected=false", name, got.Class)
		}
	}
	// The converse must not silently protect lane branches.
	for _, name := range []string{"fix/a", "feat/a", "wip/a", "investigate/a", "crawl/a"} {
		got, err := ClassifyBranchName(name)
		if err != nil {
			t.Fatalf("ClassifyBranchName(%q): %v", name, err)
		}
		if got.Protected {
			t.Fatalf("lane branch %q must not be protected, got %+v", name, got)
		}
		if protectedBranch(name, "refs/heads/"+name, nil) {
			t.Fatalf("lane branch %q unexpectedly matches cleanup keep patterns", name)
		}
	}
}

func TestClassifyBranchNameRefMatchesPathMatchSemantics(t *testing.T) {
	// Sort order and slash handling must not change the keep-pattern decision.
	for _, name := range []string{"backup/a/b", "live/a/b", "fix/a/b"} {
		got, err := ClassifyBranchName(name)
		if err != nil {
			t.Fatal(err)
		}
		wantProtected := protectedBranch(name, got.Ref, nil)
		if got.Protected != wantProtected {
			t.Fatalf("%q protected=%v want %v (path.Match semantics)", name, got.Protected, wantProtected)
		}
		if ok, _ := path.Match("backup/*", name); ok && !got.Protected {
			t.Fatalf("%q matches backup/* but is not protected: %+v", name, got)
		}
	}
}
