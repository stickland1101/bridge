package dash

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// trunk-gate-12: production lane view is nil/Missing when unified dash
// read is not enabled or the queue is empty (observed=false), so the
// writer silently wrote nothing for 33m. When the unified DB itself is
// readable, an empty lane queue is an observed real zero and must still
// produce a lane-queue sample; unreadable DB writes nothing.
func TestRecordLaneQueueBackpressureFallsBackToUnifiedDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bp.db")
	st, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: path, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	c := &Collector{cfg: Config{BackpressureDBPath: path}}
	now := time.UnixMilli(1_700_000_000_000)
	c.recordLaneQueueBackpressure(nil, now)
	got := readBackpressure(path)
	if len(got) != 1 || got[0].Subject != "lane-queue" || got[0].Queued != 0 || got[0].Running != 0 {
		t.Fatalf("fallback sample = %+v; want one lane-queue zero sample", got)
	}
}

func TestRecordLaneQueueBackpressureFallbackUnreadableWritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-dir", "bp.db")
	c := &Collector{cfg: Config{BackpressureDBPath: path}}
	c.recordLaneQueueBackpressure(nil, time.Now())
	if got := readBackpressure(path); len(got) != 0 {
		t.Fatalf("unreadable fallback wrote %+v; want none", got)
	}
}
