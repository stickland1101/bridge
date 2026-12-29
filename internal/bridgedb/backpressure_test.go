package bridgedb

import (
	"context"
	"path/filepath"
	"testing"
)

// trunk-gate-12 场景表:
// Given 空 DB, When 记录背压样本, Then LatestBackpressure 读回同值;
// When 同 subject 更新, Then 替换不追加; 非法样本(负数/空 subject)拒绝。
func TestBackpressureRecordAndLatest(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bp.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if got, err := s.LatestBackpressure(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty latest = %+v, %v", got, err)
	}
	in := BackpressureSample{ObservedAtMS: 1000, Subject: "integration", Queued: 7, Running: 3, OldestAgeMS: 90000, Snoozed: 2}
	if err := s.RecordBackpressure(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := s.LatestBackpressure(ctx)
	if err != nil || len(got) != 1 || got[0] != in {
		t.Fatalf("latest = %+v, %v; want %+v", got, err, in)
	}
	in.ObservedAtMS, in.Queued = 2000, 1
	if err := s.RecordBackpressure(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err = s.LatestBackpressure(ctx)
	if err != nil || len(got) != 1 || got[0].Queued != 1 || got[0].ObservedAtMS != 2000 {
		t.Fatalf("replaced latest = %+v, %v", got, err)
	}
	if err := s.RecordBackpressure(ctx, BackpressureSample{ObservedAtMS: 3000, Subject: "", Queued: 1}); err == nil {
		t.Fatal("empty subject accepted")
	}
	if err := s.RecordBackpressure(ctx, BackpressureSample{ObservedAtMS: 3000, Subject: "x", Queued: -1}); err == nil {
		t.Fatal("negative queued accepted")
	}
}
