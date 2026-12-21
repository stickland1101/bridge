package main

import (
	"context"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// Regression for the 2026-12-17 dispatch outage. The scheduler lease in
// preflight.Target is a colab-lab lease (id + backend name such as colab-a); it
// is not the credential lease (lease-cred-prod-..., backend pi-remote). Copying
// those fields into DeriveSpec made every derive fail the broker's admitted
// lease/backend check before it could mint anything.
func TestCredDispatchLeaseModeUsesParentBindingNotSchedulerLease(t *testing.T) {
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
	r := stage7Runner(cfg, "tr-7", "lane-a")
	target := stage7Target("scheduler-lease-42")
	target.Lease.Backend = "colab-a"

	env, h, err := r.issueDispatchCredentialHandle(ctx, target, nil)
	if err != nil {
		t.Fatalf("lease dispatch refused although the parent lease is valid: %v", err)
	}
	if h == nil || h.Lease != parent.Cap.Lease || h.Backend != parent.Cap.Backend {
		t.Fatalf("dispatch did not inherit the parent lease binding: %+v parent=%s/%s",
			h, parent.Cap.Lease, parent.Cap.Backend)
	}
	if !strings.Contains(strings.Join(env, "\n"), credbroker.EnvCredLease+"="+parent.Cap.Lease) {
		t.Fatalf("lane env does not carry the parent lease: %v", env)
	}
}

// The other side of the same boundary: a parent token that is not bound to a
// lease must still be refused in capability-only mode, never downgraded to a
// static credential or an unbound issue.
func TestCredDispatchLeaseModeRefusesUnboundParent(t *testing.T) {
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
	r := stage7Runner(cfg, "tr-unbound", "lane-a")
	if _, _, err := r.issueDispatchCredentialHandle(ctx, stage7Target("scheduler-lease-42"), nil); err == nil {
		t.Fatal("capability-only dispatch accepted a parent that is not bound to a lease")
	} else if !strings.Contains(err.Error(), "not bound to a lease") || !strings.Contains(err.Error(), "capability-only") {
		t.Fatalf("unexpected refusal: %v", err)
	}
}
