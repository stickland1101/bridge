package bridgedb

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func appendPipelineRetentionEvent(t *testing.T, s *Store, changeID, trainID, kind string, at int64, seq int) {
	t.Helper()
	if _, _, err := s.AppendPipelineEvent(context.Background(), PipelineEvent{
		EventKey: fmt.Sprintf("retention:%s:%s:%d", changeID, kind, seq),
		ChangeID: changeID, TrainID: trainID, Kind: kind,
		ToState: "running", Source: PipelineSourceOwner, CreatedAtMS: at,
	}); err != nil {
		t.Fatalf("append pipeline event %s/%d: %v", kind, seq, err)
	}
}

func seedPipelineRetentionProjection(t *testing.T, s *Store, createdAt int64) (string, string) {
	t.Helper()
	changeID, trainID := "lane-retention-1", "train:lane-retention-1"
	if _, err := s.RecordPipelineObservation(context.Background(), PipelineObservation{
		Change: PipelineChange{
			ChangeID: changeID, LaneID: changeID, State: "running",
			CreatedAtMS: createdAt, UpdatedAtMS: createdAt,
		},
		Train: PipelineTrain{
			TrainID: trainID, ChangeID: changeID, LaneID: changeID,
			State: "running", Phase: "observed",
			CreatedAtMS: createdAt, UpdatedAtMS: createdAt,
		},
	}); err != nil {
		t.Fatalf("seed pipeline projection: %v", err)
	}
	return changeID, trainID
}

func TestPrunePipelineEventsAgeCapDryRunIdempotent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	s := openRetentionTest(t, now)
	changeID, trainID := seedPipelineRetentionProjection(t, s, now.Add(-50*24*time.Hour).UnixMilli())
	for i := 0; i < 3; i++ {
		at := now.Add(-40 * 24 * time.Hour).UnixMilli() + int64(i)
		appendPipelineRetentionEvent(t, s, changeID, trainID, "change_updated", at, i)
		appendPipelineRetentionEvent(t, s, changeID, trainID, "train_updated", at, i)
	}
	for i := 0; i < 3; i++ {
		at := now.Add(-time.Hour).UnixMilli() + int64(i)
		appendPipelineRetentionEvent(t, s, changeID, trainID, "change_updated", at, 100+i)
		appendPipelineRetentionEvent(t, s, changeID, trainID, "train_updated", at, 100+i)
	}
	policy := PipelineEventRetentionPolicy{
		MaxAgeMS: DefaultPipelineEventRetentionMaxAgeMS, MaxRows: 4, DryRun: true,
	}
	dry, err := s.PrunePipelineEvents(context.Background(), policy)
	if err != nil {
		t.Fatalf("dry prune pipeline_events: %v", err)
	}
	// 8 rows are older than 30d (2 observed + 6 old updates); the newest
	// change and train events are protected. 6 recent rows remain, so the cap
	// removes 2 more.
	if dry.DeletedByAge != 8 || dry.DeletedByCap != 2 || dry.DeletedTotal != 10 ||
		dry.Remaining != 4 || dry.Protected != 2 {
		t.Fatalf("dry result=%+v", dry)
	}
	var n int
	if err := s.SQL().QueryRow(`SELECT COUNT(*) FROM pipeline_events`).Scan(&n); err != nil || n != 14 {
		t.Fatalf("dry changed rows n=%d err=%v", n, err)
	}

	policy.DryRun = false
	first, err := s.PrunePipelineEvents(context.Background(), policy)
	if err != nil {
		t.Fatalf("prune pipeline_events: %v", err)
	}
	if first.DeletedTotal != 10 || first.Remaining != 4 {
		t.Fatalf("first result=%+v", first)
	}
	rec, err := s.ReconcilePipeline(context.Background())
	if err != nil || !rec.OK {
		t.Fatalf("reconcile after retention: ok=%v err=%v rec=%+v", rec.OK, err, rec)
	}
	second, err := s.PrunePipelineEvents(context.Background(), policy)
	if err != nil || second.DeletedTotal != 0 || second.Remaining != 4 {
		t.Fatalf("second result=%+v err=%v", second, err)
	}
}

func TestPrunePipelineEventsCapKeepsLatestPerProjection(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	s := openRetentionTest(t, now)
	changeID, trainID := seedPipelineRetentionProjection(t, s, now.UnixMilli())
	for i := 0; i < 5; i++ {
		appendPipelineRetentionEvent(t, s, changeID, trainID, "change_updated", now.UnixMilli()+int64(i), i)
		appendPipelineRetentionEvent(t, s, changeID, trainID, "train_updated", now.UnixMilli()+int64(i), i)
	}
	res, err := s.PrunePipelineEvents(context.Background(), PipelineEventRetentionPolicy{MaxRows: 1})
	if err != nil {
		t.Fatalf("prune pipeline_events: %v", err)
	}
	// 12 rows total, 2 protected, cap 1 -> the 10 unprotected rows go; the
	// protected floor leaves 2 rather than reaching the requested cap.
	if res.Protected != 2 || res.DeletedByCap != 10 || res.DeletedTotal != 10 || res.Remaining != 2 {
		t.Fatalf("result=%+v", res)
	}
	rec, err := s.ReconcilePipeline(context.Background())
	if err != nil || !rec.OK {
		t.Fatalf("reconcile after cap floor: ok=%v err=%v rec=%+v", rec.OK, err, rec)
	}
}
