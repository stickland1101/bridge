package preflight

// POOL-COLLAPSE-COLABH-20261221 F2P-3 / probes:
//
//  1. Sequential Choose with released inflight reservations reproduces the
//     pool collapse: equal health, colab-h established (started -1h) and
//     colab5 fresh (started -60s). Both dispatches land on colab-h even though
//     no session count has changed yet (the bind path releases inflight before
//     executor health catches up).
//  2. Probe (must pass): cross-tier auto selection does try kaggle3 once every
//     colab lease is rejected (saturated here). Therefore strict tier order
//     alone does not explain kaggle3 never taking over; the blocker must be
//     inventory/lease visibility or an executor-dead mark.
//  3. Probe (must pass): leases whose executor policies share a listen port are
//     not direct-probed; the pool path returns undecided and falls back to the
//     single sampled backend row, making fresh colab5 invisible to selection.
//     This is a concrete Q3 mechanism if colab5/kaggle3 shared the relay port
//     or lacked a same-name executor policy.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
)

func accLeaseRow(name, id, role string, ttl time.Duration, started int64) map[string]any {
	return map[string]any{
		"backend": name, "id": id, "status": "active", "role": role,
		"started": started, "expires_at": time.Now().Add(ttl).Unix(),
	}
}

func accHealth(name, leaseID string, sessions int) client.Health {
	return client.Health{OK: true, Name: name, Session: true,
		Sessions: int64(sessions), MaxSessions: 10, FreeSessions: 10 - sessions,
		MemTotalMB: 12000, MemAvailMB: 11000, MemWorkingMB: 1000,
		Load1: 0.2, CPU: 2, RuntimeKind: "colab", RuntimeID: leaseID,
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(3 * time.Hour).Unix()}
}

func accWriteLeasesAt(t *testing.T, path string, rows ...map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": rows})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceSequentialChooseCollapsesOntoColabH(t *testing.T) {
	now := time.Now()
	hSrv := healthServer(t, accHealth("colab-h", "lease-h", 0))
	c5Srv := healthServer(t, accHealth("colab5", "lease-c5", 0))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	accWriteLeasesAt(t, leasePath,
		accLeaseRow("colab-h", "lease-h", "pool", 3*time.Hour, now.Add(-time.Hour).Unix()),
		accLeaseRow("colab5", "lease-c5", "pool", 3*time.Hour, now.Add(-60*time.Second).Unix()),
	)
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-h", hSrv.URL, token, leasePath)
	writePoolExecutor(t, execDir, "colab5", c5Srv.URL, token, leasePath)

	cfg := backends(t, []map[string]any{
		{"name": "colab", "url": hSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi"}},
	})
	mgr := poolMgr(t, leasePath)
	opts := Options{NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir}

	var picks []string
	for i := 0; i < 2; i++ {
		plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr, opts)
		if err != nil {
			t.Fatal(err)
		}
		if !plan.OK() {
			t.Fatalf("choose %d rejected: %s", i+1, plan.RejectedText())
		}
		picks = append(picks, plan.Target.Lease.Backend)
		mgr.ReleaseColabInflight(plan.Target.Inflight)
	}
	if picks[0] == picks[1] {
		t.Fatalf("sequential Choose with released inflight collapsed onto %q twice (picks=%v); fresh idle colab5 never selected",
			picks[0], picks)
	}
}

func TestAcceptanceKaggleTakeoverWhenColabSaturated(t *testing.T) {
	now := time.Now()
	// colab-h is the only colab lease and is saturated (10/10 sessions).
	hSrv := healthServer(t, accHealth("colab-h", "lease-h", 10))
	kSrv := healthServer(t, client.Health{OK: true, Name: "kaggle3", Session: true,
		Sessions: 0, MaxSessions: 10, FreeSessions: 10,
		MemTotalMB: 12000, MemAvailMB: 11000, Load1: 0.2, CPU: 2,
		RuntimeKind: "kaggle", RuntimeID: "lease-k3",
		LeaseStatus: "active", LeaseExpiresAt: now.Add(3 * time.Hour).Unix()})

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	colabLease := filepath.Join(dir, "colab-lease.json")
	kaggleLease := filepath.Join(dir, "kaggle-lease.json")
	accWriteLeasesAt(t, colabLease,
		accLeaseRow("colab-h", "lease-h", "pool", 3*time.Hour, now.Add(-time.Hour).Unix()))
	accWriteLeasesAt(t, kaggleLease,
		accLeaseRow("kaggle3", "lease-k3", "pool", 3*time.Hour, now.Add(-time.Hour).Unix()))
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-h", hSrv.URL, token, colabLease)
	writeKindExecutor(t, execDir, "kaggle3", "kaggle", kSrv.URL, token, kaggleLease)

	cfg := backends(t, []map[string]any{
		{"name": "colab", "url": hSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi"}},
		{"name": "kaggle", "url": kSrv.URL, "kind": "kaggle", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi"}},
	})
	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFromSources([]sched.LeaseSource{
		{Kind: sched.LeaseKindColab, Path: colabLease},
		{Kind: sched.LeaseKindKaggle, Path: kaggleLease},
	}, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(dir, "executor-dead.json"))
	mgr.Colab.DeadPath = filepath.Join(dir, "executor-dead.json")

	plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr,
		Options{NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("saturated colab should fall through to kaggle3, rejected=%s", plan.RejectedText())
	}
	if plan.Target.Lease.Backend != "kaggle3" {
		t.Fatalf("expected kaggle3 takeover, got backend=%s lease=%s", plan.Target.Backend.Name, plan.Target.Lease.Backend)
	}
}

func TestAcceptanceSharedPortHidesFreshLeaseFromPool(t *testing.T) {
	now := time.Now()
	// Shared listen port between colab-h and colab5; sampled row reports colab-h.
	shared := healthServer(t, accHealth("colab-h", "lease-h", 1))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	accWriteLeasesAt(t, leasePath,
		accLeaseRow("colab-h", "lease-h", "active", 3*time.Hour, now.Add(-time.Hour).Unix()),
		accLeaseRow("colab5", "lease-c5", "pool", 3*time.Hour, now.Add(-60*time.Second).Unix()),
	)
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	port := portOf(t, shared.URL)
	writeExecutorOnPort(t, execDir, "colab-h", port, token, leasePath)
	writeExecutorOnPort(t, execDir, "colab5", port, token, leasePath)

	cfg := backends(t, []map[string]any{
		{"name": "colab", "url": shared.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi"}},
	})
	mgr := poolMgr(t, leasePath)
	plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr,
		Options{NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("shared-port fallback expected to pick sampled row, rejected=%s", plan.RejectedText())
	}
	if plan.Target.Lease.Backend != "colab-h" {
		t.Fatalf("probe expected shared-port fallback to sampled colab-h, got %q", plan.Target.Lease.Backend)
	}
}
