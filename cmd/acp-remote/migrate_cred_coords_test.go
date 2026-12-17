package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// Migration leases come from the new scheduler, but their credential identity
// comes from the parent capability. Missing/stale scheduler coords must not
// reach the broker as a 403 lease-mismatch.
func TestMigrationCapabilityResolvesParentCoords(t *testing.T) {
	_, sock, lc := stage7Broker(t)
	ctx := context.Background()
	parent, err := lc.Bootstrap(ctx, stage7LeaseSpec())
	if err != nil {
		t.Fatal(err)
	}
	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example/v1",
		Spec: credbroker.DispatchSpec{Repo: "owner/demo.git"},
		Mode: credDispatchModeLease, LeaseTokenFile: writeLeaseTokenFile(t, parent.Token),
		CapabilityOnly: true,
	}
	r := stage7Runner(cfg, "tr-migrate", "")
	target := stage7Target("scheduler-lease-new")
	target.Lease.Backend = "stale-lab-backend"

	env, h, degraded, _, err := r.issueMigrationCredentialHandle(ctx, target, []string{"PATH=/usr/bin"})
	if err != nil {
		t.Fatalf("migration capability issuance failed: %v", err)
	}
	if degraded {
		t.Fatal("healthy parent binding should not degrade migration credentials")
	}
	if h == nil || h.Lease != parent.Cap.Lease || h.Backend != parent.Cap.Backend {
		t.Fatalf("migration did not inherit admitted parent coords: h=%+v parent=%s/%s",
			h, parent.Cap.Lease, parent.Cap.Backend)
	}
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, credbroker.EnvCredLease+"="+parent.Cap.Lease) {
		t.Fatalf("migration env missing admitted lease: %v", env)
	}
}

// A parent that cannot provide admitted lease coords must degrade the
// migration explicitly (no handle, no managed/static credential), not return
// an error that burns the lease budget into budget_exhausted.
func TestMigrationCapabilityIncompleteCoordsDegrades(t *testing.T) {
	_, sock, _ := stage7Broker(t)
	ctx := context.Background()
	admin := credbroker.NewAdminClient(sock)
	plain, err := admin.Issue(ctx, credbroker.DispatchSpec{
		Trace: "tr-plain", Lane: "lane-a", Repo: "owner/demo.git", Grants: stage7LeaseSpec().Grants,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example/v1",
		Spec: credbroker.DispatchSpec{Repo: "owner/demo.git"},
		Mode: credDispatchModeLease, LeaseTokenFile: writeLeaseTokenFile(t, plain.Token),
		CapabilityOnly: true,
	}
	r := stage7Runner(cfg, "tr-migrate", "lane-b")
	base := []string{
		"PATH=/usr/bin",
		"GIT_ASKPASS=/bin/false",
		credbroker.EnvCredToken + "=stale",
		"BRIDGE_CAPABILITY_ONLY=1",
	}

	env, h, degraded, reason, err := r.issueMigrationCredentialHandle(ctx, stage7Target("scheduler-lease-new"), base)
	if err != nil {
		t.Fatalf("incomplete coords must degrade, not fail: %v", err)
	}
	if !degraded || h != nil || reason == "" {
		t.Fatalf("expected explicit degradation: degraded=%t h=%v reason=%q", degraded, h, reason)
	}
	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{credbroker.EnvCredToken, credbroker.EnvCredLease, "GIT_ASKPASS"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("degraded env leaked %q: %v", forbidden, env)
		}
	}
}

func TestMigrationCapabilityMissingParentTokenDegrades(t *testing.T) {
	_, sock, _ := stage7Broker(t)
	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example/v1",
		Spec: credbroker.DispatchSpec{Repo: "owner/demo.git"},
		Mode: credDispatchModeLease,
		// Parent token was not materialized for this old session.
		LeaseTokenFile: filepath.Join(t.TempDir(), "missing.token"),
		CapabilityOnly: true,
	}
	r := stage7Runner(cfg, "tr-migrate", "lane-b")
	env, h, degraded, _, err := r.issueMigrationCredentialHandle(context.Background(), stage7Target("scheduler-lease-new"), nil)
	if err != nil {
		t.Fatalf("missing parent coords must degrade migration, not fail: %v", err)
	}
	if !degraded || h != nil || len(env) != 0 {
		t.Fatalf("expected empty degraded env, got degraded=%t h=%v env=%v", degraded, h, env)
	}
}
