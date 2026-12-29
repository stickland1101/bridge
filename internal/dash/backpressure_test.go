package dash

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// trunk-gate-12: dash 可读 DB 背压; DB 缺失 => 空(UNKNOWN 不填假 0 行)。
func TestReadBackpressureFromDB(t *testing.T) {
	if got := readBackpressure(filepath.Join(t.TempDir(), "missing.db")); len(got) != 0 {
		t.Fatalf("missing db = %+v", got)
	}
	path := filepath.Join(t.TempDir(), "bp.db")
	s, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	in := bridgedb.BackpressureSample{ObservedAtMS: 1000, Subject: "integration", Queued: 5, Running: 2, OldestAgeMS: 60000, Snoozed: 1}
	if err := s.RecordBackpressure(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	s.Close()
	got := readBackpressure(path)
	if len(got) != 1 || got[0] != in {
		t.Fatalf("readBackpressure = %+v; want %+v", got, in)
	}
}
