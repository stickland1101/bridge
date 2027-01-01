package lanelledger

import (
	"fmt"
	"strings"
)

// ProbeLine is the bridge-tdd-5 S4 audit probe. Audit verdict: lanes
// lifecycle fields (state/external/branch/transcript/heartbeat/
// failure_class/evidence) are independent session truth, kept. Derived
// task-level views are plan.go ReconcilePlan (reads a PLAN checkbox
// file; PLAN retired 2026-12-28, task-table is sole task truth) and
// tasks.go materializeTasks (lanes -> bridgedb tasks/task_events
// projection). Both are projections, not truth. This probe exposes the
// mapping drift that must reach zero before either view is deleted:
// active lanes with neither ticket_id nor dispatch_id cannot be joined
// to task-table/dispatch truth. Terminal unmapped lanes are history.
func ProbeLine(lanes []Lane) string {
	mapped := 0
	var unmapped []string
	for _, lane := range lanes {
		if strings.TrimSpace(lane.DispatchID) != "" || strings.TrimSpace(lane.TicketID) != "" {
			mapped++
			continue
		}
		if isActiveState(lane.State) {
			unmapped = append(unmapped, lane.LaneID)
		}
	}
	ids := capProbeIDs(unmapped)
	return fmt.Sprintf(
		"lanelledger-probe lanes=%d mapped=%d unmapped_active=%d unmapped_ids=%s drift_ok=%v derived_views=plan_reconcile,tasks_projection",
		len(lanes), mapped, len(unmapped), ids, len(unmapped) == 0)
}

func isActiveState(state string) bool {
	switch CanonicalState(state) {
	case StateQueued, StateDispatching, StateRunning, StateStalled, StateBlocked:
		return true
	}
	return false
}

func capProbeIDs(ids []string) string {
	if len(ids) == 0 {
		return "-"
	}
	if len(ids) > 10 {
		return strings.Join(ids[:10], ",") + fmt.Sprintf(",+%d", len(ids)-10)
	}
	return strings.Join(ids, ",")
}
