package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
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

func TestLanequeueProbeReportUnifiedMissing(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "q.db")
	s, err := lanequeue.Open(lanequeue.Options{
		Path: legacyPath, MaxDepth: 10,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.Enqueue(context.Background(), lanequeue.EnqueueRequest{
		DispatchID: "d-s5", AgentType: "pi", WorkingDir: "/work/x",
		Prompt: "probe", TTL: time.Hour,
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	out := lanequeueProbeReport(legacyPath, filepath.Join(dir, "missing-unified.db"))
	want := "lanequeue-probe tickets=1 unified_mirror=UNKNOWN drift_ok=false error="
	if !strings.HasPrefix(out, want) {
		t.Fatalf("got %q want prefix %q", out, want)
	}
}
