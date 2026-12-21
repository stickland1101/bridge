package credbroker

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/testsock"
)

// shortSocketDir returns a short directory for unix socket files. A socket
// path must fit sockaddr_un.sun_path (107 bytes on Linux), but t.TempDir()
// honours $TMPDIR, which may itself be longer than that — net.Listen then
// fails with "bind: invalid argument" through no fault of the code under
// test. Regular files (audit logs, stores) stay in t.TempDir(); only socket
// paths need the short prefix, so tests put sockets here and everything
// else in t.TempDir().
func shortSocketDir(t *testing.T) string {
	t.Helper()
	return testsock.Dir(t, "b-sock-")
}

// newDispatchHarness starts the real admin plane on a unix socket, so the tests
// exercise the same issue/renew/revoke path acp-remote uses (no direct Store
// shortcut).
func newDispatchHarness(t *testing.T) (*AdminClient, *Store, *AuditLog, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	auditPath := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(shortSocketDir(t), "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: NewServer(store, audit, map[string]Entry{}).AdminHandler()}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() {
		_ = hs.Close()
		_ = ln.Close()
	})
	return NewAdminClient(sock), store, audit, auditPath
}

func dispatchSpec() DispatchSpec {
	return DispatchSpec{
		Trace: "tr-dispatch", Session: "sess-1", Lane: "lane-1", Backend: "colab",
		Lease: "lease-1", Repo: "owner/demo.git", TTL: 30 * time.Minute, MaxTTL: 8 * time.Hour,
		Grants: []Grant{{
			Entry: "git/github", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/fix/*", "refs/heads/feat/*"},
			RefDeny:  []string{"refs/heads/beta", "refs/heads/main"},
		}},
	}
}

func TestDispatchIssueBindsSettlesAndAudits(t *testing.T) {
	client, store, _, auditPath := newDispatchHarness(t)
	const upstreamPlaceholder = "upstream-secret-value-1234567890"

	h, err := client.Issue(context.Background(), dispatchSpec())
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if !strings.HasPrefix(h.Token, TokenPrefixGit) {
		t.Fatalf("token prefix: %q", h.Token)
	}
	if h.ID == "" || h.Lane != "lane-1" || h.Lease != "lease-1" || h.Backend != "colab" || h.Repo != "owner/demo.git" {
		t.Fatalf("bindings not carried: %+v", h)
	}
	if d := h.MaxExpiresAt.Sub(time.Now()); d <= 0 || d >= 24*time.Hour {
		t.Fatalf("max expiry %s must be positive and below 24h", d)
	}
	cap, err := store.Lookup(h.Token)
	if err != nil {
		t.Fatal(err)
	}
	if cap.Trace != "tr-dispatch" || cap.Lane != "lane-1" || cap.Backend != "colab" || cap.Lease != "lease-1" {
		t.Fatalf("store record lost bindings: %+v", cap)
	}
	if len(cap.Grants) != 1 || cap.Grants[0].Entry != "git/github" ||
		!containsOp(cap.Grants[0].Ops, OpPush) || len(cap.Grants[0].RefAllow) != 2 {
		t.Fatalf("store record lost grants: %+v", cap.Grants)
	}
	if d := cap.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, "refs/heads/fix/x"); d != nil {
		t.Fatalf("fix branch should be allowed: %v", d)
	}
	for _, ref := range []string{"refs/heads/beta", "refs/heads/main"} {
		if d := cap.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, ref); d == nil || d.Code != CodeProtectedRef {
			t.Fatalf("%s must be protected, got %+v", ref, d)
		}
	}
	if d := cap.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, "refs/heads/release/x"); d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("out-of-scope branch must be denied, got %+v", d)
	}
	if d := cap.Authorize(time.Now(), "git/other", "owner/demo.git", OpFetch, ""); d == nil || d.Code != CodeEntryNotAllowed {
		t.Fatalf("other entry must be denied, got %+v", d)
	}

	// The lane environment carries the capability and no upstream value.
	env := strings.Join(DispatchEnv(h.Token, "https://cred.example/v1", h.Lane, h.ID, h.ExpiresAt, h.MaxExpiresAt), "\n")
	if !strings.Contains(env, EnvCredToken+"="+h.Token) || !strings.Contains(env, EnvCredURL+"=https://cred.example/v1") {
		t.Fatalf("capability env missing: %s", env)
	}
	if strings.Contains(env, upstreamPlaceholder) || strings.Contains(env, "github_pat_") {
		t.Fatalf("lane env leaked an upstream credential: %s", env)
	}

	// Settlement revokes immediately; a second settle is an idempotent no-op.
	if err := h.Settle("turn-end"); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if err := h.Settle("turn-end"); err != nil {
		t.Fatalf("second settle must be idempotent: %v", err)
	}
	if _, d := store.Authorize(h.Token, "git/github", "owner/demo.git", OpPush, "refs/heads/fix/x"); d == nil || d.Code != CodeTokenRevoked {
		t.Fatalf("use after settle must be revoked, got %+v", d)
	}

	assertNoSecrets(t, auditPath, h.Token, upstreamPlaceholder)
	evs := eventsAt(t, auditPath)
	var issue, revoke bool
	for _, ev := range evs {
		if ev.Event == "cap.issue" && ev.TokenID == h.ID && ev.Lane == "lane-1" {
			issue = true
		}
		if ev.Event == "cap.revoke" && ev.TokenID == h.ID {
			revoke = true
		}
	}
	if !issue || !revoke {
		t.Fatalf("audit missing issue/revoke rows: %+v", evs)
	}
}

func TestDispatchExpiryAndRenewCap(t *testing.T) {
	client, store, _, _ := newDispatchHarness(t)

	// Expiry is derived from the store clock; no explicit revoke is needed.
	spec := dispatchSpec()
	spec.TTL = time.Minute
	spec.MaxTTL = 2 * time.Minute
	h, err := client.Issue(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	store.SetClock(func() time.Time { return base.Add(2 * time.Minute) })
	if d := h.closed; d {
		t.Fatal("handle should still be open")
	}
	cap, _ := store.Lookup(h.Token)
	if d := cap.Authorize(base.Add(2*time.Minute), "git/github", "owner/demo.git", OpFetch, ""); d == nil || d.Code != CodeTokenExpired {
		t.Fatalf("expired token must be denied, got %+v", d)
	}

	// Sliding renewal cannot pass max_exp, and the absolute ceiling is <24h.
	store.SetClock(time.Now)
	h2, err := client.Issue(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h2.Renew(time.Minute); err != nil {
		t.Fatalf("first renew inside max_exp should succeed: %v", err)
	}
	if _, err := h2.Renew(2 * time.Minute); err == nil {
		t.Fatal("renew past max_exp must fail")
	}
	if MaxTokenLife >= 24*time.Hour {
		t.Fatalf("MaxTokenLife %s must stay below 24h", MaxTokenLife)
	}
}

func TestVerifyDispatchChecksLiveBinding(t *testing.T) {
	client, store, _, _ := newDispatchHarness(t)
	ctx := context.Background()
	spec := dispatchSpec()
	h, err := client.Issue(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.VerifyDispatch(ctx, h, spec); err != nil {
		t.Fatalf("verify fresh capability: %v", err)
	}
	wrong := spec
	wrong.Repo = "owner/other"
	if err := client.VerifyDispatch(ctx, h, wrong); !isDenialCode(err, CodeRepoNotAllowed) {
		t.Fatalf("verify wrong repository: %v", err)
	}
	store.SetClock(func() time.Time { return h.ExpiresAt.Add(time.Second) })
	if err := client.VerifyDispatch(ctx, h, spec); !isClientCode(err, CodeTokenExpired) {
		t.Fatalf("verify broker-expired capability: %v", err)
	}
	store.SetClock(time.Now)
	// Revoke through the broker, leaving the runner's candidate metadata intact.
	if err := client.Revoke(h.Token, "test-lease-end"); err != nil {
		t.Fatal(err)
	}
	if err := h.CheckBinding(spec); err != nil {
		t.Fatalf("local coordinates should still look valid: %v", err)
	}
	if err := client.VerifyDispatch(ctx, h, spec); !isClientCode(err, CodeTokenRevoked) {
		t.Fatalf("verify broker-revoked capability: %v", err)
	}
}

func TestDispatchDeclarationRestrictions(t *testing.T) {
	base := dispatchSpec()
	cases := map[string]func(*DispatchSpec){
		"force":  func(s *DispatchSpec) { s.Grants[0].Force = true },
		"delete": func(s *DispatchSpec) { s.Grants[0].Delete = true },
		"no branch pattern": func(s *DispatchSpec) {
			s.Grants[0].RefAllow = nil
		},
		"protected pattern": func(s *DispatchSpec) {
			s.Grants[0].RefAllow = []string{"refs/heads/beta"}
		},
		"integration flag": func(s *DispatchSpec) {
			s.Grants[0].AllowIntegration = true
		},
		"merge main": func(s *DispatchSpec) {
			s.Grants[0].MergeRef = "refs/heads/main"
		},
		"merge master": func(s *DispatchSpec) {
			s.Grants[0].MergeRef = "refs/heads/master"
		},
		"merge unbound ref": func(s *DispatchSpec) {
			s.Grants[0].MergeRef = "refs/heads/release/x"
		},
		"merge wildcard repo": func(s *DispatchSpec) {
			s.Grants[0].MergeRef = MergeRefBeta
			s.Repo = "owner/*.git"
		},
		"merge without push": func(s *DispatchSpec) {
			s.Grants[0].MergeRef = MergeRefBeta
			s.Grants[0].RefAllow = nil
			s.Grants[0].Ops = []string{OpFetch}
		},
		"merge with delete": func(s *DispatchSpec) {
			s.Grants[0].MergeRef = MergeRefBeta
			s.Grants[0].Delete = true
		},
		"24h cap": func(s *DispatchSpec) {
			s.MaxTTL = 24 * time.Hour
		},
		"max below ttl": func(s *DispatchSpec) {
			s.TTL = 2 * time.Hour
			s.MaxTTL = time.Hour
		},
		"missing repo":        func(s *DispatchSpec) { s.Repo = "" },
		"owner wildcard repo": func(s *DispatchSpec) { s.Repo = "*/*.git" },
		"traversal repo":      func(s *DispatchSpec) { s.Repo = "owner/../x.git" },
		"empty repo segment":  func(s *DispatchSpec) { s.Repo = "owner//x.git" },
		"mixed kinds": func(s *DispatchSpec) {
			s.Grants = append(s.Grants, Grant{Entry: "ai/x", Ops: []string{OpChat}, Models: []string{"m"}, QuotaRequests: 1})
		},
	}
	for name, mutate := range cases {
		spec := base
		spec.Grants = cloneGrants(base.Grants)
		mutate(&spec)
		if err := spec.Validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

// TestE2EDispatchIssuedCapability proves the dispatch-issued token (not a
// hand-issued store token) is what the lane holds, and that the stage1-3
// policy still denies protected refs, out-of-scope branches, force pushes and
// use after settlement.
func TestE2EDispatchIssuedCapability(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	spec := DispatchSpec{
		Trace: "tr-e2e-dispatch", Lane: "lane-e2e", Backend: "codex", Lease: "lease-e2e",
		Repo: "owner/demo.git", TTL: 30 * time.Minute, MaxTTL: 8 * time.Hour,
		Grants: defaultE2EGrants(),
	}
	in, err := spec.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := e.store.Issue(in)
	if err != nil {
		t.Fatal(err)
	}
	e.token = token

	work := e.clone("work-dispatch")
	e.mustRun(work, "checkout", "-q", "-b", "fix/dispatch")
	e.commit(work, "DISPATCH.md", "dispatch\n", "dispatch change")
	if out, err := e.run(work, append(authArgs(token), "push", "-q", "origin", "HEAD:refs/heads/fix/dispatch")...); err != nil {
		t.Fatalf("dispatch capability should push fix/*: %v\n%s", err, out)
	}

	for _, ref := range []string{"refs/heads/beta", "refs/heads/main"} {
		e.commit(work, "DENY.md", ref+"\n", "denied "+ref)
		out, err := e.run(work, append(authArgs(token), "push", "-q", "origin", "HEAD:"+ref)...)
		if err == nil {
			t.Fatalf("push to %s must fail:\n%s", ref, out)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) {
			t.Fatalf("%s: want protected-ref, got %+v", ref, ev)
		}
	}

	e.commit(work, "RELEASE.md", "release\n", "release")
	if out, err := e.run(work, append(authArgs(token), "push", "-q", "origin", "HEAD:refs/heads/release/x")...); err == nil {
		t.Fatalf("out-of-scope branch must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeScopeExceeded) {
		t.Fatalf("want scope-exceeded, got %+v", ev)
	}

	// Force: move fix/dispatch to a non-descendant commit and push --force.
	before := e.bareRev("refs/heads/fix/dispatch")
	e.fetch(work)
	e.mustRun(work, "checkout", "-q", "-B", "fix/dispatch", "origin/fix/dispatch")
	e.mustRun(work, "reset", "-q", "--hard", "origin/main")
	e.commit(work, "FORCED.md", "forced\n", "forced")
	if out, err := e.run(work, append(authArgs(token), "push", "-q", "--force", "origin", "HEAD:refs/heads/fix/dispatch")...); err == nil {
		t.Fatalf("force push must fail:\n%s", out)
	}
	if after := e.bareRev("refs/heads/fix/dispatch"); after != before {
		t.Fatalf("force push moved the remote ref: %s -> %s", before, after)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeNonFastForward) {
		t.Fatalf("want non-fast-forward, got %+v", ev)
	}

	// Settlement (or a lost lane) revokes; the same token is then unusable.
	if _, err := e.store.Revoke(token, "dispatch-settle"); err != nil {
		t.Fatal(err)
	}
	out, err := e.run(work, append(authArgs(token), "ls-remote", "origin")...)
	if err == nil {
		t.Fatalf("use after revoke must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeTokenRevoked) {
		t.Fatalf("want token-revoked, got %+v", ev)
	}

	upstream := os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN")
	env := strings.Join(DispatchEnv(token, "https://cred.example/v1", spec.Lane, "id", time.Now().Add(time.Minute), time.Now().Add(time.Hour)), "\n")
	if upstream != "" && strings.Contains(env, upstream) {
		t.Fatal("lane env contains the upstream credential")
	}
	assertNoSecrets(t, e.auditFn, token, upstream)
}

// TestDispatchMergeGrantIssueAndAuthorize exercises the real admin socket for
// the explicit merge grant: bound repo beta is writable, main/master, other
// repos and unbound refs stay denied, and expiry/revocation still close it.
func TestDispatchMergeGrantIssueAndAuthorize(t *testing.T) {
	client, store, _, auditPath := newDispatchHarness(t)
	spec := dispatchSpec()
	spec.Grants = []Grant{{
		Entry: "git/github", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"},
		MergeRef: MergeRefBeta,
	}}
	h, err := client.Issue(context.Background(), spec)
	if err != nil {
		t.Fatalf("issue merge grant: %v", err)
	}
	cap, err := store.Lookup(h.Token)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"refs/heads/beta", "refs/heads/fix/x"} {
		if d := cap.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, ref); d != nil {
			t.Fatalf("merge grant should allow %s: %+v", ref, d)
		}
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/master"} {
		if d := cap.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, ref); d == nil || d.Code != CodeProtectedRef {
			t.Fatalf("merge grant must deny %s: %+v", ref, d)
		}
	}
	for ref, want := range map[string]DenialCode{MergeRefOKXCrawlFull: CodeProtectedRef, "refs/heads/release/x": CodeScopeExceeded} {
		if d := cap.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, ref); d == nil || d.Code != want {
			t.Fatalf("unbound ref %s must be %s: %+v", ref, want, d)
		}
	}
	if d := cap.Authorize(time.Now(), "git/github", "other/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("other-repo beta must be repo-not-allowed: %+v", d)
	}

	// Merge-only grant (no normal ref_allow): beta works, fix/* is unbound.
	specOnly := dispatchSpec()
	specOnly.Grants = []Grant{{
		Entry: "git/github", Ops: []string{OpPush}, MergeRef: MergeRefOKXCrawlFull,
	}}
	h2, err := client.Issue(context.Background(), specOnly)
	if err != nil {
		t.Fatalf("issue merge-only grant: %v", err)
	}
	cap2, _ := store.Lookup(h2.Token)
	if d := cap2.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, MergeRefOKXCrawlFull); d != nil {
		t.Fatalf("okx merge target must be allowed: %+v", d)
	}
	if d := cap2.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, MergeRefBeta); d == nil || d.Code != CodeProtectedRef {
		t.Fatalf("beta on crawl-bound grant must be protected: %+v", d)
	}
	if d := cap2.Authorize(time.Now(), "git/github", "owner/demo.git", OpPush, "refs/heads/fix/x"); d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("merge-only unbound fix must be scope-exceeded: %+v", d)
	}

	// Audit issue rows carry the grant coordinate and no plaintext token.
	assertNoSecrets(t, auditPath, h.Token, h2.Token)
	var sawBeta, sawOKX bool
	for _, ev := range eventsAt(t, auditPath) {
		if ev.Event != "cap.issue" {
			continue
		}
		if ev.TokenID == h.ID {
			sawBeta = ev.GrantType == "merge" && ev.TargetRef == MergeRefBeta
		}
		if ev.TokenID == h2.ID {
			sawOKX = ev.GrantType == "merge" && ev.TargetRef == MergeRefOKXCrawlFull
		}
	}
	if !sawBeta || !sawOKX {
		t.Fatalf("audit missing merge grant coordinates: beta=%v okx=%v events=%+v", sawBeta, sawOKX, eventsAt(t, auditPath))
	}

	// Expiry and revocation apply to merge grants exactly as to normal ones.
	base := time.Now()
	store.SetClock(func() time.Time { return base.Add(2 * time.Hour) })
	if _, d := store.Authorize(h.Token, "git/github", "owner/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeTokenExpired {
		t.Fatalf("expired merge grant must be denied: %+v", d)
	}
	store.SetClock(time.Now)
	if _, err := store.Revoke(h.Token, "merge-settle"); err != nil {
		t.Fatal(err)
	}
	if _, d := store.Authorize(h.Token, "git/github", "owner/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeTokenRevoked {
		t.Fatalf("revoked merge grant must be denied: %+v", d)
	}
}

// TestE2EDispatchMergeGrant is the local-bare-upstream acceptance push: the
// explicit merge grant fast-forwards beta, while main, force and delete stay
// denied and audit records the merge coordinate without a plaintext secret.
func TestE2EDispatchMergeGrant(t *testing.T) {
	mergeGrants := []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"},
		MergeRef: MergeRefBeta,
	}}
	e := newE2E(t, mergeGrants)
	work := e.clone("work-merge")
	e.commit(work, "MERGE.md", "merge\n", "merge change")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/beta")...); err != nil {
		t.Fatalf("merge grant beta push failed: %v\n%s", err, out)
	}
	betaTip := e.bareRev("refs/heads/beta")
	if betaTip == "" {
		t.Fatal("merge push did not update beta")
	}

	// main stays protected on the same bound repo.
	e.commit(work, "MAIN.md", "main\n", "main change")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/main")...); err == nil {
		t.Fatalf("merge grant main push must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) || ev.Scope != "refs/heads/main" {
		t.Fatalf("main deny = %+v, want protected-ref on main", ev)
	}

	// Force and delete on beta stay denied.
	e.mustRun(work, "reset", "-q", "--hard", "origin/main")
	e.commit(work, "FORCED.md", "forced\n", "forced")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "--force", "origin", "HEAD:refs/heads/beta")...); err == nil {
		t.Fatalf("merge grant force beta push must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/beta"); got != betaTip {
		t.Fatalf("force moved beta: %s != %s", got, betaTip)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeNonFastForward) || ev.Scope != "refs/heads/beta" {
		t.Fatalf("force deny = %+v, want non-fast-forward on beta", ev)
	}
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "beta")...); err == nil {
		t.Fatalf("merge grant delete beta must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/beta"); got != betaTip {
		t.Fatalf("delete moved beta: %q", got)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeDeleteDenied) || ev.Scope != "refs/heads/beta" {
		t.Fatalf("delete deny = %+v, want delete-denied on beta", ev)
	}

	// Other repo beta is refused at the authorization gate.
	if d := e.cap.Authorize(time.Now(), "git/test", "other/demo.git", OpPush, "refs/heads/beta"); d == nil || d.Code != CodeRepoNotAllowed {
		t.Fatalf("other-repo beta = %+v, want repo-not-allowed", d)
	}

	// Audit allow row carries grant_type=merge + target_ref=beta and no token.
	var sawMergeAllow bool
	for _, ev := range e.events() {
		if ev.Event == "use.git" && ev.Decision == "allow" && ev.Op == OpPush && ev.Scope == "refs/heads/beta" {
			if ev.GrantType != "merge" || ev.TargetRef != "refs/heads/beta" {
				t.Fatalf("beta allow audit coordinate wrong: %+v", ev)
			}
			sawMergeAllow = true
		}
	}
	if !sawMergeAllow {
		t.Fatalf("audit missing merge beta allow row: %+v", e.events())
	}
	assertNoSecrets(t, e.auditFn, e.token, "upstream-secret-value-1234567890")
}
