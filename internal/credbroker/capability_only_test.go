package credbroker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCapabilityOnlyConfig(t *testing.T) {
	var c Config
	if c.CapabilityOnly {
		t.Fatal("CapabilityOnly must default to false")
	}

	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	base := `"admin_socket":"/tmp/x.sock","state_dir":"/tmp/x","entries":[]`

	if _, err := LoadConfig(write("half.json", `{`+base+`,"capability_only":true}`)); err == nil {
		t.Fatal("capability_only without lease_bootstrap must be refused")
	}
	cfg, err := LoadConfig(write("full.json", `{`+base+`,"keystore":true,"key_file":"/tmp/x.key","lease_bootstrap":true,"capability_only":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.CapabilityOnly || !cfg.LeaseBootstrap || !cfg.Keystore {
		t.Fatalf("switch not loaded: %+v", cfg)
	}
	cfg, err = LoadConfig(write("old.json", `{`+base+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CapabilityOnly {
		t.Fatal("an old config gained capability-only")
	}
}

// TestCapabilityOnlyConfigGuards covers G4: capability-only is not a lease
// flag alone. It must also retire the static-PAT fallback, so the broker needs
// the keystore and the GitHub entry must resolve through key_ref.
func TestCapabilityOnlyConfigGuards(t *testing.T) {
	base := func() Config {
		return Config{
			AdminSocket:    "/tmp/cap-only.sock",
			StateDir:       "/tmp/cap-only-state",
			LeaseBootstrap: true,
			CapabilityOnly: true,
		}
	}
	githubEnv := Entry{Name: "git/github", Kind: KindGit, Upstream: "https://github.com",
		Username: "x-access-token", TokenEnv: "GITHUB_TOKEN"}
	githubFile := Entry{Name: "git/github", Kind: KindGit, Upstream: "https://github.com",
		Username: "x-access-token", TokenFile: "/run/cred-broker/github.token"}
	githubKey := Entry{Name: "git/github", Kind: KindGit, Upstream: "https://github.com",
		Username: "x-access-token", KeyRef: "git/github"}

	t.Run("keystore off is refused", func(t *testing.T) {
		c := base()
		c.Entries = []Entry{githubEnv}
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "capability_only requires keystore") {
			t.Fatalf("capability_only with keystore off err = %v", err)
		}
	})

	t.Run("github entry without key_ref is refused", func(t *testing.T) {
		for _, e := range []Entry{githubEnv, githubFile} {
			c := base()
			c.Keystore = true
			c.KeyFile = "/tmp/cap-only-master.key"
			c.Entries = []Entry{e}
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), "capability_only requires GitHub entry") ||
				!strings.Contains(err.Error(), "key_ref") {
				t.Fatalf("capability_only with %s err = %v", e.Name, err)
			}
		}
	})

	t.Run("keystore and github key_ref pass", func(t *testing.T) {
		c := base()
		c.Keystore = true
		c.KeyFile = "/tmp/cap-only-master.key"
		c.Entries = []Entry{
			githubKey,
			// A non-GitHub entry may keep its legacy shape: the guard targets
			// the production GitHub PAT, not every auxiliary test upstream.
			{Name: "git/test", Kind: KindGit, Upstream: "http://127.0.0.1:18899",
				Username: "x-access-token", TokenEnv: "CREDBROKER_TEST_ENTRY_TOKEN"},
		}
		if err := c.Validate(); err != nil {
			t.Fatalf("complete capability-only config rejected: %v", err)
		}
	})

	t.Run("capability_only off keeps legacy github entry", func(t *testing.T) {
		c := Config{
			AdminSocket: "/tmp/cap-only-off.sock",
			StateDir:    "/tmp/cap-only-off-state",
			Entries:     []Entry{githubFile},
		}
		if err := c.Validate(); err != nil {
			t.Fatalf("capability_only off rejected a legacy GitHub entry: %v", err)
		}
	})
}

func TestCapabilityOnlyRefusesUnboundIssue(t *testing.T) {
	f := newLeaseFixture(t, true)
	f.srv.CapabilityOnly = true

	body := `{"trace":"tr-8","lane":"lane-8","repo":"owner/demo.git","ttl_s":300,"max_ttl_s":600,` +
		`"grants":[{"entry":"git/test","ops":["fetch"]}]}`
	resp, err := http.Post(f.admin.URL+"/v1/capability", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unbound issue returned %d, want 403", resp.StatusCode)
	}
	if got := len(f.store.List()); got != 0 {
		t.Fatalf("unbound issue minted %d capabilities", got)
	}

	var req issueRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	req.Lease = "lease-8"
	raw, _ := json.Marshal(req)
	resp2, err := http.Post(f.admin.URL+"/v1/capability", "application/json", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("lease-bound issue returned %d, want 200", resp2.StatusCode)
	}
	caps := f.store.List()
	if len(caps) != 1 || caps[0].Lease != "lease-8" {
		t.Fatalf("bound capability wrong: %+v", caps)
	}
}

// TestCapabilityOnlyLeaseE2E is the Stage8 mock end-to-end: a lane gets only a
// lease-bound capability (no static PAT in its environment), then clones,
// fetches and pushes through the broker. Scope excess, expiry and revocation
// are all refused, and a missing capability is a hard failure (covered by the
// acp-remote test).
func TestCapabilityOnlyLeaseE2E(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	// Walk the full chain through the public ingress prefix, the same shape
	// the lane gets from BRIDGE_CRED_URL=https://<host>/v1/cred.
	e.url = e.relay.URL + DataPathPrefix + "/v1/git/git%2Ftest/owner/demo.git"
	e.server.EnableLeaseBootstrap()
	e.server.CapabilityOnly = true

	admin := httptest.NewServer(e.server.AdminHandler())
	t.Cleanup(admin.Close)
	lc := newLeaseClientForURL(admin.URL, nil)

	ctx := context.Background()
	spec := leaseTestSpec()
	spec.Trace, spec.Session, spec.Lane, spec.Lease = "tr-8", "sess-8", "lane-8", "lease-8"
	sess, err := lc.Bootstrap(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}

	// The lane environment is capability-only: seven BRIDGE_CRED_* keys and
	// none of the upstream secret or a static-PAT pointer.
	env, err := sess.Environment(e.relay.URL + DataPathPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(env) != 7 {
		t.Fatalf("want 7 capability-only env pairs, got %d: %v", len(env), env)
	}
	for _, kv := range env {
		if !strings.HasPrefix(kv, "BRIDGE_CRED_") {
			t.Fatalf("non-capability env leaked into the lane: %q", kv)
		}
		if strings.Contains(kv, bundleTestSecret) {
			t.Fatal("upstream secret leaked into the lane environment")
		}
	}

	// clone + lazy fetch + push, all with the capability token only.
	dir := filepath.Join(t.TempDir(), "lease-clone")
	e.mustRun("", append(authArgs(sess.Token), "clone", "-q", e.url, dir)...)
	if got := strings.TrimSpace(e.mustRun(dir, "rev-parse", "HEAD")); got != e.bareRev("refs/heads/main") {
		t.Fatalf("clone HEAD %s != upstream main %s", got, e.bareRev("refs/heads/main"))
	}
	upstream := filepath.Join(t.TempDir(), "upstream-work")
	e.mustRun("", "clone", "-q", e.bare, upstream)
	if err := os.WriteFile(filepath.Join(upstream, "ADVANCE.md"), []byte("advance\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mustRun(upstream, "add", "ADVANCE.md")
	e.mustRun(upstream, "commit", "-q", "-m", "advance")
	e.mustRun(upstream, "push", "-q", "origin", "HEAD:refs/heads/main")
	e.mustRun(dir, append(authArgs(sess.Token), "fetch", "-q", "origin")...)
	if got := strings.TrimSpace(e.mustRun(dir, "rev-parse", "origin/main")); got != e.bareRev("refs/heads/main") {
		t.Fatalf("fetch did not see the upstream advance")
	}
	e.commit(dir, "LANE.md", "lane\n", "lane")
	e.mustRun(dir, append(authArgs(sess.Token), "push", "-q", "origin", "HEAD:refs/heads/fix/stage8")...)
	if e.bareRev("refs/heads/fix/stage8") == "" {
		t.Fatal("capability push did not land upstream")
	}

	// Force push: a capability can create a fix/* branch but can never rewrite
	// an existing one (non-fast-forward is denied before upstream).
	e.mustRun(dir, append(authArgs(sess.Token), "push", "-q", "origin", "HEAD:refs/heads/fix/force")...)
	forceTip := e.bareRev("refs/heads/fix/force")
	e.mustRun(dir, "reset", "-q", "--hard", "origin/main")
	e.commit(dir, "FORCED.md", "forced\n", "forced")
	if out, err := e.run(dir, append(authArgs(sess.Token), "push", "-q", "--force", "origin", "HEAD:refs/heads/fix/force")...); err == nil {
		t.Fatalf("force push must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/fix/force"); got != forceTip {
		t.Fatalf("force push moved the ref: %s != %s", got, forceTip)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeNonFastForward) {
		t.Fatalf("want non-fast-forward deny, got %+v", ev)
	}

	// Delete: refs are append-only through the broker.
	if out, err := e.run(dir, append(authArgs(sess.Token), "push", "-q", "origin", "--delete", "fix/stage8")...); err == nil {
		t.Fatalf("delete must fail:\n%s", out)
	}
	if e.bareRev("refs/heads/fix/stage8") == "" {
		t.Fatal("delete removed the upstream ref")
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeDeleteDenied) {
		t.Fatalf("want delete-denied, got %+v", ev)
	}

	// Unknown entry: the route exists but the grant does not.
	unknown := e.relay.URL + DataPathPrefix + "/v1/git/git%2Fnope/owner/demo.git"
	if out, err := e.run(dir, append(authArgs(sess.Token), "fetch", "-q",
		unknown, "+refs/heads/main:refs/remotes/nope/main")...); err == nil {
		t.Fatalf("unknown entry fetch must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Decision != "deny" {
		t.Fatalf("unknown entry did not produce a deny row: %+v", ev)
	}

	// No token at all: the ingress must pass the broker's 401 shape through.
	if out, err := e.run(dir, "fetch", "-q", "origin"); err == nil {
		t.Fatalf("missing token fetch must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeTokenMissing) {
		t.Fatalf("want token-missing deny, got %+v", ev)
	}

	// Over-privilege: the capability grant only allows fix/*.
	e.commit(dir, "BETA.md", "beta\n", "beta")
	if out, err := e.run(dir, append(authArgs(sess.Token), "push", "-q", "origin", "HEAD:refs/heads/beta")...); err == nil {
		t.Fatalf("push to beta must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/beta"); got != "" {
		t.Fatalf("beta was created upstream: %s", got)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) {
		t.Fatalf("want protected-ref deny, got %+v", ev)
	}

	// Expiry: advance the broker clock past the lease capability's hard cap.
	e.store.SetClock(func() time.Time { return time.Now().Add(2 * time.Hour) })
	e.commit(dir, "EXPIRED.md", "expired\n", "expired")
	if out, err := e.run(dir, append(authArgs(sess.Token), "push", "-q", "origin", "HEAD:refs/heads/fix/expired")...); err == nil {
		t.Fatalf("expired capability push must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeTokenExpired) {
		t.Fatalf("want token-expired deny, got %+v", ev)
	}
	e.store.SetClock(time.Now)

	// Revocation: a fresh lease capability is valid until lease end, then the
	// same token is refused.
	spec2 := leaseTestSpec()
	spec2.Trace, spec2.Session, spec2.Lane, spec2.Lease = "tr-8b", "sess-8b", "lane-8b", "lease-8b"
	sess2, err := lc.Bootstrap(ctx, spec2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lc.EndLease(ctx, "lease-8b", "lane-8b", "lease-ended"); err != nil {
		t.Fatal(err)
	}
	e.commit(dir, "REVOKED.md", "revoked\n", "revoked")
	if out, err := e.run(dir, append(authArgs(sess2.Token), "push", "-q", "origin", "HEAD:refs/heads/fix/revoked")...); err == nil {
		t.Fatalf("revoked capability push must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeTokenRevoked) {
		t.Fatalf("want token-revoked deny, got %+v", ev)
	}

	// The audit log never records the upstream secret or a token.
	raw, err := os.ReadFile(e.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), bundleTestSecret) {
		t.Fatal("audit log contains the upstream secret")
	}
	if strings.Contains(string(raw), sess.Token) || strings.Contains(string(raw), sess2.Token) {
		t.Fatal("audit log contains a capability token")
	}
}
