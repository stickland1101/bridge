package credtools

// Direct-push gate (cred-broker S1 follow-up, default deny).
//
// Direct fetch is already separated from push (see directfetch.go): push keeps
// using url.<broker>.pushInsteadOf so the broker can enforce ref_allow,
// ref_deny, protected refs and merge_ref. A future direct-push mode would hand
// GitHub an installation token that carries repository permissions but no
// bridge ref scope. Before such a mode may be enabled, every item below has to
// be proven:
//
//   - private-repo rulesets are available and enforced;
//   - the enforced ruleset reproduces the capability's ref scope (an
//     unscoped installation token must not widen ref_allow/ref_deny);
//   - merge_ref authority never leaves the broker relay;
//   - the broker push rewrite is still installed as the failure fallback.
//
// EvaluateDirectPush is deliberately fail-closed: missing or unproven
// evidence denies. It does not read the environment, enable a flag, contact
// GitHub, or handle a token; callers supply already-checked evidence.
type DirectPushEvidence struct {
	// RefAllow is the capability's push scope. Empty scope is denied: a
	// repository-wide installation token would otherwise be unconstrained.
	RefAllow []string
	// MergeRef is non-empty for an explicit merge/integration grant. Direct
	// push never carries merge authority, even when a ruleset covers the ref.
	MergeRef string
	// RulesetsAvailable reports that the private repository's account plan
	// exposes rulesets. Investigation 7999 left this UNKNOWN without GitHub
	// admin credentials.
	RulesetsAvailable bool
	// RulesetsEnforced reports that at least one enforced ruleset applies to
	// the repository's protected refs.
	RulesetsEnforced bool
	// RulesetCovers proves, per ref, that an enforced ruleset covers it. Nil
	// means no proof and is denied.
	RulesetCovers func(ref string) bool
	// BrokerFallbackReady reports that the broker push rewrite is installed
	// and reachable, so a failed direct push can fall back without losing
	// ref_allow enforcement.
	BrokerFallbackReady bool
}

// DirectPushDecision is the gate result. Reasons are stable, secret-free
// strings suitable for audit records.
type DirectPushDecision struct {
	Allowed bool
	Reasons []string
}

// EvaluateDirectPush returns Allowed only when every direct-push precondition
// is positively proven. It is the fail-first half of the gate: the zero value
// of DirectPushEvidence must deny.
func EvaluateDirectPush(ev DirectPushEvidence) DirectPushDecision {
	d := DirectPushDecision{}
	deny := func(reason string) { d.Reasons = append(d.Reasons, reason) }

	if len(ev.RefAllow) == 0 {
		deny("capability has no ref_allow push scope")
	}
	if ev.MergeRef != "" {
		deny("merge_ref authority must stay on the broker relay")
	}
	if !ev.RulesetsAvailable {
		deny("private-repo rulesets availability is unverified")
	}
	if !ev.RulesetsEnforced {
		deny("repository ruleset enforcement is unverified")
	}
	if ev.RulesetsAvailable && ev.RulesetsEnforced {
		if ev.RulesetCovers == nil {
			deny("ruleset ref coverage is unproven")
		} else {
			for _, ref := range ev.RefAllow {
				if !ev.RulesetCovers(ref) {
					deny("ruleset does not cover ref_allow ref " + ref)
				}
			}
		}
	}
	if !ev.BrokerFallbackReady {
		deny("broker push fallback is not ready")
	}
	d.Allowed = len(d.Reasons) == 0
	return d
}
