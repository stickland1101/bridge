package lanelledger

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func almostEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestQualityAuditTerminalRowAndRedFlags(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l.opts.Now = func() time.Time { return now }

	// Verified terminal row with PASS gate, spot-check and landing evidence.
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-good", State: StateMerged, Model: "model-a", TaskClass: "code",
		Branch: "fix/good", Head: "1111111111111111111111111111111111111111",
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.SaveOutcome(ctx, Outcome{
		LaneID: "lane-good", Outcome: OutcomeSettledVerified, Model: "model-a",
		Branch: "fix/good", RemoteState: OutcomeRemoteExists, RemoteHead: "1111111111111111111111111111111111111111",
		Mode: OutcomeModeShadow, CheckedAt: now.UnixMilli(), CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	q, err := l.RecordQualityAudit(ctx, "lane-good", QualityAuditOptions{
		Now: now, MachineGate: "PASS", GateMode: "strict",
		SamplingChecked: true, SamplingVerdict: "pass", SamplingNote: "manual audit ok",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !q.Terminal || q.Model != "model-a" || q.TaskClass != "code" || q.MachineGate != "PASS" ||
		q.GateMode != "strict" || !q.SamplingChecked || q.SamplingVerdict != "pass" ||
		q.FakeDone || q.Returned || !q.Landed || q.Rating != "B" {
		t.Fatalf("verified row mismatch: %+v", q)
	}
	got, ok, err := l.GetQualityAudit(ctx, "lane-good")
	if err != nil || !ok || got.LandedEvidence == "" || got.Rating != q.Rating {
		t.Fatalf("reader mismatch: ok=%v err=%v row=%+v", ok, err, got)
	}

	// Settled but unpushed: false-DONE derived, rating capped D, not landed.
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-fake", State: StateSettled, Model: "model-b", TaskClass: "code",
		Branch: "fix/fake", Head: "2222222222222222222222222222222222222222",
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.SaveOutcome(ctx, Outcome{
		LaneID: "lane-fake", Outcome: OutcomeUnpushed, Model: "model-b",
		Branch: "fix/fake", RemoteState: OutcomeRemoteAbsent, Mode: OutcomeModeShadow,
		CheckedAt: now.UnixMilli(), CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	fake, err := l.RecordQualityAudit(ctx, "lane-fake", QualityAuditOptions{Now: now, MachineGate: "SHADOW", GateMode: "shadow", GateExpiresAt: now.Add(time.Hour).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if !fake.FakeDone || fake.FakeDoneReason != "outcome_unpushed" || fake.Rating != "D" ||
		fake.Returned || fake.Landed {
		t.Fatalf("fake-DONE row mismatch: %+v", fake)
	}
	if _, err := l.RecordQualityAudit(ctx, "lane-fake", QualityAuditOptions{
		Now: now, SamplingChecked: true, SamplingVerdict: "fail", SamplingNote: "spot-check failed",
	}); err != nil {
		t.Fatal(err)
	}
	fake2, _, _ := l.GetQualityAudit(ctx, "lane-fake")
	if !fake2.Returned || fake2.ReturnReason != "sampling_fail" || fake2.Rating != "D" {
		t.Fatalf("sampling fail must return row: %+v", fake2)
	}
}

func TestQualityAuditLandedRequiresEvidence(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	if _, err := l.Register(ctx, RegisterInput{LaneID: "lane-noland", State: StateSettled}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.RecordQualityAudit(ctx, "lane-noland", QualityAuditOptions{Landed: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("landed without evidence err=%v want ErrInvalid", err)
	}
	// Save-level guard too.
	if err := l.SaveQualityAudit(ctx, QualityAudit{LaneID: "lane-noland", Terminal: true, LaneState: StateSettled, Landed: true, AuditedAt: time.Now().UnixMilli()}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("save landed without evidence err=%v want ErrInvalid", err)
	}
}

func TestQualityReconcileAndWeeklyReportQueries(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l.opts.Now = func() time.Time { return now }

	seed := []struct {
		id, state, outcome, gate, mode string
		expires                        time.Time
		sampling                       string
		score                          int
	}{
		{"q-good", StateMerged, OutcomeSettledVerified, "PASS", "strict", time.Time{}, "pass", 90},
		{"q-fake", StateSettled, OutcomeUnpushed, "SHADOW", "shadow", now.Add(-time.Hour), "fail", 30},
		{"q-merged", StateMerged, OutcomeSettledVerified, "SHADOW", "shadow", now.Add(72 * time.Hour), "pass", 85},
		{"q-abandon", StateAbandoned, OutcomeCancelled, "SHADOW", "shadow", now.Add(time.Hour), "", 10},
	}
	for _, s := range seed {
		if _, err := l.Register(ctx, RegisterInput{
			LaneID: s.id, State: s.state, Model: "model-x", TaskClass: "code",
			Branch: "fix/" + s.id, Head: "3333333333333333333333333333333333333333",
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.SaveOutcome(ctx, Outcome{
			LaneID: s.id, Outcome: s.outcome, Model: "model-x", Branch: "fix/" + s.id,
			RemoteState: OutcomeRemoteAbsent, Mode: OutcomeModeShadow,
			CheckedAt: now.UnixMilli(), CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
		e := Evaluation{
			LaneID: s.id, Model: "model-x", TaskClass: "code", Verdict: "pass",
			Score: s.score, EvaluatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
		}
		if err := l.saveEvaluation(ctx, e); err != nil {
			t.Fatal(err)
		}
		if _, err := l.RecordQualityAudit(ctx, s.id, QualityAuditOptions{
			Now: now, MachineGate: s.gate, GateMode: s.mode,
			GateExpiresAt: expiresMS(s.expires), SamplingChecked: s.sampling != "",
			SamplingVerdict: s.sampling,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Non-terminal lane must not get a terminal audit row.
	if _, err := l.Register(ctx, RegisterInput{LaneID: "q-running", State: StateRunning}); err != nil {
		t.Fatal(err)
	}
	rec, err := l.ReconcileQualityAudits(ctx, QualityReconcileOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Scanned != 4 || len(rec.Errors) != 0 {
		t.Fatalf("reconcile result: %+v", rec)
	}
	rec2, err := l.ReconcileQualityAudits(ctx, QualityReconcileOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if rec2.Scanned != 4 || rec2.Unchanged != 4 || rec2.Written != 0 {
		t.Fatalf("second reconcile must be stable: %+v", rec2)
	}
	if _, ok, _ := l.GetQualityAudit(ctx, "q-running"); ok {
		t.Fatal("running lane must not have terminal audit row")
	}

	rep, err := l.WeeklyQualityReport(ctx, QualityReportOptions{Now: now, Since: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if rep.TotalTerminal != 4 || rep.FalseDone != 1 || rep.Returned != 2 ||
		rep.ShadowTotal != 3 || rep.ShadowOverdue != 1 || rep.Landed != 2 {
		t.Fatalf("weekly counts mismatch: %+v", rep)
	}
	if !almostEqual(rep.FalseDoneRate, 0.25) || !almostEqual(rep.ReturnRate, 0.5) ||
		!almostEqual(rep.ShadowOverdueRate, 1.0/3.0) || !almostEqual(rep.LandedRate, 0.5) {
		t.Fatalf("weekly rates mismatch: %+v", rep)
	}
	if rep.MachineGate["PASS"] != 1 || rep.MachineGate["SHADOW"] != 3 ||
		rep.Ratings["A"] != 2 || rep.Ratings["D"] != 2 {
		t.Fatalf("weekly distributions mismatch: %+v", rep)
	}
	if len(rep.Groups) != 1 || rep.Groups[0].Model != "model-x" || rep.Groups[0].Total != 4 {
		t.Fatalf("weekly groups mismatch: %+v", rep.Groups)
	}
}

func expiresMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
