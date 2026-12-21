package credbroker

import (
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

// Regression coverage for the feat/* ref_allow sub-item (lane 5379 / 5414).
//
// The code default synchronized in both DefaultGrants and normalizePolicy
// already includes refs/heads/feat/*; the production issuance path does not
// call those defaults, so an explicit entry policy / lease / dispatch
// declaration is still the ceiling. These tests pin the feat/* create and
// fast-forward update path, the entry ceiling, and the deny matrix.

func TestFeatDefaultRefAllowAndEntryCeiling(t *testing.T) {
	grants := DefaultGrants("git/test")
	if len(grants) != 1 {
		t.Fatalf("DefaultGrants returned %d grants, want 1", len(grants))
	}
	g := grants[0]
	want := []string{"refs/heads/fix/*", "refs/heads/feat/*"}
	if !reflect.DeepEqual(g.RefAllow, want) {
		t.Fatalf("DefaultGrants RefAllow = %v, want %v", g.RefAllow, want)
	}
	if g.Force || g.Delete {
		t.Fatalf("default feat grant must never allow force/delete: %+v", g)
	}

	pol, err := normalizePolicy(KindGit, "git/test", KeyPolicy{})
	if err != nil {
		t.Fatalf("normalizePolicy default: %v", err)
	}
	if !reflect.DeepEqual(pol.Refs, want) {
		t.Fatalf("entry policy default Refs = %v, want %v", pol.Refs, want)
	}

	spec := leaseTestSpec()
	spec.Grants[0].RefAllow = []string{"refs/heads/feat/*"}
	entries := map[string]Entry{"git/test": {Name: "git/test", Kind: KindGit}}
	if err := spec.Validate(entries); err != nil {
		t.Fatalf("lease declaration with feat/* must validate: %v", err)
	}

	f := newKeyFixture(t)
	f.put(KeyInput{Name: "git/github", Kind: KindGit, Secret: "ghs_feat_fake_0123456789abcdef"})
	featGrant := Grant{Entry: "git/github", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/feat/*"}}
	if err := f.ks.CheckGrant("git/github", KindGit, "stickland1101/bridge.git", featGrant); err != nil {
		t.Fatalf("feat grant against default entry policy must pass: %v", err)
	}

	f.put(KeyInput{Name: "git/github-legacy", Kind: KindGit, Secret: "ghs_legacy_feat_fake_0123456789",
		Policy: KeyPolicy{Ops: []string{OpFetch, OpPush},
			Refs: []string{"refs/heads/fix/*", "refs/heads/investigate/*"}}})
	legacyGrant := featGrant
	legacyGrant.Entry = "git/github-legacy"
	if err := f.ks.CheckGrant("git/github-legacy", KindGit, "stickland1101/bridge.git", legacyGrant); err == nil ||
		!strings.Contains(err.Error(), string(CodeScopeExceeded)) {
		t.Fatalf("feat grant against entry policy without feat/* must be scope-exceeded, got %v", err)
	}

	f.put(KeyInput{Name: "git/github-with-feat", Kind: KindGit, Secret: "ghs_with_feat_fake_0123456789",
		Policy: KeyPolicy{Ops: []string{OpFetch, OpPush},
			Refs: []string{"refs/heads/fix/*", "refs/heads/feat/*"}}})
	withFeatGrant := featGrant
	withFeatGrant.Entry = "git/github-with-feat"
	if err := f.ks.CheckGrant("git/github-with-feat", KindGit, "stickland1101/bridge.git", withFeatGrant); err != nil {
		t.Fatalf("feat grant against entry policy with feat/* must pass: %v", err)
	}
}

func TestFeatPushAuthorizationMatrix(t *testing.T) {
	s := newTestStore(t)
	tok, _ := issue(t, s, IssueInput{Trace: "tr-feat", Repo: "acme/demo", Grants: DefaultGrants("git/test")})

	cases := []struct {
		name string
		repo string
		ref  string
		code DenialCode
	}{
		{"feat top-level", "acme/demo", "refs/heads/feat/topic", ""},
		{"feat nested", "acme/demo", "refs/heads/feat/team/topic", ""},
		{"fix control", "acme/demo", "refs/heads/fix/topic", ""},
		{"main protected", "acme/demo", "refs/heads/main", CodeProtectedRef},
		{"master protected", "acme/demo", "refs/heads/master", CodeProtectedRef},
		{"beta protected", "acme/demo", "refs/heads/beta", CodeProtectedRef},
		{"outside allow", "acme/demo", "refs/heads/release/x", CodeScopeExceeded},
		{"bare feat prefix", "acme/demo", "refs/heads/feat", CodeScopeExceeded},
		{"tag outside allow", "acme/demo", "refs/tags/feat-v1", CodeScopeExceeded},
		{"cross repo", "acme/other", "refs/heads/feat/topic", CodeRepoNotAllowed},
		{"cross repo .git", "stickland1101/bridge.git", "refs/heads/feat/topic", CodeRepoNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := s.Authorize(tok, "git/test", tc.repo, OpPush, tc.ref)
			if tc.code == "" {
				if d != nil {
					t.Fatalf("push %s must be allowed, got %+v", tc.ref, d)
				}
				return
			}
			if d == nil || d.Code != tc.code {
				t.Fatalf("push %s denial = %+v, want %s", tc.ref, d, tc.code)
			}
			if got := statusFor(d.Code); got != http.StatusForbidden {
				t.Fatalf("denial %s maps to HTTP %d, want 403", tc.code, got)
			}
		})
	}

	// Create and fast-forward update of feat/* are both authorized at the
	// command gate; deletion of a feat/* source candidate passes to the
	// ancestry gate, where an unmerged branch is refused as delete-denied.
	rt := &gitRoute{entryName: "git/test", repo: "owner/demo.git"}
	store, cap := mustIssueCap(t, []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/feat/*"},
	}})
	relay := NewGitRelay(store, nil, nil)
	for _, tc := range []struct {
		name string
		cmd  pushCommand
		want DenialCode
	}{
		{"create feat", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/feat/y"}, ""},
		{"ff update feat", pushCommand{Old: oidTipA, New: oidTipB, Ref: "refs/heads/feat/y"}, ""},
		{"delete feat candidate passes static gate", pushCommand{Old: oidTipA, New: oidCreateOld, Ref: "refs/heads/feat/y"}, ""},
		{"main denied", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/main"}, CodeProtectedRef},
		{"release denied", pushCommand{Old: oidCreateOld, New: oidTipA, Ref: "refs/heads/release/x"}, CodeScopeExceeded},
	} {
		t.Run("command "+tc.name, func(t *testing.T) {
			d := relay.checkPushCommand(cap, rt, tc.cmd)
			if tc.want == "" && d != nil {
				t.Fatalf("want allowed, got %+v", d)
			}
			if tc.want != "" && (d == nil || d.Code != tc.want) {
				t.Fatalf("want %s, got %+v", tc.want, d)
			}
		})
	}
}

func TestE2EFeatCreateUpdateAndDeniedMatrix(t *testing.T) {
	e := newE2E(t, DefaultGrants("git/test"))
	const featBranch = "feat/broker-ref-policy-0925"
	const featRef = "refs/heads/" + featBranch

	work := e.clone("work")
	e.mustRun(work, "checkout", "-q", "-b", featBranch)
	pushRelay := func(url, ref string) (string, error) {
		return e.run(work, append(authArgs(e.token), "push", "-q", url, "HEAD:"+ref)...)
	}
	deny := func(name string, want DenialCode, run func() (string, error)) {
		t.Helper()
		out, err := run()
		if err == nil {
			t.Fatalf("%s must fail:\n%s", name, out)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(want) {
			t.Fatalf("%s: want %s deny, got %+v", name, want, ev)
		}
		if got := statusFor(want); got != http.StatusForbidden {
			t.Fatalf("%s: denial %s maps to HTTP %d, want 403", name, want, got)
		}
	}

	// Create feat/* through the relay.
	e.commit(work, "FEAT.md", "v1\n", "feat v1")
	if out, err := pushRelay(e.url, featRef); err != nil {
		t.Fatalf("create feat/* should be allowed: %v\n%s", err, out)
	}
	createTip := e.bareRev(featRef)
	if createTip == "" {
		t.Fatalf("upstream did not receive created %s", featRef)
	}

	// Fast-forward update of the same feat/* branch.
	e.commit(work, "FEAT2.md", "v2\n", "feat v2")
	if out, err := pushRelay(e.url, featRef); err != nil {
		t.Fatalf("fast-forward update feat/* should be allowed: %v\n%s", err, out)
	}
	updateTip := e.bareRev(featRef)
	if updateTip == createTip || updateTip == "" {
		t.Fatalf("feat update did not advance upstream: %s -> %s", createTip, updateTip)
	}

	// Force/rewrite stays refused and leaves upstream untouched.
	e.mustRun(work, "reset", "-q", "--hard", "origin/main")
	e.commit(work, "FORCED.md", "forced\n", "forced")
	deny("force feat push", CodeNonFastForward, func() (string, error) {
		return e.run(work, append(authArgs(e.token), "push", "-q", "--force", "origin", "HEAD:"+featRef)...)
	})
	if got := e.bareRev(featRef); got != updateTip {
		t.Fatalf("force push moved feat ref: %s != %s", got, updateTip)
	}

	// Protected refs, out-of-scope refs, deletion and cross-repo stay denied.
	deny("direct main", CodeProtectedRef, func() (string, error) {
		return pushRelay(e.url, "refs/heads/main")
	})
	deny("outside ref_allow", CodeScopeExceeded, func() (string, error) {
		return pushRelay(e.url, "refs/heads/release/x")
	})
	deny("delete unmerged feat", CodeDeleteDenied, func() (string, error) {
		return e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", featRef)...)
	})
	if got := e.bareRev(featRef); got != updateTip {
		t.Fatalf("denied delete moved/removed feat ref: %s != %s", got, updateTip)
	}
	otherURL := e.relay.URL + "/v1/git/git%2Ftest/owner/other.git"
	deny("cross-repo feat push", CodeRepoNotAllowed, func() (string, error) {
		return pushRelay(otherURL, featRef)
	})
	if got := e.bareRev(featRef); got != updateTip {
		t.Fatalf("cross-repo push moved bound feat ref: %s != %s", got, updateTip)
	}

	assertNoSecrets(t, e.auditFn, e.token, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
}
