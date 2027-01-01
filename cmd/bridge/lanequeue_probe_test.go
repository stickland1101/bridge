package main

import (
	"strings"
	"testing"
)

func TestLanequeueProbeReportMissingDB(t *testing.T) {
	out := lanequeueProbeReport("/nonexistent/lane-queue.db", "/nonexistent/bridge.db")
	if !strings.Contains(out, "lanequeue-probe") || !strings.Contains(out, "drift_ok=false") ||
		!strings.Contains(out, "error=") {
		t.Fatalf("missing db must explicit error, never drift_ok: %s", out)
	}
}

func TestLanequeueProbeReportExactMissing(t *testing.T) {
	out := lanequeueProbeReport("/nonexistent/lane-queue.db", "/nonexistent/bridge.db")
	want := "lanequeue-probe tickets=UNKNOWN drift_ok=false error=legacy_missing_or_unreadable:"
	if !strings.HasPrefix(out, want) {
		t.Fatalf("got %q want prefix %q", out, want)
	}
}
