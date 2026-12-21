package credbroker

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func refPolicyCapability(allow []string, integration bool, deny []string) *Capability {
	now := time.Now()
	return &Capability{
		ID: "refpolicy", TokenSHA256: "sha", Trace: "tr-ref", Lane: "lane-ref",
		Repo: "owner/demo.git", Status: StatusActive, Audience: "lane",
		IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		MaxExpiresAt: now.Add(2 * time.Hour),
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: allow, RefDeny: deny, AllowIntegration: integration,
		}},
	}
}

func mergeRefPolicyCapability(repo string, allow []string, mergeRef string, legacy bool, deny []string) *Capability {
	now := time.Now()
	return &Capability{
		ID: "refpolicy-merge", TokenSHA256: "sha-merge", Trace: "tr-ref-merge", Lane: "lane-ref",
		Repo: repo, Status: StatusActive, Audience: "lane",
		IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		MaxExpiresAt: now.Add(2 * time.Hour),
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: allow, RefDeny: deny, MergeRef: mergeRef,
			AllowIntegration: legacy,
		}},
	}
}

// TestIntegrationRefPolicyAuthorize pins the policy matrix at the gate itself:
// without an explicit merge binding every protected ref is refused; a merge
// binding admits only its one allowed integration ref (beta or crawl/full),
// never main/master, never another repo, and ref_deny still wins.
func TestIntegrationRefPolicyAuthorize(t *testing.T) {
	now := time.Now()
	plain := refPolicyCapability([]string{"refs/heads/fix/*"}, false, nil)
	for _, ref := range []string{"refs/heads/beta", "refs/heads/main", "refs/heads/master"} {
		if d := plain.Authorize(now, "git/test", "owner/demo.git", OpPush, ref); d == nil || d.Code != CodeProtectedRef {
			t.Fatalf("%s without merge grant = %+v, want protected-ref", ref, d)
		}
	}
	if d := plain.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/fix/x"); d != nil {
		t.Fatalf("fix/* must stay allowed: %+v", d)
	}

	merge := mergeRefPolicyCapability("owner/demo.git", []string{"refs/heads/fix/*"}, MergeRefBeta, false, nil)
	for _, ref := range []string{"refs/heads/fix/x", "refs/heads/beta"} {
		if d := merge.Authorize(now, "git/test", "owner/demo.git", OpPush, ref); d != nil {
			t.Fatalf("%s with merge beta = %+v, want allow", ref, d)
		}
	}
	if d := merge.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/main"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("main must stay protected even with a merge grant: %+v", d)
	}
	if d := merge.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/master"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("master must stay protected even with a merge grant: %+v", d)
	}
	if d := merge.Authorize(now, "git/test", "other/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("other repo beta = %+v, want repo-not-allowed", d)
	}
	if d := merge.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/release/x"); d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("unbound ref = %+v, want scope-exceeded", d)
	}

	// Merge-only grant: no normal ref_allow, only the bound target is writable.
	mergeOnly := mergeRefPolicyCapability("owner/demo.git", nil, MergeRefBeta, false, nil)
	if d := mergeOnly.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/beta"); d != nil {
		t.Fatalf("merge-only beta must be allowed: %+v", d)
	}
	if d := mergeOnly.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/fix/x"); d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("merge-only unbound fix ref = %+v, want scope-exceeded", d)
	}

	// The okx integration ref is the other allowed explicit target.
	okx := mergeRefPolicyCapability("owner/demo.git", nil, MergeRefOKXCrawlFull, false, nil)
	if d := okx.Authorize(now, "git/test", "owner/demo.git", OpPush, MergeRefOKXCrawlFull); d != nil {
		t.Fatalf("merge crawl/full must be allowed: %+v", d)
	}
	if d := okx.Authorize(now, "git/test", "owner/demo.git", OpPush, MergeRefBeta); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("beta on crawl-bound grant = %+v, want protected-ref", d)
	}

	// A wildcard repo binding cannot carry a merge grant.
	wild := mergeRefPolicyCapability("owner/*.git", nil, MergeRefBeta, false, nil)
	if d := wild.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("wildcard repo merge grant = %+v, want repo-not-allowed", d)
	}

	// legacy allow_integration is narrowed to the same single allowed target.
	legacy := mergeRefPolicyCapability("owner/demo.git", []string{"refs/heads/fix/*", "refs/heads/beta"}, "", true, nil)
	if d := legacy.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/beta"); d != nil {
		t.Fatalf("legacy beta merge must be allowed: %+v", d)
	}
	if d := legacy.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/main"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("legacy main must be denied: %+v", d)
	}
	// A legacy flag with an exact main entry is an invalid binding and fails closed.
	legacyMain := mergeRefPolicyCapability("owner/demo.git", []string{"refs/heads/main"}, "", true, nil)
	if d := legacyMain.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/main"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("legacy main binding must fail closed: %+v", d)
	}
	// The flag alone is not enough: no bound target means beta stays protected.
	flagOnly := refPolicyCapability([]string{"refs/heads/fix/*"}, true, nil)
	if d := flagOnly.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("allow_integration without an exact beta entry = %+v, want protected-ref", d)
	}
	// A glob never covers a protected ref, even when the flag is on.
	globOnly := refPolicyCapability([]string{"refs/heads/beta/*"}, true, nil)
	if d := globOnly.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("beta/* must not authorize beta itself: %+v", d)
	}
	// ref_deny still wins over the integration allow.
	denied := mergeRefPolicyCapability("owner/demo.git", []string{"refs/heads/beta"}, MergeRefBeta, false, []string{"refs/heads/beta"})
	if d := denied.Authorize(now, "git/test", "owner/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("ref_deny must still deny beta: %+v", d)
	}
}

// TestAllowIntegrationOnlyFromLeaseBootstrap proves the flag cannot be minted
// through the generic store path; a validated LeaseSpec is the only issuer.
func TestAllowIntegrationOnlyFromLeaseBootstrap(t *testing.T) {
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	unbound := IssueInput{
		Trace: "tr-no-lease", Lane: "lane-no-lease", Repo: "owner/demo.git",
		TTL: 10 * time.Minute, MaxTTL: 30 * time.Minute,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpPush},
			RefAllow: []string{"refs/heads/beta"}, AllowIntegration: true,
		}},
	}
	if _, _, err := store.Issue(unbound); err == nil || !strings.Contains(err.Error(), "only available through lease bootstrap") {
		t.Fatalf("non-lease allow_integration err = %v", err)
	}
	if got := len(store.List()); got != 0 {
		t.Fatalf("refused issue minted %d capabilities", got)
	}

	spec := integrationLeaseSpec()
	in, err := spec.Normalize(nil)
	if err != nil {
		t.Fatal(err)
	}
	token, cap, err := store.Issue(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(cap.Grants) != 1 || !cap.Grants[0].AllowIntegration {
		t.Fatalf("lease issue lost allow_integration: %+v", cap.Grants)
	}
	if _, d := store.Authorize(token, "git/test", "owner/demo.git", OpPush, "refs/heads/beta"); d != nil {
		t.Fatalf("lease integration token must push beta: %+v", d)
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/master"} {
		if _, d := store.Authorize(token, "git/test", "owner/demo.git", OpPush, ref); d == nil || d.Code != CodeProtectedRef {
			t.Fatalf("lease integration token must not push %s: %+v", ref, d)
		}
	}
}

// TestLeaseDeriveIntegrationCannotWiden covers the parent ceiling: a child can
// inherit allow_integration only when the lease already has it, and its refs
// still have to be inside the parent's ref_allow.
func TestLeaseDeriveIntegrationCannotWiden(t *testing.T) {
	f := newLeaseFixture(t, true)
	plainSpec := integrationLeaseSpec()
	plainSpec.Grants[0].AllowIntegration = false
	plainSpec.Grants[0].RefAllow = []string{"refs/heads/fix/*"}
	plainSpec.Grants[0].RefDeny = nil
	parent, err := f.client.Bootstrap(context.Background(), plainSpec)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.client.Derive(context.Background(), parent.Token, DeriveSpec{
		Lane: "lane-child-plain", Lease: plainSpec.Lease, Backend: plainSpec.Backend,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpPush},
			RefAllow: []string{"refs/heads/beta"}, AllowIntegration: true,
		}},
	}); err == nil || !isClientCode(err, CodeLeaseScopeDenied) {
		t.Fatalf("derived integration widening err = %v, want %s", err, CodeLeaseScopeDenied)
	}

	integrationSpec := integrationLeaseSpec()
	integrationSpec.Lane, integrationSpec.Lease = "lane-int-parent", "lease-int-parent"
	integrationParent, err := f.client.Bootstrap(context.Background(), integrationSpec)
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := f.client.Derive(context.Background(), integrationParent.Token, DeriveSpec{
		Lane: "lane-int-child", Lease: integrationSpec.Lease, Backend: integrationSpec.Backend,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpPush},
			RefAllow: []string{"refs/heads/beta"}, AllowIntegration: true,
		}},
	})
	if err != nil {
		t.Fatalf("child inheriting the parent's integration grant was refused: %v", err)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", integrationSpec.Repo, OpPush, "refs/heads/beta"); d != nil {
		t.Fatalf("integration child must push beta: %+v", d)
	}
	if _, d := f.store.Authorize(child.Token, "git/test", integrationSpec.Repo, OpPush, "refs/heads/main"); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("child was not narrowed to beta: %+v", d)
	}
}

func integrationLeaseSpec() LeaseSpec {
	s := leaseTestSpec()
	s.Trace, s.Session = "tr-ref-integration", "sess-ref-integration"
	s.Lane, s.Backend, s.Lease = "lane-ref-integration", "colab-ref", "lease-ref-integration"
	s.Grants[0].RefAllow = []string{
		"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/crawl/*",
		"refs/heads/beta",
	}
	s.Grants[0].RefDeny = nil
	s.Grants[0].AllowIntegration = true
	return s
}

// TestE2ERefPolicyIntegration is the mock full-chain matrix: declaration
// refusal without an explicit target, separate beta/crawl integration
// bindings, and force/delete still refused on integration branches.
func TestE2ERefPolicyIntegration(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	e.server.EnableLeaseBootstrap()
	admin := httptest.NewServer(e.server.AdminHandler())
	t.Cleanup(admin.Close)
	lc := newLeaseClientForURL(admin.URL, nil)
	ctx := context.Background()

	// No flag: a declaration naming beta is refused at bootstrap.
	noFlagBad := integrationLeaseSpec()
	noFlagBad.Lane, noFlagBad.Lease = "lane-noflag-bad", "lease-noflag-bad"
	noFlagBad.Grants[0].AllowIntegration = false
	noFlagBad.Grants[0].RefAllow = []string{"refs/heads/beta"}
	if _, err := lc.Bootstrap(ctx, noFlagBad); err == nil || !strings.Contains(err.Error(), "protected branch") {
		t.Fatalf("beta pattern without allow_integration err = %v", err)
	}

	// A normal topic lease (no integration) can still only push its own topic.
	noFlag := integrationLeaseSpec()
	noFlag.Lane, noFlag.Lease = "lane-noflag", "lease-noflag"
	noFlag.Grants[0].AllowIntegration = false
	noFlag.Grants[0].RefAllow = []string{"refs/heads/fix/*"}
	noFlag.Grants[0].RefDeny = nil
	noFlagSess, err := lc.Bootstrap(ctx, noFlag)
	if err != nil {
		t.Fatal(err)
	}

	integration := integrationLeaseSpec()
	intSess, err := lc.Bootstrap(ctx, integration)
	if err != nil {
		t.Fatal(err)
	}
	if _, d := e.store.Authorize(intSess.Token, "git/test", integration.Repo, OpPush, "refs/heads/beta"); d != nil {
		t.Fatalf("bootstrap token must authorize beta before the git round-trip: %+v", d)
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/master"} {
		if _, d := e.store.Authorize(intSess.Token, "git/test", integration.Repo, OpPush, ref); d == nil || d.Code != CodeProtectedRef {
			t.Fatalf("bootstrap token must deny %s: %+v", ref, d)
		}
	}
	if _, d := e.store.Authorize(intSess.Token, "git/test", "other/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("bootstrap token must deny other-repo beta: %+v", d)
	}

	cloneWith := func(name, token string) string {
		dir := filepath.Join(t.TempDir(), name)
		e.mustRun("", append(authArgs(token), "clone", "-q", e.url, dir)...)
		return dir
	}
	pushRef := func(dir string, token, ref string, extra ...string) (string, error) {
		args := append(authArgs(token), "-c", "pack.window=0", "push", "--no-thin", "-q")
		args = append(args, extra...)
		args = append(args, "origin", "HEAD:"+ref)
		return e.run(dir, args...)
	}

	noFlagDir := cloneWith("noflag", noFlagSess.Token)
	e.commit(noFlagDir, "NOFLAG.md", "noflag\n", "noflag")
	if out, err := pushRef(noFlagDir, noFlagSess.Token, "refs/heads/beta"); err == nil {
		t.Fatalf("no-flag beta push must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) || ev.Scope != "refs/heads/beta" {
		t.Fatalf("no-flag beta deny = %+v, want protected-ref on refs/heads/beta", ev)
	}
	if out, err := pushRef(noFlagDir, noFlagSess.Token, "refs/heads/crawl/full-20261126"); err == nil {
		t.Fatalf("no-flag crawl push must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) {
		t.Fatalf("no-flag crawl deny = %+v, want protected-ref", ev)
	}

	crawlDir := cloneWith("crawl", intSess.Token)
	e.commit(crawlDir, "CRAWL.md", "crawl\n", "crawl")
	if out, err := pushRef(crawlDir, intSess.Token, MergeRefOKXCrawlFull); err == nil {
		t.Fatalf("beta-bound lease with crawl/* must not move crawl integration ref: %s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) || ev.Scope != MergeRefOKXCrawlFull {
		t.Fatalf("crawl target without its merge binding = %+v", ev)
	}
	crawlSpec := integrationLeaseSpec()
	crawlSpec.Lease, crawlSpec.Lane = "lease-crawl", "lane-crawl"
	crawlSpec.Grants[0].RefAllow = nil
	crawlSpec.Grants[0].AllowIntegration = false
	crawlSpec.Grants[0].MergeRef = MergeRefOKXCrawlFull
	crawlSess, err := lc.Bootstrap(ctx, crawlSpec)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := pushRef(crawlDir, crawlSess.Token, MergeRefOKXCrawlFull); err != nil {
		t.Fatalf("explicit crawl merge push: %v\n%s", err, out)
	}
	betaDir := cloneWith("beta", intSess.Token)
	e.commit(betaDir, "BETA.md", "beta\n", "beta")
	if out, err := pushRef(betaDir, intSess.Token, "refs/heads/beta"); err != nil {
		t.Fatalf("integration beta push: %v\n%s\naudit=%+v", err, out, e.events())
	}
	betaTip := e.bareRev("refs/heads/beta")
	if betaTip == "" {
		t.Fatal("integration push did not create beta")
	}
	mainDir := cloneWith("main", intSess.Token)
	e.commit(mainDir, "MAIN.md", "main\n", "main")
	if out, err := pushRef(mainDir, intSess.Token, "refs/heads/main"); err == nil {
		t.Fatalf("integration main push must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) || ev.Scope != "refs/heads/main" {
		t.Fatalf("integration main deny = %+v, want protected-ref on refs/heads/main", ev)
	}

	// Force a rewrite of beta to a non-descendant commit: still refused.
	e.mustRun(betaDir, "reset", "-q", "--hard", "origin/main")
	e.commit(betaDir, "FORCED.md", "forced\n", "forced")
	if out, err := pushRef(betaDir, intSess.Token, "refs/heads/beta", "--force"); err == nil {
		t.Fatalf("force push to beta must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/beta"); got != betaTip {
		t.Fatalf("force push moved beta: %s != %s", got, betaTip)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeNonFastForward) || ev.Scope != "refs/heads/beta" {
		t.Fatalf("beta force deny = %+v, want non-fast-forward on refs/heads/beta", ev)
	}

	// Delete is still impossible, integration flag or not.
	if out, err := e.run(betaDir, append(authArgs(intSess.Token), "push", "-q", "origin", "--delete", "beta")...); err == nil {
		t.Fatalf("delete beta must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/beta"); got != betaTip {
		t.Fatalf("delete removed beta: %q", got)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeDeleteDenied) || ev.Scope != "refs/heads/beta" {
		t.Fatalf("beta delete deny = %+v, want delete-denied on refs/heads/beta", ev)
	}

	// Each integration push is audited against its explicit target.
	wantAllow := map[string]string{MergeRefOKXCrawlFull: "merge", MergeRefBeta: "merge"}
	seenAllow := map[string]bool{}
	for _, ev := range e.events() {
		if ev.Event == "use.git" && ev.Decision == "allow" && ev.Op == OpPush {
			if wantType, ok := wantAllow[ev.Scope]; ok {
				seenAllow[ev.Scope] = true
				if ev.GrantType != wantType {
					t.Fatalf("allow row for %s grant_type=%q, want %q: %+v", ev.Scope, ev.GrantType, wantType, ev)
				}
				if ev.TargetRef != ev.Scope {
					t.Fatalf("allow row for %s has wrong target_ref: %+v", ev.Scope, ev)
				}
			}
			if ev.Scope == "refs/heads/main" {
				t.Fatalf("main must never have an allow row: %+v", ev)
			}
		}
	}
	for ref := range wantAllow {
		if !seenAllow[ref] {
			t.Fatalf("audit missing allow row for %s: %+v", ref, e.events())
		}
	}
	for _, tok := range []string{noFlagSess.Token, intSess.Token} {
		assertNoSecrets(t, e.auditFn, tok, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
	}
}
