package bridgedb

import (
	"context"
	"testing"
	"time"
)

// Impl3: generic log events (bridgedb.events) filter by lane/lease in
// addition to the existing source/level/kind/trace/time filters.

func TestQueryEventsLaneLeaseFilters(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir, "dash", SourceBridge)
	ctx := context.Background()
	base := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC).UnixMilli()
	for i, in := range []EventInput{
		{OccurredAt: base, Level: "info", Kind: "lane.heartbeat", LaneID: "lane-a", LeaseID: "lease-a", Message: "m1"},
		{OccurredAt: base + 1000, Level: "warn", Kind: "lane.heartbeat", LaneID: "lane-b", LeaseID: "lease-a", Message: "m2"},
		{OccurredAt: base + 2000, Level: "info", Kind: "other", LaneID: "lane-a", LeaseID: "lease-b", Message: "m3"},
	} {
		in.Source = SourceBridge
		if _, err := s.AppendEvent(ctx, in); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	cases := []struct {
		name string
		q    EventQuery
		want int
	}{
		{"lane", EventQuery{LaneID: "lane-a"}, 2},
		{"lease", EventQuery{LeaseID: "lease-a"}, 2},
		{"lane+lease", EventQuery{LaneID: "lane-a", LeaseID: "lease-a"}, 1},
		{"lane+level+time", EventQuery{LaneID: "lane-a", Level: "info", SinceMS: base + 1500}, 1},
		{"none", EventQuery{LaneID: "lane-z"}, 0},
	}
	for _, tc := range cases {
		got, err := s.QueryEvents(ctx, tc.q)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got) != tc.want {
			t.Fatalf("%s: got %d want %d (%+v)", tc.name, len(got), tc.want, got)
		}
	}
}
