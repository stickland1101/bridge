package dashcollect

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A completed collect round must leave one real dash_snapshots row carrying
// its observation watermark, not merely update the four domain tables.
func TestCollectOncePersistsDashSnapshotRow(t *testing.T) {
	opts := writeFixtures(t)
	if _, err := CollectOnce(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	// A retry with the same clock observation must upsert, not duplicate.
	if _, err := CollectOnce(context.Background(), opts); err != nil {
		t.Fatal(err)
	}

	db := openReadOnly(t, opts.DBPath)
	if got := countRows(t, db, "dash_snapshots"); got != 1 {
		t.Fatalf("dash_snapshots rows=%d want 1 after one observed collect round", got)
	}
	var id, source, instanceID, rev, payload string
	var collectedAt, createdAt int64
	err := db.QueryRow(`SELECT snapshot_id,collected_at,source,instance_id,rev,payload_json,created_at
		FROM dash_snapshots`).Scan(&id, &collectedAt, &source, &instanceID, &rev, &payload, &createdAt)
	if err != nil {
		t.Fatal(err)
	}
	if id == "" || source != "bridge" || instanceID == "" || len(rev) != 64 {
		t.Fatalf("unexpected identity columns: id=%q source=%q instance=%q rev=%q", id, source, instanceID, rev)
	}
	if collectedAt != 1700000100000 || createdAt <= 0 {
		t.Fatalf("timestamps collected_at=%d created_at=%d", collectedAt, createdAt)
	}
	for _, secret := range []string{"secret-token", "secret-session", "resume_token"} {
		if strings.Contains(payload, secret) {
			t.Fatalf("dash_snapshots payload leaked %q: %s", secret, payload)
		}
	}
	var p struct {
		Version      int   `json:"version"`
		ObservedAtMS int64 `json:"observed_at_ms"`
		Components   struct {
			Present bool `json:"present"`
			Rows    int  `json:"rows"`
		} `json:"components"`
		Leases struct {
			Present bool `json:"present"`
			Rows    int  `json:"rows"`
		} `json:"leases"`
	}
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		t.Fatalf("payload not JSON: %v: %s", err, payload)
	}
	if p.Version != 1 || p.ObservedAtMS != collectedAt || !p.Components.Present || p.Components.Rows != 2 ||
		!p.Leases.Present || p.Leases.Rows != 3 {
		t.Fatalf("unexpected payload summary: %+v raw=%s", p, payload)
	}
}

func TestCollectOnceDashSnapshotsKillSwitch(t *testing.T) {
	t.Setenv("BRIDGE_DASH_SNAPSHOTS_WRITE", "0")
	opts := writeFixtures(t)
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !res.Components.Present {
		t.Fatalf("kill switch must only skip snapshot rows, got %+v", res)
	}
	db := openReadOnly(t, opts.DBPath)
	if got := countRows(t, db, "dash_snapshots"); got != 0 {
		t.Fatalf("dash_snapshots rows=%d want 0 with BRIDGE_DASH_SNAPSHOTS_WRITE=0", got)
	}
	if got := countRows(t, db, "backends"); got != 2 {
		t.Fatalf("backends rows=%d want 2 (domain collection still active)", got)
	}
}
