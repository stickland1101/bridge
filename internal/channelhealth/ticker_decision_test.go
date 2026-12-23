package channelhealth

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Fail-first fixture: a probe tick persists the routing decision log, not only
// the raw breaker observations. The log is bounded and never carries secrets.
func TestProbeTickPersistsDecisionLog(t *testing.T) {
	const secret = "TICKER_DECISION_SECRET"
	now := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	store := openTickerTestDB(t, filepath.Join(dir, "bridge.db"))
	up := newFakeUpstream(t, secret)
	cfg := v2SingleConfig(up.baseURL("ok"))

	_, tick, err := RunProbeTick(context.Background(), cfg, filepath.Join(dir, "state.json"), store, TickerOptions{
		TickID: "decision-log-1",
		Probe:  tickProbeOptions(now, secret, filepath.Join(dir, "inbox")),
	})
	if err != nil {
		t.Fatalf("probe tick: %v", err)
	}
	if len(tick.Decisions) != 3 {
		t.Fatalf("tick decisions = %d, want one per task class: %+v", len(tick.Decisions), tick.Decisions)
	}
	want := map[string]bool{"p0": false, "normal": false, "volume": false}
	for _, d := range tick.Decisions {
		if _, ok := want[d.Class]; !ok {
			t.Fatalf("unexpected decision class %q", d.Class)
		}
		want[d.Class] = true
		if d.Action == "" || d.Reason == "" {
			t.Fatalf("decision %+v must carry action and reason", d)
		}
	}
	for class, seen := range want {
		if !seen {
			t.Fatalf("missing decision for class %q: %+v", class, tick.Decisions)
		}
	}

	var summary string
	if err := store.SQL().QueryRow(`SELECT summary_json FROM channel_probe_ticks WHERE tick_id=?`, "decision-log-1").Scan(&summary); err != nil {
		t.Fatalf("read summary_json: %v", err)
	}
	if strings.Contains(summary, secret) {
		t.Fatalf("decision summary leaked the channel credential")
	}
	var doc struct {
		Decisions []struct {
			Class  string `json:"class"`
			Action string `json:"action"`
			Reason string `json:"reason"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal([]byte(summary), &doc); err != nil {
		t.Fatalf("summary_json is not valid JSON: %v (%s)", err, summary)
	}
	if len(doc.Decisions) != 3 {
		t.Fatalf("persisted decisions = %d, want 3: %s", len(doc.Decisions), summary)
	}
}
