package supplyread

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func makeDashSnapshotsDB(t *testing.T, collectedAt int64, payload string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bridge.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE dash_snapshots (
		snapshot_id TEXT PRIMARY KEY,
		collected_at INTEGER NOT NULL,
		source TEXT NOT NULL DEFAULT 'bridge',
		instance_id TEXT NOT NULL DEFAULT '',
		rev TEXT NOT NULL DEFAULT '',
		payload_json TEXT NOT NULL DEFAULT '{}',
		created_at INTEGER NOT NULL,
		CHECK (length(payload_json) <= 65536)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO dash_snapshots(snapshot_id,collected_at,source,instance_id,rev,payload_json,created_at)
		VALUES ('sid-1',?,'bridge','inst-1',? ,?,?)`, collectedAt, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", payload, collectedAt+1); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadDashSnapshotsNoDataIsPassive(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "missing.db")
	got, err := ReadDashSnapshots(ctx, path, time.Now().UnixMilli(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusNoData || got.Latest != nil || got.Total != 0 {
		t.Fatalf("missing db summary=%+v", got)
	}
	if _, err := filepath.Glob(path); err != nil {
		t.Fatal(err)
	}
}

func TestReadDashSnapshotsFreshAndStale(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UnixMilli()
	payload := `{"version":1,"observed_at_ms":1,"components":{"present":true,"rows":2}}`
	path := makeDashSnapshotsDB(t, now, payload)
	fresh, err := ReadDashSnapshots(ctx, path, now, DefaultDashSnapshotMaxAgeMS)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != StatusOK || fresh.Total != 1 || fresh.Latest == nil ||
		fresh.Latest.SnapshotID != "sid-1" || string(fresh.Latest.Payload) != payload {
		t.Fatalf("fresh summary=%+v", fresh)
	}
	stale, err := ReadDashSnapshots(ctx, path, now+30*60*1000, DefaultDashSnapshotMaxAgeMS)
	if err != nil {
		t.Fatal(err)
	}
	if stale.Status != StatusStale || stale.Latest != nil || stale.Total != 0 || stale.ObservedAtMS == nil {
		t.Fatalf("stale summary=%+v", stale)
	}
}

func TestReadDashSnapshotsRejectsInvalidPayload(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UnixMilli()
	path := makeDashSnapshotsDB(t, now, `not-json`)
	got, err := ReadDashSnapshots(ctx, path, now, DefaultDashSnapshotMaxAgeMS)
	if err == nil || got.Status != StatusError {
		t.Fatalf("invalid payload summary=%+v err=%v", got, err)
	}
}
