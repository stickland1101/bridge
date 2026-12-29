package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/routinggate"
)

func writeEv(t *testing.T, ev routinggate.Evidence) string {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "evidence.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRun(t *testing.T) {
	if rc := run(nil); rc != 2 {
		t.Fatalf("no args rc=%d want 2", rc)
	}
	if rc := run([]string{"a", "b"}); rc != 2 {
		t.Fatalf("two args rc=%d want 2", rc)
	}
	if rc := run([]string{filepath.Join(t.TempDir(), "missing.json")}); rc != 2 {
		t.Fatalf("unreadable rc=%d want 2", rc)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{bad}); rc != 2 {
		t.Fatalf("malformed rc=%d want 2", rc)
	}
	good := routinggate.Evidence{SourceHost: "8.221.108.244", ExportedAtMs: time.Now().UnixMilli(), RoutingAppliedReadback: true, RoutingMode: "applied", RoutingDecisionRows: 1, DecisionHasScoreComponents: true, DynamicConcurrencyApplied: true, ConcurrencyDerivedFromMeasuredSignals: true, DefaultUnlimitedCircuitBreak: true, RoutedSessionTrueRows: 1, RoutedFramesOrTurns: 1}
	if rc := run([]string{writeEv(t, good)}); rc != 0 {
		t.Fatalf("good rc=%d want 0", rc)
	}
	good.RoutedSessionTrueRows = 0
	if rc := run([]string{writeEv(t, good)}); rc != 1 {
		t.Fatalf("fail rc=%d want 1", rc)
	}
	zero := 0
	good.RoutingMode = "shadow"
	good.RoutingDecisionRows = 20
	good.ShadowFalseTransfers = &zero
	if rc := run([]string{writeEv(t, good)}); rc != 3 {
		t.Fatalf("shadow rc=%d want 3", rc)
	}
}
