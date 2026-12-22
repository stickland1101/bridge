package lanelledger

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// materializePipeline projects the current lane truth into the pipeline tables
// (changes/trains/train_changes) and appends immutable history to
// pipeline_events. It is the owner-side real writer for the pipeline tables,
// using the existing bridgedb API and the same single-writer reconciliation
// pass as lanes.
//
// One lane maps to one observed change (change_id = lane_id) and one observed
// train (train_id = "train:"+lane_id). No merge/deploy decision is fabricated:
// source/phase stay explicitly reconciler-owner/observed, while state mirrors
// the reconciled lane state. Re-running the same tick is idempotent.
func (l *Ledger) materializePipeline(ctx context.Context, opts ReconcileOptions, lanes []Lane) []string {
	var errs []string
	addErr := func(format string, args ...any) {
		errs = append(errs, "materialize pipeline "+fmt.Sprintf(format, args...))
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMS := now.UnixMilli()
	for _, lane := range lanes {
		changeID := strings.TrimSpace(lane.LaneID)
		if changeID == "" {
			continue
		}
		state := CanonicalState(lane.State)
		if state == "" {
			state = "observed"
		}
		created := firstPositive(lane.CreatedAt, lane.QueuedAt, lane.DispatchedAt, nowMS)
		updated := firstPositive(lane.UpdatedAt, lane.LastProgressAt, lane.HeartbeatAt, lane.FinishedAt, lane.SettledAt, created)
		if updated < created {
			updated = created
		}
		meta := pipelineMetadata(lane)
		change := bridgedb.PipelineChange{
			ChangeID: changeID, Repo: lane.Repo, Branch: lane.Branch,
			LaneID: lane.LaneID, ExternalID: lane.ExternalID,
			HeadSHA: lane.Head, Marker: lane.Marker, State: state,
			Source: bridgedb.PipelineSourceOwner, CreatedAtMS: created,
			UpdatedAtMS: updated, MetadataJSON: meta,
		}
		trainID := "train:" + changeID
		var deployedAt int64
		if state == StateDeployed {
			deployedAt = firstPositive(lane.FinishedAt, lane.SettledAt, lane.UpdatedAt, nowMS)
		}
		train := bridgedb.PipelineTrain{
			TrainID: trainID, ChangeID: changeID, Repo: lane.Repo, Branch: lane.Branch,
			LaneID: lane.LaneID, HeadSHA: lane.Head, Marker: lane.Marker,
			State: state, Phase: "observed", Source: bridgedb.PipelineSourceOwner,
			CreatedAtMS: created, UpdatedAtMS: updated, DeployedAtMS: deployedAt,
			MetadataJSON: meta,
		}
		if _, err := l.store.RecordPipelineObservation(ctx, bridgedb.PipelineObservation{
			Change: change, Train: train,
		}); err != nil {
			addErr("lane %s: %v", lane.LaneID, err)
		}
	}
	// Heal relation rows that are fully derivable from trains/changes but were
	// never written (pre-migration trains, a lost relation row). Reconcile below
	// still reports anything that cannot be repaired, such as orphan trains.
	if _, err := l.store.RepairPipelineTrainChanges(ctx); err != nil {
		addErr("repair train_changes: %v", err)
	}
	rec, err := l.store.ReconcilePipeline(ctx)
	if err != nil {
		addErr("reconcile: %v", err)
		return errs
	}
	if !rec.OK {
		addErr("reconcile lanes=%d changes=%d trains=%d train_changes=%d events=%d missing_changes=%d missing_trains=%d missing_train_changes=%d missing_change_events=%d missing_train_events=%d state_mismatches=%d orphan_events=%d orphan_train_changes=%d",
			rec.Lanes, rec.Changes, rec.Trains, rec.TrainChanges, rec.Events,
			len(rec.MissingChanges), len(rec.MissingTrains), len(rec.MissingTrainChanges),
			len(rec.MissingChangeEvents), len(rec.MissingTrainEvents),
			len(rec.StateMismatches), len(rec.OrphanChangeEvents), len(rec.OrphanTrainChanges))
	}
	return errs
}

func pipelineMetadata(lane Lane) string {
	m := map[string]any{}
	put := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			m[k] = truncate(v, 512)
		}
	}
	put("dispatch_id", lane.DispatchID)
	put("ticket_id", lane.TicketID)
	put("session_id", lane.SessionID)
	put("model", lane.Model)
	put("task_class", lane.TaskClass)
	put("failure_class", lane.FailureClass)
	b, err := json.Marshal(m)
	if err != nil || len(b) == 0 {
		return "{}"
	}
	return string(b)
}
