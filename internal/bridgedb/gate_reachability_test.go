package bridgedb

import (
	"context"
	"testing"
	"time"
)

// plan-67a69318 P1 gate reachability: blocked task whose gate executor
// capability is missing/unreachable must not sit silently: it moves to
// exception and a human decision task is created (dedup on rerun).
// Reachable blocked tasks stay blocked.
func TestGateReachabilityUnreachableToException(t *testing.T) {
	st := openTest(t, t.TempDir(), "bridge", SourceBridge)
	ctx := context.Background()
	ttl := time.Now().Add(2 * time.Hour).UnixMilli()
	mk := func(id, cap string) {
		if _, err := st.CreateTask(ctx, TaskCreate{
			TaskID: id, Title: id, State: TaskStateBlocked,
			GateTTLAt: ttl, GateEvidenceSource: "probe", GateExecutorCapability: cap,
		}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	mk("gate-dead", "colab")
	mk("gate-empty", "")
	mk("gate-live", "actions")

	res, err := st.ApplyGateReachability(ctx, map[string]bool{"actions": true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Exceptioned != 2 || len(res.DecisionTaskIDs) != 2 {
		t.Fatalf("res=%+v want 2 exceptioned + 2 decisions", res)
	}
	for _, id := range []string{"gate-dead", "gate-empty"} {
		got, err := st.GetTask(ctx, id)
		if err != nil || got.State != TaskStateException {
			t.Fatalf("%s state=%s err=%v want exception", id, got.State, err)
		}
	}
	live, _ := st.GetTask(ctx, "gate-live")
	if live.State != TaskStateBlocked {
		t.Fatalf("gate-live state=%s want blocked", live.State)
	}
	for _, did := range res.DecisionTaskIDs {
		d, err := st.GetTask(ctx, did)
		if err != nil || d.State != TaskStateWaitingHuman || d.ActionKind != TaskActionHuman {
			t.Fatalf("decision %s = %+v err=%v", did, d, err)
		}
	}
	// rerun dedup: no new exception/decision
	res2, err := st.ApplyGateReachability(ctx, map[string]bool{"actions": true})
	if err != nil || res2.Exceptioned != 0 || len(res2.DecisionTaskIDs) != 0 {
		t.Fatalf("rerun res=%+v err=%v want zero", res2, err)
	}
}
