package dash

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestSnapshotReadsDashSnapshotsStaleUnknown(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	observed := now.UnixMilli()
	if _, err := st.SyncDashSnapshot(ctx, bridgedb.DashSnapshot{
		ObservedAtMS:      observed,
		ComponentsPresent: true,
		Components: []bridgedb.DashComponent{
			{BackendID: "b1", Name: "b1", Kind: "local", State: "active", UpdatedAt: observed},
			{BackendID: "b2", Name: "b2", Kind: "local", State: "active", UpdatedAt: observed},
		},
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	c := &Collector{cfg: Config{BridgeDBPath: path}}
	snap := c.Snapshot()
	if snap.DashSnapshots.Status != "ok" || snap.DashSnapshots.Total != 1 || snap.DashSnapshots.Latest == nil {
		t.Fatalf("fresh snapshot dash_snapshots=%+v", snap.DashSnapshots)
	}
	// Rewind beyond freshness window: stale must omit latest/total (UNKNOWN).
	st, err = bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	old := now.Add(-30 * time.Minute).UnixMilli()
	if _, err := st.SQL().ExecContext(ctx, `UPDATE dash_snapshots SET collected_at=?`, old); err != nil {
		t.Fatal(err)
	}
	st.Close()
	snap2 := c.Snapshot()
	if snap2.DashSnapshots.Status != "stale" || snap2.DashSnapshots.Latest != nil || snap2.DashSnapshots.Total != 0 {
		t.Fatalf("stale snapshot dash_snapshots=%+v", snap2.DashSnapshots)
	}
}
