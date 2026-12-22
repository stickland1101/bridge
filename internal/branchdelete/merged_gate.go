package branchdelete

import (
	"fmt"
	"strings"
	"time"
)

// MergedGateDecision is the shadow-only, machine-readable determination for
// already merged source branches. It runs the same six gates as the
// true-switch proof (including ancestry and the protected list), but it never
// requires or flips the true switch and never executes a deletion.
type MergedGateDecision struct {
	Version          int          `json:"version"`
	Shadow           bool         `json:"shadow"`
	Execute          bool         `json:"execute"`
	TrueSwitch       bool         `json:"true_switch"`
	Eligible         bool         `json:"eligible"`
	WouldDelete      int          `json:"would_delete"`
	ManifestID       string       `json:"manifest_id,omitempty"`
	TargetRef        string       `json:"target_ref,omitempty"`
	TargetHead       string       `json:"target_head,omitempty"`
	Candidates       int          `json:"candidates"`
	MergedCandidates int          `json:"merged_candidates"`
	Deletable        int          `json:"deletable"`
	MergedOnly       bool         `json:"merged_only"`
	Gates            []GateResult `json:"gates"`
	Reason           string       `json:"reason,omitempty"`
	DecidedAt        time.Time    `json:"decided_at"`
}

// EvaluateMergedGate is the shadow projection of the six-gate proof. A
// candidate may reach Eligible only when it is tier B (merged), is marked
// deletable, and all six gates pass. Execute is always false: this package has
// no deletion, push or force-update path.
func EvaluateMergedGate(in GateInput) MergedGateDecision {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	m := in.Manifest
	merged, misclassified := mergedSelection(m)
	gates := evaluateSixGates(in, now)
	allOK, failed := summarizeGates(gates)
	mergedOnly := len(merged) > 0 && len(misclassified) == 0

	d := MergedGateDecision{
		Version:          1,
		Shadow:           true,
		Execute:          false,
		TrueSwitch:       in.Enabled,
		ManifestID:       m.ManifestID,
		TargetRef:        m.TargetRef,
		TargetHead:       m.TargetHead,
		Candidates:       len(m.Candidates),
		MergedCandidates: len(merged),
		Deletable:        len(deletableCandidates(m)),
		MergedOnly:       mergedOnly,
		Gates:            gates,
		DecidedAt:        now,
	}
	d.Eligible = mergedOnly && allOK
	if d.Eligible {
		d.WouldDelete = len(merged)
	}
	switch {
	case len(merged) == 0:
		d.Reason = "no tier-B merged candidates; shadow refuses to propose a delete"
	case len(misclassified) > 0:
		d.Reason = "candidate tier/deletable mismatch: " + strings.Join(misclassified, ",")
	case !allOK:
		d.Reason = "blocked by gates: " + strings.Join(failed, ",")
	default:
		d.Reason = fmt.Sprintf("all six gates passed for %d merged candidate(s); execute remains unavailable", len(merged))
	}
	return d
}

// mergedSelection splits tier-B candidates from inconsistent ones. A tier-B
// candidate must be deletable; any other tier must not claim deletable.
func mergedSelection(m Manifest) (merged []Candidate, misclassified []string) {
	for _, c := range m.Candidates {
		if c.Tier == TierMerged {
			merged = append(merged, c)
			if !c.Deletable {
				misclassified = append(misclassified, c.Branch+":tier-merged-not-deletable")
			}
			continue
		}
		if c.Deletable {
			misclassified = append(misclassified, c.Branch+":deletable-but-tier-"+c.Tier)
		}
	}
	return merged, misclassified
}
