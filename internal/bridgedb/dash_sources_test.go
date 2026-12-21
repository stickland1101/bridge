package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestDashSourcesSnapshotPruneAndWatermarks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(ctx, Options{Path: path, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	obs, err := st.SyncDashComponents(ctx, []DashComponent{
		{Name: "b1", Kind: "leased", URL: "http://127.0.0.1:1", Priority: 5, SessionEnabled: true, State: "active", UpdatedAt: 100},
		{Name: "b2", Kind: "remote", URL: "http://127.0.0.1:2", State: "active", UpdatedAt: 100},
	}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Source != SourceDashComponents || obs.RowCount != 2 || obs.Revision != 1 || len(obs.Fingerprint) != 64 {
		t.Fatalf("unexpected observation: %+v", obs)
	}
	if _, err := st.SyncDashComponents(ctx, []DashComponent{
		{Name: "b1", Kind: "leased", URL: "http://127.0.0.1:1", State: "active", UpdatedAt: 200},
	}, 2000); err != nil {
		t.Fatal(err)
	}
	rows, obs2, err := st.ListDashComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "b1" || obs2.Revision != 2 || obs2.RowCount != 1 {
		t.Fatalf("prune failed rows=%+v obs=%+v", rows, obs2)
	}

	if _, err := st.ReadSourceObservation(ctx, SourceDashLeases); !errors.Is(err, ErrNotFound) {
		t.Fatalf("never observed should be ErrNotFound, got %v", err)
	}
	if lrows, lobs, err := st.ListDashLeases(ctx); err != nil || len(lrows) != 0 || lobs.Revision != 0 {
		t.Fatalf("unobserved leases: rows=%v obs=%+v err=%v", lrows, lobs, err)
	}

	lev, err := st.SyncDashLeases(ctx, []DashLease{{
		LeaseID: "l1", Kind: "leased", Source: "bridge", Backend: "b1", State: "active", UpdatedAt: 50,
		MetadataJSON: `{"agent":"a"}`,
	}}, 3000)
	if err != nil || lev.Source != SourceDashLeases || lev.RowCount != 1 {
		t.Fatalf("lease sync: %+v err=%v", lev, err)
	}
	if _, err := st.SyncDashSessions(ctx, []DashSession{{
		SessionID: "s1", Backend: "b1", State: "active", StartedAt: 10, HeartbeatAt: 20,
	}}, 4000); err != nil {
		t.Fatal(err)
	}
	evObs, err := st.SyncDashEvents(ctx, []EventInput{{
		OccurredAt: 10000, Kind: "session.start", SessionID: "s1", Backend: "b1", PayloadJSON: `{"x":1}`,
	}}, 5000)
	if err != nil || evObs.Source != SourceDashEvents || evObs.RowCount != 1 {
		t.Fatalf("event sync: %+v err=%v", evObs, err)
	}
	events, err := st.QueryDashEvents(ctx, "session.", 10)
	if err != nil || len(events) != 1 || events[0].SessionID != "s1" {
		t.Fatalf("query events: %+v err=%v", events, err)
	}
}

func TestDashSessionEmptyIdentityDoesNotClobberKnownValues(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SyncDashSessions(ctx, []DashSession{{
		SessionID: "s-id", LaneID: "lane-1", ExternalID: "ext-1", State: "active", HeartbeatAt: 10,
	}}, 1000); err != nil {
		t.Fatal(err)
	}
	// A later observation without identity must not erase the join.
	if _, err := st.SyncDashSessions(ctx, []DashSession{{
		SessionID: "s-id", State: "active", HeartbeatAt: 20,
	}}, 2000); err != nil {
		t.Fatal(err)
	}
	rows, _, err := st.ListDashSessions(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	if rows[0].LaneID != "lane-1" || rows[0].ExternalID != "ext-1" {
		t.Fatalf("identity clobbered: %+v", rows[0])
	}
}
