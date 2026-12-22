package credtools

import (
	"strings"
	"testing"
)

func hasReason(d DirectPushDecision, want string) bool {
	for _, r := range d.Reasons {
		if strings.Contains(r, want) {
			return true
		}
	}
	return false
}

// TestEvaluateDirectPushGateFailsClosed is the fail-first fixture: before any
// evidence is supplied the gate must deny, not allow.
func TestEvaluateDirectPushGateFailsClosed(t *testing.T) {
	d := EvaluateDirectPush(DirectPushEvidence{})
	if d.Allowed {
		t.Fatalf("zero evidence allowed: %+v", d)
	}
	for _, want := range []string{
		"no ref_allow",
		"rulesets availability",
		"ruleset enforcement",
		"broker push fallback",
	} {
		if !hasReason(d, want) {
			t.Fatalf("missing reason %q in %v", want, d.Reasons)
		}
	}
}

func TestEvaluateDirectPushGateRequiresEveryProof(t *testing.T) {
	covered := func(string) bool { return true }
	base := DirectPushEvidence{
		RefAllow:            []string{"refs/heads/fix/*"},
		RulesetsAvailable:   true,
		RulesetsEnforced:    true,
		RulesetCovers:       covered,
		BrokerFallbackReady: true,
	}

	if d := EvaluateDirectPush(base); !d.Allowed {
		t.Fatalf("fully proven lane push denied: %v", d.Reasons)
	}

	cases := []struct {
		name   string
		mutate func(*DirectPushEvidence)
		want   string
	}{
		{"no rulesets", func(e *DirectPushEvidence) { e.RulesetsAvailable = false }, "rulesets availability"},
		{"not enforced", func(e *DirectPushEvidence) { e.RulesetsEnforced = false }, "ruleset enforcement"},
		{"no coverage proof", func(e *DirectPushEvidence) { e.RulesetCovers = nil }, "coverage is unproven"},
		{"ref uncovered", func(e *DirectPushEvidence) {
			e.RulesetCovers = func(ref string) bool { return ref != "refs/heads/fix/secret" }
			e.RefAllow = []string{"refs/heads/fix/*", "refs/heads/fix/secret"}
		}, "does not cover"},
		{"no broker fallback", func(e *DirectPushEvidence) { e.BrokerFallbackReady = false }, "fallback"},
		{"empty scope", func(e *DirectPushEvidence) { e.RefAllow = nil }, "no ref_allow"},
		{"merge ref", func(e *DirectPushEvidence) { e.MergeRef = "refs/heads/beta" }, "merge_ref"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := base
			tc.mutate(&e)
			d := EvaluateDirectPush(e)
			if d.Allowed {
				t.Fatalf("%s allowed: %+v", tc.name, d)
			}
			if !hasReason(d, tc.want) {
				t.Fatalf("%s: missing reason %q in %v", tc.name, tc.want, d.Reasons)
			}
		})
	}
}

// TestEvaluateDirectPushGateNeverDelegatesMergeRef pins the merge_ref rule:
// even a fully covering ruleset cannot make a merge grant direct-pushable.
func TestEvaluateDirectPushGateNeverDelegatesMergeRef(t *testing.T) {
	d := EvaluateDirectPush(DirectPushEvidence{
		RefAllow:            []string{"refs/heads/beta"},
		MergeRef:            "refs/heads/beta",
		RulesetsAvailable:   true,
		RulesetsEnforced:    true,
		RulesetCovers:       func(string) bool { return true },
		BrokerFallbackReady: true,
	})
	if d.Allowed {
		t.Fatalf("merge_ref allowed on direct push: %+v", d)
	}
}
