package kernel

import (
	"testing"

	"github.com/stickland1101/bridge/internal/verdict"
)

// decouple-4 caller: verdict.Sign/Fingerprint is the single judging
// entry; kernel only advances the bounded row by fingerprint handle.
func TestJudgeClaimDeliverableOnlyWithL2L3(t *testing.T) {
	it := Item{ID: "row1", State: Unverified, Owner: "o", Deadline: "2026-12-30"}
	claim := verdict.Claim{ClaimedDone: true, Handles: []verdict.Handle{
		{Kind: verdict.KindTrueRowL2, ID: "l2"},
		{Kind: verdict.KindChainL3, ID: "l3"},
	}}
	got, v := JudgeClaim(it, claim)
	if v.State != verdict.Deliverable || got.State != Deliverable {
		t.Fatalf("state=%s/%s want deliverable", v.State, got.State)
	}
	if v.Fingerprint != verdict.Fingerprint(claim) || got.LastHandle != v.Fingerprint {
		t.Fatalf("fingerprint handle not stamped: %q vs %q", got.LastHandle, v.Fingerprint)
	}
}

func TestJudgeClaimReportOnlyIsFakeDone(t *testing.T) {
	it := Item{ID: "row1", State: Unverified}
	claim := verdict.Claim{ClaimedDone: true, Handles: []verdict.Handle{
		{Kind: verdict.KindReport, ID: "done!"}}}
	got, v := JudgeClaim(it, claim)
	if v.State != verdict.Unverified || got.State != Unverified {
		t.Fatalf("report-only claimed done signed %s/%s", v.State, got.State)
	}
}

func TestJudgeClaimSameEvidenceConsumesRound(t *testing.T) {
	it := Item{ID: "row1", State: Unverified}
	claim := verdict.Claim{Handles: []verdict.Handle{{Kind: verdict.KindCommit, ID: "abc"}}}
	it, _ = JudgeClaim(it, claim)
	it, _ = JudgeClaim(it, claim)
	if it.Round != 1 {
		t.Fatalf("same fingerprint rejudged as new handle, round=%d", it.Round)
	}
}
