package credbroker

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Stage7 acceptance, broker side: the dispatch/bootstrap path reuses one lease
// capability (share on the lease's lane, one-hop derive on another lane), the
// derived token is a strict narrowing that dies with the lease, and nothing
// above can widen scope or re-derive.

func TestLeaseDeriveOffByDefault(t *testing.T) {
	f := newLeaseFixture(t, false)
	resp, err := http.Post(f.admin.URL+"/v1/lease/derive", "application/json",
		strings.NewReader(`{"token":"cbt_x","lane":"lane-6"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled admin plane returned %d, want 404", resp.StatusCode)
	}
	if got := f.store.List(); len(got) != 0 {
		t.Fatalf("disabled plane minted %d capabilities, want 0", len(got))
	}
}

func TestLeaseDeriveShareOnLeaseLane(t *testing.T) {
	f := newLeaseFixture(t, true)
	sess, err := f.client.Bootstrap(context.Background(), leaseTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	shared, isShared, err := f.client.Derive(context.Background(), sess.Token,
		DeriveSpec{Trace: "tr-lease", Session: "sess-lease", Lane: sess.Cap.Lane})
	if err != nil {
		t.Fatal(err)
	}
	if !isShared {
		t.Fatal("same lane must share the lease capability, not mint a child")
	}
	if shared.Token != sess.Token || shared.Cap.ID != sess.Cap.ID {
		t.Fatalf("shared derive returned a different token: %s != %s", shared.Cap.ID, sess.Cap.ID)
	}
	if got := f.store.List(); len(got) != 1 {
		t.Fatalf("share minted extra records: %d", len(got))
	}
}

func TestLeaseDeriveChildIsNarrowAndBound(t *testing.T) {
	f := newLeaseFixture(t, true)
	sess, err := f.client.Bootstrap(context.Background(), leaseTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	child, isShared, err := f.client.Derive(context.Background(), sess.Token,
		DeriveSpec{Trace: "tr-lease", Session: "sess-child", Lane: "lane-7", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if isShared {
		t.Fatal("another lane must get a derived child, not the lease token")
	}
	if child.Token == sess.Token {
		t.Fatal("child token must differ from the parent")
	}
	c := child.Cap
	if c.Lease != sess.Cap.Lease || c.Backend != sess.Cap.Backend || c.Repo != sess.Cap.Repo {
		t.Fatalf("child lost the lease binding: %+v", c)
	}
	if c.Lane != "lane-7" || c.DerivedFrom != sess.Cap.ID {
		t.Fatalf("child binding bad: lane=%q derived_from=%q", c.Lane, c.DerivedFrom)
	}
	if !c.MaxExpiresAt.Equal(sess.Cap.MaxExpiresAt) {
		t.Fatalf("child hard deadline %s != lease %s", c.MaxExpiresAt, sess.Cap.MaxExpiresAt)
	}
	if c.ExpiresAt.After(c.MaxExpiresAt) {
		t.Fatalf("child expires %s after its hard deadline %s", c.ExpiresAt, c.MaxExpiresAt)
	}
	if c.RenewIntervalS != sess.Cap.RenewIntervalS || c.MaxRenews != sess.Cap.MaxRenews {
		t.Fatalf("child renewal knobs not inherited: %d/%d", c.RenewIntervalS, c.MaxRenews)
	}
	// Inherited grants are the lease's, unchanged (the store record is
	// authoritative; the client copy deliberately carries no grants).
	rec, err := f.store.Lookup(child.Token)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Grants) != 1 || rec.Grants[0].Entry != "git/test" || len(rec.Grants[0].RefAllow) != 1 {
		t.Fatalf("inherited grants wrong: %+v", rec.Grants)
	}

	// The child works inside the lease scope and nowhere else.
	if _, d := f.store.Authorize(child.Token, "git/test", sess.Cap.Repo, OpPush, "refs/heads/fix/child"); d != nil {
		t.Fatalf("child must push its own branch: %+v", d)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", sess.Cap.Repo, OpPush, "refs/heads/main"); d == nil {
		t.Fatal("child must not push a denied ref")
	}
	if _, d := f.store.Authorize(child.Token, "git/test", "owner/other.git", OpPush, "refs/heads/fix/x"); d == nil {
		t.Fatal("child must not reach another repo")
	}
	// The record keeps the derivation marker (one-hop enforcement).
	if rec, err := f.store.Lookup(child.Token); err != nil || rec.DerivedFrom != sess.Cap.ID {
		t.Fatalf("derived_from not persisted: %+v err=%v", rec, err)
	}
}

// seedLegacyWildcardLease mints a pre-fix wildcard parent straight through the
// store so derive tests can exercise legacy records that cannot be created by
// the current bootstrap path anymore.
func seedLegacyWildcardLease(t *testing.T, f *leaseFixture, repo string) (string, *Capability) {
	t.Helper()
	spec := leaseTestSpec()
	spec.Lane, spec.Lease = "lane-wild-parent", "lease-wild-parent"
	spec.Repo = repo
	in := IssueInput{
		Trace: spec.Trace, Session: spec.Session, Lane: spec.Lane, Backend: spec.Backend,
		Lease: spec.Lease, Repo: spec.Repo, Kind: spec.Kind,
		TTL: spec.TTL, MaxTTL: spec.MaxTTL, Grants: cloneGrants(spec.Grants),
		LeaseRenewInterval: spec.RenewInterval, LeaseMaxRenews: spec.MaxRenews,
		leaseBootstrap: true,
	}
	token, cap, err := f.store.Issue(in)
	if err != nil {
		t.Fatalf("seed legacy wildcard lease: %v", err)
	}
	return token, cap
}

func TestLeaseDeriveRejectsWildcardRepoBinding(t *testing.T) {
	f := newLeaseFixture(t, true)
	spec := leaseTestSpec()
	spec.Repo = "stickland1101/*.git"
	if _, err := f.client.Bootstrap(context.Background(), spec); err == nil ||
		!strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("wildcard bootstrap err = %v, want readable exact single repo error", err)
	}
	if got := len(f.store.List()); got != 0 {
		t.Fatalf("refused wildcard bootstrap minted %d capabilities", got)
	}

	// A legacy wildcard parent may not mint a new wildcard child by omitting
	// the repo, but it can still narrow to an exact repo (covered below).
	token, _ := seedLegacyWildcardLease(t, f, spec.Repo)
	before := len(f.store.List())
	_, _, err := f.client.Derive(context.Background(), token,
		DeriveSpec{Trace: "tr-wild", Session: "sess-wild", Lane: "lane-wild", TTL: time.Minute})
	if err == nil || !isClientCode(err, CodeLeaseScopeDenied) || !strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("wildcard derive err = %v, want %s with exact single repo hint", err, CodeLeaseScopeDenied)
	}
	if after := len(f.store.List()); after != before {
		t.Fatalf("refused derive minted records: %d -> %d", before, after)
	}
}

func TestLeaseDeriveRefusesWidening(t *testing.T) {
	f := newLeaseFixture(t, true)
	sess, err := f.client.Bootstrap(context.Background(), leaseTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	parentGrants := sess.Cap.Grants
	cases := []struct {
		name  string
		grant Grant
	}{
		{"foreign entry", Grant{Entry: "ai/test", Ops: []string{OpFetch}}},
		{"extra privilege", Grant{Entry: "git/test", Ops: []string{OpFetch, OpPush}, Force: true}},
		{"wider ref", Grant{Entry: "git/test", Ops: []string{OpPush}, RefAllow: []string{"refs/heads/feature/x"}}},
		{"dropped deny", Grant{Entry: "git/test", Ops: []string{OpPush}, RefAllow: []string{"refs/heads/fix/*"}}},
	}
	for _, tc := range cases {
		_, _, err := f.client.Derive(context.Background(), sess.Token,
			DeriveSpec{Lane: "lane-8", Grants: []Grant{tc.grant}})
		if err == nil {
			t.Fatalf("%s: widening was accepted", tc.name)
		}
		if !isClientCode(err, CodeLeaseScopeDenied) {
			t.Fatalf("%s: got %v, want %s", tc.name, err, CodeLeaseScopeDenied)
		}
	}
	if got := f.store.List(); len(got) != 1 {
		t.Fatalf("refused derives still minted records: %d", len(got))
	}

	// A genuine narrowing is accepted (fewer ops, tighter refs).
	narrow := Grant{Entry: "git/test", Ops: []string{OpFetch}, RefAllow: []string{"refs/heads/fix/mock-*"},
		RefDeny: []string{"refs/heads/main", "refs/heads/beta"}}
	if _, _, err := f.client.Derive(context.Background(), sess.Token,
		DeriveSpec{Lane: "lane-9", Grants: []Grant{narrow}}); err != nil {
		t.Fatalf("narrowing refused: %v", err)
	}
	_ = parentGrants
}

func TestLeaseDeriveOneHopOnly(t *testing.T) {
	f := newLeaseFixture(t, true)
	sess, err := f.client.Bootstrap(context.Background(), leaseTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := f.client.Derive(context.Background(), sess.Token, DeriveSpec{Lane: "lane-7"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.client.Derive(context.Background(), child.Token, DeriveSpec{Lane: "lane-9"}); err == nil {
		t.Fatal("a derived capability must not derive again")
	} else if !isClientCode(err, CodeLeaseMismatch) {
		t.Fatalf("got %v, want %s", err, CodeLeaseMismatch)
	}
	// A Stage1-5 (non-lease) capability is not a derivable parent either.
	plain, _, err := f.store.Issue(IssueInput{
		Trace: "tr-plain", Session: "s", Lane: "lane-plain", Backend: "b", Repo: "owner/demo.git",
		Kind: KindGit, TTL: time.Minute, MaxTTL: time.Minute,
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.client.Derive(context.Background(), plain, DeriveSpec{Lane: "lane-x"}); err == nil {
		t.Fatal("a non-lease capability must not derive")
	} else if !isClientCode(err, CodeLeaseMismatch) {
		t.Fatalf("got %v, want %s", err, CodeLeaseMismatch)
	}
}

func TestLeaseDeriveEndRevokesParentAndChildren(t *testing.T) {
	f := newLeaseFixture(t, true)
	sess, err := f.client.Bootstrap(context.Background(), leaseTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := f.client.Derive(context.Background(), sess.Token, DeriveSpec{Lane: "lane-7"})
	if err != nil {
		t.Fatal(err)
	}
	// The normal end path on the lease host: `cred-lease end --lease` without a
	// lane ends every lane of the lease, derived children included.
	n, err := f.client.EndLease(context.Background(), sess.Cap.Lease, "", "lease-end")
	if err != nil || n != 2 {
		t.Fatalf("end revoked=%d err=%v, want 2", n, err)
	}
	for _, tok := range []string{sess.Token, child.Token} {
		if _, d := f.store.Authorize(tok, "git/test", sess.Cap.Repo, OpFetch, "refs/heads/fix/x"); d == nil {
			t.Fatal("capability stayed usable after lease end")
		} else if d.Code != CodeTokenRevoked {
			t.Fatalf("got %s, want %s", d.Code, CodeTokenRevoked)
		}
	}
	// Idempotent, both client-side (EndLease without a session) and broker-side.
	again, err := f.client.EndLease(context.Background(), sess.Cap.Lease, "", "watchdog")
	if err != nil || again != 0 {
		t.Fatalf("second end revoked=%d err=%v, want 0/nil", again, err)
	}
}

func TestLeaseDeriveExpiredParentAndAudit(t *testing.T) {
	f := newLeaseFixture(t, true)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	f.store.SetClock(func() time.Time { return now })
	sess, err := f.client.Bootstrap(context.Background(), leaseTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	// One shared derivation first: that is the audited path.
	if _, shared, err := f.client.Derive(context.Background(), sess.Token,
		DeriveSpec{Lane: sess.Cap.Lane}); err != nil || !shared {
		t.Fatalf("share: shared=%t err=%v", shared, err)
	}
	now = now.Add(11 * time.Minute) // past the parent ttl, inside its hard deadline
	if _, _, err := f.client.Derive(context.Background(), sess.Token, DeriveSpec{Lane: "lane-7"}); err == nil {
		t.Fatal("expired lease capability must not derive")
	} else if !isClientCode(err, CodeTokenExpired) {
		t.Fatalf("got %v, want %s", err, CodeTokenExpired)
	}
	now = now.Add(30 * time.Minute) // past the hard deadline too
	if _, _, err := f.client.Derive(context.Background(), sess.Token, DeriveSpec{Lane: "lane-7"}); err == nil {
		t.Fatal("hard-expired lease capability must not derive")
	}

	raw, err := os.ReadFile(f.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), sess.Token) {
		t.Fatal("audit log contains the lease capability token")
	}
	if !strings.Contains(string(raw), "cap.derive") {
		t.Fatal("successful share was not audited")
	}
	for _, bad := range []string{bundleTestSecret, "x-access-token:", "://"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("audit log leaked %q", bad)
		}
	}
}

func TestLeaseDeriveNarrowsWildcardRepoBinding(t *testing.T) {
	f := newLeaseFixture(t, true)
	parentToken, parentCap := seedLegacyWildcardLease(t, f, "stickland1101/*.git")
	child, isShared, err := f.client.Derive(context.Background(), parentToken, DeriveSpec{
		Trace: "tr-wild-narrow", Session: "sess-wild-narrow", Lane: "lane-wild-child",
		TTL: time.Minute, Repo: "stickland1101/bridge.git",
	})
	if err != nil {
		t.Fatalf("derive with covered repo binding: %v", err)
	}
	if isShared {
		t.Fatal("repo narrowing on another lane must mint a child")
	}
	if child.Cap.Repo != "stickland1101/bridge.git" {
		t.Fatalf("child repo binding = %q, want declared exact repo", child.Cap.Repo)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", "stickland1101/bridge.git", OpPush, "refs/heads/fix/child"); d != nil {
		t.Fatalf("narrowed child must push its declared repo: %+v", d)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", "stickland1101/colab-lab.git", OpPush, "refs/heads/fix/child"); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("narrowed child reached sibling repo: %+v", d)
	}

	before := len(f.store.List())
	if _, _, err := f.client.Derive(context.Background(), parentToken, DeriveSpec{
		Lane: "lane-outside", Repo: "someoneelse/bridge.git",
	}); err == nil || !isClientCode(err, CodeLeaseScopeDenied) {
		t.Fatalf("outside repo derive err = %v, want %s", err, CodeLeaseScopeDenied)
	}
	if _, _, err := f.client.Derive(context.Background(), parentToken, DeriveSpec{
		Lane: "lane-wild-again", Repo: "stickland1101/*.git",
	}); err == nil || !isClientCode(err, CodeLeaseScopeDenied) || !strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("wildcard narrowing derive err = %v, want %s exact single repo", err, CodeLeaseScopeDenied)
	}
	if parentCap.Repo != "stickland1101/*.git" {
		t.Fatalf("legacy parent repo mutated: %q", parentCap.Repo)
	}
	if after := len(f.store.List()); after != before {
		t.Fatalf("refused derive minted records: %d -> %d", before, after)
	}
}

func TestLeaseDeriveRefusesRepoOutsideExactParent(t *testing.T) {
	f := newLeaseFixture(t, true)
	spec := leaseTestSpec()
	spec.Lane, spec.Lease = "lane-exact-parent", "lease-exact-parent"
	spec.Repo = "stickland1101/bridge.git"
	parent, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.store.List())
	if _, _, err := f.client.Derive(context.Background(), parent.Token, DeriveSpec{
		Trace: "tr-cross-repo", Session: "sess-cross-repo", Lane: "lane-other-repo",
		Repo: "stickland1101/colab-lab.git",
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/fix/*"},
		}},
	}); err == nil || !isClientCode(err, CodeLeaseScopeDenied) {
		t.Fatalf("cross-repo derive err = %v, want %s", err, CodeLeaseScopeDenied)
	}
	if after := len(f.store.List()); after != before {
		t.Fatalf("refused cross-repo derive minted records: %d -> %d", before, after)
	}
}

func TestLeaseDeriveMergeRepoBindingMustBeExactAndCovered(t *testing.T) {
	f := newLeaseFixture(t, true)
	parentSpec := integrationLeaseSpec()
	parent, err := f.client.Bootstrap(context.Background(), parentSpec)
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := f.client.Derive(context.Background(), parent.Token, DeriveSpec{
		Lane: "lane-int-repo-child", Repo: parentSpec.Repo,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/beta"}, AllowIntegration: true,
		}},
	})
	if err != nil {
		t.Fatalf("same-repo merge derive: %v", err)
	}
	if child.Cap.Repo != parentSpec.Repo {
		t.Fatalf("merge child repo = %q, want %q", child.Cap.Repo, parentSpec.Repo)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", parentSpec.Repo, OpPush, "refs/heads/beta"); d != nil {
		t.Fatalf("merge child must push beta on its repo: %+v", d)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", "stickland1101/colab-lab.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("merge child reached sibling repo: %+v", d)
	}
	if _, _, err := f.client.Derive(context.Background(), parent.Token, DeriveSpec{
		Lane: "lane-int-repo-other", Repo: "stickland1101/colab-lab.git",
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/beta"}, AllowIntegration: true,
		}},
	}); err == nil || !isClientCode(err, CodeLeaseScopeDenied) {
		t.Fatalf("cross-repo merge derive err = %v, want %s", err, CodeLeaseScopeDenied)
	}
}

func TestLeaseDeriveSameLaneNarrowedGrantsMintsChild(t *testing.T) {
	f := newLeaseFixture(t, true)
	parent, err := f.client.Bootstrap(context.Background(), leaseTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	child, isShared, err := f.client.Derive(context.Background(), parent.Token, DeriveSpec{
		Lane: parent.Cap.Lane, TTL: time.Minute,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch},
			RefAllow: []string{"refs/heads/fix/narrow"},
			RefDeny:  []string{"refs/heads/main", "refs/heads/beta"},
		}},
	})
	if err != nil {
		t.Fatalf("same-lane narrowed derive: %v", err)
	}
	if isShared || child.Token == parent.Token {
		t.Fatalf("same-lane narrowed derive shared the wider lease token: shared=%t", isShared)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", parent.Cap.Repo, OpPush, "refs/heads/fix/narrow"); d == nil {
		t.Fatal("narrowed child lost fetch/push scope unexpectedly")
	} else if d.Code != CodeOpNotAuthorized {
		t.Fatalf("narrowed child push denial code = %s, want %s", d.Code, CodeOpNotAuthorized)
	}
}
