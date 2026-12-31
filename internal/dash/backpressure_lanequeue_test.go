package dash

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

// trunk-gate-12 successor: heavy-queue (memmon) absent on new server, so
// lane-queue real Stats must feed backpressure sample; missing view writes
// nothing (UNKNOWN, never fake zero).
func TestRecordLaneQueueBackpressureWritesSample(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bp.db")
	c := &Collector{cfg: Config{BackpressureDBPath: path}}
	now := time.UnixMilli(1_700_000_000_000)
	v := &lanequeue.View{Stats: lanequeue.Stats{
		Queued: 4, Granted: 1, Dispatched: 2,
		OldestQueuedMS: now.UnixMilli() - 90_000,
	}}
	c.recordLaneQueueBackpressure(v, now)
	got := readBackpressure(path)
	if len(got) != 1 {
		t.Fatalf("samples = %+v; want 1", got)
	}
	s := got[0]
	if s.Subject != "lane-queue" || s.Queued != 4 || s.Running != 3 ||
		s.OldestAgeMS != 90_000 || s.ObservedAtMS != now.UnixMilli() {
		t.Fatalf("sample = %+v", s)
	}
}

func TestRecordLaneQueueBackpressureSkipsMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bp.db")
	c := &Collector{cfg: Config{BackpressureDBPath: path}}
	c.recordLaneQueueBackpressure(nil, time.Now())
	c.recordLaneQueueBackpressure(&lanequeue.View{Missing: true}, time.Now())
	if got := readBackpressure(path); len(got) != 0 {
		t.Fatalf("missing lane queue wrote %+v; want no sample", got)
	}
	// Future oldest timestamp clamps age to 0, never negative.
	now := time.UnixMilli(1_700_000_000_000)
	c.recordLaneQueueBackpressure(&lanequeue.View{Stats: lanequeue.Stats{
		Queued: 1, OldestQueuedMS: now.UnixMilli() + 5_000,
	}}, now)
	got := readBackpressure(path)
	if len(got) != 1 || got[0].OldestAgeMS != 0 {
		t.Fatalf("clamped sample = %+v", got)
	}
}

func TestRecordLaneQueueBackpressureBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bp.db")
	now := time.UnixMilli(1_700_000_000_000)
	// Fallback path: BridgeDBPath used when BackpressureDBPath empty.
	c := &Collector{cfg: Config{BridgeDBPath: path}}
	// Oldest exactly now: age 0 boundary.
	c.recordLaneQueueBackpressure(&lanequeue.View{Stats: lanequeue.Stats{
		Queued: 2, OldestQueuedMS: now.UnixMilli(),
	}}, now)
	got := readBackpressure(path)
	if len(got) != 1 || got[0].OldestAgeMS != 0 || got[0].Queued != 2 {
		t.Fatalf("boundary sample = %+v", got)
	}
	// No oldest (0): age stays 0.
	c.recordLaneQueueBackpressure(&lanequeue.View{Stats: lanequeue.Stats{Queued: 1}}, now)
	got = readBackpressure(path)
	if len(got) != 1 || got[0].OldestAgeMS != 0 {
		t.Fatalf("no-oldest sample = %+v", got)
	}
	// Nil collector: no panic, no write.
	var nilC *Collector
	nilC.recordLaneQueueBackpressure(&lanequeue.View{}, now)
	// No write path configured: silent.
	(&Collector{}).recordLaneQueueBackpressure(&lanequeue.View{Stats: lanequeue.Stats{Queued: 9}}, now)
}
