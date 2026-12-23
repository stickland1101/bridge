package bridgedb

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChannelProbeDecisionLogFreshOnlyAndBounded(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	store, err := Open(ctx, Options{Path: dbPath, Role: "test", NoRegister: true})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	now := time.Unix(1700000000, 0)
	decisions := make([]ChannelProbeDecision, 0, 20)
	for i := 0; i < 20; i++ {
		decisions = append(decisions, ChannelProbeDecision{
			Class: "p0", Action: "dispatch", Channel: "subq",
			Reason: strings.Repeat("r", 400), Chain: []string{"subq"},
		})
	}
	summary := MarshalChannelProbeSummary([]string{"warn"}, []string{"err"}, decisions)
	if strings.Count(summary, `"class":"p0"`) != channelProbeMaxDecisions {
		t.Fatalf("summary decisions not bounded to %d: %s", channelProbeMaxDecisions, summary)
	}
	if strings.Contains(summary, strings.Repeat("r", 300)) {
		t.Fatal("decision reason was not clipped")
	}
	if err := store.RecordChannelProbeTick(ctx, ChannelProbeTick{
		TickID:       "decision-bounds-1",
		StartedAtMS:  now.UnixMilli(),
		FinishedAtMS: now.UnixMilli(),
		SummaryJSON:  summary,
	}); err != nil {
		t.Fatalf("record tick: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	fresh, err := ReadChannelProbeLatest(ctx, dbPath, now.Add(time.Minute).UnixMilli(), DefaultChannelProbeMaxAgeMS)
	if err != nil {
		t.Fatalf("fresh read: %v", err)
	}
	if fresh.Status != ChannelProbeStatusOK || len(fresh.Decisions) != channelProbeMaxDecisions {
		t.Fatalf("fresh summary = %+v", fresh)
	}
	stale, err := ReadChannelProbeLatest(ctx, dbPath, now.Add(10*time.Minute).UnixMilli(), DefaultChannelProbeMaxAgeMS)
	if err != nil {
		t.Fatalf("stale read: %v", err)
	}
	if stale.Status != ChannelProbeStatusStale || len(stale.Decisions) != 0 || stale.ResultsTotal != 0 {
		t.Fatalf("stale summary must be UNKNOWN without counts/decisions: %+v", stale)
	}
	missing, err := ReadChannelProbeLatest(ctx, filepath.Join(dir, "missing.db"), now.UnixMilli(), DefaultChannelProbeMaxAgeMS)
	if err != nil || missing.Status != ChannelProbeStatusNoData || len(missing.Decisions) != 0 {
		t.Fatalf("missing db = %+v err=%v", missing, err)
	}
}
