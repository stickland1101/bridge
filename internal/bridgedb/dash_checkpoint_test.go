package bridgedb

import (
	"context"
	"path/filepath"
	"testing"
)

// Freshness周期stale根因: shadow用immutable=1被动读忽略WAL, collect写入
// 只在WAL里时被动读看到的是上次checkpoint的旧观测, 年龄周期性超300s判
// stale且local health unknown, 断30帧证据窗。SyncDashSnapshot后必须
// checkpoint, 使被动读立刻看到本轮观测。
func TestSyncDashSnapshotCheckpointsForPassiveReader(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(ctx, Options{Path: path, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SyncDashSnapshot(ctx, DashSnapshot{
		ObservedAtMS:      1798540000000,
		ComponentsPresent: true,
		Components: []DashComponent{
			{Name: "local", Kind: "local", State: "active", UpdatedAt: 1798540000},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Writer stays open (production collect/dash long-lived): passive
	// immutable reader must still see this round, not wait for the
	// autocheckpoint cycle.
	passive, err := OpenPassiveReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer passive.Close()
	rows, obs, err := passive.ListDashComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "local" {
		t.Fatalf("passive reader missed WAL-only components: rows=%+v", rows)
	}
	if obs.ObservedAtMS != 1798540000000 {
		t.Fatalf("passive reader observation stale: %+v", obs)
	}
}
