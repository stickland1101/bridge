package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/testsock"
)

// Stage7 acceptance, runner side. Both wiring points are default-off, so every
// test also pins the zero-behaviour path.

// shortSocketDir returns a short directory for the broker's unix socket. A
// socket path must fit sockaddr_un.sun_path (107 bytes on Linux), but
// t.TempDir() honours $TMPDIR, which may itself be longer than that —
// net.Listen then fails with "bind: invalid argument". Callers in the
// stage7/8, lane-env and canary tests reuse the returned socket path, so
// this is the single fix point for all of them. Regular files (audit)
// stay in t.TempDir().
func shortSocketDir(t *testing.T) string {
	t.Helper()
	return testsock.Dir(t, "b-sock-")
}

func stage7Broker(t *testing.T) (*credbroker.Server, string, *credbroker.LeaseClient) {
	t.Helper()
	store, err := credbroker.OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := credbroker.OpenAuditLog(filepath.Join(t.TempDir(), "state", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]credbroker.Entry{
		"git/test": {Name: "git/test", Upstream: "http://127.0.0.1:1", Username: "x-access-token", TokenEnv: "STAGE7_TOKEN"},
	}
	srv := credbroker.NewServer(store, audit, entries)
	srv.EnableLeaseBootstrap()

	sock := filepath.Join(shortSocketDir(t), "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.AdminHandler()}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() {
		_ = hs.Close()
		_ = ln.Close()
	})
	client, err := credbroker.NewLeaseClient(sock)
	if err != nil {
		t.Fatal(err)
	}
	return srv, sock, client
}

func stage7LeaseSpec() credbroker.LeaseSpec {
	return credbroker.LeaseSpec{
		Trace: "tr-7", Session: "sess-7", Lane: "lane-a", Backend: "colab-7",
		Lease: "lease-7", Repo: "owner/demo.git",
		TTL: 10 * time.Minute, MaxTTL: 30 * time.Minute,
		RenewInterval: time.Minute, MaxRenews: 3,
		Grants: []credbroker.Grant{{
			Entry: "git/test", Ops: []string{credbroker.OpFetch, credbroker.OpPush},
			RefAllow: []string{"refs/heads/fix/*"},
			RefDeny:  []string{"refs/heads/main", "refs/heads/beta"},
		}},
	}
}

func writeLeaseTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lease.token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func stage7Runner(cfg credDispatchConfig, trace, lane string) *acpRunner {
	r := &acpRunner{cfg: &acpConfig{trace: trace, lane: lane}}
	r.logf = func(string, ...any) {}
	iss := &credDispatchIssuer{cfg: cfg, client: mustAdminClient(cfg), logf: r.logf}
	r.credDispatch = iss
	return r
}

func mustAdminClient(cfg credDispatchConfig) *credbroker.AdminClient {
	return credbroker.NewAdminClient(cfg.AdminSocket)
}

func stage7Target(lease string) preflight.Target {
	return preflight.Target{
		Backend: client.Backend{Name: "colab-pool"},
		Lease:   sched.ColabLease{ID: lease, Backend: "colab-7", Status: "active"},
		// A capability-only lane is gated on this plane report before any
		// capability is dispatched (CRED-DISPATCH-LANE-ENV). Tests that are
		// not about staleness describe a healthy, current lane.
		Health: client.Health{
			Name:          "health-label",
			BridgeVersion: testLaneVersion,
			CredPlane:     credtools.Features(),
			CredHelper:    true,
			CredLease:     true,
		},
	}
}

// testLaneVersion is a stand-in build id for lane-health fixtures. It is never
// compared against a real build.
const testLaneVersion = "test-lane-version"

func TestCredDispatchLeaseModeDefaultOff(t *testing.T) {
	// Default (no mode) stays the Stage4 issue path: an extra env var alone
	// must never flip the dispatch source.
	cfg, err := parseCredDispatchConfig(envMap(map[string]string{
		envCredDispatch:    "on",
		envCredAdminSocket: "/tmp/x.sock",
		envCredBrokerURL:   "https://cred.example/v1",
		envCredDeclaration: `{"repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["fetch"]}]}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != credDispatchModeIssue || cfg.LeaseTokenFile != "" {
		t.Fatalf("default mode changed: %+v", cfg)
	}
}

func TestCredDispatchLeaseModeConfig(t *testing.T) {
	tok := writeLeaseTokenFile(t, "cbt_"+strings.Repeat("A", 40))
	base := map[string]string{
		envCredDispatch:       "on",
		envCredAdminSocket:    "/tmp/x.sock",
		envCredBrokerURL:      "https://cred.example/v1",
		envCredDeclaration:    `{"repo":"owner/demo.git"}`,
		envCredDispatchMode:   credDispatchModeLease,
		envCredLeaseTokenFile: tok,
	}
	cfg, err := parseCredDispatchConfig(envMap(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != credDispatchModeLease || cfg.LeaseTokenFile != tok {
		t.Fatalf("lease mode not parsed: %+v", cfg)
	}
	if len(cfg.Spec.Grants) != 0 {
		t.Fatalf("lease mode must allow an empty grant set: %+v", cfg.Spec.Grants)
	}

	withFolderMap := map[string]string{}
	for k, v := range base {
		withFolderMap[k] = v
	}
	withFolderMap[envCredFolderRepoMap] = `{"version":1,"folders":{"/work/newapi":"owner/newapi.git"}}`
	cfg, err = parseCredDispatchConfig(envMap(withFolderMap))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FolderRepos["/work/newapi"] != "owner/newapi.git" {
		t.Fatalf("folder repo map not parsed: %+v", cfg.FolderRepos)
	}
	withFolderMap[envCredFolderRepoMap] = `{"folders":{"/work/newapi":"owner/*.git"}}`
	if _, err := parseCredDispatchConfig(envMap(withFolderMap)); err == nil {
		t.Fatal("wildcard folder repo map accepted")
	}

	cases := []struct{ name, key, val string }{
		{"bad mode", envCredDispatchMode, "derive"},
		{"missing token file", envCredLeaseTokenFile, ""},
		{"relative token file", envCredLeaseTokenFile, "lease.token"},
		{"missing file", envCredLeaseTokenFile, "/nonexistent/lease.token"},
	}
	for _, tc := range cases {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		m[tc.key] = tc.val
		if _, err := parseCredDispatchConfig(envMap(m)); err == nil {
			t.Fatalf("%s: accepted", tc.name)
		}
	}
	// A token file is meaningless on the issue path.
	m := map[string]string{}
	for k, v := range base {
		m[k] = v
	}
	m[envCredDispatchMode] = credDispatchModeIssue
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil {
		t.Fatal("token file accepted without lease mode")
	}
	// A token file readable by others is refused: it holds the whole lease scope.
	loose := filepath.Join(t.TempDir(), "loose.token")
	if err := os.WriteFile(loose, []byte("cbt_x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil { // independent of the test runner's umask
		t.Fatal(err)
	}
	if _, err := readLeaseTokenFile(loose); err == nil {
		t.Fatal("0644 token file accepted")
	}
	link := filepath.Join(t.TempDir(), "link.token")
	if err := os.Symlink(tok, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readLeaseTokenFile(link); err == nil {
		t.Fatal("symlink token file accepted")
	}
}

func TestCredDispatchLeaseModeSharesAndDerives(t *testing.T) {
	_, sock, lc := stage7Broker(t)
	parent, err := lc.Bootstrap(context.Background(), stage7LeaseSpec())
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := writeLeaseTokenFile(t, parent.Token)
	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example/v1",
		Spec: credbroker.DispatchSpec{Repo: "owner/demo.git"},
		Mode: credDispatchModeLease, LeaseTokenFile: tokenFile,
	}

	// Same lane: the dispatch uses the lease capability itself and settling
	// does not end the lease.
	own := stage7Runner(cfg, "tr-7", "lane-a")
	env, h, err := own.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if h == nil || !h.Shared || h.Token != parent.Token {
		t.Fatalf("same-lane dispatch did not share the lease: %+v", h)
	}
	want := credbroker.DispatchEnv(h.Token, cfg.BrokerURL, h.Lane, h.ID, h.ExpiresAt, h.MaxExpiresAt, h.Lease)
	if strings.Join(env, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unexpected lease-lane env: got %v want %v", env, want)
	}
	if !strings.Contains(strings.Join(env, "\n"), "BRIDGE_CRED_LEASE=lease-7") {
		t.Fatalf("lease-lane env has no BRIDGE_CRED_LEASE: %v", env)
	}
	if err := h.Settle("session-settled"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lc.Derive(context.Background(), parent.Token, credbroker.DeriveSpec{Lane: "lane-a", Lease: parent.Cap.Lease, Backend: parent.Cap.Backend}); err != nil {
		t.Fatalf("settling a shared dispatch revoked the lease: %v", err)
	}

	// Another lane: a one-hop child bound to the same lease.
	other := stage7Runner(cfg, "tr-7", "lane-b")
	_, child, err := other.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if child == nil || child.Shared || child.Token == parent.Token {
		t.Fatalf("other-lane dispatch did not derive: %+v", child)
	}
	if child.DerivedFrom != parent.Cap.ID || child.Lease != "lease-7" || child.Lane != "lane-b" {
		t.Fatalf("child binding wrong: %+v", child)
	}
	if child.MaxExpiresAt.After(parent.Cap.MaxExpiresAt) {
		t.Fatalf("child outlives the lease: %s > %s", child.MaxExpiresAt, parent.Cap.MaxExpiresAt)
	}

	// Lease death revokes both; a later dispatch cannot obtain a capability.
	if n, err := lc.EndLease(context.Background(), "lease-7", "", "lease-lost"); err != nil || n != 2 {
		t.Fatalf("end revoked=%d err=%v", n, err)
	}
	base := []string{"PATH=/usr/bin"}
	env, h, err = other.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), base)
	if err == nil || h != nil || env != nil {
		t.Fatal("configured dispatch after lease end must fail closed")
	}
}

func TestLeaseEndSupervisorDefaultOff(t *testing.T) {
	if sup, err := newLeaseEndSupervisor(envMap(nil), nil); sup != nil || err != nil {
		t.Fatalf("default must be off: %+v %v", sup, err)
	}
	for _, raw := range []string{"0", "off", "false", "no"} {
		if sup, err := newLeaseEndSupervisor(envMap(map[string]string{envCredLeaseEnd: raw}), nil); sup != nil || err != nil {
			t.Fatalf("%q must be off: %+v %v", raw, sup, err)
		}
	}
	if _, err := newLeaseEndSupervisor(envMap(map[string]string{envCredLeaseEnd: "on"}), nil); err == nil {
		t.Fatal("on without a socket must fail closed")
	}
	if _, err := newLeaseEndSupervisor(envMap(map[string]string{envCredLeaseEnd: "maybe"}), nil); err == nil {
		t.Fatal("an unrecognised value must be an error, not silently off")
	}
	// Off means the call site is a no-op even for a terminally dead lease.
	r := &acpRunner{}
	r.noteDeadLeaseCred(stage7Target("lease-7"), "lease lost")
}

type countingEnder struct {
	calls  atomic.Int64
	leases sync.Map
	err    error
}

func (c *countingEnder) EndLease(_ context.Context, lease, lane, reason string) (int, error) {
	c.calls.Add(1)
	c.leases.Store(lease, reason)
	if c.err != nil {
		return 0, c.err
	}
	return 1, nil
}

func TestLeaseEndSupervisorHookIdempotent(t *testing.T) {
	fake := &countingEnder{}
	sup := &leaseEndSupervisor{
		client: fake, logf: func(string, ...any) {},
		ended: map[string]bool{}, inflight: map[string]bool{},
	}
	r := &acpRunner{leaseEnd: sup}
	// Concurrent duplicate notifications (a lease seen dead by two passes)
	// must still produce one end call.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.noteDeadLeaseCred(stage7Target("lease-7"), "lease lost") }()
	}
	wg.Wait()
	sup.waitEnds()
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("hook called EndLease %d times, want 1", got)
	}
	// A later pass for the same lease is a no-op.
	r.noteDeadLeaseCred(stage7Target("lease-7"), "lease lost")
	sup.waitEnds()
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("second notification called EndLease again: %d", got)
	}

	// Recoverable states are never ended; another lease is independent.
	for _, tc := range []struct {
		status   string
		draining bool
		degraded bool
	}{
		{"draining", true, false},
		{"degraded", false, true},
		{"active", false, true},
	} {
		target := stage7Target("lease-8")
		target.Lease.Status = tc.status
		target.Lease.Draining = tc.draining
		target.Lease.Degraded = tc.degraded
		if leaseDeathTerminal(target, "lease draining") {
			t.Fatalf("status %q draining=%t degraded=%t classified terminal", tc.status, tc.draining, tc.degraded)
		}
	}
	if leaseDeathTerminal(stage7Target("lease-8"), "") {
		t.Fatal("an empty reason must not be terminal")
	}
}

func TestLeaseEndSupervisorRetriesAfterFailure(t *testing.T) {
	fake := &countingEnder{err: errors.New("socket gone")}
	sup := &leaseEndSupervisor{
		client: fake, logf: func(string, ...any) {},
		ended: map[string]bool{}, inflight: map[string]bool{},
	}
	r := &acpRunner{leaseEnd: sup}
	r.noteDeadLeaseCred(stage7Target("lease-9"), "lease lost")
	sup.waitEnds()
	if fake.calls.Load() != 1 || sup.endedLease("lease-9") {
		t.Fatalf("failed end must not be recorded as done")
	}
	// The next pass retries: the broker end is idempotent, so a retry is safe.
	fake.err = nil
	r.noteDeadLeaseCred(stage7Target("lease-9"), "lease lost")
	sup.waitEnds()
	if fake.calls.Load() != 2 || !sup.endedLease("lease-9") {
		t.Fatalf("retry did not end the lease: calls=%d ended=%t", fake.calls.Load(), sup.endedLease("lease-9"))
	}
}

func TestLeaseEndSupervisorEndsRealBrokerLease(t *testing.T) {
	srv, sock, lc := stage7Broker(t)
	parent, err := lc.Bootstrap(context.Background(), stage7LeaseSpec())
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := lc.Derive(context.Background(), parent.Token, credbroker.DeriveSpec{Lane: "lane-b", Lease: parent.Cap.Lease, Backend: parent.Cap.Backend})
	if err != nil {
		t.Fatal(err)
	}
	sup, err := newLeaseEndSupervisor(envMap(map[string]string{
		envCredLeaseEnd:    "on",
		envCredAdminSocket: sock,
	}), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	r := &acpRunner{leaseEnd: sup}
	r.noteDeadLeaseCred(stage7Target("lease-7"), "lease lost")
	r.noteDeadLeaseCred(stage7Target("lease-7"), "lease lost") // duplicate pass
	sup.waitEnds()

	for _, tok := range []string{parent.Token, child.Token} {
		if _, d := srv.Store.Authorize(tok, "git/test", "owner/demo.git", credbroker.OpFetch, "refs/heads/fix/x"); d == nil {
			t.Fatal("capability survived the lease-death hook")
		}
	}
	// Idempotent at the broker too: ending again reports nothing revoked.
	if n, err := lc.EndLease(context.Background(), "lease-7", "", "hook"); err != nil || n != 0 {
		t.Fatalf("second end revoked=%d err=%v", n, err)
	}
}
