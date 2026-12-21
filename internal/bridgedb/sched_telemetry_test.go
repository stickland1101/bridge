package bridgedb

import (
	"context"
	"errors"
	"testing"
)

func TestSchedTelemetryLifecycleAndReplenishMonotonic(t *testing.T) {
	store := openTest(t, t.TempDir(), "bridge", "bridge")
	defer store.Close()
	ctx := context.Background()
	base := int64(1700000000000)
	in := SchedTelemetryInput{
		LeaseLifecycle: []SchedLeaseLifecycle{{
			LeaseID: "cl-1", Kind: "colab", Source: SourceBridge,
			Backend: "colab-a", Role: "active", State: "draining", LifeState: "alive", BornAtMS: base,
		}},
		ReplenishObservations: []SchedReplenishObservation{{
			ObservationKey: "drain:colab:cl-1", Kind: "colab", Source: SourceBridge,
			LeaseID: "cl-1", TriggerKind: "drain", TriggerAtMS: base + 1000,
			Status: "in_progress",
		}},
	}
	sync, err := store.SyncSchedTelemetry(ctx, in, base+2000)
	if err != nil || sync.LeaseLifecycleRows != 1 || sync.ReplenishRows != 1 {
		t.Fatalf("first sync=%+v err=%v", sync, err)
	}
	d, err := store.ReadSchedTelemetry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.SchemaVersion != latestSchemaVersionForCurrentBinary() || len(d.LeaseLifecycle) != 1 || len(d.ReplenishObservations) != 1 {
		t.Fatalf("data=%+v", d)
	}
	life := d.LeaseLifecycle[0]
	if life.LifeState != "alive" || !life.Censored || life.CensorReason == "" {
		t.Fatalf("alive row=%+v", life)
	}
	rep := d.ReplenishObservations[0]
	if rep.Status != "in_progress" || rep.DurationMS != nil || rep.CensorReason == "" {
		t.Fatalf("in-progress row=%+v", rep)
	}

	ready := base + 1250
	in.ReplenishObservations[0].Status = "completed"
	in.ReplenishObservations[0].ReadyAtMS = ready
	in.ReplenishObservations[0].ReplacementLeaseID = "cl-2"
	in.LeaseLifecycle = nil
	if _, err := store.SyncSchedTelemetry(ctx, in, base+3000); err != nil {
		t.Fatal(err)
	}
	// A late in-progress sample must not regress a completed observation.
	in.ReplenishObservations[0].Status = "in_progress"
	in.ReplenishObservations[0].DurationMS = nil
	in.ReplenishObservations[0].ReadyAtMS = 0
	if _, err := store.SyncSchedTelemetry(ctx, in, base+4000); err != nil {
		t.Fatal(err)
	}
	d, err = store.ReadSchedTelemetry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rep = d.ReplenishObservations[0]
	if rep.Status != "completed" || rep.DurationMS == nil || *rep.DurationMS != 250 ||
		rep.ReplacementLeaseID != "cl-2" || rep.CensorReason != "" {
		t.Fatalf("completed row regressed: %+v", rep)
	}

	// Complete source observation with the lease missing marks it dead.
	in = SchedTelemetryInput{LeaseSourcesComplete: true}
	if _, err := store.SyncSchedTelemetry(ctx, in, base+5000); err != nil {
		t.Fatal(err)
	}
	d, err = store.ReadSchedTelemetry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	life = d.LeaseLifecycle[0]
	if life.LifeState != "dead" || life.DiedAtMS != base+5000 || life.DeathReason != "disappeared_from_source" || life.Censored {
		t.Fatalf("disappeared row=%+v", life)
	}

	bad := SchedTelemetryInput{ReplenishObservations: []SchedReplenishObservation{{
		ObservationKey: "x", Kind: "colab", Source: SourceBridge,
		TriggerKind: "bogus", TriggerAtMS: base,
	}}}
	if _, err := store.SyncSchedTelemetry(ctx, bad, base+6000); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid trigger_kind err=%v", err)
	}
}
