package main

import (
	"fmt"

	"github.com/stickland1101/bridge/internal/kernel"
	"github.com/stickland1101/bridge/internal/verdict"
)

// verdictProbeReport is the production caller for kernel.JudgeClaim
// (decouple-4): verdict.Sign is the single judging entry, fingerprint
// is the round handle. Report-only claims never sign deliverable;
// L2+L3 handles do. Output is the L2 true-row surface for
// `bridge flag-audit verdict-probe` on the deployed binary.
func verdictProbeReport() string {
	judge := func(handles ...verdict.Handle) verdict.Verdict {
		_, v := kernel.JudgeClaim(kernel.Item{ID: "verdict-probe"},
			verdict.Claim{ClaimedDone: true, Handles: handles})
		return v
	}
	rep := judge(verdict.Handle{Kind: verdict.KindReport, ID: "report"})
	full := judge(
		verdict.Handle{Kind: verdict.KindTrueRowL2, ID: "l2"},
		verdict.Handle{Kind: verdict.KindChainL3, ID: "l3"})
	return fmt.Sprintf("verdict-probe state=%s report_state=%s fingerprint=%.12s judgeclaim=kernel",
		full.State, rep.State, full.Fingerprint)
}
