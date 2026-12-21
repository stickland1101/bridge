package credbroker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testToken = "cbt_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore("")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	return s
}

func issue(t *testing.T, s *Store, in IssueInput) (string, *Capability) {
	t.Helper()
	if in.Repo == "" {
		in.Repo = "acme/demo"
	}
	if len(in.Grants) == 0 {
		in.Grants = DefaultGrants("git/test")
	}
	tok, cap, err := s.Issue(in)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	return tok, cap
}

func TestIssueLookupAndNoPlaintextAtRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "capabilities.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	tok, cap := issue(t, s, IssueInput{Trace: "tr-1", Lease: "lease-1", Lane: "lane-1"})
	if !strings.HasPrefix(tok, "cbt_") || len(tok) < 40 {
		t.Fatalf("token shape = %q", tok)
	}
	if cap.ID != cap.TokenSHA256[:12] {
		t.Fatalf("id %q is not the sha256 prefix", cap.ID)
	}
	if cap.Repo != "acme/demo" || cap.Audience != "lane" {
		t.Fatalf("unexpected capability: %+v", cap)
	}
	if got, err := s.Lookup(tok); err != nil || got.ID != cap.ID {
		t.Fatalf("Lookup = %v, %v", got, err)
	}
	if _, err := s.Lookup("cbt_bogus"); err != ErrNotFound {
		t.Fatalf("Lookup(bogus) err = %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	if strings.Contains(string(raw), tok) {
		t.Fatal("capability file contains the token plaintext")
	}
	if !strings.Contains(string(raw), cap.TokenSHA256) {
		t.Fatal("capability file is missing the sha256 record")
	}
	// The file must be 0600.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat store: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("store mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestAuthorizeDimensions(t *testing.T) {
	s := newTestStore(t)
	tok, _ := issue(t, s, IssueInput{Trace: "tr", Repo: "acme/demo",
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch},
			RefAllow: []string{"refs/heads/fix/*"}}}})

	cases := []struct {
		name  string
		entry string
		repo  string
		op    string
		ref   string
		code  DenialCode
	}{
		{"fetch allowed", "git/test", "acme/demo", OpFetch, "", ""},
		{"entry not granted", "git/other", "acme/demo", OpFetch, "", CodeEntryNotAllowed},
		{"op not granted", "git/test", "acme/demo", OpPush, "refs/heads/fix/x", CodeOpNotAuthorized},
		{"repo mismatch", "git/test", "acme/other", OpFetch, "", CodeRepoNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := s.Authorize(tok, tc.entry, tc.repo, tc.op, tc.ref)
			if tc.code == "" {
				if d != nil {
					t.Fatalf("unexpected denial: %v", d)
				}
				return
			}
			if d == nil || d.Code != tc.code {
				t.Fatalf("denial = %v, want code %s", d, tc.code)
			}
		})
	}
	if _, d := s.Authorize("", "git/test", "acme/demo", OpFetch, ""); d == nil || d.Code != CodeTokenMissing {
		t.Fatalf("missing token denial = %v", d)
	}
	if _, d := s.Authorize(testToken, "git/test", "acme/demo", OpFetch, ""); d == nil || d.Code != CodeTokenMissing {
		t.Fatalf("unknown token denial = %v", d)
	}
}

func TestAuthorizeExactRepoBinding(t *testing.T) {
	s := newTestStore(t)
	tok, _ := issue(t, s, IssueInput{Trace: "tr-exact", Repo: "stickland1101/bridge.git",
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/fix/*"}}}})
	cases := []struct {
		name  string
		repo  string
		allow bool
	}{
		{"matching repo", "stickland1101/bridge.git", true},
		{"matching repo without git suffix", "stickland1101/bridge", true},
		{"sibling repo", "stickland1101/other.git", false},
		{"empty repo", "", false},
		{"wildcard request", "stickland1101/*.git", false},
		{"case folded", "Stickland1101/Bridge.GIT", true},
		{"different owner", "someoneelse/bridge.git", false},
		{"extra segment", "stickland1101/team/bridge.git", false},
		{"traversal", "stickland1101/../bridge.git", false},
		{"empty segment", "stickland1101//bridge.git", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := s.Authorize(tok, "git/test", tc.repo, OpFetch, "")
			if tc.allow {
				if d != nil {
					t.Fatalf("repo %q should match: %v", tc.repo, d)
				}
				return
			}
			if d == nil || d.Code != CodeRepoNotAllowed {
				t.Fatalf("repo %q denial = %v, want %s", tc.repo, d, CodeRepoNotAllowed)
			}
		})
	}
	if _, d := s.Authorize(tok, "git/test", "stickland1101/bridge.git", OpPush, "refs/heads/fix/x"); d != nil {
		t.Fatalf("push through exact binding denied: %v", d)
	}
	for _, repo := range []string{"", "stickland1101/*.git"} {
		_, _, err := s.Issue(IssueInput{Repo: repo, Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}}})
		d, ok := err.(*Denial)
		if !ok || d.Code != CodeRepoNotAllowed {
			t.Fatalf("fetch-only issue for %q = %v, want %s", repo, err, CodeRepoNotAllowed)
		}
	}
}

func TestRepoBindingValidationRejectsOutOfBounds(t *testing.T) {
	valid := []string{
		"owner/demo", "owner/demo.git", "owner/*.git", "owner/*",
		"Owner/Repo-1.git", "owner/foo*.git",
	}
	for _, binding := range valid {
		if err := validateRepoBinding(binding); err != nil {
			t.Fatalf("valid binding %q rejected: %v", binding, err)
		}
	}
	invalid := []string{
		"", "*/*", "*/*.git", "owner/*/*.git", "owner/repo/extra",
		"/owner/repo.git", "owner/", "owner//repo.git", "owner",
		"owner/../repo.git", "../repo.git", "owner/re?o.git",
		"owner\\repo.git", "owner/re po.git", "owner/.git",
	}
	for _, binding := range invalid {
		t.Run(binding, func(t *testing.T) {
			if err := validateRepoBinding(binding); err == nil {
				t.Fatalf("invalid binding %q accepted", binding)
			}
			s := newTestStore(t)
			if binding != "" {
				if _, _, err := s.Issue(IssueInput{Trace: "tr-bad", Repo: binding,
					Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}}}); err == nil {
					t.Fatalf("store accepted invalid binding %q", binding)
				}
			}
			lease := leaseTestSpec()
			lease.Repo = binding
			if err := lease.Validate(nil); err == nil {
				t.Fatalf("lease accepted invalid binding %q", binding)
			}
			dispatch := dispatchSpec()
			dispatch.Repo = binding
			if err := dispatch.Validate(); err == nil {
				t.Fatalf("dispatch accepted invalid binding %q", binding)
			}
		})
	}
}

func TestPushRefPolicy(t *testing.T) {
	s := newTestStore(t)
	tok, _ := issue(t, s, IssueInput{Trace: "tr", Repo: "acme/demo", Grants: DefaultGrants("git/test")})

	allowed := []string{"refs/heads/fix/x", "refs/heads/feat/a/b"}
	for _, ref := range allowed {
		if _, d := s.Authorize(tok, "git/test", "acme/demo", OpPush, ref); d != nil {
			t.Fatalf("ref %s should be allowed, got %v", ref, d)
		}
	}
	denied := []struct {
		ref  string
		code DenialCode
	}{
		{"refs/heads/beta", CodeProtectedRef},
		{"refs/heads/main", CodeProtectedRef},
		{"refs/heads/master", CodeProtectedRef},
		{"refs/heads/feature/x", CodeScopeExceeded},
		{"refs/tags/v1", CodeScopeExceeded},
		{"", CodeBadRequest},
	}
	for _, tc := range denied {
		if _, d := s.Authorize(tok, "git/test", "acme/demo", OpPush, tc.ref); d == nil || d.Code != tc.code {
			t.Fatalf("ref %q denial = %v, want %s", tc.ref, d, tc.code)
		}
	}
}

func TestLegacyOverbroadGrantCannotAuthorizePush(t *testing.T) {
	s := newTestStore(t)
	g := Grant{Entry: "git/test", Ops: []string{OpPush}, RefAllow: []string{"refs/heads/*"}, Force: true, Delete: true}
	if _, _, err := s.Issue(IssueInput{Trace: "tr", Repo: "acme/demo", Grants: []Grant{g}}); err == nil {
		t.Fatal("overbroad grant passed issuance")
	}
	// A capability that predates validation is still subject to redemption policy.
	cap := refPolicyCapability(g.RefAllow, false, nil)
	for ref, want := range map[string]DenialCode{
		MergeRefBeta: CodeProtectedRef, MergeRefOKXCrawlFull: CodeProtectedRef,
		"refs/heads/main": CodeProtectedRef, "refs/heads/master": CodeProtectedRef,
		"refs/heads/investigate/test": CodeScopeExceeded, "refs/heads/crawl/test": CodeScopeExceeded,
	} {
		if d := cap.Authorize(time.Now(), "git/test", cap.Repo, OpPush, ref); d == nil || d.Code != want {
			t.Fatalf("push %s: got %v, want %s", ref, d, want)
		}
	}
}

func TestExpiryRevocationAndRenewCap(t *testing.T) {
	s := newTestStore(t)
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	now := base
	s.SetClock(func() time.Time { return now })
	tok, cap := issue(t, s, IssueInput{Trace: "tr", TTL: 10 * time.Minute, MaxTTL: 30 * time.Minute})

	if _, d := s.Authorize(tok, "git/test", "acme/demo", OpFetch, ""); d != nil {
		t.Fatalf("fresh token denied: %v", d)
	}
	now = base.Add(11 * time.Minute)
	if _, d := s.Authorize(tok, "git/test", "acme/demo", OpFetch, ""); d == nil || d.Code != CodeTokenExpired {
		t.Fatalf("expired denial = %v", d)
	}
	if _, err := s.Renew(tok, time.Minute); err == nil {
		t.Fatal("renew after expiry must fail")
	}

	// A second token: renew slides from now, but never past the hard cap.
	tok2, _ := issue(t, s, IssueInput{Trace: "tr2", TTL: 10 * time.Minute, MaxTTL: 30 * time.Minute})
	now = base.Add(20 * time.Minute)
	c2, err := s.Renew(tok2, 10*time.Minute)
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	if !c2.ExpiresAt.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("renew expiry = %s, want now+10m", c2.ExpiresAt)
	}
	if _, err := s.Renew(tok2, 30*time.Minute); err == nil {
		t.Fatal("renew past the hard cap must fail")
	}
	if c2.RenewCount != 1 {
		t.Fatalf("renew_count = %d", c2.RenewCount)
	}

	if _, err := s.Revoke(tok2, "turn-end"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, d := s.Authorize(tok2, "git/test", "acme/demo", OpFetch, ""); d == nil || d.Code != CodeTokenRevoked {
		t.Fatalf("revoked denial = %v", d)
	}
	if cap.ID == "" {
		t.Fatal("empty id")
	}
}

func TestBatchRevocationByTraceAndLease(t *testing.T) {
	s := newTestStore(t)
	_, _ = issue(t, s, IssueInput{Trace: "tr-a", Lease: "lease-a"})
	_, _ = issue(t, s, IssueInput{Trace: "tr-a", Lease: "lease-a"})
	_, _ = issue(t, s, IssueInput{Trace: "tr-b", Lease: "lease-b"})

	if n, err := s.RevokeByTrace("tr-a", "turn-end"); err != nil || n != 2 {
		t.Fatalf("RevokeByTrace = %d, %v", n, err)
	}
	if n, err := s.RevokeByLease("lease-b", "lease-dead"); err != nil || n != 1 {
		t.Fatalf("RevokeByLease = %d, %v", n, err)
	}
	for _, c := range s.List() {
		if c.Status != StatusRevoked {
			t.Fatalf("capability %s still %s", c.ID, c.Status)
		}
	}
}

func TestIssueRejectsOutOfBoundsLifecycle(t *testing.T) {
	s := newTestStore(t)
	cases := []IssueInput{
		{TTL: 24 * time.Hour, Grants: DefaultGrants("git/test")},
		{TTL: time.Minute, MaxTTL: 24 * time.Hour, Grants: DefaultGrants("git/test")},
		{TTL: time.Minute, MaxTTL: time.Minute, Grants: []Grant{{Entry: "git/test", Ops: []string{OpPush}}}},
		{Grants: []Grant{{Entry: "", Ops: []string{OpFetch}}}},
	}
	for i, in := range cases {
		if _, _, err := s.Issue(in); err == nil {
			t.Fatalf("case %d: expected an error", i)
		}
	}
}

func TestGrantCopyIsolation(t *testing.T) {
	s := newTestStore(t)
	tok, cap := issue(t, s, IssueInput{Trace: "tr",
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}}})
	cap.Grants[0].Ops = append(cap.Grants[0].Ops, OpPush)
	stored, err := s.Lookup(tok)
	if err != nil {
		t.Fatalf("Lookup by sha: %v", err)
	}
	if containsOp(stored.Grants[0].Ops, "push") {
		t.Fatal("store record was mutated through a returned copy")
	}
}

func TestRefGlobMatch(t *testing.T) {
	cases := []struct {
		pat, ref string
		want     bool
	}{
		{"refs/heads/fix/*", "refs/heads/fix/x", true},
		{"refs/heads/fix/*", "refs/heads/fix/x/y", true},
		{"refs/heads/fix/*", "refs/heads/feat/x", false},
		{"refs/heads/*", "refs/heads/main", true},
		{"", "refs/heads/main", false},
		{"refs/tags/v?", "refs/tags/v1", true},
		{"refs/tags/v?", "refs/tags/v10", false},
		{"refs/heads/main", "refs/heads/main", true},
	}
	for _, tc := range cases {
		if got := matchRef(tc.pat, tc.ref); got != tc.want {
			t.Fatalf("matchRef(%q,%q) = %v, want %v", tc.pat, tc.ref, got, tc.want)
		}
	}
}

func TestStoreJSONRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "capabilities.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	tok, cap := issue(t, s, IssueInput{Trace: "tr", Lease: "lease"})
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err := reopened.Lookup(tok)
	if err != nil {
		t.Fatalf("Lookup after reopen: %v", err)
	}
	if got.ID != cap.ID || got.Trace != "tr" || got.Lease != "lease" {
		t.Fatalf("round trip lost data: %+v", got)
	}
	if _, d := reopened.Authorize(tok, "git/test", "acme/demo", OpFetch, ""); d != nil {
		t.Fatalf("authorize after reopen: %v", d)
	}
}

func TestIssueRejectsNonGitOp(t *testing.T) {
	s := newTestStore(t)
	if _, _, err := s.Issue(IssueInput{Grants: []Grant{{Entry: "git/test", Ops: []string{"admin"}}}}); err == nil {
		t.Fatal("expected unknown op to be rejected")
	}
}

func TestCapabilityJSONDoesNotCarryTokenField(t *testing.T) {
	_, cap := issue(t, newTestStore(t), IssueInput{Trace: "tr"})
	raw, err := json.Marshal(cap)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "cbt_") {
		t.Fatal("capability json contains a token")
	}
}
