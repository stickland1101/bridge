package main

import (
	"context"
	"fmt"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

// lanequeueProbeReport is the production entry for the S5 probe:
// bridge flag-audit lanequeue-probe (read-only). Missing/unreadable
// sources are explicit error= lines, never drift_ok.
func lanequeueProbeReport(legacyPath, unifiedPath string) string {
	if legacyPath == "" {
		legacyPath = lanequeue.DefaultPath()
	}
	if unifiedPath == "" {
		unifiedPath = bridgedb.ConfiguredPath("laneq")
	}
	legacy, err := lanequeue.ReadView(legacyPath, 100000)
	if err != nil || legacy.Missing {
		return fmt.Sprintf("lanequeue-probe tickets=UNKNOWN drift_ok=false error=legacy_missing_or_unreadable:%v", err)
	}
	unified, err := lanequeue.ReadUnifiedView(context.Background(), unifiedPath, 100000, lanequeue.DefaultMaxDepth)
	if err != nil {
		return fmt.Sprintf("lanequeue-probe tickets=%d unified_mirror=UNKNOWN drift_ok=false error=%v", len(legacy.Tickets), err)
	}
	return lanequeue.ProbeLine(legacy.Tickets, unified.Tickets)
}
