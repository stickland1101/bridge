package credbroker

import (
	"path/filepath"
	"testing"
	"time"
)

// TestMergeGrantBetaSourceCleanup pins the merge-grant cleanup contract: an
// explicit merge grant bound to beta authorizes beta integration and cleanup
// (deletion) of merged fix/feat source branches even when the grant carries no
// ordinary ref_allow patterns. It never authorizes main/master, a non-beta
// integration ref, a foreign repo, or ordinary pushes to source branches, and
// ref_deny still wins.
func TestMergeGrantBetaSourceCleanup(t *testing.T) {
	now := time.Now()
	mergeOnly := mergeRefPolicyCapability("owner/demo.git", nil, MergeRefBeta, false, nil)

	if d := mergeOnly.Authorize(now, "git/test", "owner/demo.git", OpPush, MergeRefBeta); d != nil {
		t.Fatalf("merge-only beta push = %+v, want allow", d)
	}
	if d := mergeOnly.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/fix/topic"); d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("merge-only ordinary source push = %+v, want %s", d, CodeScopeExceeded)
	}
	for _, ref := range []string{"refs/heads/fix/topic", "refs/heads/feat/topic"} {
		if d := mergeOnly.checkDeleteGrant("git/test", ref); d != nil {
			t.Fatalf("merge-only static cleanup gate for %s = %+v, want allow", ref, d)
		}
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/master", "refs/heads/beta", "refs/heads/release/x", "refs/heads/crawl/full-20261126"} {
		if d := mergeOnly.checkDeleteGrant("git/test", ref); d == nil {
			t.Fatalf("merge-only static cleanup gate for %s = nil, want denial", ref)
		}
	}
	if d := mergeOnly.checkDeleteGrant("git/other", "refs/heads/fix/topic"); d == nil {
		t.Fatalf("cleanup on missing entry = nil, want denial")
	}

	// Legacy allow_integration form (exact beta in ref_allow, no source
	// patterns) carries the same cleanup authority.
	legacy := mergeRefPolicyCapability("owner/demo.git", []string{MergeRefBeta}, "", true, nil)
	if d := legacy.Authorize(now, "git/test", "owner/demo.git", OpPush, MergeRefBeta); d != nil {
		t.Fatalf("legacy beta push = %+v, want allow", d)
	}
	if d := legacy.checkDeleteGrant("git/test", "refs/heads/fix/topic"); d != nil {
		t.Fatalf("legacy merge static cleanup gate = %+v, want allow", d)
	}
	if d := legacy.checkDeleteGrant("git/test", "refs/heads/main"); d == nil {
		t.Fatalf("legacy merge cleanup main = nil, want denial")
	}

	// A different integration target and a foreign repo never gain cleanup.
	okx := mergeRefPolicyCapability("owner/demo.git", nil, MergeRefOKXCrawlFull, false, nil)
	if d := okx.checkDeleteGrant("git/test", "refs/heads/fix/topic"); d == nil {
		t.Fatalf("non-beta merge cleanup = nil, want denial")
	}
	foreign := mergeRefPolicyCapability("other/demo.git", nil, MergeRefBeta, false, nil)
	if d := foreign.Authorize(now, "git/test", "other/demo.git", OpPush, MergeRefBeta); d != nil {
		t.Fatalf("foreign repo beta push = %+v, want allow for its own repo", d)
	}
	if d := foreign.Authorize(now, "git/test", "owner/demo.git", OpPush, MergeRefBeta); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("foreign repo beta push on owner/demo.git = %+v, want %s", d, CodeRepoNotAllowed)
	}

	// ref_deny on a source branch still denies cleanup.
	denied := mergeRefPolicyCapability("owner/demo.git", nil, MergeRefBeta, false, []string{"refs/heads/fix/secret"})
	if d := denied.checkDeleteGrant("git/test", "refs/heads/fix/secret"); d == nil {
		t.Fatalf("ref_deny cleanup = nil, want denial")
	}
}

// TestMergeOnlyGrantRelaySourceCleanup is the wire-level FAIL_TO_PASS check:
// a merge-only token (no ref_allow at all) can push beta and delete a merged
// fix/feat source branch, but cannot delete main or an unmerged source.
func TestMergeOnlyGrantRelaySourceCleanup(t *testing.T) {
	e := newE2E(t, []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush}, MergeRef: MergeRefBeta,
	}})

	up := filepath.Join(t.TempDir(), "upstream-work")
	e.mustRun("", "clone", "-q", e.bare, up)
	e.mustRun(up, "checkout", "-q", "-b", "fix/topic")
	e.commit(up, "TOPIC.md", "topic\n", "topic change")
	e.mustRun(up, "push", "-q", "origin", "HEAD:refs/heads/fix/topic")

	// Merge fix/topic into beta (beta starts at main).
	e.mustRun(up, "checkout", "-q", "-b", "beta", "origin/main")
	e.mustRun(up, "merge", "-q", "--no-ff", "--no-edit", "fix/topic")
	e.mustRun(up, "push", "-q", "origin", "HEAD:refs/heads/beta")
	betaTip := e.bareRev("refs/heads/beta")

	// Seed an unmerged source branch directly on the bare repo.
	unmerged := filepath.Join(t.TempDir(), "unmerged-work")
	e.mustRun("", "clone", "-q", e.bare, unmerged)
	e.mustRun(unmerged, "checkout", "-q", "-b", "fix/unmerged")
	e.commit(unmerged, "UNMERGED.md", "not merged\n", "unmerged change")
	e.mustRun(unmerged, "push", "-q", "origin", "HEAD:refs/heads/fix/unmerged")

	work := e.clone("work")
	// Merged source delete: allowed under merge-only grant after ancestry proof.
	if out, err := e.run(work, append(authArgs(e.token), "push", "origin", ":refs/heads/fix/topic")...); err != nil {
		t.Fatalf("merge-only merged-source delete failed: %v\n%s", err, out)
	}
	if e.bareRev("refs/heads/fix/topic") != "" {
		t.Fatalf("merged source branch was not deleted upstream")
	}
	// Unmerged source delete: still denied, upstream unchanged.
	if out, err := e.run(work, append(authArgs(e.token), "push", "origin", ":refs/heads/fix/unmerged")...); err == nil {
		t.Fatalf("unmerged source delete unexpectedly succeeded:\n%s", out)
	}
	if e.bareRev("refs/heads/fix/unmerged") == "" {
		t.Fatalf("unmerged source branch disappeared after denied delete")
	}
	// main delete: protected ref remains denied.
	if out, err := e.run(work, append(authArgs(e.token), "push", "origin", ":refs/heads/main")...); err == nil {
		t.Fatalf("main delete unexpectedly succeeded:\n%s", out)
	}
	if e.bareRev("refs/heads/main") == "" {
		t.Fatalf("main disappeared after denied delete")
	}
	// Beta fast-forward push is still allowed and advances beta.
	e.commit(up, "BETA.md", "beta advance\n", "beta advance")
	if out, err := e.run(up, append(authArgs(e.token), "push", "origin", "HEAD:refs/heads/beta")...); err != nil {
		t.Fatalf("merge-only beta push failed: %v\n%s", err, out)
	}
	if got := e.bareRev("refs/heads/beta"); got == betaTip || got == "" {
		t.Fatalf("beta did not advance: got %s (was %s)", got, betaTip)
	}
}
