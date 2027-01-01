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
	wantTables := []string{"changes", "trains", "train_changes", "gate_runs", "pipeline_events"}
	for i, tb := range rep.Tables {
		if tb.Table != wantTables[i] || tb.Count != 1 || tb.Owner == "" || tb.UpdatedUnix != now {
			t.Fatalf("table=%+v want %s count1 owner updated=now", tb, wantTables[i])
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
	if len(rep.Failures) != 1 || rep.Failures[0] != "gate_runs:missing" {
		t.Fatalf("failures=%v want exactly [gate_runs:missing]", rep.Failures)
	}
	for _, tb := range rep.Tables {
		if tb.Table == "gate_runs" && (tb.Count != 0 || tb.UpdatedUnix != 0) {
			t.Fatalf("gate_runs stat=%+v want count0 updated0", tb)
		}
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
	if len(rep.Failures) != 1 || rep.Failures[0] != "pipeline_events:stale" {
		t.Fatalf("failures=%v want exactly [pipeline_events:stale]", rep.Failures)
	}
}

func TestOwnerFiveReportNowZeroAndFuture(t *testing.T) {
	st := openPipelineTestStore(t)
	now := int64(1_700_000_000)
	seedOwnerFive(t, st, now*1000, false, false)
	rep, err := st.OwnerFiveReport(context.Background(), 0)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if rep.OK || len(rep.Failures) != 1 || rep.Failures[0] != "now:missing" {
		t.Fatalf("rep=%+v want now:missing only", rep)
	}
	// Future-dated rows are stale, never fresh.
	rep, err = st.OwnerFiveReport(context.Background(), now-1000)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if rep.OK || len(rep.Failures) != 5 {
		t.Fatalf("rep=%+v want 5 stale failures", rep)
	}
	for _, f := range rep.Failures {
		if len(f) < 6 || f[len(f)-6:] != ":stale" {
			t.Fatalf("failure=%q want :stale suffix", f)
		}
	}
	// Exactly at freshness edge (360s) still OK; 361s stale.
	rep, _ = st.OwnerFiveReport(context.Background(), now+360)
	if !rep.OK {
		t.Fatalf("edge rep=%+v want ok", rep)
	}
	rep, _ = st.OwnerFiveReport(context.Background(), now+361)
	if rep.OK || len(rep.Failures) != 5 {
		t.Fatalf("past edge rep=%+v want 5 stale", rep)
	}
}

func TestOwnerFiveStatHelper(t *testing.T) {
	e := TableOwner{Table: "gate_runs", Owner: "trunk-gate"}
	now := int64(1_700_000_000)
	ms := now * 1000
	st, probe, present := ownerFiveStat(e, 3, &ms, now)
	if !present || st.Count != 3 || st.UpdatedUnix != now || st.Owner != "trunk-gate" ||
		probe.DeadlineUnix != now+86400 || probe.UpdatedUnix != now || probe.Handle != "gate_runs:count=3" {
		t.Fatalf("st=%+v probe=%+v present=%v", st, probe, present)
	}
	if _, _, present := ownerFiveStat(e, 0, &ms, now); present {
		t.Fatal("zero count must be absent")
	}
	if _, _, present := ownerFiveStat(e, 3, nil, now); present {
		t.Fatal("nil max must be absent")
	}
	if _, _, present := ownerFiveStat(e, -1, &ms, now); present {
		t.Fatal("negative count must be absent")
	}
	// Sub-second ms truncates to seconds.
	ms2 := now*1000 + 999
	st, _, _ = ownerFiveStat(e, 1, &ms2, now)
	if st.UpdatedUnix != now {
		t.Fatalf("updated=%d want %d", st.UpdatedUnix, now)
	}
}
