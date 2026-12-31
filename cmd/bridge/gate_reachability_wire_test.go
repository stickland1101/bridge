package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// plan-67a69318 wiring: reconciler-owner tick must call
// ApplyGateReachability and log the L3 line
// `gate_reachability checked=N exceptioned=M decisions=[...]`.
// Default reachable set = declared capability vocabulary, so only
// empty-capability blocked tasks exception (no mass mis-kill);
// BRIDGE_GATE_REACHABLE_CAPS narrows it explicitly.
func TestOwnerTickGateReachabilityWiring(t *testing.T) {
	bin, _, dbPath, args := setupOwnerPipelineFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "gate-wire-test"})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(id, cap string) {
		if _, err := st.CreateTask(ctx, bridgedb.TaskCreate{
			TaskID: id, Title: id, State: bridgedb.TaskStateBlocked,
			GateExecutorCapability: cap,
		}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	mk("gate-wire-empty", "")
	mk("gate-wire-actions", "actions")
	mk("gate-wire-colab", "colab")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := runBridge(t, bin, args...)
	if err != nil {
		t.Fatalf("owner tick failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "gate_reachability checked=3 exceptioned=1") {
		t.Fatalf("owner tick must log gate_reachability L3 line checked=3 exceptioned=1, got:\n%s", out)
	}
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	empty, err := db.GetTask(ctx, "gate-wire-empty")
	if err != nil || empty.State != bridgedb.TaskStateException {
		t.Fatalf("gate-wire-empty state=%s err=%v want exception", empty.State, err)
	}
	for _, id := range []string{"gate-wire-actions", "gate-wire-colab"} {
		got, err := db.GetTask(ctx, id)
		if err != nil || got.State != bridgedb.TaskStateBlocked {
			t.Fatalf("%s state=%s err=%v want blocked (declared vocab reachable by default)", id, got.State, err)
		}
	}
	var decisions int
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tasks WHERE task_id LIKE 'decision-gate-%' AND state='waiting_human'`).Scan(&decisions); err != nil {
		t.Fatal(err)
	}
	if decisions != 1 {
		t.Fatalf("decision-gate waiting_human rows=%d want 1", decisions)
	}
}
