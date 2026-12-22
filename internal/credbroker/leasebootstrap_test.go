package credbroker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// leaseFixture is the smallest admin-plane setup: a store, an audit file and a
// server with the Stage6 routes explicitly enabled.
type leaseFixture struct {
	store   *Store
	audit   *AuditLog
	auditFn string
	srv     *Server
	admin   *httptest.Server
	client  *LeaseClient
	entries map[string]Entry
}

func newLeaseFixture(t *testing.T, enable bool) *leaseFixture {
	t.Helper()
	return newLeaseFixtureFrom(t, enable, "")
}

func newLeaseFixtureFrom(t *testing.T, enable bool, storePath string) *leaseFixture {
	t.Helper()
	store, err := OpenStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	auditFn := filepath.Join(t.TempDir(), "state", "audit.jsonl")
	audit, err := OpenAuditLog(auditFn)
	if err != nil {
		t.Fatal(err)
	}
	audit.AddSecret(bundleTestSecret)
	entries := map[string]Entry{
		"git/test": {Name: "git/test", Upstream: "http://127.0.0.1:1", Username: "x-access-token", TokenEnv: "LEASE_TEST_UPSTREAM_TOKEN"},
		"ai/test":  {Name: "ai/test", Kind: KindAI, Upstream: "http://127.0.0.1:1", TokenEnv: "LEASE_TEST_AI_TOKEN"},
	}
	srv := NewServer(store, audit, entries)
	if enable {
		srv.EnableLeaseBootstrap()
	}
	admin := httptest.NewServer(srv.AdminHandler())
	t.Cleanup(admin.Close)
	f := &leaseFixture{store: store, audit: audit, auditFn: auditFn, srv: srv, admin: admin, entries: entries}
	f.client = newLeaseClientForURL(admin.URL, nil)
	return f
}

func leaseTestSpec() LeaseSpec {
	return LeaseSpec{
		Trace: "tr-lease", Session: "sess-lease", Lane: "lane-6", Backend: "colab-d",
		Lease: "lease-6", Repo: "owner/demo.git",
		TTL: 10 * time.Minute, MaxTTL: 30 * time.Minute,
		RenewInterval: time.Minute, MaxRenews: 3,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/fix/*"},
			RefDeny:  []string{"refs/heads/main", "refs/heads/beta"},
		}},
	}
}

// TestLeaseBootstrapOffByDefault pins the zero-behaviour guarantee: with the
// plane not enabled, the admin routes do not exist and no capability can be
// minted for a lease.
func TestLeaseBootstrapOffByDefault(t *testing.T) {
	f := newLeaseFixture(t, false)
	resp, err := http.Post(f.admin.URL+"/v1/lease/bootstrap", "application/json",
		strings.NewReader(`{"lease":"lease-6","lane":"lane-6"}`))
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
	if f.srv.Lease != nil {
		t.Fatal("Server.Lease must stay nil unless EnableLeaseBootstrap was called")
	}
	// The data plane never grows a lease route: /v1/lease/* is admin-only.
	data := httptest.NewServer(f.srv.DataHandler())
	defer data.Close()
	if resp, err := http.Post(data.URL+"/v1/lease/bootstrap", "application/json", nil); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("data plane lease route returned %d, want 404", resp.StatusCode)
		}
	}
}

func TestLeaseBootstrapConfigDefaultOff(t *testing.T) {
	var c Config
	if c.LeaseBootstrap {
		t.Fatal("LeaseBootstrap must default to false")
	}
	// A Stage1-5 config without the key keeps loading with the plane off.
	dir := t.TempDir()
	p := filepath.Join(dir, "broker.json")
	raw := `{"admin_socket":"/tmp/x.sock","state_dir":"/tmp/x","entries":[]}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LeaseBootstrap || cfg.BundlePush {
		t.Fatalf("old config enabled new planes: lease=%v bundle=%v", cfg.LeaseBootstrap, cfg.BundlePush)
	}
}

func TestLeaseBootstrapGate(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"", false}, {"off", false}, {"0", false}, {"no", false}, {"false", false},
		{"on", true}, {"1", true}, {"true", true}, {"YES", true},
	} {
		got, err := LeaseBootstrapEnabled(func(string) string { return tc.raw })
		if err != nil {
			t.Fatalf("%q: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("%q: got %v want %v", tc.raw, got, tc.want)
		}
	}
	if _, err := LeaseBootstrapEnabled(func(string) string { return "maybe" }); err == nil {
		t.Fatal("garbage gate value must be an error")
	}
}

func TestLeaseSpecValidation(t *testing.T) {
	entries := map[string]Entry{
		"git/test": {Name: "git/test", Upstream: "http://127.0.0.1:1", TokenEnv: "X"},
		"ai/test":  {Name: "ai/test", Kind: KindAI, Upstream: "http://127.0.0.1:1", TokenEnv: "Y"},
	}
	base := func() LeaseSpec { return leaseTestSpec() }
	cases := []struct {
		name   string
		mutate func(*LeaseSpec)
		want   string
	}{
		{"no-lease", func(s *LeaseSpec) { s.Lease = "" }, "lease binding"},
		{"no-lane", func(s *LeaseSpec) { s.Lane = "" }, "lane binding"},
		{"no-backend", func(s *LeaseSpec) { s.Backend = "" }, "backend binding"},
		{"no-trace", func(s *LeaseSpec) { s.Trace = "" }, "trace binding"},
		{"lease-slash", func(s *LeaseSpec) { s.Lease = "a/b" }, "forbidden character"},
		{"no-grants", func(s *LeaseSpec) { s.Grants = nil }, "no grants"},
		{"no-repo", func(s *LeaseSpec) { s.Repo = "" }, "repo binding"},
		{"traversal-repo", func(s *LeaseSpec) { s.Repo = "owner/../x.git" }, "traversal"},
		{"wildcard-repo", func(s *LeaseSpec) { s.Repo = "owner/*.git" }, "exact single repo"},
		{"owner-wildcard-repo", func(s *LeaseSpec) { s.Repo = "*/*.git" }, "exact single repo"},
		{"empty-repo-segment", func(s *LeaseSpec) { s.Repo = "owner//x.git" }, "exactly owner/repo"},
		{"missing-repo-segment", func(s *LeaseSpec) { s.Repo = "owner/" }, "empty segment"},
		{"extra-repo-segment", func(s *LeaseSpec) { s.Repo = "owner/x.git/extra" }, "exactly owner/repo"},
		{"question-repo-glob", func(s *LeaseSpec) { s.Repo = "owner/x?.git" }, "exact single repo"},
		{"unknown-entry", func(s *LeaseSpec) { s.Grants[0].Entry = "git/other" }, "unknown entry"},
		{"kind-mismatch", func(s *LeaseSpec) { s.Grants[0].Entry = "ai/test" }, "ai entry"},
		{"duplicate-entry", func(s *LeaseSpec) { s.Grants = append(s.Grants, s.Grants[0]) }, "duplicate entry"},
		{"force", func(s *LeaseSpec) { s.Grants[0].Force = true }, "force"},
		{"delete", func(s *LeaseSpec) { s.Grants[0].Delete = true }, "delete"},
		{"push-without-scope", func(s *LeaseSpec) { s.Grants[0].RefAllow = nil }, "needs ref_allow"},
		{"integration-branch", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/beta"} }, "protected branch"},
		{"main-branch", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/main"} }, "protected branch"},
		{"full-wildcard", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/*"} }, "full wildcard"},
		{"outside-prefix", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/release/team/*"} }, "scope-exceeded"},
		{"investigate-prefix", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/investigate/*"} }, "scope-exceeded"},
		{"unbound-crawl-target", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{MergeRefOKXCrawlFull} }, "protected branch"},
		{"short-pattern", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"fix/*"} }, "must start with"},
		{"overbroad-prefix", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/fix*"} }, "scope-exceeded"},
		{"embedded-star", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/fix/*/x"} }, "valid branch"},
		{"double-star", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/fix/**"} }, "valid branch"},
		{"question-glob", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/fix/?"} }, "valid branch"},
		{"empty-component", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/fix//x"} }, "valid branch"},
		{"traversal-ref", func(s *LeaseSpec) { s.Grants[0].RefAllow = []string{"refs/heads/fix/../main"} }, "valid branch"},
		{"deny-extra", func(s *LeaseSpec) { s.Grants[0].RefDeny = append(s.Grants[0].RefDeny, "refs/heads/fix/never") }, ""},
		{"ttl-small", func(s *LeaseSpec) { s.TTL = 30 * time.Second }, "ttl"},
		{"ttl-large", func(s *LeaseSpec) { s.TTL = 5 * time.Hour }, "ttl"},
		{"max-below-ttl", func(s *LeaseSpec) { s.MaxTTL = 5 * time.Minute }, "below ttl"},
		{"max-over-life", func(s *LeaseSpec) { s.MaxTTL = 9 * time.Hour }, "max_ttl"},
		{"interval-small", func(s *LeaseSpec) { s.RenewInterval = 5 * time.Second }, "renew interval"},
		{"interval-over-ttl", func(s *LeaseSpec) { s.RenewInterval = s.TTL }, "shorter than ttl"},
		{"renews-high", func(s *LeaseSpec) { s.MaxRenews = MaxLeaseRenews + 1 }, "max_renews"},
		{"too-many-grants", func(s *LeaseSpec) {
			s.Grants = make([]Grant, MaxLeaseGrants+1)
			for i := range s.Grants {
				s.Grants[i] = Grant{Entry: "git/test", Ops: []string{OpFetch}}
			}
		}, "limit is"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := base()
			tc.mutate(&s)
			err := s.Validate(entries)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("expected acceptance, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected validation error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
	good := base()
	if err := good.Validate(entries); err != nil {
		t.Fatalf("baseline spec must validate: %v", err)
	}
	// Exact and narrower topic patterns are accepted, as is explicit crawl scope.
	for _, allow := range [][]string{
		{"refs/heads/crawl/*", "refs/heads/fix/*", "refs/heads/feat/*"},
		{"refs/heads/fix/team/*"},
		{"refs/heads/fix/mock-*"},
		{"refs/heads/feat/new"},
	} {
		s := base()
		s.Grants[0].RefAllow = allow
		if err := s.Validate(entries); err != nil {
			t.Fatalf("in-scope ref_allow %v must validate: %v", allow, err)
		}
	}
	// Integration refs are accepted only through one explicit allowed target
	// (legacy allow_integration or the explicit merge_ref form), on an exact
	// repo binding, and never for main/master.
	s := base()
	s.Grants[0].AllowIntegration = true
	s.Grants[0].RefAllow = []string{"refs/heads/fix/*", "refs/heads/beta"}
	if err := s.Validate(entries); err != nil {
		t.Fatalf("explicit integration declaration must validate: %v", err)
	}
	s = base()
	s.Grants[0].AllowIntegration = true
	s.Grants[0].RefAllow = []string{"refs/heads/fix/*", "refs/heads/beta", "refs/heads/main"}
	if err := s.Validate(entries); err == nil {
		t.Fatal("integration declaration naming main must be rejected")
	}
	s = base()
	s.Grants[0].MergeRef = MergeRefBeta
	s.Grants[0].RefAllow = []string{"refs/heads/fix/*"}
	if err := s.Validate(entries); err != nil {
		t.Fatalf("explicit merge_ref declaration must validate: %v", err)
	}
	s = base()
	s.Grants[0].MergeRef = MergeRefOKXCrawlFull
	s.Grants[0].RefAllow = nil
	if err := s.Validate(entries); err != nil {
		t.Fatalf("merge_ref-only crawl/full declaration must validate: %v", err)
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/master", "refs/heads/release/x"} {
		s = base()
		s.Grants[0].MergeRef = ref
		s.Grants[0].RefAllow = nil
		if err := s.Validate(entries); err == nil {
			t.Fatalf("merge_ref %q must be rejected", ref)
		}
	}
	s = base()
	s.Grants[0].MergeRef = MergeRefBeta
	s.Grants[0].RefAllow = nil
	s.Repo = "owner/*.git"
	if err := s.Validate(entries); err == nil {
		t.Fatal("merge_ref on a wildcard repo binding must be rejected")
	}
	s = base()
	s.Grants[0].MergeRef = MergeRefBeta
	s.Grants[0].RefAllow = nil
	s.Grants[0].Force = true
	if err := s.Validate(entries); err == nil {
		t.Fatal("merge_ref with force must be rejected")
	}
	s = base()
	s.Grants[0].MergeRef = MergeRefBeta
	s.Grants[0].RefAllow = nil
	s.Grants[0].Delete = true
	if err := s.Validate(entries); err == nil {
		t.Fatal("merge_ref with delete must be rejected")
	}
	s = base()
	s.Grants[0].MergeRef = MergeRefBeta
	s.Grants[0].RefAllow = nil
	s.Grants[0].Ops = []string{OpFetch}
	if err := s.Validate(entries); err == nil {
		t.Fatal("merge_ref without push must be rejected")
	}
	s = base()
	s.Grants[0].AllowIntegration = true
	s.Grants[0].RefAllow = []string{"refs/heads/*"}
	if err := s.Validate(entries); err == nil {
		t.Fatal("allow_integration must not accept the full wildcard")
	}
	s = base()
	s.Grants[0].AllowIntegration = true
	s.Grants[0].Ops = []string{OpFetch}
	s.Grants[0].RefAllow = nil
	if err := s.Validate(entries); err == nil || !strings.Contains(err.Error(), "needs push") {
		t.Fatalf("allow_integration without push err = %v", err)
	}
	// Naming an integration branch in ref_deny is redundant but explicitly
	// safe: it narrows, never widens.
	denied := base()
	denied.Grants[0].RefDeny = []string{"refs/heads/main", "refs/heads/beta", "refs/heads/fix/nope"}
	if err := denied.Validate(entries); err != nil {
		t.Fatalf("ref_deny narrowing must validate: %v", err)
	}
	// nil entries skips only the existence check, not the shape checks.
	if err := base().Validate(nil); err != nil {
		t.Fatalf("nil entries must still accept a well formed spec: %v", err)
	}
}

func TestLeaseBootstrapIssuesBoundCapability(t *testing.T) {
	f := newLeaseFixture(t, true)
	spec := leaseTestSpec()
	sess, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sess.Token, TokenPrefixGit) {
		t.Fatalf("token %q is not a git capability", sess.Token)
	}
	cap := sess.Cap
	if cap.Lease != spec.Lease || cap.Lane != spec.Lane || cap.Backend != spec.Backend {
		t.Fatalf("binding mismatch: %+v", cap)
	}
	if cap.Trace != spec.Trace || cap.Repo != spec.Repo || cap.Kind != KindGit {
		t.Fatalf("identity mismatch: %+v", cap)
	}
	if cap.RenewIntervalS != int(spec.RenewInterval/time.Second) || cap.MaxRenews != spec.MaxRenews {
		t.Fatalf("renewal knobs not persisted: %d/%d", cap.RenewIntervalS, cap.MaxRenews)
	}
	if got := cap.ExpiresAt.Sub(cap.IssuedAt); got > spec.TTL || got < spec.TTL-time.Second {
		t.Fatalf("ttl = %s want ~%s", got, spec.TTL)
	}

	// The store record is authoritative; the client's copy is only a cache.
	rec, err := f.store.Lookup(sess.Token)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Lease != spec.Lease || rec.TokenSHA256 == sess.Token {
		t.Fatalf("store record bad: %+v", rec)
	}

	// The environment carries the token and nothing else.
	env, err := sess.Environment("http://127.0.0.1:18996")
	if err != nil {
		t.Fatal(err)
	}
	if len(env) != 7 {
		t.Fatalf("env has %d pairs, want 7: %v", len(env), env)
	}
	wantKeys := map[string]bool{
		LeaseEnvURL: true, LeaseEnvToken: true, LeaseEnvExpires: true, LeaseEnvMaxExpires: true,
		LeaseEnvID: true, LeaseEnvLane: true, LeaseEnvLease: true,
	}
	for _, kv := range env {
		k := strings.SplitN(kv, "=", 2)[0]
		if !wantKeys[k] {
			t.Fatalf("unexpected env key %q", k)
		}
		delete(wantKeys, k)
		if strings.Contains(kv, bundleTestSecret) {
			t.Fatal("lane environment leaked the upstream secret")
		}
	}
	if len(wantKeys) != 0 {
		t.Fatalf("missing env keys: %v", wantKeys)
	}
	if _, err := LaneEnvironment("ftp://x", sess.Token, cap); err == nil {
		t.Fatal("non-http broker URL must be refused")
	}
	if _, err := LaneEnvironment("http://127.0.0.1:1", "plain-token", cap); err == nil {
		t.Fatal("non-capability token must be refused")
	}
	if _, err := LaneEnvironment("http://127.0.0.1:1", sess.Token, nil); err == nil {
		t.Fatal("nil capability must be refused")
	}
}

func TestLeaseRenewBindingRateAndCap(t *testing.T) {
	f := newLeaseFixture(t, true)
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	f.store.SetClock(func() time.Time { return now })
	spec := leaseTestSpec()
	spec.TTL = 2 * time.Minute
	spec.MaxTTL = 6 * time.Minute
	spec.RenewInterval = 30 * time.Second
	spec.MaxRenews = 2
	sess, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Cap.MaxRenews != 2 {
		t.Fatalf("max_renews = %d want 2", sess.Cap.MaxRenews)
	}

	// Wrong lease / wrong lane are refused before anything else.
	if _, err := f.srv.Lease.Renew(sess.Token, "other-lease", spec.Lane, spec.TTL); !isDenialCode(err, CodeLeaseMismatch) {
		t.Fatalf("wrong lease: %v", err)
	}
	if _, err := f.srv.Lease.Renew(sess.Token, spec.Lease, "other-lane", spec.TTL); !isDenialCode(err, CodeLeaseMismatch) {
		t.Fatalf("wrong lane: %v", err)
	}
	// A renewal inside the interval is rate-limited.
	if _, err := f.srv.Lease.Renew(sess.Token, spec.Lease, spec.Lane, spec.TTL); !isDenialCode(err, CodeRenewTooSoon) {
		t.Fatalf("immediate renew: %v", err)
	}

	now = now.Add(31 * time.Second)
	if err := sess.Renew(context.Background()); err != nil {
		t.Fatalf("first renew: %v", err)
	}
	if sess.Cap.RenewCount != 1 {
		t.Fatalf("renew_count = %d want 1", sess.Cap.RenewCount)
	}
	if !sess.Cap.ExpiresAt.Equal(now.Add(spec.TTL)) {
		t.Fatalf("expiry %s is not now+ttl %s", sess.Cap.ExpiresAt, now.Add(spec.TTL))
	}

	now = now.Add(31 * time.Second)
	if err := sess.Renew(context.Background()); err != nil {
		t.Fatalf("second renew: %v", err)
	}
	now = now.Add(31 * time.Second)
	if err := sess.Renew(context.Background()); !isClientCode(err, CodeRenewCapReached) {
		t.Fatalf("third renew: %v", err)
	}

	// Hard deadline: a fresh lease with a 1m ttl / 2m hard cap cannot slide
	// past the cap even though its renewal-count ceiling is far away.
	now = time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	hard := leaseTestSpec()
	hard.Lease, hard.Lane, hard.Trace = "lease-hard", "lane-hard", "tr-hard"
	hard.TTL = time.Minute
	hard.MaxTTL = 2 * time.Minute
	hard.RenewInterval = 30 * time.Second
	hard.MaxRenews = 4
	hs, err := f.client.Bootstrap(context.Background(), hard)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Second)
	if err := hs.Renew(context.Background()); err != nil {
		t.Fatalf("hard renew 1: %v", err)
	}
	now = now.Add(31 * time.Second) // window would end at +122s, past the +120s cap
	if err := hs.Renew(context.Background()); !isClientCode(err, CodeRenewCapReached) {
		t.Fatalf("hard cap renew: %v", err)
	}
}

func TestLeaseRenewAfterExpiryAndRevoke(t *testing.T) {
	f := newLeaseFixture(t, true)
	now := time.Now().UTC()
	f.store.SetClock(func() time.Time { return now })
	spec := leaseTestSpec()
	sess, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(spec.TTL + time.Minute)
	if err := sess.Renew(context.Background()); !isClientCode(err, CodeTokenExpired) {
		t.Fatalf("renew after expiry: %v", err)
	}

	other := spec
	other.Lease, other.Trace = "lease-rev", "tr-rev"
	revSess, err := f.client.Bootstrap(context.Background(), other)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := revSess.End(context.Background(), "test-end"); err != nil || n != 1 {
		t.Fatalf("end revoked=%d err=%v", n, err)
	}
	if err := revSess.Renew(context.Background()); !isClientCode(err, CodeTokenRevoked) {
		t.Fatalf("renew after revoke: %v", err)
	}
	// Ending twice is a no-op, not an error.
	if n, err := revSess.End(context.Background(), "test-end"); err != nil || n != 0 {
		t.Fatalf("second end revoked=%d err=%v", n, err)
	}
}

func TestLeaseEndScopesToLeaseAndLane(t *testing.T) {
	f := newLeaseFixture(t, true)
	a := leaseTestSpec()
	a.Lease, a.Lane, a.Trace = "lease-a", "lane-a", "tr-a"
	b := a
	b.Lease, b.Lane, b.Trace = "lease-b", "lane-b", "tr-b"
	sa, err := f.client.Bootstrap(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := f.client.Bootstrap(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	// A lane mismatch ends nothing: a lease host cannot revoke another lane's
	// capability by guessing the lease id.
	if n, err := f.srv.Lease.End("lease-a", "lane-b", "wrong-lane"); err != nil || n != 0 {
		t.Fatalf("wrong-lane end revoked=%d err=%v", n, err)
	}
	if rec, err := f.store.Lookup(sa.Token); err != nil || rec.Status != StatusActive {
		t.Fatalf("lease-a token was revoked by a foreign lane: %+v", rec)
	}
	if n, err := f.srv.Lease.End("lease-a", "lane-a", "lease-dead"); err != nil || n != 1 {
		t.Fatalf("end lease-a revoked=%d err=%v", n, err)
	}
	if rec, err := f.store.Lookup(sb.Token); err != nil || rec.Status != StatusActive {
		t.Fatalf("lease-b token must survive lease-a end: %+v", rec)
	}
	// A lease-wide end (no lane) still revokes everything of that lease.
	if n, err := f.srv.Lease.End("lease-b", "", "watchdog"); err != nil || n != 1 {
		t.Fatalf("lease-wide end revoked=%d err=%v", n, err)
	}
}

func TestLeaseBootstrapAuditHasNoSecrets(t *testing.T) {
	f := newLeaseFixture(t, true)
	spec := leaseTestSpec()
	sess, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Renew(context.Background()); err == nil {
		t.Fatal("immediate renew should have been rate-limited")
	}
	now := time.Now().UTC().Add(2 * time.Minute)
	f.store.SetClock(func() time.Time { return now })
	if err := sess.Renew(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.End(context.Background(), "done"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(f.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, sess.Token) {
		t.Fatal("audit log contains the plaintext capability token")
	}
	if strings.Contains(text, bundleTestSecret) {
		t.Fatal("audit log contains the upstream secret")
	}
	if strings.Contains(text, "cbt_") || strings.Contains(text, "cbk_") || strings.Contains(text, "cba_") {
		t.Fatal("audit log contains a token-shaped string")
	}
	for _, ev := range []string{"cap.bootstrap", "cap.renew", "cap.end"} {
		if !strings.Contains(text, `"event":"`+ev+`"`) {
			t.Fatalf("audit log has no %s row", ev)
		}
	}
	var rows []Event
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("audit line is not JSON: %v", err)
		}
		rows = append(rows, ev)
	}
	found := false
	for _, ev := range rows {
		if ev.Event == "cap.renew" && ev.Decision == "deny" {
			if ev.Code != string(CodeRenewTooSoon) {
				t.Fatalf("rate-limited renew audited as %q", ev.Code)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("rate-limited renewal was not audited")
	}
}

// TestLeaseBootstrapBundleFlow is the end-to-end mock lease bootstrap:
// bootstrap over the admin socket, fetch/push through the relay with the
// lease capability, land a fix/* branch through the Stage5 bundle plane, and
// verify the same push is refused after the lease ends.
func TestLeaseBootstrapBundleFlow(t *testing.T) {
	requireGit(t)
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	// The fixture's own tokens are irrelevant here; the lease plane mints the
	// only token this test uses.
	f.server.EnableLeaseBootstrap()
	admin := httptest.NewServer(f.server.AdminHandler())
	defer admin.Close()
	client := newLeaseClientForURL(admin.URL, nil)

	spec := LeaseSpec{
		Trace: "tr-mock", Session: "sess-mock", Lane: "lane-mock", Backend: "colab-mock",
		Lease: "lease-mock", Repo: "owner/demo.git",
		TTL: 5 * time.Minute, MaxTTL: 20 * time.Minute, RenewInterval: time.Minute, MaxRenews: 4,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/fix/*"},
			RefDeny:  []string{"refs/heads/main", "refs/heads/beta"},
		}},
	}
	sess, err := client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	env, err := sess.Environment(f.server.entries["git/test"].Upstream)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range env {
		if strings.Contains(kv, bundleTestSecret) {
			t.Fatal("lane env leaked the upstream secret")
		}
	}

	// The lane's only channel is the relay; it holds the capability, not a PAT.
	dir := filepath.Join(t.TempDir(), "lane-mock")
	f.mustRun("", append(authArgs(sess.Token), "clone", "-q",
		f.relay.URL+"/v1/git/git%2Ftest/owner/demo.git", dir)...)
	f.mustRun(dir, "checkout", "-q", "-b", "fix/mock-lease")
	f.mustRun(dir, "config", "user.email", "mock@controller.invalid")
	f.mustRun(dir, "config", "user.name", "mock")
	if err := os.WriteFile(filepath.Join(dir, "mock.txt"), []byte("mock\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mustRun(dir, "add", ".")
	f.mustRun(dir, "commit", "-q", "-m", "mock lease commit")
	bundlePath := filepath.Join(dir, "mock.bundle")
	f.mustRun(dir, "bundle", "create", "-q", bundlePath, "fix/mock-lease")
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}

	// A foreign lane cannot redeem the capability on the bundle plane.
	if status, body, _ := f.rawPush(sess.Token, "refs/heads/fix/mock-lease", "lane-other", nil, bundle, "owner/demo.git"); status != http.StatusForbidden {
		t.Fatalf("foreign lane push: status=%d body=%s", status, body)
	}
	// An integration branch is refused even with a valid lease capability.
	if status, body, _ := f.rawPush(sess.Token, "refs/heads/beta", spec.Lane, nil, bundle, "owner/demo.git"); status != http.StatusForbidden {
		t.Fatalf("beta push: status=%d body=%s", status, body)
	}
	// The mock bootstrap push succeeds end to end.
	status, body, _ := f.rawPush(sess.Token, "refs/heads/fix/mock-lease", spec.Lane, nil, bundle, "owner/demo.git")
	if status != http.StatusOK {
		t.Fatalf("bundle push: status=%d body=%s", status, body)
	}
	if got := f.upstreamHead("refs/heads/fix/mock-lease"); got == "" {
		t.Fatal("upstream has no fix/mock-lease head after the delegated push")
	}

	// Lease end revokes the capability; the very same push is now refused.
	n, err := sess.End(context.Background(), "lease-end")
	if err != nil || n != 1 {
		t.Fatalf("end revoked=%d err=%v", n, err)
	}
	status, body, _ = f.rawPush(sess.Token, "refs/heads/fix/mock-lease-2", spec.Lane, nil, bundle, "owner/demo.git")
	if status != http.StatusUnauthorized {
		t.Fatalf("push after lease end: status=%d body=%s", status, body)
	}
	if !strings.Contains(string(body), string(CodeTokenRevoked)) {
		t.Fatalf("expected token-revoked, got %s", body)
	}
	assertNoSecretInAudit(t, f.auditFn, bundle)
	if raw, err := os.ReadFile(f.auditFn); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(raw), sess.Token) {
		t.Fatal("audit log contains the lease capability token")
	}
}

// TestUnixSocketPathTooLongRefused pins the sun_path guard: a socket path
// over 107 bytes can never be bound or dialed on Linux, so config
// validation and the lease client must refuse it up front with a message
// naming the limit, not surface an opaque bind/dial failure later. This is
// the production counterpart of shortSocketDir in the tests.
func TestUnixSocketPathTooLongRefused(t *testing.T) {
	long := "/tmp/" + strings.Repeat("a", maxUnixSocketPathLen) + ".sock"
	if err := checkUnixSocketPath(long); err == nil || !strings.Contains(err.Error(), "sun_path") {
		t.Fatalf("over-long socket path must be refused naming sun_path, got %v", err)
	}
	atLimit := "/" + strings.Repeat("a", maxUnixSocketPathLen-1)
	if err := checkUnixSocketPath(atLimit); err != nil {
		t.Fatalf("path at the %d-byte limit must be accepted: %v", maxUnixSocketPathLen, err)
	}
	if _, err := NewLeaseClient(long); err == nil || !strings.Contains(err.Error(), "sun_path") {
		t.Fatalf("NewLeaseClient must refuse an over-long path up front, got %v", err)
	}
	cfg := &Config{AdminSocket: long, StateDir: "/tmp/state"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "sun_path") {
		t.Fatalf("Config.Validate must refuse an over-long admin socket, got %v", err)
	}
	cfg.AdminSocket = "/tmp/a.sock"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("short admin socket must validate: %v", err)
	}
}

func TestLeaseClientSocketChecks(t *testing.T) {
	// Short dir: the real socket below must fit sun_path even when $TMPDIR
	// is too long for it (see shortSocketDir).
	dir := shortSocketDir(t)

	if _, err := NewLeaseClient(""); err == nil {
		t.Fatal("empty socket must be refused")
	}
	if _, err := NewLeaseClient("relative.sock"); err == nil {
		t.Fatal("relative socket must be refused")
	}
	if _, err := NewLeaseClient(filepath.Join(dir, "missing.sock")); err == nil {
		t.Fatal("missing socket must be refused")
	}

	// Regular file: refused even with 0600.
	reg := filepath.Join(dir, "file.sock")
	if err := os.WriteFile(reg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLeaseClient(reg); err == nil {
		t.Fatal("regular file must be refused")
	}

	// Real socket, but too permissive: refused.
	loose := filepath.Join(dir, "loose.sock")
	ln, err := net.Listen("unix", loose)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	defer ln.Close()
	if err := os.Chmod(loose, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLeaseClient(loose); err == nil {
		t.Fatal("0666 socket must be refused")
	}
	if err := os.Chmod(loose, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewLeaseClient(loose)
	if err != nil {
		t.Fatalf("0600 socket must be accepted: %v", err)
	}
	if c.socket != loose {
		t.Fatalf("socket = %q want %q", c.socket, loose)
	}
}

// TestWaitLeaseClientWaitsForStartupOrder is the startup-race fixture: the
// admin socket does not exist when the lease host starts. NewLeaseClient fails
// immediately (the old behaviour); WaitLeaseClient must keep polling and
// return a usable client once the broker binds the socket.
func TestWaitLeaseClientWaitsForStartupOrder(t *testing.T) {
	sock := filepath.Join(shortSocketDir(t), "late-admin.sock")
	lnCh := make(chan net.Listener, 1)
	go func() {
		time.Sleep(150 * time.Millisecond)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			lnCh <- nil
			return
		}
		_ = os.Chmod(sock, 0o600)
		lnCh <- ln
	}()
	start := time.Now()
	client, err := WaitLeaseClient(context.Background(), sock, 3*time.Second, 20*time.Millisecond)
	elapsed := time.Since(start)
	ln := <-lnCh
	if ln != nil {
		defer ln.Close()
	}
	if err != nil {
		t.Fatalf("WaitLeaseClient: %v", err)
	}
	if client == nil || client.socket != sock {
		t.Fatalf("client = %+v, want socket %s", client, sock)
	}
	if elapsed < 100*time.Millisecond {
		t.Fatalf("returned after %s, before the socket existed", elapsed)
	}
}

// TestWaitLeaseClientWaitsForChmod covers the bind->chmod window: the broker
// creates the socket and only then makes it 0600. The wait must never accept
// the loose mode, but it must not treat that short window as fatal either.
func TestWaitLeaseClientWaitsForChmod(t *testing.T) {
	sock := filepath.Join(shortSocketDir(t), "chmod-admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	defer ln.Close()
	if err := os.Chmod(sock, 0o666); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = os.Chmod(sock, 0o600)
	}()
	if _, err := WaitLeaseClient(context.Background(), sock, 2*time.Second, 20*time.Millisecond); err != nil {
		t.Fatalf("WaitLeaseClient after chmod: %v", err)
	}
}

func TestWaitLeaseClientFailsFastOnNonSocket(t *testing.T) {
	dir := shortSocketDir(t)
	reg := filepath.Join(dir, "regular.sock")
	if err := os.WriteFile(reg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := WaitLeaseClient(context.Background(), reg, 5*time.Second, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "not a unix socket") {
		t.Fatalf("regular file err = %v, want not-a-unix-socket", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("regular file waited %s instead of failing fast", elapsed)
	}
}

func TestWaitLeaseClientDeadline(t *testing.T) {
	sock := filepath.Join(shortSocketDir(t), "never-admin.sock")
	start := time.Now()
	_, err := WaitLeaseClient(context.Background(), sock, 120*time.Millisecond, 20*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "not ready after") {
		t.Fatalf("missing socket err = %v, want bounded not-ready error", err)
	}
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("waited %s, want about the 120ms deadline", elapsed)
	}
}

func TestWaitLeaseClientContextCancel(t *testing.T) {
	sock := filepath.Join(shortSocketDir(t), "cancel-admin.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	_, err := WaitLeaseClient(ctx, sock, 5*time.Second, 20*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context deadline", err)
	}
}

func TestLeaseStatsNoTokenOnRefresh(t *testing.T) {
	// A token that never went through the lease path has no rate/count knobs,
	// so Store.Renew keeps its Stage1-5 behaviour exactly.
	f := newLeaseFixture(t, true)
	token, _, err := f.store.Issue(IssueInput{
		Trace: "tr-plain", Lane: "lane-plain", Repo: "owner/demo.git",
		TTL: time.Minute, MaxTTL: 5 * time.Minute, Grants: defaultBundleGrants(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.RenewLease(token, "lease-plain", "lane-plain", time.Minute); !isDenialCode(err, CodeLeaseMismatch) {
		t.Fatalf("non-lease token renewed as a lease token: %v", err)
	}
	if _, err := f.store.Renew(token, time.Minute); err != nil {
		t.Fatalf("plain Stage1-5 renew broke: %v", err)
	}
}

// TestLeaseRenewTooSoonRetryAfter is the broker half of the renew-too-soon
// fix: a renewal inside the interval is refused 429 with the remaining
// interval advertised (Retry-After header + retry_after_s body + the
// client's LeaseClientError.RetryAfter), the capability is NOT revoked or
// otherwise harmed, and a renewal after the interval succeeds well before
// expiry. Store-side, the Denial itself must carry the same remaining time.
func TestLeaseRenewTooSoonRetryAfter(t *testing.T) {
	f := newLeaseFixture(t, true)
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	now := start
	f.store.SetClock(func() time.Time { return now })
	spec := leaseTestSpec()
	spec.TTL = 10 * time.Minute
	spec.MaxTTL = 30 * time.Minute
	spec.RenewInterval = time.Minute // 60s
	spec.MaxRenews = 4
	sess, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}

	// 15s in: 45s of the interval remain. Store-side denial carries it.
	now = start.Add(15 * time.Second)
	_, derr := f.store.RenewLease(sess.Token, spec.Lease, spec.Lane, spec.TTL)
	var denial *Denial
	if !errors.As(derr, &denial) || denial.Code != CodeRenewTooSoon {
		t.Fatalf("early store renew: %v", derr)
	}
	if denial.RetryAfter != 45*time.Second {
		t.Fatalf("denial retry_after = %s, want 45s", denial.RetryAfter)
	}

	// Wire-side: 429 + Retry-After header + retry_after_s body.
	resp, err := http.Post(f.admin.URL+"/v1/lease/renew", "application/json",
		strings.NewReader(`{"token":"`+sess.Token+`","lease":"`+spec.Lease+`","lane":"`+spec.Lane+`","ttl_s":600}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("early HTTP renew status = %d, want 429", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "45" {
		t.Fatalf("Retry-After header = %q, want 45", got)
	}
	var body struct {
		Code        string  `json:"code"`
		RetryAfterS float64 `json:"retry_after_s"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Code != string(CodeRenewTooSoon) || body.RetryAfterS != 45 {
		t.Fatalf("early HTTP renew body = %+v, want code=%s retry_after_s=45", body, CodeRenewTooSoon)
	}

	// Client-side: the typed error carries RetryAfter and the capability is
	// untouched (still active, same expiry) — too-soon revokes nothing.
	err = sess.Renew(context.Background())
	if !isClientCode(err, CodeRenewTooSoon) {
		t.Fatalf("early client renew: %v", err)
	}
	var le *LeaseClientError
	if !errors.As(err, &le) || le.RetryAfter != 45*time.Second {
		t.Fatalf("client retry_after = %v, want 45s (err=%v)", le, err)
	}
	if rec, err := f.store.Lookup(sess.Token); err != nil || rec.Status != StatusActive {
		t.Fatalf("capability after too-soon = %+v err=%v, want still active", rec, err)
	}

	// After the interval (and long before the 10m expiry) renewal succeeds.
	now = start.Add(61 * time.Second)
	if err := sess.Renew(context.Background()); err != nil {
		t.Fatalf("renew after interval: %v", err)
	}
	if sess.Cap.RenewCount != 1 {
		t.Fatalf("renew_count = %d, want 1", sess.Cap.RenewCount)
	}
	if !sess.Cap.ExpiresAt.After(now) || sess.Cap.ExpiresAt.Sub(now) != spec.TTL {
		t.Fatalf("expiry after renew = %s (now %s), want now+ttl", sess.Cap.ExpiresAt, now)
	}
}

// isDenialCode reports whether err is a *Denial with the given code.
func isDenialCode(err error, code DenialCode) bool {
	var d *Denial
	return errors.As(err, &d) && d.Code == code
}

// isClientCode reports whether err is an admin-plane refusal with the code.
func isClientCode(err error, code DenialCode) bool {
	var le *LeaseClientError
	return errors.As(err, &le) && le.Code == code
}
