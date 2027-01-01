package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/lanelledger"
)

// dispatchLanesProbeReport is the bridge-tdd-5 S3 production probe:
// dispatch ledger (idempotency truth) vs lanes.dispatch_id (index
// projection) double-record reconciliation. Read-only; missing ledger
// or DB is an explicit error line, never drift_ok. Id lists are capped
// at 10 names, counts are exact.
func dispatchLanesProbeReport(ledgerPath, dbPath string) string {
	ledgerIDs, err := dispatch.ListDispatchIDs(ledgerPath)
	if err != nil {
		return fmt.Sprintf(
			"dispatch-lanes-probe ledger=UNKNOWN lanes=UNKNOWN drift=UNKNOWN drift_ok=false error=%v", err)
	}
	l, err := lanelledger.Open(context.Background(), lanelledger.Options{
		Path: dbPath, Role: "dispatch-lanes-probe", ReadOnly: true})
	if err != nil {
		return fmt.Sprintf(
			"dispatch-lanes-probe ledger=%d lanes=UNKNOWN drift=UNKNOWN drift_ok=false error=%v",
			len(ledgerIDs), err)
	}
	defer l.Close()
	lanes, err := l.List(context.Background(),
		lanelledger.LaneFilter{Limit: 5000})
	if err != nil {
		return fmt.Sprintf(
			"dispatch-lanes-probe ledger=%d lanes=UNKNOWN drift=UNKNOWN drift_ok=false error=%v",
			len(ledgerIDs), err)
	}
	var laneIDs []string
	for _, lane := range lanes {
		if lane.DispatchID != "" {
			laneIDs = append(laneIDs, lane.DispatchID)
		}
	}
	onlyLedger, onlyLanes := dispatch.CompareDispatchIDs(ledgerIDs, laneIDs)
	drift := len(onlyLedger) + len(onlyLanes)
	return fmt.Sprintf(
		"dispatch-lanes-probe ledger=%d lanes=%d drift=%d missing_in_lanes=%s missing_in_ledger=%s drift_ok=%v",
		len(ledgerIDs), len(uniqueLaneIDs(laneIDs)), drift,
		capIDs(onlyLedger), capIDs(onlyLanes), drift == 0)
}

func uniqueLaneIDs(ids []string) []string {
	// Compare against empty set yields the deduped sorted id set.
	uniq, _ := dispatch.CompareDispatchIDs(ids, nil)
	return uniq
}

func capIDs(ids []string) string {
	if len(ids) == 0 {
		return "-"
	}
	if len(ids) > 10 {
		return strings.Join(ids[:10], ",") +
			fmt.Sprintf(",+%d", len(ids)-10)
	}
	return strings.Join(ids, ",")
}
