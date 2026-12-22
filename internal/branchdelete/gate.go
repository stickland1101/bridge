package branchdelete

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// EnvTrueSwitch is the second, independent switch for any future real
// branch-delete execution. It is default OFF and is not sufficient on its
// own: EvaluateTrueSwitch additionally requires all six gates below. This
// package still has no execution path, so an allowed decision is only an
// eligibility proof, never a deletion.
const EnvTrueSwitch = "BRANCH_DELETE_TRUE_SWITCH"

// Audit constants for the real (non-shadow) true-switch gate row.
const (
	AuditOpTrueGate = "use.branch-delete-true-gate"
	AuditResultTrue = "true"
)

// The six independent fail-closed gates. Every one must pass before a future
// executor may even be considered.
const (
	GateShadowReconcile = "shadow-reconcile"
	GateAncestry        = "ancestry"
	GateProtected       = "protected-list"
	GateDenied403       = "denied-403-list"
	GateRollback        = "rollback"
	GateAuditTrueRows   = "audit-true-rows"
)

// TrueSwitchEnabled reports whether the true switch is explicitly enabled.
// Unset, empty, false/0/no/off/disabled/garbage and the shadow-only value all
// fail closed.
func TrueSwitchEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch normalizedSwitch(getenv(EnvTrueSwitch)) {
	case "1", "true", "yes", "on", "execute":
		return true
	default:
		return false
	}
}

// AncestryProof is one independently verified ancestor relation between the
// target head and a candidate head. Ahead must be zero for a safe delete.
type AncestryProof struct {
	TargetHead    string `json:"target_head"`
	CandidateHead string `json:"candidate_head"`
	Ahead         int    `json:"ahead"`
	Behind        int    `json:"behind"`
	Verified      bool   `json:"verified"`
}

// DeniedRef is one recorded broker 403/delete-denied observation. A branch in
// this list must never be retried by the true switch.
type DeniedRef struct {
	Branch string `json:"branch"`
	Head   string `json:"head,omitempty"`
	Status int    `json:"status,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// AuditRow is one real audit-ledger row. Shadow rows are deliberately not
// accepted as authorization.
type AuditRow struct {
	Op           string    `json:"op"`
	Result       string    `json:"result"`
	ManifestID   string    `json:"manifest_id"`
	Branch       string    `json:"branch"`
	ExpectedHead string    `json:"expected_head"`
	At           time.Time `json:"at"`
}

// GateInput is the complete, caller-supplied evidence for one true-switch
// evaluation. Nil slices mean "evidence unavailable" and fail closed; an
// explicitly empty slice means "checked and empty".
type GateInput struct {
	Enabled    bool                     `json:"enabled"`
	Manifest   Manifest                 `json:"manifest"`
	ShadowRows []ManifestRow            `json:"shadow_rows"`
	Live       map[string]string        `json:"live"`
	Ancestry   map[string]AncestryProof `json:"ancestry"`
	Protected  []string                 `json:"protected"`
	Denied     []DeniedRef              `json:"denied"`
	Rollback   map[string]Restore       `json:"rollback"`
	AuditRows  []AuditRow               `json:"audit_rows"`
	Now        time.Time                `json:"now"`
}

// GateResult is the outcome of one gate. Blocked names every branch that
// failed (or "*" for a whole-input failure).
type GateResult struct {
	Gate    string   `json:"gate"`
	OK      bool     `json:"ok"`
	Code    string   `json:"code"`
	Detail  string   `json:"detail,omitempty"`
	Blocked []string `json:"blocked,omitempty"`
}

// TrueSwitchDecision is a read-only eligibility proof. Execute is always
// false because this package contains no deletion, push or force-update path.
type TrueSwitchDecision struct {
	Version    int          `json:"version"`
	Allowed    bool         `json:"allowed"`
	Execute    bool         `json:"execute"`
	TrueSwitch bool         `json:"true_switch"`
	ManifestID string       `json:"manifest_id,omitempty"`
	TargetRef  string       `json:"target_ref,omitempty"`
	TargetHead string       `json:"target_head,omitempty"`
	Candidates int          `json:"candidates"`
	Deletable  int          `json:"deletable"`
	Gates      []GateResult `json:"gates"`
	Reason     string       `json:"reason,omitempty"`
	DecidedAt  time.Time    `json:"decided_at"`
}

// EvaluateTrueSwitch runs all six gates and allows only when the true switch
// is explicitly on and every gate passes. It is pure: no refs, rows or audit
// entries are written or mutated.
func EvaluateTrueSwitch(in GateInput) TrueSwitchDecision {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	d := TrueSwitchDecision{
		Version:    1,
		Execute:    false,
		TrueSwitch: in.Enabled,
		ManifestID: in.Manifest.ManifestID,
		TargetRef:  in.Manifest.TargetRef,
		TargetHead: in.Manifest.TargetHead,
		Candidates: len(in.Manifest.Candidates),
		Deletable:  len(deletableCandidates(in.Manifest)),
		DecidedAt:  now,
	}
	d.Gates = evaluateSixGates(in, now)
	allOK, failed := summarizeGates(d.Gates)
	d.Allowed = in.Enabled && allOK
	switch {
	case !in.Enabled:
		d.Reason = EnvTrueSwitch + " is off (default); true-switch execution refused"
	case !allOK:
		d.Reason = "blocked by gates: " + strings.Join(failed, ",")
	default:
		d.Reason = "all six gates passed; execute remains unavailable in this lane"
	}
	return d
}

// evaluateSixGates runs the fixed, independent gate set. Both the true-switch
// proof and the merged-gate shadow use this one list so the two determinations
// cannot drift apart.
func evaluateSixGates(in GateInput, now time.Time) []GateResult {
	return []GateResult{
		gateShadowReconcile(in, now),
		gateAncestry(in),
		gateProtected(in),
		gateDenied403(in),
		gateRollback(in),
		gateAuditTrueRows(in, now),
	}
}

// summarizeGates reports whether every gate passed and names the failed ones.
func summarizeGates(gates []GateResult) (allOK bool, failed []string) {
	allOK = true
	for _, g := range gates {
		if !g.OK {
			allOK = false
			failed = append(failed, g.Gate)
		}
	}
	return allOK, failed
}

func newGate(name string) GateResult { return GateResult{Gate: name, OK: true, Code: "ok"} }

func (g *GateResult) block(branch, code, detail string) {
	if g.Code == "ok" {
		g.Code = code
	}
	g.OK = false
	if strings.TrimSpace(branch) == "" {
		branch = "*"
	}
	for _, b := range g.Blocked {
		if b == branch {
			return
		}
	}
	g.Blocked = append(g.Blocked, branch)
	if detail != "" {
		if g.Detail != "" {
			g.Detail += "; "
		}
		g.Detail += branch + ": " + detail
	}
}

func deletableCandidates(m Manifest) []Candidate {
	out := make([]Candidate, 0, m.Deletable)
	for _, c := range m.Candidates {
		if c.Deletable {
			out = append(out, c)
		}
	}
	return out
}

func gateShadowReconcile(in GateInput, now time.Time) GateResult {
	g := newGate(GateShadowReconcile)
	m := in.Manifest
	if m.Execute {
		g.block("", "manifest-execute-claimed", "manifest claims execute=true but no execution path exists")
	}
	if strings.TrimSpace(m.ManifestID) == "" {
		g.block("", "manifest-id-missing", "shadow manifest has no id")
	}
	if m.Expired(now) {
		g.block("", "manifest-expired", "shadow manifest TTL elapsed")
	}
	byBranch := map[string]Candidate{}
	for _, c := range m.Candidates {
		byBranch[normalizeBranch(c.Branch)] = c
	}
	del := deletableCandidates(m)
	if len(del) == 0 {
		g.block("", "no-deletable-candidates", "nothing to reconcile")
	}
	rows := map[string][]ManifestRow{}
	for _, r := range in.ShadowRows {
		branch := normalizeBranch(r.Branch)
		rows[branch] = append(rows[branch], r)
		c, ok := byBranch[branch]
		if !ok {
			g.block(branch, "shadow-extra", "shadow row has no candidate in this manifest")
			continue
		}
		switch {
		case r.ManifestID != m.ManifestID:
			g.block(branch, "shadow-manifest-mismatch", "row belongs to another manifest")
		case r.State != ManifestStateShadow:
			g.block(branch, "shadow-not-active", "row state is "+r.State)
		case r.ExpiresAtMS <= now.UnixMilli():
			g.block(branch, "shadow-expired", "row TTL elapsed")
		case r.Ref != c.Ref:
			g.block(branch, "shadow-ref-mismatch", "row ref differs from candidate")
		case r.ExpectedHead != c.ExpectedHead:
			g.block(branch, "shadow-expected-mismatch", "row expected_head differs from candidate")
		case r.LiveHead != c.LiveHead:
			g.block(branch, "shadow-head-mismatch", "row live_head differs from candidate")
		case r.Tier != c.Tier:
			g.block(branch, "shadow-tier-mismatch", "row tier differs from candidate")
		}
	}
	for _, c := range del {
		branch := normalizeBranch(c.Branch)
		if len(rows[branch]) == 0 {
			g.block(branch, "shadow-missing", "deletable candidate has no active shadow row")
		} else if len(rows[branch]) > 1 {
			g.block(branch, "shadow-ambiguous", "multiple active shadow rows for one branch")
		}
	}
	return g
}

func gateAncestry(in GateInput) GateResult {
	g := newGate(GateAncestry)
	m := in.Manifest
	if strings.TrimSpace(m.TargetHead) == "" || strings.TrimSpace(m.TargetRef) == "" {
		g.block("", "target-unavailable", "target ref/head is required for an ancestry proof")
	}
	for _, c := range deletableCandidates(m) {
		live := strings.TrimSpace(in.Live[c.Ref])
		p, ok := in.Ancestry[c.Branch]
		switch {
		case live == "":
			g.block(c.Branch, "live-missing", "live upstream head unavailable")
		case strings.TrimSpace(c.ExpectedHead) == "" || strings.TrimSpace(c.LiveHead) == "":
			g.block(c.Branch, "head-lock-missing", "expected/live head lock missing")
		case live != c.LiveHead:
			g.block(c.Branch, "live-drift", "live head moved after the shadow manifest")
		case c.ExpectedHead != c.LiveHead:
			g.block(c.Branch, "expected-live-mismatch", "expected_head does not equal live head")
		case !ok:
			g.block(c.Branch, "proof-missing", "no ancestry proof supplied")
		case !p.Verified:
			g.block(c.Branch, "proof-unverified", "ancestry proof was not independently verified")
		case p.TargetHead != m.TargetHead:
			g.block(c.Branch, "target-drift", "proof target head differs from manifest")
		case p.CandidateHead != c.ExpectedHead:
			g.block(c.Branch, "candidate-drift", "proof candidate head differs from locked head")
		case p.Ahead != 0:
			g.block(c.Branch, "not-ancestor", fmt.Sprintf("candidate is ahead by %d", p.Ahead))
		case p.Behind < 0:
			g.block(c.Branch, "invalid-count", "negative behind count")
		}
	}
	return g
}

func gateProtected(in GateInput) GateResult {
	g := newGate(GateProtected)
	if in.Protected == nil {
		g.block("", "protected-list-unavailable", "protected policy list was not supplied")
	}
	for _, c := range deletableCandidates(in.Manifest) {
		if protectedBranch(c.Branch) {
			g.block(c.Branch, "default-protected-deletable", "matches the built-in protected pattern")
		}
		if c.Ref == in.Manifest.TargetRef {
			g.block(c.Branch, "target-deletable", "integration target can never be a delete candidate")
		}
		if protectedListMatch(in.Protected, c.Branch, c.Ref) {
			g.block(c.Branch, "policy-protected", "matches the explicit protected policy list")
		}
	}
	return g
}

func protectedListMatch(entries []string, branch, ref string) bool {
	b := normalizeBranch(branch)
	for _, raw := range entries {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		e = strings.TrimPrefix(e, "refs/heads/")
		if e == b || e == ref {
			return true
		}
		if strings.HasSuffix(e, "/*") && strings.HasPrefix(b, strings.TrimSuffix(e, "*")) {
			return true
		}
		if ok, _ := path.Match(e, b); ok {
			return true
		}
	}
	return false
}

func gateDenied403(in GateInput) GateResult {
	g := newGate(GateDenied403)
	if in.Denied == nil {
		g.block("", "denied-list-unavailable", "403/delete-denied list was not supplied")
	}
	denied := map[string][]DeniedRef{}
	for _, d := range in.Denied {
		branch := normalizeBranch(d.Branch)
		if branch == "" {
			continue
		}
		denied[branch] = append(denied[branch], d)
	}
	for _, c := range deletableCandidates(in.Manifest) {
		entries := denied[normalizeBranch(c.Branch)]
		if len(entries) == 0 {
			continue
		}
		reason := entries[0].Reason
		if reason == "" {
			reason = fmt.Sprintf("recorded denial status=%d", entries[0].Status)
		}
		g.block(c.Branch, "denied-403", reason)
	}
	return g
}

func gateRollback(in GateInput) GateResult {
	g := newGate(GateRollback)
	if in.Rollback == nil {
		g.block("", "rollback-plan-unavailable", "rollback plan map was not supplied")
	}
	for _, c := range deletableCandidates(in.Manifest) {
		r, ok := in.Rollback[c.Branch]
		switch {
		case !ok || strings.TrimSpace(r.Head) == "" || strings.TrimSpace(r.Ref) == "":
			g.block(c.Branch, "rollback-missing", "no complete restore plan")
		case strings.TrimSpace(in.Manifest.HeadLock[c.Ref]) == "":
			g.block(c.Branch, "head-lock-missing", "manifest has no expected_head lock")
		case in.Manifest.HeadLock[c.Ref] != c.ExpectedHead:
			g.block(c.Branch, "head-lock-mismatch", "manifest head lock differs from candidate")
		case r.Head != c.ExpectedHead:
			g.block(c.Branch, "rollback-head-mismatch", "restore head differs from locked head")
		case r.Ref != c.Ref:
			g.block(c.Branch, "rollback-ref-mismatch", "restore ref differs from candidate")
		case strings.TrimSpace(r.Command) == "":
			g.block(c.Branch, "rollback-command-missing", "restore command is empty")
		case !strings.Contains(r.Command, r.Head) || !strings.Contains(r.Command, r.Ref):
			g.block(c.Branch, "rollback-command-incomplete", "restore command does not name head and ref")
		case forcePushCommand(r.Command):
			g.block(c.Branch, "rollback-force", "restore command must never force-push")
		}
	}
	return g
}

func forcePushCommand(cmd string) bool {
	s := strings.ToLower(cmd)
	return strings.Contains(s, "--force") || strings.Contains(s, " -f ") || strings.Contains(s, " +")
}

func gateAuditTrueRows(in GateInput, now time.Time) GateResult {
	g := newGate(GateAuditTrueRows)
	if in.AuditRows == nil {
		g.block("", "audit-unavailable", "audit rows were not supplied")
	}
	rows := map[string][]AuditRow{}
	for _, r := range in.AuditRows {
		branch := normalizeBranch(r.Branch)
		rows[branch] = append(rows[branch], r)
	}
	m := in.Manifest
	for _, c := range deletableCandidates(m) {
		entries := rows[normalizeBranch(c.Branch)]
		if len(entries) == 0 {
			g.block(c.Branch, "audit-true-row-missing", "no audit row for candidate")
			continue
		}
		valid := false
		for _, r := range entries {
			if r.Result == "shadow" || r.Op == "use.branch-delete-propose" {
				g.block(c.Branch, "audit-shadow-row", "shadow audit cannot authorize the true switch")
				continue
			}
			if r.Op != AuditOpTrueGate || r.Result != AuditResultTrue {
				continue
			}
			if r.ManifestID != m.ManifestID {
				continue
			}
			if r.ExpectedHead != c.ExpectedHead {
				continue
			}
			if r.At.IsZero() || r.At.After(now) || r.At.Before(m.CreatedAt) {
				continue
			}
			valid = true
		}
		if !valid {
			g.block(c.Branch, "audit-true-row-invalid", "no real, current audit row matching manifest/head")
		}
	}
	return g
}

// TrueGateAuditRows constructs the real audit rows that a future caller would
// append after an allowed first-phase decision. Re-evaluating with these rows
// (and the same evidence) is what satisfies the audit-true-rows gate.
func TrueGateAuditRows(m Manifest, at time.Time) []AuditRow {
	if at.IsZero() {
		at = time.Now()
	}
	at = at.UTC()
	branches := deletableCandidates(m)
	sort.Slice(branches, func(i, j int) bool { return branches[i].Branch < branches[j].Branch })
	out := make([]AuditRow, 0, len(branches))
	for _, c := range branches {
		out = append(out, AuditRow{
			Op: AuditOpTrueGate, Result: AuditResultTrue,
			ManifestID: m.ManifestID, Branch: c.Branch,
			ExpectedHead: c.ExpectedHead, At: at,
		})
	}
	return out
}
