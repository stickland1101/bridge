package branchdelete

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Stable shadow-r2 actions. There is deliberately no execute action: r2 plans
// only and never deletes, pushes or force-updates a ref.
const (
	R2ActionWouldDelete = "would-delete-shadow"
	R2ActionHold        = "hold"
)

// R2Candidate is one entry from the merged-not-deleted list. ExpectedHead is
// the locked upstream head; LiveHead is the current observation. When both are
// present they must agree or the candidate is held.
type R2Candidate struct {
	Branch       string `json:"branch"`
	Ref          string `json:"ref,omitempty"`
	ExpectedHead string `json:"expected_head,omitempty"`
	LiveHead     string `json:"live_head,omitempty"`
}

// R2Input is the merged-not-deleted list plus the protected policy and target.
// TrueSwitch is recorded for the report only and can never change an action.
type R2Input struct {
	TargetRef  string        `json:"target_ref,omitempty"`
	TargetHead string        `json:"target_head,omitempty"`
	Protected  []string      `json:"protected"`
	Candidates []R2Candidate `json:"candidates"`
	TrueSwitch bool          `json:"true_switch,omitempty"`
	Now        time.Time     `json:"now,omitempty"`
}

// R2Item is one candidate's shadow-r2 outcome for the ancestry/protected
// facet. Merged means the candidate head is an ancestor of the target head.
type R2Item struct {
	Branch       string `json:"branch"`
	Ref          string `json:"ref"`
	Head         string `json:"head,omitempty"`
	ExpectedHead string `json:"expected_head,omitempty"`
	LiveHead     string `json:"live_head,omitempty"`
	Merged       bool   `json:"merged"`
	Ahead        int    `json:"ahead"`
	Behind       int    `json:"behind"`
	Protected    bool   `json:"protected"`
	ProtectedBy  string `json:"protected_by,omitempty"`
	Action       string `json:"action"`
	BlockedBy    string `json:"blocked_by,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// R2Decision is a shadow-only plan. Execute is always false, including when
// the true switch is on and every candidate is eligible.
type R2Decision struct {
	Version     int       `json:"version"`
	Shadow      bool      `json:"shadow"`
	Execute     bool      `json:"execute"`
	TrueSwitch  bool      `json:"true_switch"`
	Eligible    bool      `json:"eligible"`
	TargetRef   string    `json:"target_ref"`
	TargetHead  string    `json:"target_head,omitempty"`
	Protected   []string  `json:"protected"`
	Candidates  int       `json:"candidates"`
	Merged      int       `json:"merged"`
	WouldDelete int       `json:"would_delete"`
	Held        int       `json:"held"`
	Items       []R2Item  `json:"items"`
	Reason      string    `json:"reason,omitempty"`
	DecidedAt   time.Time `json:"decided_at"`
}

// R2Options injects the ancestry proof and clock. Compare must return
// (ahead, behind, err) of candidate relative to target. A nil Compare fails
// closed per candidate instead of assuming ancestry.
type R2Options struct {
	Compare func(targetHead, candidateHead string) (ahead, behind int, err error)
	Now     time.Time
}

// EvaluateMergedListShadow decides the merged-not-deleted list on exactly two
// facets: independently supplied ancestry proofs and the protected list. It
// never requires the true switch and never produces an execute action.
func EvaluateMergedListShadow(in R2Input, opts R2Options) R2Decision {
	now := opts.Now
	if now.IsZero() {
		now = in.Now
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	targetRef := strings.TrimSpace(in.TargetRef)
	if targetRef == "" {
		targetRef = "refs/heads/main"
	}
	if !strings.HasPrefix(targetRef, "refs/") {
		targetRef = "refs/heads/" + strings.TrimPrefix(targetRef, "refs/heads/")
	}
	targetBranch := normalizeBranch(targetRef)
	targetHead := strings.TrimSpace(in.TargetHead)

	d := R2Decision{
		Version: 1, Shadow: true, Execute: false,
		TrueSwitch: in.TrueSwitch, TargetRef: targetRef, TargetHead: targetHead,
		DecidedAt: now,
	}

	protectedSet := map[string]bool{targetBranch: true}
	for _, raw := range in.Protected {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		protectedSet[strings.TrimPrefix(e, "refs/heads/")] = true
	}

	for _, c := range in.Candidates {
		d.Candidates++
		branch := normalizeBranch(c.Branch)
		ref := strings.TrimSpace(c.Ref)
		if ref == "" && branch != "" {
			ref = "refs/heads/" + branch
		}
		expected := strings.TrimSpace(c.ExpectedHead)
		live := strings.TrimSpace(c.LiveHead)
		head := live
		if head == "" {
			head = expected
		}
		item := R2Item{
			Branch: branch, Ref: ref, Head: head,
			ExpectedHead: expected, LiveHead: live,
		}
		if branch == "" {
			item.Action, item.BlockedBy = R2ActionHold, "invalid-branch"
			item.Reason = "candidate branch name is empty"
			d.Items = append(d.Items, item)
			continue
		}
		if protectedBranch(branch) {
			item.Protected, item.ProtectedBy = true, "built-in-pattern"
			protectedSet[branch] = true
		}
		if protectedListMatch(in.Protected, branch, ref) {
			item.Protected = true
			if item.ProtectedBy == "" {
				item.ProtectedBy = "policy-list"
			}
			protectedSet[branch] = true
		}
		if ref == targetRef || branch == targetBranch {
			item.Protected = true
			if item.ProtectedBy == "" {
				item.ProtectedBy = "target-ref"
			}
			protectedSet[branch] = true
		}

		switch {
		case expected != "" && live != "" && expected != live:
			item.Action, item.BlockedBy = R2ActionHold, "head-lock"
			item.Reason = "live head differs from the locked expected head"
		case head == "":
			item.Action, item.BlockedBy = R2ActionHold, "head-missing"
			item.Reason = "candidate has neither a live nor an expected head"
		case targetHead == "":
			item.Action, item.BlockedBy = R2ActionHold, "target-unavailable"
			item.Reason = "target head is unavailable; ancestry cannot be verified"
		case item.Protected:
			item.Action, item.BlockedBy = R2ActionHold, GateProtected
			item.Reason = "protected by " + item.ProtectedBy
		case opts.Compare == nil:
			item.Action, item.BlockedBy = R2ActionHold, GateAncestry
			item.Reason = "ancestry compare callback is unavailable"
		default:
			ahead, behind, err := opts.Compare(targetHead, head)
			switch {
			case err != nil:
				item.Action, item.BlockedBy = R2ActionHold, GateAncestry
				item.Reason = "ancestry proof failed: " + err.Error()
			case ahead < 0 || behind < 0:
				item.Action, item.BlockedBy = R2ActionHold, GateAncestry
				item.Reason = "ancestry proof returned negative counts"
			default:
				item.Ahead, item.Behind = ahead, behind
				item.Merged = ahead == 0
				if item.Merged {
					item.Action = R2ActionWouldDelete
					item.Reason = fmt.Sprintf("ancestor of target (behind=%d); shadow plan only", behind)
				} else {
					item.Action, item.BlockedBy = R2ActionHold, GateAncestry
					item.Reason = fmt.Sprintf("not an ancestor (ahead=%d behind=%d)", ahead, behind)
				}
			}
		}
		if item.Merged {
			d.Merged++
		}
		if item.Action == R2ActionWouldDelete {
			d.WouldDelete++
		}
		d.Items = append(d.Items, item)
	}
	d.Held = len(d.Items) - d.WouldDelete

	d.Protected = make([]string, 0, len(protectedSet))
	for e := range protectedSet {
		d.Protected = append(d.Protected, e)
	}
	sort.Strings(d.Protected)

	d.Eligible = len(d.Items) > 0 && d.Held == 0
	switch {
	case len(d.Items) == 0:
		d.Reason = "empty merged-not-deleted list; nothing to plan"
	case d.Eligible:
		d.Reason = fmt.Sprintf("all %d candidate(s) are merged ancestors and unprotected; execute remains unavailable", len(d.Items))
	case d.WouldDelete > 0:
		d.Reason = fmt.Sprintf("%d would-delete, %d held; execute remains unavailable", d.WouldDelete, d.Held)
	default:
		d.Reason = fmt.Sprintf("all %d candidate(s) held; execute remains unavailable", len(d.Items))
	}
	return d
}
