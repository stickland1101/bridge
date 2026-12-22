package branchdelete

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Shadow cutover condition names. This lane evaluates exactly these three
// conditions; a future cutover review is ready only when all of them pass.
const (
	CutoverSixGateChecklist = "six-gate-checklist"
	CutoverMergedNotDeleted = "merged-not-deleted-count"
	CutoverShadowExit       = "shadow-exit-within-24h"

	// MaxShadowExitWindow is the hard upper bound for an open shadow window.
	// A shadow plan with an exit farther away than this is open-ended and is
	// not cutover-ready.
	MaxShadowExitWindow = 24 * time.Hour
)

// ShadowCutoverInput composes the existing six-gate evidence with the two
// cutover-only observations: the live merged-not-deleted count and the shadow
// exit deadline. MergedNotDeleted is the count produced by the shadow-r2 /
// inventory run; InventoryMergedNotDeleted is the settled snapshot count and
// is optional (zero means "not supplied"). ShadowExitAt defaults to the
// manifest's ExpiresAt.
type ShadowCutoverInput struct {
	GateInput
	MergedNotDeleted          int       `json:"merged_not_deleted"`
	InventoryMergedNotDeleted int       `json:"inventory_merged_not_deleted,omitempty"`
	ShadowExitAt              time.Time `json:"shadow_exit_at,omitempty"`
	MaxShadowExitHours        int       `json:"max_shadow_exit_hours,omitempty"`
}

// ShadowCutoverCondition is one checklist item. Code is stable for reports and
// automation; Detail is human-readable evidence.
type ShadowCutoverCondition struct {
	Condition string `json:"condition"`
	OK        bool   `json:"ok"`
	Code      string `json:"code"`
	Detail    string `json:"detail,omitempty"`
}

// ShadowCutoverDecision is a read-only cutover-readiness proof. Execute is
// always false: this package has no deletion, push or force-update path.
type ShadowCutoverDecision struct {
	Version                   int                      `json:"version"`
	Shadow                    bool                     `json:"shadow"`
	Execute                   bool                     `json:"execute"`
	TrueSwitch                bool                     `json:"true_switch"`
	Ready                     bool                     `json:"ready"`
	ManifestID                string                   `json:"manifest_id,omitempty"`
	TargetRef                 string                   `json:"target_ref,omitempty"`
	TargetHead                string                   `json:"target_head,omitempty"`
	SixGates                  int                      `json:"six_gates"`
	MergedNotDeleted          int                      `json:"merged_not_deleted"`
	ManifestMerged            int                      `json:"manifest_merged"`
	InventoryMergedNotDeleted int                      `json:"inventory_merged_not_deleted,omitempty"`
	ShadowExitAt              time.Time                `json:"shadow_exit_at,omitempty"`
	ShadowExitInSeconds       int64                    `json:"shadow_exit_in_seconds,omitempty"`
	MaxShadowExitHours        int                      `json:"max_shadow_exit_hours"`
	Gates                     []GateResult             `json:"gates"`
	Conditions                []ShadowCutoverCondition `json:"conditions"`
	Reason                    string                   `json:"reason,omitempty"`
	DecidedAt                 time.Time                `json:"decided_at"`
}

// EvaluateShadowCutover evaluates the three cutover conditions against one
// GateInput document. It never requires the true switch and never mutates a
// ref, row or audit entry.
func EvaluateShadowCutover(in ShadowCutoverInput) ShadowCutoverDecision {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	d := ShadowCutoverDecision{
		Version:                   1,
		Shadow:                    true,
		Execute:                   false,
		TrueSwitch:                in.Enabled,
		ManifestID:                in.Manifest.ManifestID,
		TargetRef:                 in.Manifest.TargetRef,
		TargetHead:                in.Manifest.TargetHead,
		MergedNotDeleted:          in.MergedNotDeleted,
		InventoryMergedNotDeleted: in.InventoryMergedNotDeleted,
		DecidedAt:                 now,
	}
	d.Gates = evaluateSixGates(in.GateInput, now)
	d.SixGates = len(d.Gates)
	d.Conditions = []ShadowCutoverCondition{
		cutoverSixGateChecklist(d.Gates),
		cutoverMergedCount(in, &d),
		cutoverShadowExit(in, now, &d),
	}

	d.Ready = true
	var failed []string
	for _, c := range d.Conditions {
		if !c.OK {
			d.Ready = false
			failed = append(failed, c.Condition)
		}
	}
	if d.Ready {
		d.Reason = "all three shadow cutover conditions passed; execute remains unavailable"
	} else {
		d.Reason = "blocked by cutover conditions: " + strings.Join(failed, ",")
	}
	return d
}

// cutoverSixGateChecklist requires the fixed six gates to be present exactly
// once and to pass. A short, duplicated or unknown gate list fails closed even
// if every listed gate happens to be green.
func cutoverSixGateChecklist(gates []GateResult) ShadowCutoverCondition {
	c := ShadowCutoverCondition{Condition: CutoverSixGateChecklist}
	order := []string{
		GateShadowReconcile, GateAncestry, GateProtected,
		GateDenied403, GateRollback, GateAuditTrueRows,
	}
	known := map[string]bool{}
	for _, name := range order {
		known[name] = true
	}
	seen := map[string]int{}
	var failed, extra []string
	for _, g := range gates {
		seen[g.Gate]++
		if !g.OK {
			failed = append(failed, g.Gate)
		}
		if !known[g.Gate] {
			extra = append(extra, g.Gate)
		}
	}
	var missing, duplicate []string
	for _, name := range order {
		switch {
		case seen[name] == 0:
			missing = append(missing, name)
		case seen[name] > 1:
			duplicate = append(duplicate, name)
		}
	}
	sort.Strings(extra)

	switch {
	case len(gates) != len(order) || len(missing) > 0 || len(duplicate) > 0 || len(extra) > 0:
		c.Code = "checklist-incomplete"
		c.Detail = fmt.Sprintf("gates=%d want=%d missing=%s duplicate=%s extra=%s",
			len(gates), len(order), joinOrNone(missing), joinOrNone(duplicate), joinOrNone(extra))
	case len(failed) > 0:
		c.Code = "gate-failed"
		c.Detail = "failed=" + strings.Join(failed, ",")
	default:
		c.OK = true
		c.Code = "ok"
		c.Detail = "all six gates present once and passing"
	}
	return c
}

// cutoverMergedCount reconciles the live merged-not-deleted count with the
// manifest's tier-B merged candidates. When the settled inventory count is
// supplied it must agree as well. Zero live evidence fails closed.
func cutoverMergedCount(in ShadowCutoverInput, d *ShadowCutoverDecision) ShadowCutoverCondition {
	c := ShadowCutoverCondition{Condition: CutoverMergedNotDeleted}
	merged, _ := mergedSelection(in.Manifest)
	d.ManifestMerged = len(merged)
	switch {
	case in.MergedNotDeleted <= 0:
		c.Code = "merged-count-missing"
		c.Detail = "merged_not_deleted evidence is absent or zero"
	case d.ManifestMerged <= 0:
		c.Code = "manifest-merged-zero"
		c.Detail = "manifest has no tier-B merged candidate"
	case in.MergedNotDeleted != d.ManifestMerged:
		c.Code = "merged-count-drift"
		c.Detail = fmt.Sprintf("live=%d manifest=%d", in.MergedNotDeleted, d.ManifestMerged)
	case in.InventoryMergedNotDeleted > 0 && in.InventoryMergedNotDeleted != in.MergedNotDeleted:
		c.Code = "inventory-count-drift"
		c.Detail = fmt.Sprintf("inventory=%d live=%d", in.InventoryMergedNotDeleted, in.MergedNotDeleted)
	default:
		c.OK = true
		c.Code = "ok"
		if in.InventoryMergedNotDeleted > 0 {
			c.Detail = fmt.Sprintf("merged-not-deleted=%d matches manifest and inventory", in.MergedNotDeleted)
		} else {
			c.Detail = fmt.Sprintf("merged-not-deleted=%d matches manifest; inventory not supplied", in.MergedNotDeleted)
		}
	}
	return c
}

// cutoverShadowExit requires a bounded, not-yet-expired shadow exit within the
// 24h hard window. An explicit ShadowExitAt wins over the manifest ExpiresAt;
// a caller cannot widen the window beyond 24h.
func cutoverShadowExit(in ShadowCutoverInput, now time.Time, d *ShadowCutoverDecision) ShadowCutoverCondition {
	c := ShadowCutoverCondition{Condition: CutoverShadowExit}
	maxHours := in.MaxShadowExitHours
	if maxHours <= 0 || maxHours > int(MaxShadowExitWindow/time.Hour) {
		maxHours = int(MaxShadowExitWindow / time.Hour)
	}
	d.MaxShadowExitHours = maxHours

	exit := in.ShadowExitAt
	source := "input"
	if exit.IsZero() {
		exit = in.Manifest.ExpiresAt
		source = "manifest.expires_at"
	}
	d.ShadowExitAt = exit.UTC()
	if exit.IsZero() {
		c.Code = "shadow-exit-missing"
		c.Detail = "no shadow_exit_at and manifest expires_at is zero"
		return c
	}

	remaining := exit.Sub(now)
	d.ShadowExitInSeconds = int64(remaining / time.Second)
	switch {
	case remaining <= 0:
		c.Code = "shadow-expired"
		c.Detail = fmt.Sprintf("exit %s already elapsed by %s",
			exit.UTC().Format(time.RFC3339), (-remaining).Round(time.Second))
	case remaining > time.Duration(maxHours)*time.Hour:
		c.Code = "shadow-exit-too-far"
		c.Detail = fmt.Sprintf("exit in %s exceeds %dh hard window",
			remaining.Round(time.Second), maxHours)
	default:
		c.OK = true
		c.Code = "ok"
		c.Detail = fmt.Sprintf("exit in %s (<=%dh) source=%s",
			remaining.Round(time.Second), maxHours, source)
	}
	return c
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ",")
}
