package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func setupOwnerPipelineFixture(t *testing.T) (bin, dir, dbPath string, args []string) {
	t.Helper()
	bin = buildBridgeBinary(t)
	dir = t.TempDir()
	dbPath = filepath.Join(dir, "state", "bridge.db")
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("fixture precondition: db must start absent, stat err=%v", err)
	}
	transcripts := filepath.Join(dir, "transcripts")
	inbox := filepath.Join(dir, "inbox")
	laneID := "lane-pipeline-owner-1"
	if err := os.MkdirAll(filepath.Join(inbox, laneID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(transcripts, 0o700); err != nil {
		t.Fatal(err)
	}
	event := `{"event_id":"evt-pipe-1","external_id":"ext-pipe-1","summary":"pipeline realrows smoke",` +
		`"branch":"fix/pipeline-smoke-20261222","commit":"0123456789abcdef0123456789abcdef01234567",` +
		`"marker":"PIPELINE-SMOKE-DONE","model":"pi"}`
	if err := os.WriteFile(filepath.Join(inbox, laneID, "0001-done-20261222T000000Z.json"), []byte(event), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchLedger := filepath.Join(dir, "missing-dispatches.jsonl")
	args = []string{
		"reconciler-owner", "serve", "-once",
		"-db", dbPath,
		"-transcript-root", transcripts,
		"-inbox-root", inbox,
		"-dispatch-ledger", dispatchLedger,
		"-tasks", filepath.Join(dir, "missing-tasks.jsonl"),
		"-codeg-db", filepath.Join(dir, "missing-codeg.db"),
		"-legacy-db", "",
		"-plan", "",
	}
	return
}

func queryPipelineCounts(t *testing.T, dbPath string) (map[string]int, bridgedb.PipelineSnapshot, bridgedb.PipelineReconcileResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	counts := map[string]int{}
	for _, table := range []string{"lanes", "changes", "trains", "train_changes", "pipeline_events"} {
		var n int
		if err := db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = n
	}
	snap, err := db.PipelineSnapshot(ctx, 0)
	if err != nil {
		t.Fatalf("pipeline snapshot: %v", err)
	}
	rec, err := db.ReconcilePipeline(ctx)
	if err != nil {
		t.Fatalf("reconcile pipeline: %v", err)
	}
	return counts, snap, rec
}

func TestReconcilerOwnerMaterializesPipelineDefaultOnAndIdempotent(t *testing.T) {
	bin, _, dbPath, args := setupOwnerPipelineFixture(t)
	for round := 1; round <= 2; round++ {
		out, err := runBridge(t, bin, args...)
		if err != nil {
			t.Fatalf("owner round %d failed: %v\n%s", round, err, out)
		}
		counts, snap, rec := queryPipelineCounts(t, dbPath)
		if counts["lanes"] != 1 || counts["changes"] != 1 || counts["trains"] != 1 || counts["train_changes"] != 1 {
			t.Fatalf("round %d counts=%v want lanes/changes/trains/train_changes=1", round, counts)
		}
		if round == 1 {
			if counts["pipeline_events"] < 2 {
				t.Fatalf("round 1 pipeline_events=%d want >=2 (change+train history)", counts["pipeline_events"])
			}
			if !rec.OK {
				t.Fatalf("round 1 pipeline reconcile failed: %+v", rec)
			}
			if len(snap.Changes) != 1 || len(snap.Trains) != 1 || len(snap.TrainChanges) != 1 {
				t.Fatalf("round 1 snapshot changes=%d trains=%d train_changes=%d", len(snap.Changes), len(snap.Trains), len(snap.TrainChanges))
			}
			c := snap.Changes[0]
			if c.ChangeID != "lane-pipeline-owner-1" || c.LaneID != "lane-pipeline-owner-1" ||
				c.Branch != "fix/pipeline-smoke-20261222" ||
				c.HeadSHA != "0123456789abcdef0123456789abcdef01234567" ||
				c.Marker != "PIPELINE-SMOKE-DONE" || c.Source != bridgedb.PipelineSourceOwner {
				t.Fatalf("round 1 bad change row: %+v", c)
			}
			tr := snap.Trains[0]
			if tr.TrainID != "train:lane-pipeline-owner-1" || tr.ChangeID != c.ChangeID ||
				tr.State != c.State || tr.Phase != "observed" {
				t.Fatalf("round 1 bad train row: %+v", tr)
			}
			if snap.Events[0].Kind != "change_observed" || snap.Events[1].Kind != "train_observed" {
				t.Fatalf("round 1 event kinds=%q,%q want change_observed,train_observed",
					snap.Events[0].Kind, snap.Events[1].Kind)
			}
		}
		if round == 2 {
			if counts["pipeline_events"] != 2 {
				t.Fatalf("round 2 duplicated pipeline history: counts=%v events=%+v changes=%+v", counts, snap.Events, snap.Changes)
			}
			if !rec.OK {
				t.Fatalf("round 2 pipeline reconcile failed: %+v", rec)
			}
		}
	}
}

func TestReconcilerOwnerPipelineEscapeSwitch(t *testing.T) {
	bin, _, dbPath, args := setupOwnerPipelineFixture(t)
	t.Setenv("BRIDGE_OWNER_PIPELINE", "0")
	out, err := runBridge(t, bin, args...)
	if err != nil {
		t.Fatalf("owner with pipeline escape switch failed: %v\n%s", err, out)
	}
	counts, _, _ := queryPipelineCounts(t, dbPath)
	if counts["lanes"] != 1 {
		t.Fatalf("escape switch must keep owner baseline lane row, counts=%v", counts)
	}
	if counts["changes"] != 0 || counts["trains"] != 0 || counts["train_changes"] != 0 || counts["pipeline_events"] != 0 {
		t.Fatalf("escape switch BRIDGE_OWNER_PIPELINE=0 still materialized pipeline counts=%v", counts)
	}
}

func insertOwnerPipelineEvents(t *testing.T, dbPath string, round, n int) {
	t.Helper()
	ctx := context.Background()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "pipeline-retention-test", NoRegister: true})
	if err != nil {
		t.Fatalf("open db for event insert: %v", err)
	}
	defer db.Close()
	base := time.Now().UnixMilli()
	for i := 0; i < n; i++ {
		kind := "change_updated"
		if i%2 == 1 {
			kind = "train_updated"
		}
		if _, _, err := db.AppendPipelineEvent(ctx, bridgedb.PipelineEvent{
			EventKey: fmt.Sprintf("owner-retention:%d:%s:%d", round, kind, i),
			ChangeID: "lane-pipeline-owner-1", TrainID: "train:lane-pipeline-owner-1",
			Kind: kind, ToState: "running", Source: bridgedb.PipelineSourceOwner,
			CreatedAtMS: base + int64(i),
		}); err != nil {
			t.Fatalf("append owner pipeline event %d: %v", i, err)
		}
	}
}

func TestReconcilerOwnerPipelineRetentionGate(t *testing.T) {
	bin, _, dbPath, args := setupOwnerPipelineFixture(t)
	if out, err := runBridge(t, bin, args...); err != nil {
		t.Fatalf("owner seed round failed: %v\n%s", err, out)
	}
	insertOwnerPipelineEvents(t, dbPath, 1, 20)
	before, _, _ := queryPipelineCounts(t, dbPath)
	if before["pipeline_events"] < 10 {
		t.Fatalf("fixture events=%d want >=10", before["pipeline_events"])
	}

	bounded := append(append([]string{}, args...), "-pipeline-retention-max-rows", "5")
	if out, err := runBridge(t, bin, bounded...); err != nil {
		t.Fatalf("owner retention round failed: %v\n%s", err, out)
	}
	after, _, rec := queryPipelineCounts(t, dbPath)
	if after["pipeline_events"] > 5 || after["pipeline_events"] < 2 {
		t.Fatalf("retention gate counts=%v want 2..5 (latest change/train protected)", after)
	}
	if !rec.OK {
		t.Fatalf("pipeline reconcile failed after retention: %+v", rec)
	}

	insertOwnerPipelineEvents(t, dbPath, 2, 20)
	escapeBefore, _, _ := queryPipelineCounts(t, dbPath)
	escaped := append(append([]string{}, args...), "-pipeline-retention=false")
	if out, err := runBridge(t, bin, escaped...); err != nil {
		t.Fatalf("owner retention escape round failed: %v\n%s", err, out)
	}
	escapeAfter, _, _ := queryPipelineCounts(t, dbPath)
	if escapeAfter["pipeline_events"] != escapeBefore["pipeline_events"] {
		t.Fatalf("escape switch pruned events: before=%d after=%d", escapeBefore["pipeline_events"], escapeAfter["pipeline_events"])
	}
}
