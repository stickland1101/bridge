package bridgedb

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestIBXShadowLedgerNeverApplies(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	exitAt := time.Date(2026, time.December, 25, 18, 0, 0, 0, time.UTC)
	now := exitAt.Add(-time.Hour)
	c := IBXShadowCandidate{
		CandidateID: "instabox/" + IBXShadowProvider, Provider: IBXShadowProvider,
		Backend: IBXShadowProvider, Source: IBXShadowProvider, RuntimeKind: IBXShadowProvider,
		CredRef: IBXShadowCredRef, RegisteredAtMS: now.UnixMilli(), ExitAtMS: exitAt.UnixMilli(),
	}
	inserted, err := st.RegisterIBXShadowCandidate(ctx, c)
	if err != nil || !inserted {
		t.Fatalf("RegisterIBXShadowCandidate = %v, %v; want true, nil", inserted, err)
	}
	if inserted, err = st.RegisterIBXShadowCandidate(ctx, c); err != nil || inserted {
		t.Fatalf("duplicate RegisterIBXShadowCandidate = %v, %v; want false, nil", inserted, err)
	}

	// applied=true is not merely avoided by the Go code: the table rejects it.
	if _, err := st.SQL().ExecContext(ctx,
		`UPDATE ibx_shadow_candidates SET applied = 1 WHERE candidate_id = ?`, c.CandidateID); err == nil {
		t.Fatalf("applied=1 must violate the shadow table CHECK")
	}

	u := IBXShadowUsage{
		CandidateID: c.CandidateID, ObservedAtMS: now.UnixMilli(),
		Sessions: 1, MaxSessions: 2, CPUCores: 4, MemTotalMB: 8192, MemAvailMB: 6144,
		Load1: 0.25, LeaseRemainingS: 3600, Decision: "shadow_observe",
	}
	if err := st.RecordIBXShadowUsage(ctx, u); err != nil {
		t.Fatalf("RecordIBXShadowUsage: %v", err)
	}
	if err := st.RecordIBXShadowUsage(ctx, IBXShadowUsage{
		CandidateID: "instabox/missing", ObservedAtMS: now.UnixMilli(),
	}); err == nil {
		t.Fatalf("usage for an unregistered candidate must fail")
	}

	if ok, err := st.ConcludeIBXShadowCandidate(ctx, c.CandidateID, "KEEP", "early", now.UnixMilli()); err != nil || ok {
		t.Fatalf("early conclusion = %v, %v; want false, nil", ok, err)
	}
	if ok, err := st.ConcludeIBXShadowCandidate(ctx, c.CandidateID, "PENDING", "not binary", exitAt.UnixMilli()); err == nil || ok {
		t.Fatalf("non-binary conclusion = %v, %v; want false, error", ok, err)
	}
	ok, err := st.ConcludeIBXShadowCandidate(ctx, c.CandidateID, "KEEP", "sessions_observed=1", exitAt.UnixMilli())
	if err != nil || !ok {
		t.Fatalf("exit conclusion = %v, %v; want true, nil", ok, err)
	}
	if err := st.RecordIBXShadowUsage(ctx, IBXShadowUsage{
		CandidateID: c.CandidateID, ObservedAtMS: exitAt.Add(time.Minute).UnixMilli(),
	}); err == nil {
		t.Fatalf("usage after conclusion must fail")
	}

	rows, err := st.ListIBXShadowCandidates(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListIBXShadowCandidates = %d rows, %v; want 1", len(rows), err)
	}
	got := rows[0]
	if got.Applied || got.State != "concluded" || got.Conclusion != "KEEP" {
		t.Fatalf("candidate after exit = %+v; want applied=false concluded KEEP", got)
	}
	usages, err := st.ListIBXShadowUsage(ctx, c.CandidateID)
	if err != nil || len(usages) != 1 {
		t.Fatalf("ListIBXShadowUsage = %d rows, %v; want 1", len(usages), err)
	}
	if usages[0].Applied {
		t.Fatalf("usage applied=true; shadow rows must never apply")
	}
}
