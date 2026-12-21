package lanequeue

import (
	"strings"
	"testing"
)

func TestShadowQueueIsolationGuard(t *testing.T) {
	base := ShadowIsolation{
		Mode:            "shadow",
		QueuePath:       "/work/laneq-isolated/queue.db",
		QueueExplicit:   true,
		LedgerPath:      "/work/laneq-isolated/dispatches.jsonl",
		LedgerExplicit:  true,
		UnifiedPath:     "",
		UnifiedExplicit: false,
	}
	if err := ValidateShadowQueueIsolation(base); err != nil {
		t.Fatalf("isolated shadow config rejected: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*ShadowIsolation)
		want string
	}{
		{"queue implicit", func(o *ShadowIsolation) { o.QueueExplicit = false }, "BRIDGE_LANE_QUEUE"},
		{"ledger implicit", func(o *ShadowIsolation) { o.LedgerExplicit = false }, "BRIDGE_DISPATCH_LEDGER"},
		{"queue production path", func(o *ShadowIsolation) { o.QueuePath = "/home/collin/.local/state/bridge/lane-queue.db" }, "queue path"},
		{"ledger production path", func(o *ShadowIsolation) { o.LedgerPath = "/home/bridge/.local/state/bridge/dispatches.jsonl" }, "dispatch ledger path"},
		{"unified implicit", func(o *ShadowIsolation) { o.UnifiedPath = "/work/laneq-isolated/bridge.db" }, "BRIDGE_DB"},
		{"unified production path", func(o *ShadowIsolation) {
			o.UnifiedPath = "/home/collin/.local/state/bridge/bridge.db"
			o.UnifiedExplicit = true
		}, "unified DB path"},
	}
	for _, tc := range cases {
		o := base
		tc.mut(&o)
		err := ValidateShadowQueueIsolation(o)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v want substring %q", tc.name, err, tc.want)
		}
	}
	o := base
	o.UnifiedPath = "/work/laneq-isolated/bridge.db"
	o.UnifiedExplicit = true
	if err := ValidateShadowQueueIsolation(o); err != nil {
		t.Fatalf("isolated unified DB rejected: %v", err)
	}
	o.Mode = "real"
	o.QueueExplicit = false
	o.QueuePath = "/home/collin/.local/state/bridge/lane-queue.db"
	if err := ValidateShadowQueueIsolation(o); err != nil {
		t.Fatalf("real mode should not be shadow-guarded: %v", err)
	}
}

func TestShadowSinkIsolationGuard(t *testing.T) {
	if err := ValidateShadowSinkIsolation("shadow", "/work/laneq-isolated/sink.jsonl", true); err != nil {
		t.Fatalf("isolated shadow sink rejected: %v", err)
	}
	if err := ValidateShadowSinkIsolation("shadow", "/work/laneq-isolated/sink.jsonl", false); err == nil || !strings.Contains(err.Error(), "BRIDGE_LANE_SINK_LEDGER") {
		t.Fatalf("implicit sink ledger err=%v", err)
	}
	if err := ValidateShadowSinkIsolation("shadow", "/home/collin/.local/state/bridge/laneq-sink.jsonl", true); err == nil {
		t.Fatal("production sink ledger accepted in shadow mode")
	}
	if err := ValidateShadowSinkIsolation("real", "/home/collin/.local/state/bridge/laneq-sink.jsonl", false); err != nil {
		t.Fatalf("real sink unexpectedly guarded: %v", err)
	}
}
