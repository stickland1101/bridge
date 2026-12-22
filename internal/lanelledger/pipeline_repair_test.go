package lanelledger

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// A train row that predates the train_changes migration (or whose relation row
// was lost) must be repaired from the authoritative trains projection on the
// next owner tick. Reconcile alone only reports the gap; it must not stay red
// forever for a relation that is fully derivable.
func TestMaterializePipelineRepairsMissingTrainChange(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	obs := bridgedb.PipelineObservation{
		Change: bridgedb.PipelineChange{
			ChangeID: "lane-repair-1", LaneID: "lane-repair-1", State: "running",
			Source: bridgedb.PipelineSourceOwner, CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
		Train: bridgedb.PipelineTrain{
			TrainID: "train:lane-repair-1", ChangeID: "lane-repair-1",
			LaneID: "lane-repair-1", State: "running", Phase: "observed",
			Source: bridgedb.PipelineSourceOwner, CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
	}
	if _, err := l.store.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatalf("seed observation: %v", err)
	}
	// Reproduce the production-shaped gap: changes/trains/pipeline_events exist,
	// the explicit relation row is absent.
	if _, err := l.store.SQL().ExecContext(ctx, `DELETE FROM train_changes`); err != nil {
		t.Fatalf("delete relation: %v", err)
	}
	rec, err := l.store.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatalf("reconcile before repair: %v", err)
	}
	if rec.OK || len(rec.MissingTrainChanges) != 1 {
		t.Fatalf("expected one missing train_changes relation, got %+v", rec)
	}

	errs := l.materializePipeline(ctx, ReconcileOptions{Now: time.UnixMilli(2000)}, nil)
	if len(errs) != 0 {
		t.Fatalf("materialize pipeline errors: %v", errs)
	}
	rec, err = l.store.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatalf("reconcile after repair: %v", err)
	}
	if !rec.OK || rec.TrainChanges != 1 {
		t.Fatalf("relation not repaired: %+v", rec)
	}
	tc, err := l.store.GetPipelineTrainChange(ctx, "train:lane-repair-1", "lane-repair-1")
	if err != nil {
		t.Fatalf("repaired relation unreadable: %v", err)
	}
	if tc.PayloadJSON == "" || tc.PayloadJSON == "{}" ||
		!strings.Contains(tc.PayloadJSON, `"train_id":"train:lane-repair-1"`) ||
		!strings.Contains(tc.PayloadJSON, `"change_id":"lane-repair-1"`) {
		t.Fatalf("repaired relation payload=%q want linked train/change payload", tc.PayloadJSON)
	}

	// The repair is idempotent: another tick keeps exactly one relation row.
	if errs := l.materializePipeline(ctx, ReconcileOptions{Now: time.UnixMilli(3000)}, nil); len(errs) != 0 {
		t.Fatalf("second materialize pipeline errors: %v", errs)
	}
	var n int
	if err := l.store.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM train_changes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("train_changes rows=%d want 1 after idempotent repair", n)
	}
}

// Repair must never invent a relation for a train whose change row is missing:
// that is an orphan train, and it stays visible to reconcile instead of being
// papered over with a fabricated train_changes row.
func TestRepairPipelineTrainChangesSkipsTrainWithoutChange(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	if _, err := l.store.SQL().ExecContext(ctx,
		`INSERT INTO trains(train_id,change_id,state,phase,source,created_at_ms,updated_at_ms)
		 VALUES('train:ghost','ghost-change','running','observed','test',1000,1000)`); err != nil {
		t.Fatalf("seed orphan train: %v", err)
	}
	n, err := l.store.RepairPipelineTrainChanges(ctx)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if n != 0 {
		t.Fatalf("repaired=%d want 0 for train without change row", n)
	}
	var rows int
	if err := l.store.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM train_changes`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("train_changes rows=%d want 0 (no fabricated relation)", rows)
	}
	rec, err := l.store.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rec.OK || len(rec.MissingTrainChanges) != 1 {
		t.Fatalf("orphan train must stay visible to reconcile: %+v", rec)
	}
}
