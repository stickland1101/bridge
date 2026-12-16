package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestEnvFileCredentialPlaneTriggersLeaseDerive reproduces the production
// shape: credential-plane switches live only in the 0600 env file (with
// `export`/quotes), the declaration carries allow_integration and an exact
// single-repo binding, and the runner's lane differs from the lease lane so a
// real child capability must be derived rather than shared.
func TestEnvFileCredentialPlaneTriggersLeaseDerive(t *testing.T) {
	_, sock, lc := stage7Broker(t)

	parentSpec := stage7LeaseSpec()
	parentSpec.Trace = "tr-parent"
	parentSpec.Session = "sess-cred-prod"
	parentSpec.Lane = "lane-cred-prod"
	parentSpec.Lease = "lease-cred-prod"
	parentSpec.Repo = "stickland1101/bridge.git"
	parentSpec.Grants[0].AllowIntegration = true
	// Mirror the production declaration shape, which does not carry ref_deny.
	parentSpec.Grants[0].RefDeny = nil
	parent, err := lc.Bootstrap(context.Background(), parentSpec)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := writeLeaseTokenFile(t, parent.Token)

	declPath := filepath.Join(t.TempDir(), "lease-dispatch.json")
	decl := `{"repo":"stickland1101/bridge.git","grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*"],"allow_integration":true}]}`
	if err := os.WriteFile(declPath, []byte(decl), 0o600); err != nil {
		t.Fatal(err)
	}

	envPath := filepath.Join(t.TempDir(), "acp-remote.env")
	envBody := fmt.Sprintf(`# production rotation shape: secret + credential plane switches live here
export ANTHROPIC_AUTH_TOKEN='sk-file-only'
export BRIDGE_CRED_DISPATCH='on'
export BRIDGE_CRED_DISPATCH_MODE='lease'
export BRIDGE_CRED_CAPABILITY_ONLY='on'
BRIDGE_CRED_ADMIN_SOCKET=%s
BRIDGE_CRED_URL=https://cred.example/v1
BRIDGE_CRED_DECLARATION_FILE=%s
BRIDGE_CRED_LEASE_TOKEN_FILE=%s
export BRIDGE_CRED_LEASE_END='on'
`, sock, declPath, tokenFile)
	if err := os.WriteFile(envPath, []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Process env deliberately says off: the env file must win, exactly as it
	// does for the lane environment.
	t.Setenv(envCredDispatch, "off")
	t.Setenv(envCredCapabilityOnly, "off")
	t.Setenv(envCredLeaseEnd, "")
	t.Setenv(envCredAdminSocket, "")

	f := &acpFlags{envFrom: envPath, envKeys: "ANTHROPIC_AUTH_TOKEN", envFile: true}
	pairs, err := collectAcpEnv(f, "tr-prod")
	if err != nil {
		t.Fatal(err)
	}
	if f.lookupEnv(envCredDispatch) != "on" || f.lookupEnv(envCredCapabilityOnly) != "on" {
		t.Fatalf("env file values not visible to credential lookup: dispatch=%q capability=%q",
			f.lookupEnv(envCredDispatch), f.lookupEnv(envCredCapabilityOnly))
	}
	if err := validateCapabilityOnlyEnv(f.lookupEnv); err != nil {
		t.Fatalf("capability-only from env file rejected at startup: %v", err)
	}

	r := newAcpRunner(f, &acpConfig{trace: "tr-prod", lane: "lane-cred-canary"}, nil, pairs, time.Time{}, nil)
	if r.credDispatch == nil || r.credDispatch.err != nil {
		t.Fatalf("credential dispatch not wired from env file: %+v", r.credDispatch)
	}
	if !r.credDispatch.cfg.credDispatchLeaseMode() || !r.credDispatch.cfg.credDispatchCapabilityOnly() {
		t.Fatalf("lease/capability mode lost: %+v", r.credDispatch.cfg)
	}
	if len(r.credDispatch.cfg.Spec.Grants) != 1 || !r.credDispatch.cfg.Spec.Grants[0].AllowIntegration {
		t.Fatalf("declaration grants not loaded: %+v", r.credDispatch.cfg.Spec.Grants)
	}
	// Capability-only now defaults the pre-dispatch repo probe on; this test
	// covers env-file wiring, so stub the probe (probe behaviour itself is
	// pinned in cred_capbind_live_test.go).
	r.credDispatch.repoProbe = func(context.Context, string, string, string) (int, error) {
		return 200, nil
	}
	if r.leaseEnd == nil {
		t.Fatal("lease-end supervisor from env file was not wired")
	}

	env, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-cred-prod"), pairs)
	if err != nil {
		t.Fatalf("lease derive failed: %v", err)
	}
	if h == nil || h.Shared || h.DerivedFrom != parent.Cap.ID {
		t.Fatalf("expected derived child from lease %s, got %+v", parent.Cap.ID, h)
	}
	if h.Lease != "lease-cred-prod" || h.Lane != "lane-cred-canary" {
		t.Fatalf("derived binding wrong: %+v", h)
	}
	joined := strings.Join(env, "\n")
	for _, key := range []string{"BRIDGE_CRED_URL=", "BRIDGE_CRED_TOKEN=", "BRIDGE_CRED_EXPIRES=", "BRIDGE_CRED_MAX_EXPIRES=", "BRIDGE_CRED_ID=", "BRIDGE_CRED_LANE=", "BRIDGE_CRED_LEASE="} {
		if !strings.Contains(joined, key) {
			t.Fatalf("dispatched env missing %s", key)
		}
	}
	if err := h.Settle("test-done"); err != nil {
		t.Fatalf("settle derived child: %v", err)
	}
}

func TestCredDispatchLeaseModeAcceptsIntegrationDeclaration(t *testing.T) {
	tok := writeLeaseTokenFile(t, "cbt_"+strings.Repeat("B", 40))
	base := func(mode string) map[string]string {
		m := map[string]string{
			envCredDispatch:     "on",
			envCredAdminSocket:  "/tmp/cred-derive.sock",
			envCredBrokerURL:    "https://cred.example/v1",
			envCredDispatchMode: mode,
		}
		if mode == credDispatchModeLease {
			m[envCredLeaseTokenFile] = tok
		}
		return m
	}

	// Production declaration shape: allow_integration + exact single repo + fix/*.
	m := base(credDispatchModeLease)
	m[envCredDeclaration] = `{"repo":"stickland1101/bridge.git","grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*"],"allow_integration":true}]}`
	cfg, err := parseCredDispatchConfig(envMap(m))
	if err != nil {
		t.Fatalf("lease derivation rejected production declaration: %v", err)
	}
	if len(cfg.Spec.Grants) != 1 || !cfg.Spec.Grants[0].AllowIntegration {
		t.Fatalf("allow_integration not preserved: %+v", cfg.Spec.Grants)
	}

	// Lease derivation inherits the repo binding, so a declaration may omit it.
	m = base(credDispatchModeLease)
	m[envCredDeclaration] = `{"grants":[{"entry":"git/test","ops":["push"],"ref_allow":["refs/heads/fix/*"]}]}`
	if _, err := parseCredDispatchConfig(envMap(m)); err != nil {
		t.Fatalf("lease declaration without repo rejected: %v", err)
	}

	// A protected exact ref is accepted only when the declaration explicitly
	// carries allow_integration; the broker still checks the parent lease.
	m = base(credDispatchModeLease)
	m[envCredDeclaration] = `{"repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["push"],"ref_allow":["refs/heads/beta"],"allow_integration":true}]}`
	if _, err := parseCredDispatchConfig(envMap(m)); err != nil {
		t.Fatalf("lease allow_integration exact ref rejected: %v", err)
	}
	m[envCredDeclaration] = `{"repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["push"],"ref_allow":["refs/heads/beta"]}]}`
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil {
		t.Fatal("protected ref without allow_integration accepted in lease mode")
	}

	// Standalone issue mode must still refuse allow_integration: there is no
	// parent lease to narrow it against.
	m = base(credDispatchModeIssue)
	m[envCredDeclaration] = `{"repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["push"],"ref_allow":["refs/heads/fix/*"],"allow_integration":true}]}`
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil {
		t.Fatal("allow_integration accepted on standalone issue path")
	}
}

func TestCredDispatchLeaseSkipLogsExplicitReason(t *testing.T) {
	cfg := credDispatchConfig{
		AdminSocket:    "/nonexistent/cred-derive.sock",
		BrokerURL:      "https://cred.example/v1",
		Mode:           credDispatchModeLease,
		LeaseTokenFile: "/nonexistent/lease.token",
	}
	var logs []string
	r := &acpRunner{cfg: &acpConfig{trace: "tr-skip", lane: "lane-a"}}
	r.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	r.credDispatch = &credDispatchIssuer{cfg: cfg, client: mustAdminClient(cfg), logf: r.logf}
	base := []string{"PATH=/usr/bin"}
	env, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-skip"), base)
	if err != nil || h != nil || strings.Join(env, "\n") != strings.Join(base, "\n") {
		t.Fatalf("non-capability-only skip changed env: env=%v h=%v err=%v", env, h, err)
	}
	if len(logs) == 0 || !strings.Contains(strings.Join(logs, "\n"), "CRED-DISPATCH-LEASE-ERR") {
		t.Fatalf("lease derive skip was silent: %v", logs)
	}
}

// TestCredDispatchGenerationRejectsWildcardAndOutOfSubset pins the
// generation-side fail-loud contract: wildcard repo bindings are rejected with
// a readable exact-single-repo error in both modes, and when the lease
// declaration is available the dispatch ref_allow/ref_deny set must be a
// subset of it before any derive request reaches the broker.
func TestCredDispatchGenerationRejectsWildcardAndOutOfSubset(t *testing.T) {
	tok := writeLeaseTokenFile(t, "cbt_"+strings.Repeat("C", 40))
	base := func(mode string) map[string]string {
		m := map[string]string{
			envCredDispatch:     "on",
			envCredAdminSocket:  "/tmp/cred-derive.sock",
			envCredBrokerURL:    "https://cred.example/v1",
			envCredDispatchMode: mode,
		}
		if mode == credDispatchModeLease {
			m[envCredLeaseTokenFile] = tok
		}
		return m
	}
	wildcardDecl := `{"repo":"stickland1101/*.git","grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*"]}]}`
	for _, mode := range []string{credDispatchModeIssue, credDispatchModeLease} {
		m := base(mode)
		m[envCredDeclaration] = wildcardDecl
		_, err := parseCredDispatchConfig(envMap(m))
		if err == nil || !strings.Contains(err.Error(), "wildcard") || !strings.Contains(err.Error(), "exact single repo") {
			t.Fatalf("%s wildcard declaration err = %v, want readable exact single repo error", mode, err)
		}
	}
	// Empty-grant lease declarations still cannot smuggle a wildcard repo.
	m := base(credDispatchModeLease)
	m[envCredDeclaration] = `{"repo":"stickland1101/*.git"}`
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil || !strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("lease inherit wildcard repo err = %v, want exact single repo", err)
	}

	// Lease declaration file used by both cred-lease and the local subset gate.
	leaseSpecPath := filepath.Join(t.TempDir(), "cred-lease.json")
	leaseSpec := `{"trace":"tr-prod","session":"sess-prod","lane":"lane-cred-prod","backend":"colab","lease":"lease-cred-prod","repo":"stickland1101/bridge.git","ttl_s":600,"max_ttl_s":1800,"renew_interval_s":60,"max_renews":3,"grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*","refs/heads/feat/*","refs/heads/beta","refs/heads/crawl/*"],"allow_integration":true}]}`
	if err := os.WriteFile(leaseSpecPath, []byte(leaseSpec), 0o600); err != nil {
		t.Fatal(err)
	}

	validDecl := `{"repo":"stickland1101/bridge.git","grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*","refs/heads/crawl/*","refs/heads/beta"],"allow_integration":true}]}`
	m = base(credDispatchModeLease)
	m[envCredDeclaration] = validDecl
	m["BRIDGE_CRED_LEASE_SPEC"] = leaseSpecPath
	if _, err := parseCredDispatchConfig(envMap(m)); err != nil {
		t.Fatalf("valid exact/subset lease declaration rejected: %v", err)
	}

	outside := `{"repo":"stickland1101/bridge.git","grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/investigate/*"]}]}`
	m = base(credDispatchModeLease)
	m[envCredDeclaration] = outside
	m["BRIDGE_CRED_LEASE_SPEC"] = leaseSpecPath
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil || !strings.Contains(err.Error(), "outside the lease scope") {
		t.Fatalf("out-of-subset ref_allow err = %v, want outside the lease scope", err)
	}

	fullWildcard := `{"repo":"stickland1101/bridge.git","grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/*"]}]}`
	m = base(credDispatchModeLease)
	m[envCredDeclaration] = fullWildcard
	m["BRIDGE_CRED_LEASE_SPEC"] = leaseSpecPath
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil || !strings.Contains(err.Error(), "full wildcard") {
		t.Fatalf("full wildcard ref_allow err = %v, want full wildcard", err)
	}

	otherRepo := `{"repo":"stickland1101/colab-lab.git","grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*"]}]}`
	m = base(credDispatchModeLease)
	m[envCredDeclaration] = otherRepo
	m["BRIDGE_CRED_LEASE_SPEC"] = leaseSpecPath
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil || !strings.Contains(err.Error(), "outside lease repo") {
		t.Fatalf("other-repo declaration err = %v, want outside lease repo", err)
	}

	// A wildcard lease declaration itself fails readable at load time.
	wildcardSpecPath := filepath.Join(t.TempDir(), "cred-lease-wild.json")
	if err := os.WriteFile(wildcardSpecPath, []byte(strings.Replace(leaseSpec, "stickland1101/bridge.git", "stickland1101/*.git", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	m = base(credDispatchModeLease)
	m[envCredDeclaration] = validDecl
	m["BRIDGE_CRED_LEASE_SPEC"] = wildcardSpecPath
	if _, err := parseCredDispatchConfig(envMap(m)); err == nil || !strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("wildcard lease spec err = %v, want exact single repo", err)
	}
}
