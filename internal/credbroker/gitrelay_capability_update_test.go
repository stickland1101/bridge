package credbroker

import (
	"strings"
	"testing"
	"time"
)

// Regression matrix for the capability-update lane
// (BROKER-CAPABILITY-UPDATE-2118): an authorized lane ref may be CREATED and
// then advanced by FAST-FORWARD updates for the life of the capability —
// the 5263 colab-integration2 lane could create fix/colab-integration2-20261215
// but every fast-forward update of the same branch was refused as
// non-fast-forward. Force/non-fast-forward, protected refs and unauthorized
// deletion must stay refused.
//
// Root cause of the 5263 symptom (see
// docs/cred-broker-capability-update-20261215.md): the deployed broker
// (37f345c) checked ancestry in a depth-1 grafted mirror. For a merge commit
// whose current tip is reached through the SECOND parent while the first
// parent object is absent from that mirror, `git merge-base --is-ancestor`
// exits 1 ("Could not read <first parent>") even though the update
// fast-forwards. Creates skip the walk entirely, hence the create-only
// symptom. The full-mirror ancestry re-verification that fixes this is
// already in beta (3d777c6, undeployed); it is not redone here. This file
// locks the second-parent merge-update topology at the fix/* level, pins
// the create/update/delete policy matrix at the checkPushCommand level, and
// covers the delete-grant policy below.

const (
	oidCreateOld = "0000000000000000000000000000000000000000"
	oidTipA      = "1111111111111111111111111111111111111111"
	oidTipB      = "2222222222222222222222222222222222222222"
)

func mustIssueCap(t *testing.T, grants []Grant) (*Store, *Capability) {
	t.Helper()
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	_, cap, err := store.Issue(IssueInput{
		Trace: "tr-matrix", Lane: "lane-matrix", Session: "sess-matrix", Backend: "codex",
		Lease: "lease-matrix", Repo: "owner/demo.git",
		TTL: 30 * time.Minute, Grants: grants,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, cap
}

// TestCheckPushCommandCreateUpdateMatrix pins the policy-level matrix:
// create (old == zero) and update (old == tip) are both authorized for an
// admitted lane ref; main/beta direct pushes are protected-ref. Deletion is
// admitted at this static gate for fix/feat source refs without requiring a
// Delete grant (merge ancestry is checked next in checkAncestry), and
// protected/other refs are delete-denied (or protected-ref when Authorize sees
// them first).
// Non-fast-forward/force is an ancestry decision, not a policy one, and is
// covered end-to-end by TestE2EDenyMatrix and TestE2EThinPackPushAncestry.
func TestCheckPushCommandCreateUpdateMatrix(t *testing.T) {
	rt := &gitRoute{entryName: "git/test", repo: "owner/demo.git"}

	store, cap := mustIssueCap(t, []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/crawl/*"},
	}})
	relay := NewGitRelay(store, nil, nil)

	cases := []struct {
		name string
		cmd  pushCommand
		want DenialCode // "" means allowed
	}{
		{"create fix", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/fix/x"}, ""},
		{"ff update fix", pushCommand{Old: oidTipA, New: oidTipB, Ref: "refs/heads/fix/x"}, ""},
		{"create feat", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/feat/y"}, ""},
		{"investigate denied", pushCommand{Old: oidTipA, New: oidTipB, Ref: "refs/heads/investigate/z"}, CodeScopeExceeded},
		{"crawl integration requires merge", pushCommand{Old: oidTipA, New: oidTipB, Ref: MergeRefOKXCrawlFull}, CodeProtectedRef},
		{"create crawl", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/crawl/w"}, ""},
		{"direct main", pushCommand{Old: oidTipA, New: oidTipB, Ref: "refs/heads/main"}, CodeProtectedRef},
		{"direct beta no grant", pushCommand{Old: oidTipA, New: oidTipB, Ref: "refs/heads/beta"}, CodeProtectedRef},
		{"create main", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/main"}, CodeProtectedRef},
		{"outside allow", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/release/v1"}, CodeScopeExceeded},
		{"delete fix candidate without grant", pushCommand{Old: oidTipA, New: oidCreateOld, Ref: "refs/heads/fix/x"}, ""},
		{"delete feat candidate with delete false", pushCommand{Old: oidTipA, New: oidCreateOld, Ref: "refs/heads/feat/y"}, ""},
		{"delete investigate denied", pushCommand{Old: oidTipA, New: oidCreateOld, Ref: "refs/heads/investigate/z"}, CodeScopeExceeded},
		{"delete main no grant", pushCommand{Old: oidTipA, New: oidCreateOld, Ref: "refs/heads/main"}, CodeProtectedRef},
		{"delete crawl non-source", pushCommand{Old: oidTipA, New: oidCreateOld, Ref: "refs/heads/crawl/w"}, CodeDeleteDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := relay.checkPushCommand(cap, rt, tc.cmd)
			if tc.want == "" && d != nil {
				t.Fatalf("want allowed, got %+v", d)
			}
			if tc.want != "" && (d == nil || d.Code != tc.want) {
				t.Fatalf("want %s, got %+v", tc.want, d)
			}
		})
	}

	_, capDel := mustIssueCap(t, []Grant{{Entry: "git/test", Ops: []string{OpPush},
		RefAllow: []string{"refs/heads/fix/*", "refs/heads/crawl/*"}, Delete: true}})
	for ref, want := range map[string]DenialCode{
		"refs/heads/fix/x": "", "refs/heads/feat/y": CodeScopeExceeded,
		"refs/heads/crawl/w": CodeDeleteDenied, "refs/heads/main": CodeProtectedRef,
		"refs/heads/backup/keep": CodeScopeExceeded, "refs/heads/live/keep": CodeScopeExceeded,
	} {
		d := relay.checkPushCommand(capDel, rt, pushCommand{Old: oidTipA, New: oidCreateOld, Ref: ref})
		if (want == "" && d != nil) || (want != "" && (d == nil || d.Code != want)) {
			t.Fatalf("delete %s: got %v, want %s", ref, d, want)
		}
	}
}

// TestE2EMergeSecondParentFFUpdateToFixBranch is the 5263 topology: the
// existing lane branch tip is reached through the SECOND parent of the
// merge commit being pushed as a fast-forward update, and the first-parent
// commit is not part of the depth-1 mirror the ancestry check starts from.
// The deployed broker refused this as non-fast-forward; the beta
// full-mirror re-verification accepts it. Plain first-parent merges and
// linear updates are covered by TestE2EMergeCommitPushToBeta,
// TestE2ECloneFetchPushPartial and TestE2EThinPackPushAncestry.
func TestE2EMergeSecondParentFFUpdateToFixBranch(t *testing.T) {
	e := newE2E(t, []Grant{{
		Entry:    "git/test",
		Ops:      []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"},
	}})

	// Lane branch A created through the relay (create path).
	work := e.clone("work")
	e.mustRun(work, "checkout", "-q", "-b", "fix/target")
	e.commit(work, "TARGET.md", "target\n", "target commit")
	tipA := strings.TrimSpace(mustStdout(t, work, e, "rev-parse", "HEAD"))
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/target")...); err != nil {
		t.Fatalf("create fix/target: %v\n%s", err, out)
	}

	// Second branch K created through the relay.
	other := e.clone("other")
	e.mustRun(other, "checkout", "-q", "-b", "fix/other")
	e.commit(other, "OTHER.md", "other\n", "other commit")
	if out, err := e.run(other, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/other")...); err != nil {
		t.Fatalf("create fix/other: %v\n%s", err, out)
	}

	// Merge A INTO K (parents [K, A]) and fast-forward-update fix/target to
	// the merge commit: the current tip A is the second parent.
	e.fetch(other)
	e.mustRun(other, "merge", "-q", "--no-edit", "origin/fix/target")
	mergeHead := strings.TrimSpace(mustStdout(t, other, e, "rev-parse", "HEAD"))
	parents := strings.Fields(strings.TrimSpace(mustStdout(t, other, e, "rev-list", "--parents", "-n", "1", "HEAD")))
	if len(parents) != 3 || parents[2] != tipA {
		t.Fatalf("fixture topology wrong: parents=%v want second parent %s", parents, tipA)
	}
	if out, err := e.run(other, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/target")...); err != nil {
		if ev := e.lastDeny(); ev != nil {
			t.Logf("deny code=%s scope=%s detail=%s", ev.Code, ev.Scope, ev.Detail)
		}
		t.Fatalf("merge FF update (tip as second parent) to existing fix/target refused: %v\n%s", err, out)
	}
	if got := e.bareRev("refs/heads/fix/target"); got != mergeHead {
		t.Fatalf("upstream fix/target=%s want merge head %s", got, mergeHead)
	}
}

// TestE2EDeletePolicy covers the relay delete policy end to end: an unmerged
// lane ref is delete-denied and survives even with a Delete grant; once
// merged into beta the source branch deletes with a normal delete-less lane
// capability; protected refs stay refused.
func TestE2EDeletePolicy(t *testing.T) {
	t.Run("unmerged source is delete-denied; merged deletes with ordinary capability", func(t *testing.T) {
		e := newE2E(t, defaultE2EGrants())
		if e.cap.Grants[0].Delete {
			t.Fatal("default lane capability must not carry Delete")
		}
		work := e.clone("work")
		e.mustRun(work, "checkout", "-q", "-b", "fix/del-me")
		e.commit(work, "DEL.md", "del\n", "del")
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/del-me")...); err != nil {
			t.Fatalf("create: %v\n%s", err, out)
		}
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "refs/heads/fix/del-me")...); err == nil {
			t.Fatalf("delete unmerged source must fail:\n%s", out)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeDeleteDenied) || ev.Scope != "refs/heads/fix/del-me" {
			t.Fatalf("want delete-denied on fix/del-me, got %+v", ev)
		}
		if e.bareRev("refs/heads/fix/del-me") == "" {
			t.Fatal("unmerged ref deleted despite denial")
		}
		// Merge the source into beta on the trusted side; the same
		// delete-less lane capability can now remove the merged source.
		e.mustRun(work, "checkout", "-q", "-b", "beta", "origin/main")
		e.mustRun(work, "merge", "-q", "--no-ff", "-m", "merge fix/del-me into beta", "fix/del-me")
		e.mustRun(work, "push", "-q", e.bare, "HEAD:refs/heads/beta")
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "refs/heads/fix/del-me")...); err != nil {
			t.Fatalf("delete merged fix ref with ordinary capability: %v\n%s", err, out)
		}
		if got := e.bareRev("refs/heads/fix/del-me"); got != "" {
			t.Fatalf("upstream ref still at %s after merged delete", got)
		}
	})

	t.Run("merged source deletes with normal capability; unmerged does not even with Delete grant", func(t *testing.T) {
		grants := defaultE2EGrants()
		grants[0].Delete = true
		e := newE2E(t, grants)
		work := e.clone("work")
		e.mustRun(work, "checkout", "-q", "-b", "fix/del-me")
		e.commit(work, "DEL.md", "del\n", "del")
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/del-me")...); err != nil {
			t.Fatalf("create: %v\n%s", err, out)
		}
		// Protected targets stay refused even with a Delete grant.
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "refs/heads/main")...); err == nil {
			t.Fatalf("delete main must fail:\n%s", out)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) {
			t.Fatalf("want protected-ref for delete main, got %+v", ev)
		}
		// Unmerged source stays refused even with a Delete grant.
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "refs/heads/fix/del-me")...); err == nil {
			t.Fatalf("unmerged source delete must fail:\n%s", out)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeDeleteDenied) || ev.Scope != "refs/heads/fix/del-me" {
			t.Fatalf("want delete-denied for unmerged source, got %+v", ev)
		}
		if e.bareRev("refs/heads/fix/del-me") == "" {
			t.Fatal("unmerged ref deleted despite denial")
		}
		// Merge the source into beta directly in the bare repository, then
		// the source delete is allowed (no Delete grant needed in production;
		// this capability happens to carry one).
		e.mustRun(work, "checkout", "-q", "-b", "beta", "origin/main")
		e.mustRun(work, "merge", "-q", "--no-ff", "-m", "merge fix/del-me into beta", "fix/del-me")
		e.mustRun(work, "push", "-q", e.bare, "HEAD:refs/heads/beta")
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "refs/heads/fix/del-me")...); err != nil {
			t.Fatalf("delete merged fix ref: %v\n%s", err, out)
		}
		if got := e.bareRev("refs/heads/fix/del-me"); got != "" {
			t.Fatalf("upstream ref still at %s after merged delete", got)
		}
	})
}
