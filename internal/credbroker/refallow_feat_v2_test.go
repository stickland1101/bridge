package credbroker

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// Regression coverage for the feat/* ref_allow decision chain (lane 5379 /
// 5414, re-run as v2). The earlier feat coverage pinned DefaultGrants,
// normalizePolicy, Authorize and one relay E2E, but not the two layers where
// the live 403 actually appears:
//
//   - the mint ceiling: Bootstrap -> checkKeyGrants -> KeyStore.CheckGrant
//     compares every declared pattern against the persisted entry policy, so
//     an entry without feat/* refuses the declaration before a token exists;
//   - the dispatch/derive subset: ValidateLeaseDeclaration and
//     LeaseIssuer.Derive only narrow the parent lease, so a declaration can
//     never re-widen a lease that was signed before feat/* was added.
//
// The tests also pin the negative side: once the minted grant lacks feat/*,
// a feat/* push is refused with scope-exceeded (403) rather than silently
// falling through to an upstream error.

// liveFeatEntryRefs is the live entry ceiling named in the task: the lane
// prefixes plus the integration refs, including feat/* and main.
func liveFeatEntryRefs() []string {
	return []string{
		"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta",
		"refs/heads/main", "refs/heads/crawl/*",
	}
}

// newFeatMintFixture builds a lease issuer whose git entry is keystore-backed
// with the given explicit ref ceiling, so the test walks the real mint path
// instead of calling CheckGrant directly.
func newFeatMintFixture(t *testing.T, refs []string) (*LeaseIssuer, *leaseFixture) {
	t.Helper()
	f := newLeaseFixture(t, false)
	kf := newKeyFixture(t)
	kf.put(KeyInput{
		Name: "git/github", Kind: KindGit, Secret: "ghs_feat_v2_0123456789abcdef",
		Policy: KeyPolicy{Ops: []string{OpFetch, OpPush}, Refs: refs},
	})
	entries := map[string]Entry{"git/github": {
		Name: "git/github", Kind: KindGit, Upstream: "http://127.0.0.1:1",
		Username: "x-access-token", KeyRef: "git/github",
	}}
	issuer := NewLeaseIssuer(f.store, f.audit, entries)
	issuer.Keys = kf.ks
	return issuer, f
}

// featMintSpec is the live bridge declaration shape: exact repo binding plus
// one git grant whose ref_allow spells out lane prefixes and integration refs.
func featMintSpec(lease string, refAllow ...string) LeaseSpec {
	spec := leaseTestSpec()
	spec.Lease = lease
	spec.Lane = "lane-" + lease
	spec.Repo = "stickland1101/bridge.git"
	spec.Grants = []Grant{{
		Entry: "git/github", Ops: []string{OpFetch, OpPush},
		RefAllow:         refAllow,
		RefDeny:          []string{"refs/heads/main", "refs/heads/master"},
		AllowIntegration: true,
	}}
	return spec
}

func assertFeatDenial(t *testing.T, err error, want DenialCode, scope string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want %s denial, got nil", want)
	}
	var d *Denial
	if !errors.As(err, &d) {
		t.Fatalf("error is not a Denial: %v", err)
	}
	if d.Code != want || (scope != "" && d.Scope != scope) {
		t.Fatalf("denial = %+v, want %s scope %q", d, want, scope)
	}
	if got := statusFor(d.Code); got != http.StatusForbidden {
		t.Fatalf("denial %s maps to HTTP %d, want 403", d.Code, got)
	}
}

// TestFeatMintCeilingAllowsAndRefuses walks the mint layer: the live entry
// (with feat/*) mints a feat declaration and the token pushes feat/* create
// and update, while an entry without feat/* refuses the same declaration with
// scope-exceeded and mints nothing.
func TestFeatMintCeilingAllowsAndRefuses(t *testing.T) {
	issuer, f := newFeatMintFixture(t, liveFeatEntryRefs())

	spec := featMintSpec("lease-feat-v2",
		"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta", "refs/heads/crawl/*")
	tok, cap, err := issuer.Bootstrap(spec)
	if err != nil {
		t.Fatalf("feat declaration inside the live entry ceiling must mint: %v", err)
	}
	if tok == "" || cap == nil {
		t.Fatal("mint returned no token/capability")
	}
	for _, ref := range []string{"refs/heads/feat/topic", "refs/heads/feat/team/topic"} {
		if _, d := f.store.Authorize(tok, "git/github", "stickland1101/bridge", OpPush, ref); d != nil {
			t.Fatalf("push %s must be allowed: %+v", ref, d)
		}
	}
	if _, d := f.store.Authorize(tok, "git/github", "stickland1101/bridge", OpPush, "refs/heads/main"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("main must stay protected: %+v", d)
	}
	if _, d := f.store.Authorize(tok, "git/github", "stickland1101/bridge", OpPush, "refs/heads/release/x"); d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("release must be scope-exceeded: %+v", d)
	}

	narrowIssuer, narrowFixture := newFeatMintFixture(t, []string{
		"refs/heads/fix/*", "refs/heads/beta", "refs/heads/main", "refs/heads/crawl/*",
	})
	narrow := featMintSpec("lease-feat-narrow",
		"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta")
	tok2, cap2, err := narrowIssuer.Bootstrap(narrow)
	assertFeatDenial(t, err, CodeScopeExceeded, "refs/heads/feat/*")
	if tok2 != "" || cap2 != nil {
		t.Fatalf("denied mint returned token=%q cap=%+v", tok2, cap2)
	}
	if got := narrowFixture.store.List(); len(got) != 0 {
		t.Fatalf("denied mint left %d capabilities in the store, want 0", len(got))
	}
}

// TestFeatNarrowedDeclarationDeniesPush pins the other side of the chain: the
// entry allows feat/*, but a declaration that omits it mints a narrower grant,
// and the feat push then fails closed with scope-exceeded (403).
func TestFeatNarrowedDeclarationDeniesPush(t *testing.T) {
	issuer, f := newFeatMintFixture(t, liveFeatEntryRefs())
	tok, _, err := issuer.Bootstrap(featMintSpec("lease-no-feat",
		"refs/heads/fix/*", "refs/heads/beta"))
	if err != nil {
		t.Fatalf("narrow declaration must mint: %v", err)
	}
	_, d := f.store.Authorize(tok, "git/github", "stickland1101/bridge", OpPush, "refs/heads/feat/x")
	if d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("feat push without feat in ref_allow = %+v, want scope-exceeded", d)
	}
	if got := statusFor(d.Code); got != http.StatusForbidden {
		t.Fatalf("scope-exceeded maps to HTTP %d, want 403", got)
	}
	if _, d := f.store.Authorize(tok, "git/github", "stickland1101/bridge", OpPush, "refs/heads/fix/x"); d != nil {
		t.Fatalf("fix push must still be allowed: %+v", d)
	}
}

// TestFeatDeclarationSubsetAgainstLease pins the generation-side subset gate:
// a feat declaration is accepted only while the lease it derives from also
// carries feat/*, a widening attempt fails with a readable error, and a
// narrowing declaration stays valid.
func TestFeatDeclarationSubsetAgainstLease(t *testing.T) {
	lease := leaseTestSpec()
	lease.Repo = "stickland1101/bridge.git"
	lease.Grants = []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow:         []string{"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta", "refs/heads/crawl/*"},
		AllowIntegration: true,
	}}
	decl := DispatchSpec{Repo: "stickland1101/bridge.git", Grants: []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow:         []string{"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta", "refs/heads/crawl/*"},
		AllowIntegration: true,
	}}}
	if err := ValidateLeaseDeclaration(lease, decl); err != nil {
		t.Fatalf("feat declaration inside the lease must pass: %v", err)
	}

	noFeat := lease
	noFeat.Grants = []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow:         []string{"refs/heads/fix/*", "refs/heads/beta", "refs/heads/crawl/*"},
		AllowIntegration: true,
	}}
	err := ValidateLeaseDeclaration(noFeat, decl)
	if err == nil || !strings.Contains(err.Error(), "refs/heads/feat/*") ||
		!strings.Contains(err.Error(), "outside the lease scope") {
		t.Fatalf("feat widening error = %v, want a named outside-the-lease-scope refusal", err)
	}

	narrow := decl
	narrow.Grants = []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"}, RefDeny: []string{"refs/heads/main"},
	}}
	if err := ValidateLeaseDeclaration(lease, narrow); err != nil {
		t.Fatalf("narrowing declaration must stay valid: %v", err)
	}
}

// TestFeatDeriveCannotWidenParent pins the dispatch/derive layer: deriving a
// feat grant from a parent lease that carries feat/* works and pushes, while
// deriving one from a parent without feat/* is refused as lease-scope-denied
// instead of minting a wider child.
func TestFeatDeriveCannotWidenParent(t *testing.T) {
	issuer, f := newFeatMintFixture(t, liveFeatEntryRefs())

	parent := featMintSpec("lease-feat-parent",
		"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta")
	parentTok, _, err := issuer.Bootstrap(parent)
	if err != nil {
		t.Fatalf("parent lease must mint: %v", err)
	}
	childGrants := []Grant{{
		Entry: "git/github", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/feat/*"},
		// The subset gate must keep the parent's deny list: dropping it
		// would widen the child, which is exactly what Derive refuses.
		RefDeny: []string{"refs/heads/main", "refs/heads/master"},
	}}
	childTok, childCap, shared, err := issuer.Derive(parentTok, DeriveSpec{Lane: "lane-feat-child", Lease: parent.Lease, Backend: parent.Backend, Grants: childGrants})
	if err != nil {
		t.Fatalf("derive inside the parent lease must succeed: %v", err)
	}
	if shared || childTok == "" || childCap == nil || childCap.DerivedFrom == "" {
		t.Fatalf("derive did not mint a child: shared=%v cap=%+v", shared, childCap)
	}
	if _, d := f.store.Authorize(childTok, "git/github", "stickland1101/bridge", OpPush, "refs/heads/feat/derived"); d != nil {
		t.Fatalf("derived feat push must be allowed: %+v", d)
	}

	noFeatParent := featMintSpec("lease-no-feat-parent",
		"refs/heads/fix/*", "refs/heads/beta")
	noFeatTok, _, err := issuer.Bootstrap(noFeatParent)
	if err != nil {
		t.Fatalf("no-feat parent lease must mint: %v", err)
	}
	_, _, _, err = issuer.Derive(noFeatTok, DeriveSpec{Lane: "lane-feat-widen", Lease: noFeatParent.Lease, Backend: noFeatParent.Backend, Grants: childGrants})
	assertFeatDenial(t, err, CodeLeaseScopeDenied, "")
}
