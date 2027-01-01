package bridgedb

import (
	"context"
	"testing"
)

// trunk-gate-9: owner-five probe feeder + gate_runs writer wiring.
// S1 happy: all five tables fresh -> OK. S2 boundary: empty gate_runs
// -> gate_runs:missing (never zero-as-pass). S3 error: stale
// pipeline_events -> pipeline_events:stale. S4 wiring: report counts
// come from the real tables. S5 regression: missing table row is not
// fabricated.
func seedOwnerFive(t *testing.T, st *Store, nowMS int64, skipGate bool, staleEvents bool) {
	t.Helper()
	evMS := nowMS
	if staleEvents {
		evMS = nowMS - 400_000
	}
	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO changes(change_id,created_at_ms,updated_at_ms) VALUES('c1',?,?)`, []any{nowMS, nowMS}},
		{`INSERT INTO trains(train_id,created_at_ms,updated_at_ms) VALUES('t1',?,?)`, []any{nowMS, nowMS}},
		{`INSERT INTO train_changes(train_id,change_id,created_at_ms,updated_at_ms) VALUES('t1','c1',?,?)`, []any{nowMS, nowMS}},
		{`INSERT INTO pipeline_events(event_key,kind,created_at_ms) VALUES('e1','observed',?)`, []any{evMS}},
	}
	for _, s := range stmts {
		if _, err := st.db.Exec(s.q, s.args...); err != nil {
			t.Fatalf("seed %s: %v", s.q, err)
		}
	}
	if !skipGate {
		if _, err := st.RecordTrunkGateRun(context.Background(), TrunkGateRun{
			RunID: "run-owner-five", Repo: "bridge",
			CandidateParentSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			CandidateHeadSHA:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			TreeHash:           "cccccccccccccccccccccccccccccccccccccccc",
			Runner:             "trunk-gate", Verdict: "GREEN",
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		}); err != nil {
			t.Fatalf("record gate run: %v", err)
		}
	}
}

func TestOwnerFiveReportFreshAllTables(t *testing.T) {
	st := openPipelineTestStore(t)
	now := int64(1_700_000_000)
	seedOwnerFive(t, st, now*1000, false, false)
	rep, err := st.OwnerFiveReport(context.Background(), now)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if !rep.OK || len(rep.Failures) != 0 {
		t.Fatalf("rep=%+v want ok", rep)
	}
	if len(rep.Tables) != 5 {
		t.Fatalf("tables=%d want 5", len(rep.Tables))
	}
	for _, tb := range rep.Tables {
		if tb.Count != 1 || tb.Owner == "" || tb.UpdatedUnix != now {
			t.Fatalf("table=%+v want count1 owner updated=now", tb)
		}
	}
}

func TestOwnerFiveReportEmptyGateRunsMissing(t *testing.T) {
	st := openPipelineTestStore(t)
	now := int64(1_700_000_000)
	seedOwnerFive(t, st, now*1000, true, false)
	rep, err := st.OwnerFiveReport(context.Background(), now)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if rep.OK {
		t.Fatalf("rep=%+v want not ok", rep)
	}
	found := false
	for _, f := range rep.Failures {
		if f == "gate_runs:missing" {
			found = true
		}
	}
	if !found {
		t.Fatalf("failures=%v want gate_runs:missing", rep.Failures)
	}
}

func TestOwnerFiveReportStalePipelineEvents(t *testing.T) {
	st := openPipelineTestStore(t)
	now := int64(1_700_000_000)
	seedOwnerFive(t, st, now*1000, false, true)
	rep, err := st.OwnerFiveReport(context.Background(), now)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if rep.OK {
		t.Fatalf("rep=%+v want not ok", rep)
	}
	found := false
	for _, f := range rep.Failures {
		if f == "pipeline_events:stale" {
			found = true
		}
	}
	if !found {
		t.Fatalf("failures=%v want pipeline_events:stale", rep.Failures)
	}
}
