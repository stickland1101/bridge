package main

import (
	"context"
	"fmt"

	"github.com/stickland1101/bridge/internal/lanelledger"
)

// lanelledgerProbeReport is the production entry for the S4 probe:
// bridge flag-audit lanelledger-probe (read-only).
func lanelledgerProbeReport(dbPath string) string {
	l, err := lanelledger.Open(context.Background(), lanelledger.Options{
		Path: dbPath, Role: "lanelledger-probe", ReadOnly: true})
	if err != nil {
		return fmt.Sprintf("lanelledger-probe lanes=UNKNOWN drift_ok=false error=%v", err)
	}
	defer l.Close()
	lanes, err := l.List(context.Background(), lanelledger.LaneFilter{Limit: 5000})
	if err != nil {
		return fmt.Sprintf("lanelledger-probe lanes=UNKNOWN drift_ok=false error=%v", err)
	}
	return lanelledger.ProbeLine(lanes)
}
