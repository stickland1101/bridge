package main

import (
	"context"
	"fmt"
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

// 迁移签发必须显式拿到 parent capability 的 admitted lease/backend/lane；
// 拿不到时明确降级（MIGRATE-CRED-DEGRADE）继续接管，不杀会话。
func TestMigrationCapabilityDegradesOnUnboundParent(t *testing.T) {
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
	r := stage7Runner(cfg, "tr-migrate", "lane-a")
	var logs []string
	r.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	env, h := r.migrationCapabilityEnv(ctx, stage7Target("scheduler-lease-42"), []string{"FOO=1"})
	if h != nil {
		t.Fatalf("unbound parent must not produce a handle: %+v", h)
	}
	if len(env) != 1 || env[0] != "FOO=1" {
		t.Fatalf("degrade should keep base env, got %v", env)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "MIGRATE-CRED-DEGRADE") {
		t.Fatalf("degrade must log explicitly: %v", logs)
	}
}

// 合法 parent 在迁移签发时明确解析出 lease/backend/lane 并记录 binding 日志。
func TestMigrationCapabilityResolvesParentCoordinates(t *testing.T) {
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
	r := stage7Runner(cfg, "tr-migrate", "lane-a")
	var logs []string
	r.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	r.credDispatch.logf = r.logf
	target := stage7Target("scheduler-lease-42")
	target.Lease.Backend = "colab-a"
	env, h := r.migrationCapabilityEnv(ctx, target, nil)
	if h == nil || h.Lease != parent.Cap.Lease || h.Backend != parent.Cap.Backend || h.Lane == "" {
		t.Fatalf("migration capability lacks admitted coordinates: h=%+v", h)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "CRED-DISPATCH-BINDING") ||
		!strings.Contains(joined, "lease="+parent.Cap.Lease) ||
		!strings.Contains(joined, "backend="+parent.Cap.Backend) {
		t.Fatalf("missing explicit binding log: %v", logs)
	}
	if !strings.Contains(strings.Join(env, "\n"), credbroker.EnvCredLease+"="+parent.Cap.Lease) {
		t.Fatalf("env missing lease coordinate: %v", env)
	}
}
