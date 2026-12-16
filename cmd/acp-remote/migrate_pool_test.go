package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestMigrationTargetExcludesPooledSourceBeforeClaim(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "on")
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	r.mgr = inflightTestManager(t)
	mgr := r.mgr
	now := time.Now()
	a := migrateTargetFixture("colab-a", sched.ColabLease{Status: "active", Role: "pool", Started: 1, Generation: 1, ExpiresAt: now.Add(3 * time.Hour).Unix()}, "")
	b := migrateTargetFixture("colab-b", a.Lease, "")
	b.Lease.ID = "id-colab-b"
	serve := func(l sched.ColabLease, slots int) (string, int) {
		srv := healthServer(t, client.Health{OK: true, Session: true, RuntimeID: l.ID, RuntimeKind: "colab", MaxSessions: slots, CPU: 4, MemTotalMB: 12000, MemAvailMB: 10000})
		return srv.URL, srv.Listener.Addr().(*net.TCPAddr).Port
	}
	aURL, aPort := serve(a.Lease, 20)
	_, bPort := serve(b.Lease, 4)
	rt := loadRouter(t, writeBackends(t, []map[string]any{
		{"name": "colab", "kind": "colab", "session": true, "exec": true, "url": aURL},
		{"name": "colab-alias", "kind": "colab", "session": true, "exec": true, "url": aURL},
	}))
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte("test-signing-key-0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		lease sched.ColabLease
		port  int
	}{{a.Lease, aPort}, {b.Lease, bPort}} {
		mgr.Colab.Leases[v.lease.Backend] = v.lease
		raw, _ := json.Marshal(map[string]any{"name": v.lease.Backend, "kind": "colab", "token_file": tokenPath,
			"lease_file": mgr.Colab.LeasePath, "listen": map[string]int{"backend": v.port, "relay": 18882}})
		if err := os.WriteFile(filepath.Join(dir, v.lease.Backend+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", ExecutorsDir: dir, EstMB: 80}
	r.admitFn = func(opts preflight.Options) []preflight.Target {
		plan, err := preflight.Choose(r.ctx, rt, mgr, opts)
		if err != nil {
			t.Fatal(err)
		}
		return plan.Ordered
	}
	original := r.admitFn(r.opts)
	if len(original) != 2 || original[0].Lease.ID != a.Lease.ID || original[0].Inflight == "" {
		t.Fatal("fixture did not produce a pooled winner and its alias")
	}
	releaseUnusedClaims(mgr, original, nil)
	tried := newMigrationTried(original[0])
	deadline := time.Now().Add(2 * time.Second)
	got, ok, why := r.migrationTargetWithReason(deadline, tried, time.Millisecond)
	if !ok || got.Lease.ID != b.Lease.ID || got.Inflight == "" {
		t.Fatalf("pooled source hid alternate: %s", why)
	}
	if counts := mgr.Colab.InflightCounts(time.Now()); len(counts) != 1 || counts[b.Lease.Backend] != 1 {
		t.Fatalf("only the physical destination may have a claim: %v", counts)
	}
	mgr.ReleaseColabInflight(got.Inflight)
	tried.mark(got)
	b.Lease.Generation++
	mgr.Colab.Leases[b.Lease.Backend] = b.Lease
	got, ok, why = r.migrationTargetWithReason(deadline, tried, time.Millisecond)
	if !ok || got.Lease.ID != b.Lease.ID || got.Lease.Generation != b.Lease.Generation {
		t.Fatalf("replacement generation did not become eligible: %s", why)
	}
	mgr.ReleaseColabInflight(got.Inflight)

	a.Lease.Status, b.Lease.Status = "lost", "lost"
	mgr.Colab.Leases[a.Lease.Backend], mgr.Colab.Leases[b.Lease.Backend] = a.Lease, b.Lease
	_, ok, why = r.migrationTargetWithReason(deadline, newMigrationTried(a), time.Hour)
	if ok || !strings.Contains(why, "colab-a: lease lost") || !strings.Contains(why, "colab-b: lease lost") {
		t.Fatalf("missing all-dead diagnostics: %s", why)
	}
}

func TestMigrationTriedPartialInventory(t *testing.T) {
	source := migrateTargetFixture("source", sched.ColabLease{Generation: 1}, "")
	a := migrateTargetFixture("a", sched.ColabLease{Generation: 1}, "")
	b := migrateTargetFixture("b", sched.ColabLease{Generation: 1}, "")
	ks, ka, kb := migrationLeaseGeneration(source), migrationLeaseGeneration(a), migrationLeaseGeneration(b)
	tried := newMigrationTried(source)
	tried.refresh(map[leaseGeneration]bool{ks: true, ka: true, kb: true}, true)
	tried.mark(a)
	tried.refresh(map[leaseGeneration]bool{kb: true}, false)
	tried.refresh(map[leaseGeneration]bool{ks: true, ka: true, kb: true}, true)
	if !tried.contains(ka) || !tried.contains(ks) {
		t.Fatal("partial observation reset an exclusion")
	}
	tried.refresh(map[leaseGeneration]bool{ks: true, kb: true}, true)
	if tried.contains(ka) || !tried.contains(ks) {
		t.Fatal("confirmed membership change did not reset attempts, or reset the source")
	}
}
