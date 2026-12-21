package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/execmodel"
)

func TestExecutorHeartbeatRoundTrip(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(5000)
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	i := func(v int) *int { return &v }
	i64 := func(v int64) *int64 { return &v }
	f := func(v float64) *float64 { return &v }
	rec := ExecutorHeartbeatRecord{
		Descriptor: execmodel.Descriptor{
			Name: "exec-a", Host: "host-a", OS: "linux", Version: "vtest",
			UptimeS: i64(123), CPUCores: i(8), MemTotalMB: i64(16000),
			MemAvailMB: i64(0), Load1: f(0), Sessions: i64(2),
			Source:       execmodel.SourceResident,
			Lease:        execmodel.Lease{},
			Capabilities: []string{"git", "session"},
		},
		State: execmodel.StateHealthy, Reason: "recovered",
		LastSeq: 42, LastFrameAtMS: 4900, ConsecutiveHealthy: 3, HealthySinceMS: 4000,
		UpdatedAtMS: 5000,
	}
	if err := s.UpsertExecutorHeartbeat(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetExecutorHeartbeat(ctx, "exec-a")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, rec) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, rec)
	}
	// A real zero (mem_avail=0, load=0) must survive as zero, not become NULL.
	if got.Descriptor.MemAvailMB == nil || *got.Descriptor.MemAvailMB != 0 || got.Descriptor.Load1 == nil || *got.Descriptor.Load1 != 0 {
		t.Fatalf("measured zero lost: %+v", got.Descriptor)
	}

	// Lease source + upsert idempotence (same executor, new state).
	rec.Descriptor.Name = "exec-b"
	rec.Descriptor.Source = execmodel.SourceColab
	rec.Descriptor.Lease = execmodel.Lease{Kind: "colab", ID: "lease-1", ExpiresAtMS: 9000}
	rec.Descriptor.MemTotalMB = nil
	rec.State = execmodel.StateSuspect
	rec.Reason = "missed_frames"
	if err := s.UpsertExecutorHeartbeat(ctx, rec); err != nil {
		t.Fatal(err)
	}
	rec.State = execmodel.StateUnknown
	rec.Reason = "stale"
	if err := s.UpsertExecutorHeartbeat(ctx, rec); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListExecutorHeartbeats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Descriptor.Name != "exec-a" || all[1].Descriptor.Name != "exec-b" {
		t.Fatalf("list = %+v", all)
	}
	if all[1].State != execmodel.StateUnknown || all[1].Descriptor.MemTotalMB != nil {
		t.Fatalf("upsert/scan = %+v", all[1])
	}
	if all[1].Descriptor.Source != execmodel.SourceColab || all[1].Descriptor.Lease.ExpiresAtMS != 9000 {
		t.Fatalf("lease lost: %+v", all[1].Descriptor)
	}

	if _, err := s.GetExecutorHeartbeat(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing executor err=%v, want ErrNotFound", err)
	}
}

func TestExecutorHeartbeatRejectsInvalid(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.UpsertExecutorHeartbeat(ctx, ExecutorHeartbeatRecord{State: execmodel.StateHealthy}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name err=%v", err)
	}
	if err := s.UpsertExecutorHeartbeat(ctx, ExecutorHeartbeatRecord{Descriptor: execmodel.Descriptor{Name: "x"}, State: "NOPE"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad state err=%v", err)
	}
}
