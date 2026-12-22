package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func openPipelineTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), Role: "pipeline-test"})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestPipelineObservationIdempotentAndImmutableHistory(t *testing.T) {
	ctx := context.Background()
	st := openPipelineTestStore(t)
	obs := PipelineObservation{
		Change: PipelineChange{
			ChangeID: "lane-pipe-1", Repo: "bridge", Branch: "fix/pipe",
			LaneID: "lane-pipe-1", ExternalID: "ext-pipe-1",
			HeadSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Marker: "PIPE-DONE",
			State: "running", Source: PipelineSourceOwner,
			CreatedAtMS: 1000, UpdatedAtMS: 1000, MetadataJSON: `{"model":"pi"}`,
		},
		Train: PipelineTrain{
			TrainID: "train:lane-pipe-1", ChangeID: "lane-pipe-1",
			Repo: "bridge", Branch: "fix/pipe", LaneID: "lane-pipe-1",
			HeadSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Marker: "PIPE-DONE",
			State: "running", Phase: "observed", Source: PipelineSourceOwner,
			CreatedAtMS: 1000, UpdatedAtMS: 1000, MetadataJSON: `{"model":"pi"}`,
		},
	}
	first, err := st.RecordPipelineObservation(ctx, obs)
	if err != nil {
		t.Fatalf("first observation: %v", err)
	}
	if !first.ChangeCreated || !first.TrainCreated || first.EventsAppended != 2 {
		t.Fatalf("first write result = %+v, want created change+train and 2 events", first)
	}
	second, err := st.RecordPipelineObservation(ctx, obs)
	if err != nil {
		t.Fatalf("replay observation: %v", err)
	}
	if second.ChangeCreated || second.TrainCreated || second.ChangeChanged || second.TrainChanged || second.EventsAppended != 0 {
		t.Fatalf("replayed write must be idempotent: %+v", second)
	}
	snap, err := st.PipelineSnapshot(ctx, 0)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(snap.Changes) != 1 || len(snap.Trains) != 1 || len(snap.TrainChanges) != 1 || len(snap.Events) != 2 {
		t.Fatalf("counts after replay changes=%d trains=%d train_changes=%d events=%d want 1/1/1/2",
			len(snap.Changes), len(snap.Trains), len(snap.TrainChanges), len(snap.Events))
	}
	if snap.Counts["train_changes"] != 1 {
		t.Fatalf("snapshot counts=%v want train_changes=1", snap.Counts)
	}
	tcRow, err := st.GetPipelineTrainChange(ctx, "train:lane-pipe-1", "lane-pipe-1")
	if err != nil {
		t.Fatalf("train_changes relation after write: %v", err)
	}
	if tcRow.State != "running" || !strings.Contains(tcRow.PayloadJSON, `"train_id":"train:lane-pipe-1"`) ||
		!strings.Contains(tcRow.PayloadJSON, `"change_id":"lane-pipe-1"`) {
		t.Fatalf("train_changes row=%+v want linked running payload", tcRow)
	}
	eventsBefore := append([]PipelineEvent(nil), snap.Events...)

	// A newer state transition appends immutable history and preserves created_at.
	obs.Change.State = "settled"
	obs.Change.UpdatedAtMS = 2000
	obs.Train.State = "settled"
	obs.Train.UpdatedAtMS = 2000
	third, err := st.RecordPipelineObservation(ctx, obs)
	if err != nil {
		t.Fatalf("transition observation: %v", err)
	}
	if !third.ChangeChanged || !third.TrainChanged || third.EventsAppended != 2 {
		t.Fatalf("transition result=%+v want changed change+train and 2 new events", third)
	}
	snap, err = st.PipelineSnapshot(ctx, 0)
	if err != nil {
		t.Fatalf("snapshot after transition: %v", err)
	}
	if len(snap.Events) != 4 {
		t.Fatalf("events=%d want 4 append-only rows", len(snap.Events))
	}
	for i, want := range eventsBefore {
		got := snap.Events[i]
		if got.EventID != want.EventID || got.EventKey != want.EventKey ||
			got.PayloadJSON != want.PayloadJSON || got.CreatedAtMS != want.CreatedAtMS {
			t.Fatalf("history row %d mutated: before=%+v after=%+v", i, want, got)
		}
	}
	gotChange, err := st.GetPipelineChange(ctx, "lane-pipe-1")
	if err != nil {
		t.Fatal(err)
	}
	if gotChange.State != "settled" || gotChange.CreatedAtMS != 1000 || gotChange.UpdatedAtMS != 2000 {
		t.Fatalf("change after transition = %+v", gotChange)
	}

	// Older observations never regress state or timestamps.
	obs.Change.State = "running"
	obs.Change.UpdatedAtMS = 1500
	obs.Train.State = "running"
	obs.Train.UpdatedAtMS = 1500
	stale, err := st.RecordPipelineObservation(ctx, obs)
	if err != nil {
		t.Fatalf("stale observation: %v", err)
	}
	if stale.ChangeChanged || stale.TrainChanged || stale.EventsAppended != 0 {
		t.Fatalf("stale observation must be ignored: %+v", stale)
	}
	gotChange, _ = st.GetPipelineChange(ctx, "lane-pipe-1")
	if gotChange.State != "settled" || gotChange.UpdatedAtMS != 2000 {
		t.Fatalf("stale observation regressed change: %+v", gotChange)
	}
	gotTC, err := st.GetPipelineTrainChange(ctx, "train:lane-pipe-1", "lane-pipe-1")
	if err != nil {
		t.Fatal(err)
	}
	if gotTC.State != "settled" || gotTC.UpdatedAtMS != 2000 || gotTC.CreatedAtMS != 1000 {
		t.Fatalf("stale observation regressed train_changes: %+v", gotTC)
	}

	// Direct event append is idempotent for identical content and refuses to
	// rewrite history when the same key carries different content.
	ev := PipelineEvent{
		EventKey: "manual:event:1", ChangeID: "lane-pipe-1", TrainID: "train:lane-pipe-1",
		LaneID: "lane-pipe-1", Kind: "operator_note", Source: "test",
		Reason: "audit", PayloadJSON: `{"note":"ok"}`, CreatedAtMS: 3000,
	}
	saved, added, err := st.AppendPipelineEvent(ctx, ev)
	if err != nil || !added || saved.EventID == 0 {
		t.Fatalf("append event saved=%+v added=%v err=%v", saved, added, err)
	}
	_, added, err = st.AppendPipelineEvent(ctx, ev)
	if err != nil || added {
		t.Fatalf("duplicate event must be no-op: added=%v err=%v", added, err)
	}
	conflict := ev
	conflict.PayloadJSON = `{"note":"rewritten"}`
	if _, _, err := st.AppendPipelineEvent(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("same event key with different payload err=%v want ErrConflict", err)
	}
	final, err := st.ListPipelineEvents(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(final) != 5 || final[4].PayloadJSON != `{"note":"ok"}` {
		t.Fatalf("immutable events final count=%d last=%+v", len(final), final[len(final)-1])
	}
}

func TestPipelineReconcileDetectsMissingAndStateMismatch(t *testing.T) {
	ctx := context.Background()
	st := openPipelineTestStore(t)
	if _, err := st.SQL().ExecContext(ctx,
		`INSERT INTO lanes(lane_id,state,source,created_at,updated_at) VALUES(?,?,?,?,?)`,
		"lane-rec-1", "running", SourceBridge, 1000, 1000); err != nil {
		t.Fatalf("seed lane: %v", err)
	}
	rec, err := st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatalf("reconcile empty projection: %v", err)
	}
	if rec.OK || len(rec.MissingChanges) != 1 || rec.MissingChanges[0] != "lane-rec-1" {
		t.Fatalf("expected missing change, got %+v", rec)
	}
	if rec.TrainChanges != 0 {
		t.Fatalf("expected empty train_changes count, got %+v", rec)
	}
	obs := PipelineObservation{
		Change: PipelineChange{
			ChangeID: "lane-rec-1", LaneID: "lane-rec-1", State: "running",
			Source: PipelineSourceOwner, CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
		Train: PipelineTrain{
			TrainID: "train:lane-rec-1", ChangeID: "lane-rec-1",
			LaneID: "lane-rec-1", State: "running", Phase: "observed",
			Source: PipelineSourceOwner, CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
	}
	if _, err := st.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.OK || len(rec.StateMismatches) != 0 || rec.TrainChanges != 1 {
		t.Fatalf("reconcile complete projection must pass: %+v", rec)
	}
	// Dropping the explicit relation must surface as missing_train_changes,
	// and replaying the same observation repairs the projection row.
	if _, err := st.SQL().ExecContext(ctx, `DELETE FROM train_changes`); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rec.OK || len(rec.MissingTrainChanges) != 1 || rec.MissingTrainChanges[0] != "train:lane-rec-1:lane-rec-1" {
		t.Fatalf("expected missing train_changes relation, got %+v", rec)
	}
	if _, err := st.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SQL().ExecContext(ctx,
		`UPDATE lanes SET state='settled', updated_at=2000 WHERE lane_id=?`, "lane-rec-1"); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rec.OK || len(rec.StateMismatches) != 1 || !strings.Contains(rec.StateMismatches[0], "lane-rec-1") {
		t.Fatalf("expected state mismatch, got %+v", rec)
	}
	obs.Change.State = "settled"
	obs.Change.UpdatedAtMS = 2000
	obs.Train.State = "settled"
	obs.Train.UpdatedAtMS = 2000
	if _, err := st.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.OK || rec.Changes != 1 || rec.Trains != 1 || rec.TrainChanges != 1 || rec.Events != 4 {
		t.Fatalf("reconcile after transition = %+v", rec)
	}
	// A relation row whose fields/payload drift from the train projection must
	// be reported (not silently accepted), and replaying the observation repairs it.
	if _, err := st.SQL().ExecContext(ctx,
		`UPDATE train_changes SET state='bogus', payload_json='{}' WHERE train_id=?`, obs.Train.TrainID); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rec.OK || len(rec.TrainChangeMismatches) != 1 || rec.TrainChangeMismatches[0] != "train:lane-rec-1:lane-rec-1" {
		t.Fatalf("expected train_changes mismatch, got %+v", rec)
	}
	if _, err := st.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.OK || len(rec.TrainChangeMismatches) != 0 {
		t.Fatalf("reconcile after relation repair = %+v", rec)
	}
}

// TestPipelineSchemaHasTrainChangesJoinTable locks the repaired schema truth:
// changes/trains/pipeline_events remain the frozen projection/history and the
// explicit train_changes join row is written/reconciled in the same batch.
func TestPipelineSchemaHasTrainChangesJoinTable(t *testing.T) {
	ctx := context.Background()
	st := openPipelineTestStore(t)
	var n int
	for _, table := range []string{"changes", "trains", "train_changes", "pipeline_events"} {
		if err := st.SQL().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("pipeline table %s missing: count=%d", table, n)
		}
	}
	for _, idx := range []string{"idx_train_changes_change", "idx_train_changes_lane", "idx_train_changes_updated"} {
		if err := st.SQL().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("train_changes index %s missing: count=%d", idx, n)
		}
	}
	obs := PipelineObservation{
		Change: PipelineChange{
			ChangeID: "lane-rel-1", Repo: "bridge", Branch: "fix/rel",
			LaneID: "lane-rel-1", State: "running",
			Source: PipelineSourceOwner, CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
		Train: PipelineTrain{
			TrainID: "train:lane-rel-1", ChangeID: "lane-rel-1", Repo: "bridge", Branch: "fix/rel",
			LaneID: "lane-rel-1", State: "running", Phase: "observed", Source: PipelineSourceOwner,
			CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
	}
	if _, err := st.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	var changeID string
	if err := st.SQL().QueryRowContext(ctx,
		`SELECT t.change_id FROM trains t JOIN changes c ON c.change_id=t.change_id WHERE t.train_id=?`,
		obs.Train.TrainID).Scan(&changeID); err != nil {
		t.Fatalf("train->change relation: %v", err)
	}
	if changeID != obs.Change.ChangeID {
		t.Fatalf("train change_id=%q want %q", changeID, obs.Change.ChangeID)
	}
	var linked int
	if err := st.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM train_changes tc
		 JOIN changes c ON c.change_id=tc.change_id
		 JOIN trains t ON t.train_id=tc.train_id AND t.change_id=tc.change_id
		 WHERE tc.train_id=? AND tc.change_id=? AND tc.payload_json <> '{}'
		   AND tc.created_at_ms=1000 AND tc.updated_at_ms=1000`,
		obs.Train.TrainID, obs.Change.ChangeID).Scan(&linked); err != nil {
		t.Fatalf("train_changes relation: %v", err)
	}
	if linked != 1 {
		t.Fatalf("linked train_changes rows=%d want 1", linked)
	}
	rec, err := st.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.OK || rec.TrainChanges != 1 {
		t.Fatalf("fresh relation reconcile=%+v want ok with 1 train_changes", rec)
	}
	var events int
	if err := st.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pipeline_events e
		 JOIN changes c ON c.change_id=e.change_id
		 JOIN trains t ON t.train_id=e.train_id`).Scan(&events); err != nil {
		t.Fatalf("pipeline event relation: %v", err)
	}
	if events < 2 {
		t.Fatalf("pipeline events linked to change+train=%d want >=2", events)
	}
}

// TestTrainChangesMigrationRepairsMissingV14Table is the fail-first DB fixture
// for production: a fully populated v14 pipeline DB whose train_changes table
// and ledger row are absent must be repaired by opening/writing with the new
// binary, and the existing pipeline rows must remain intact.
func TestTrainChangesMigrationRepairsMissingV14Table(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v14-missing-train-changes.db")
	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	obs := PipelineObservation{
		Change: PipelineChange{
			ChangeID: "lane-v14-1", LaneID: "lane-v14-1", State: "running",
			Source: PipelineSourceOwner, CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
		Train: PipelineTrain{
			TrainID: "train:lane-v14-1", ChangeID: "lane-v14-1", LaneID: "lane-v14-1",
			State: "running", Phase: "observed", Source: PipelineSourceOwner,
			CreatedAtMS: 1000, UpdatedAtMS: 1000,
		},
	}
	if _, err := st.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE train_changes`,
		`DELETE FROM schema_migrations WHERE name='20261222072121_train_changes'`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("damage fixture %q: %v", q, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	up, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("open v14 db missing train_changes: %v", err)
	}
	defer up.Close()
	if h := up.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("repaired health=%+v", h)
	}
	var n int
	if err := up.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='train_changes'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("repaired train_changes table n=%d err=%v", n, err)
	}
	var changes, trains int
	if err := up.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM changes`).Scan(&changes); err != nil || changes != 1 {
		t.Fatalf("preserved changes=%d err=%v want 1", changes, err)
	}
	if err := up.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM trains`).Scan(&trains); err != nil || trains != 1 {
		t.Fatalf("preserved trains=%d err=%v want 1", trains, err)
	}
	if _, err := up.RecordPipelineObservation(ctx, obs); err != nil {
		t.Fatalf("replay observation after repair: %v", err)
	}
	rec, err := up.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.OK || rec.TrainChanges != 1 {
		t.Fatalf("repaired reconcile=%+v want ok with 1 train_changes", rec)
	}
}
