package branchdelete

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ShadowApplyMetricSource is the metrics_samples source for shadow-apply
// decisions. It is deliberately separate from the proposal source so a
// dashboard can tell a classification write from an apply-plan write.
const ShadowApplyMetricSource = "branch-delete-shadow-apply"

// Stable apply actions. A plan never carries an execute action.
const (
	ApplyActionWouldDelete = "would-delete"
	ApplyActionHold        = "hold"
)

// ShadowApplyItem is one candidate's shadow outcome. Action is only ever
// would-delete or hold; there is no execute action in this package.
type ShadowApplyItem struct {
	Branch     string `json:"branch"`
	Ref        string `json:"ref"`
	Head       string `json:"head,omitempty"`
	Tier       string `json:"tier"`
	Deletable  bool   `json:"deletable"`
	Action     string `json:"action"`
	BlockedBy  string `json:"blocked_by,omitempty"`
	Reason     string `json:"reason,omitempty"`
	RestoreRef string `json:"restore_ref,omitempty"`
	RestoreCmd string `json:"restore_command,omitempty"`
}

// ShadowApplyDecision is the machine-readable application of the merged-only
// shadow gate. Execute is always false, even when the true switch is on: this
// type is a plan, not an execution authorization.
type ShadowApplyDecision struct {
	Version           int               `json:"version"`
	Shadow            bool              `json:"shadow"`
	Execute           bool              `json:"execute"`
	TrueSwitch        bool              `json:"true_switch"`
	Eligible          bool              `json:"eligible"`
	WouldDelete       int               `json:"would_delete"`
	Held              int               `json:"held"`
	ManifestID        string            `json:"manifest_id,omitempty"`
	ManifestCreatedAt time.Time         `json:"manifest_created_at,omitempty"`
	Repo              string            `json:"repo,omitempty"`
	TargetRef         string            `json:"target_ref,omitempty"`
	TargetHead        string            `json:"target_head,omitempty"`
	Protected         []string          `json:"protected"`
	Denied403         []DeniedRef       `json:"denied_403"`
	Gates             []GateResult      `json:"gates"`
	Items             []ShadowApplyItem `json:"items"`
	Reason            string            `json:"reason,omitempty"`
	DecidedAt         time.Time         `json:"decided_at"`
}

// ApplyShadowGate projects the merged-only shadow determination onto each
// candidate. It runs the same six fail-closed gates (including ancestry, the
// protected list and the 403 list), but it only builds a plan: it never
// deletes, pushes or force-updates a ref and never makes Execute true.
func ApplyShadowGate(in GateInput) ShadowApplyDecision {
	merged := EvaluateMergedGate(in)
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	d := ShadowApplyDecision{
		Version:           1,
		Shadow:            true,
		Execute:           false,
		TrueSwitch:        merged.TrueSwitch,
		Eligible:          merged.Eligible,
		ManifestID:        merged.ManifestID,
		ManifestCreatedAt: in.Manifest.CreatedAt.UTC(),
		Repo:              in.Manifest.Repo,
		TargetRef:         merged.TargetRef,
		TargetHead:        merged.TargetHead,
		Protected:         effectiveProtectedList(in),
		Denied403:         relevantDeniedRefs(in),
		Gates:             merged.Gates,
		Reason:            merged.Reason,
		DecidedAt:         now,
	}

	for _, c := range in.Manifest.Candidates {
		item := ShadowApplyItem{
			Branch: c.Branch, Ref: c.Ref, Head: c.ExpectedHead,
			Tier: c.Tier, Deletable: c.Deletable,
			RestoreRef: c.Restore.Ref, RestoreCmd: c.Restore.Command,
		}
		switch {
		case c.Tier != TierMerged:
			item.Action = ApplyActionHold
			item.BlockedBy = "tier"
			item.Reason = fmt.Sprintf("tier %s (%s) is not a merged source branch", c.Tier, c.TierLabel)
		case !c.Deletable:
			item.Action = ApplyActionHold
			item.BlockedBy = "tier"
			item.Reason = "tier-B candidate is not marked deletable"
		case merged.Eligible:
			item.Action = ApplyActionWouldDelete
			item.Reason = "all six gates passed; shadow plan only"
			d.WouldDelete++
		default:
			item.Action = ApplyActionHold
			item.BlockedBy, item.Reason = blockingGate(in, c, merged.Gates)
		}
		d.Items = append(d.Items, item)
	}
	d.Held = len(d.Items) - d.WouldDelete
	if d.Eligible && d.WouldDelete == 0 {
		d.Eligible = false
		d.Reason = "merged gate passed but no tier-B deletable candidate reached the plan"
	}
	return d
}

// blockingGate returns the first failed gate that blocks c, plus a short
// reason. The gate order is the fixed six-gate order from evaluateSixGates.
func blockingGate(in GateInput, c Candidate, gates []GateResult) (string, string) {
	for _, g := range gates {
		if g.OK || !gateBlocks(g, c.Branch) {
			continue
		}
		return g.Gate, gateReason(in, c, g)
	}
	return "unknown", "no gate result explained the hold"
}

func gateBlocks(g GateResult, branch string) bool {
	for _, b := range g.Blocked {
		if b == branch || b == "*" {
			return true
		}
	}
	return false
}

func gateReason(in GateInput, c Candidate, g GateResult) string {
	switch g.Gate {
	case GateAncestry:
		p, ok := in.Ancestry[c.Branch]
		switch {
		case !ok:
			return "no ancestry proof supplied"
		case !p.Verified:
			return "ancestry proof was not verified"
		case p.Ahead != 0:
			return fmt.Sprintf("candidate is ahead of target by %d", p.Ahead)
		default:
			return "ancestry proof did not match the locked head"
		}
	case GateProtected:
		if protectedBranch(c.Branch) {
			return "matches the built-in protected pattern"
		}
		return "matches the explicit protected policy list"
	case GateDenied403:
		for _, d := range in.Denied {
			if normalizeBranch(d.Branch) != normalizeBranch(c.Branch) {
				continue
			}
			if d.Reason != "" {
				return d.Reason
			}
			return fmt.Sprintf("recorded denial status=%d", d.Status)
		}
		return "branch is in the recorded 403/delete-denied list"
	default:
		if g.Code != "" && g.Code != "ok" {
			return g.Code
		}
		return "blocked by " + g.Gate
	}
}

// effectiveProtectedList is the protection evidence actually consulted for
// this manifest: the explicit policy entries plus any candidate that matches
// the built-in pattern. It is sorted and de-duplicated.
func effectiveProtectedList(in GateInput) []string {
	set := map[string]bool{}
	for _, raw := range in.Protected {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		set[strings.TrimPrefix(e, "refs/heads/")] = true
	}
	for _, c := range in.Manifest.Candidates {
		if protectedBranch(c.Branch) {
			set[c.Branch] = true
		}
	}
	out := make([]string, 0, len(set))
	for e := range set {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

// relevantDeniedRefs returns the recorded 403/delete-denied entries for
// branches that are actually in this manifest, sorted for stable output.
func relevantDeniedRefs(in GateInput) []DeniedRef {
	candidates := map[string]bool{}
	for _, c := range in.Manifest.Candidates {
		candidates[normalizeBranch(c.Branch)] = true
	}
	out := make([]DeniedRef, 0, len(in.Denied))
	for _, d := range in.Denied {
		b := normalizeBranch(d.Branch)
		if b == "" || !candidates[b] {
			continue
		}
		d.Branch = b
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Branch != out[j].Branch {
			return out[i].Branch < out[j].Branch
		}
		if out[i].Status != out[j].Status {
			return out[i].Status < out[j].Status
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

// ApplyMetric is one metrics_samples row a shadow-apply decision would write.
type ApplyMetric struct {
	Metric string
	Value  float64
	Labels map[string]string
}

// ShadowApplyMetrics is the complete, deterministic metric set for a decision.
// Labels carry the short decision digest so re-running the same decision is
// idempotent while new evidence creates a new sample.
func ShadowApplyMetrics(d ShadowApplyDecision) []ApplyMetric {
	digest := shadowApplyDigest(d)
	base := map[string]string{
		"manifest_id": d.ManifestID,
		"decision":    digest,
		"shadow":      "true",
		"execute":     "false",
	}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	out := []ApplyMetric{
		{Metric: "branch_delete_shadow_apply_would_delete", Value: float64(d.WouldDelete), Labels: with(nil)},
		{Metric: "branch_delete_shadow_apply_held", Value: float64(d.Held), Labels: with(nil)},
		{Metric: "branch_delete_shadow_apply_denied_403", Value: float64(len(d.Denied403)), Labels: with(nil)},
		{Metric: "branch_delete_shadow_apply_protected", Value: float64(len(d.Protected)), Labels: with(nil)},
	}
	for _, denied := range d.Denied403 {
		out = append(out, ApplyMetric{
			Metric: "branch_delete_shadow_apply_denied_ref",
			Value:  float64(denied.Status),
			Labels: with(map[string]string{
				"branch": denied.Branch,
				"reason": truncateLabel(denied.Reason, 256),
			}),
		})
	}
	for _, p := range d.Protected {
		out = append(out, ApplyMetric{
			Metric: "branch_delete_shadow_apply_protected_ref",
			Value:  1,
			Labels: with(map[string]string{"branch": p}),
		})
	}
	return out
}

func truncateLabel(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func shadowApplyDigest(d ShadowApplyDecision) string {
	type digestView struct {
		ManifestID string            `json:"manifest_id"`
		TargetHead string            `json:"target_head"`
		Eligible   bool              `json:"eligible"`
		Would      int               `json:"would_delete"`
		Items      []ShadowApplyItem `json:"items"`
		Denied     []DeniedRef       `json:"denied_403"`
		Protected  []string          `json:"protected"`
	}
	raw, _ := json.Marshal(digestView{
		ManifestID: d.ManifestID, TargetHead: d.TargetHead,
		Eligible: d.Eligible, Would: d.WouldDelete,
		Items: d.Items, Denied: d.Denied403, Protected: d.Protected,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}
