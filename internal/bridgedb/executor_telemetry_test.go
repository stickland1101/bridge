package bridgedb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/telemetry"
)

func ptrI64(v int64) *int64     { return &v }
func ptrF64(v float64) *float64 { return &v }

func TestExecutorTelemetryPersistsNullsZeroAndSynthetic(t *testing.T) {
	s := openTest(t, t.TempDir(), "dash", SourceBridge)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	measured := telemetry.Snapshot{
		Backend: "exec-a", CapturedAtMS: ptrI64(now), Source: telemetry.SourceMeasured,
		MemTotalMB: ptrI64(4096), MemAvailMB: nil,
		Load1: ptrF64(0), ACPSessions: ptrI64(0),
	}
	rec, err := s.UpsertExecutorTelemetry(ctx, measured, now+1)
	if err != nil {
		t.Fatal(err)
	}
	if rec.HistoryID <= 0 || rec.ObservedAtMS != now+1 {
		t.Fatalf("bad upsert record: %+v", rec)
	}
	got, err := s.GetExecutorTelemetry(ctx, "exec-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Snapshot.MemTotalMB == nil || *got.Snapshot.MemTotalMB != 4096 {
		t.Fatalf("mem total lost: %+v", got.Snapshot)
	}
	if got.Snapshot.MemAvailMB != nil {
		t.Fatalf("missing MemAvailMB became %v", *got.Snapshot.MemAvailMB)
	}
	if got.Snapshot.Load1 == nil || *got.Snapshot.Load1 != 0 ||
		got.Snapshot.ACPSessions == nil || *got.Snapshot.ACPSessions != 0 {
		t.Fatalf("explicit zero lost: %+v", got.Snapshot)
	}
	if got.Snapshot.Source != telemetry.SourceMeasured || got.Snapshot.Synthetic {
		t.Fatalf("source markers wrong: %+v", got.Snapshot)
	}

	// Synthetic estimate is explicit and must not populate measured memory.
	synth := telemetry.SyntheticFromEstimate("exec-a", now+100, 200)
	if _, err := s.UpsertExecutorTelemetry(ctx, synth, now+101); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetExecutorTelemetry(ctx, "exec-a")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Snapshot.Synthetic || got.Snapshot.Source != telemetry.SourceSynthetic ||
		got.Snapshot.EstimatedMemMB == nil || *got.Snapshot.EstimatedMemMB != 200 ||
		got.Snapshot.MemTotalMB != nil || got.Snapshot.MemAvailMB != nil {
		t.Fatalf("synthetic state wrong: %+v", got.Snapshot)
	}
	v := telemetry.Evaluate(got.Snapshot, time.UnixMilli(now+101), telemetry.DefaultStaleAfter)
	if !v.Synthetic || v.Complete {
		t.Fatalf("synthetic view wrong: %+v", v)
	}

	// A missing observation clears current measured fields while history keeps
	// the earlier measurement (NULL is never rewritten as zero).
	if _, err := s.UpsertExecutorTelemetry(ctx, telemetry.Missing("exec-a"), now+200); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetExecutorTelemetry(ctx, "exec-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Snapshot.Source != telemetry.SourceMissing || got.Snapshot.MemTotalMB != nil ||
		got.Snapshot.MemAvailMB != nil || got.Snapshot.Load1 != nil ||
		got.Snapshot.ACPSessions != nil || got.Snapshot.EstimatedMemMB != nil {
		t.Fatalf("missing row not cleared/nulled: %+v", got.Snapshot)
	}
	if v := telemetry.Evaluate(got.Snapshot, time.UnixMilli(now+201), telemetry.DefaultStaleAfter); !v.Stale || v.StaleReason != "missing" {
		t.Fatalf("missing row should evaluate stale: %+v", v)
	}

	hist, err := s.ListExecutorTelemetryHistory(ctx, "exec-a", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 {
		t.Fatalf("history len=%d want 3", len(hist))
	}
	if hist[0].Snapshot.Source != telemetry.SourceMissing || hist[2].Snapshot.MemTotalMB == nil ||
		*hist[2].Snapshot.MemTotalMB != 4096 {
		t.Fatalf("history order/content wrong: %+v", hist)
	}
	if hist[1].Snapshot.Source != telemetry.SourceSynthetic || hist[1].Snapshot.EstimatedMemMB == nil ||
		*hist[1].Snapshot.EstimatedMemMB != 200 {
		t.Fatalf("history synthetic row wrong: %+v", hist[1].Snapshot)
	}
	if hist[2].Snapshot.MemAvailMB != nil || hist[2].Snapshot.Load1 == nil || *hist[2].Snapshot.Load1 != 0 {
		t.Fatalf("history lost null/zero distinction: %+v", hist[2].Snapshot)
	}

	list, err := s.ListExecutorTelemetry(ctx)
	if err != nil || len(list) != 1 || list[0].Snapshot.Backend != "exec-a" {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	if _, err := s.GetExecutorTelemetry(ctx, "absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent backend err=%v want ErrNotFound", err)
	}
}

func TestExecutorTelemetryUpsertValidation(t *testing.T) {
	s := openTest(t, t.TempDir(), "dash", SourceBridge)
	ctx := context.Background()
	if _, err := s.UpsertExecutorTelemetry(ctx, telemetry.Snapshot{Source: telemetry.SourceMeasured}, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty backend err=%v want ErrInvalid", err)
	}
	bad, err := s.UpsertExecutorTelemetry(ctx, telemetry.Snapshot{Backend: "e", Source: "bogus"}, 1)
	if err != nil {
		t.Fatalf("unknown source should degrade to explicit missing, got %v", err)
	}
	if bad.Snapshot.Source != telemetry.SourceMissing {
		t.Fatalf("bogus source became %q want %q", bad.Snapshot.Source, telemetry.SourceMissing)
	}
	zero := telemetry.Snapshot{
		Backend: "zero", Source: telemetry.SourceMeasured,
		CapturedAtMS: ptrI64(123), MemTotalMB: ptrI64(2048), MemAvailMB: ptrI64(0),
		Load1: ptrF64(0), ACPSessions: ptrI64(0),
	}
	if _, err := s.UpsertExecutorTelemetry(ctx, zero, 200); err != nil {
		t.Fatalf("measured zero fields must be persistable: %v", err)
	}
	rec, err := s.GetExecutorTelemetry(ctx, "zero")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Snapshot.MemAvailMB == nil || *rec.Snapshot.MemAvailMB != 0 {
		t.Fatalf("measured zero avail lost: %+v", rec.Snapshot)
	}
}
