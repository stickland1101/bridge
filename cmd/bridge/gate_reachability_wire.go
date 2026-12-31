package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// gateReachableCaps is the reachable executor-capability set for
// ApplyGateReachability. Default = declared vocabulary: only
// empty-capability blocked tasks exception, so wiring cannot mass
// mis-kill valid gates without a liveness signal.
// BRIDGE_GATE_REACHABLE_CAPS=actions,colab narrows explicitly;
// =none declares nothing reachable.
func gateReachableCaps() map[string]bool {
	raw, ok := os.LookupEnv("BRIDGE_GATE_REACHABLE_CAPS")
	if !ok {
		out := make(map[string]bool, len(bridgedb.GateExecutorCapabilities))
		for c := range bridgedb.GateExecutorCapabilities {
			out[c] = true
		}
		return out
	}
	out := map[string]bool{}
	for _, c := range strings.Split(raw, ",") {
		if c = strings.TrimSpace(c); c != "" && c != "none" {
			out[c] = true
		}
	}
	return out
}

// runGateReachabilityTick is the production caller (plan-67a69318):
// reconciler-owner tick -> ApplyGateReachability + L3 log line
// `gate_reachability checked=N exceptioned=M decisions=[...]`.
func runGateReachabilityTick(ctx context.Context, db *bridgedb.Store, sum *ownerTickSummary) {
	gate, err := db.ApplyGateReachability(ctx, gateReachableCaps())
	if err != nil {
		fmt.Fprintf(os.Stderr, "gate_reachability error: %v\n", err)
		return
	}
	sum.GateChecked = gate.Checked
	sum.GateExceptioned = gate.Exceptioned
	fmt.Printf("gate_reachability checked=%d exceptioned=%d decisions=%v\n",
		gate.Checked, gate.Exceptioned, gate.DecisionTaskIDs)
}
