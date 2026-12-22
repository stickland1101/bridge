package branchdelete

import (
	"encoding/json"
	"strings"
	"testing"
)

func mergedGateResult(t *testing.T, d MergedGateDecision, name string) GateResult {
	t.Helper()
	for _, g := range d.Gates {
		if g.Gate == name {
			return g
		}
	}
	t.Fatalf("gate %s missing from merged decision: %+v", name, d.Gates)
	return GateResult{}
}

func TestMergedGateShadowIgnoresTrueSwitchAndNeverExecutes(t *testing.T) {
	in := gateFixture(t)
	in.Enabled = false
	d := EvaluateMergedGate(in)
	if !d.Shadow || d.Execute || d.TrueSwitch {
		t.Fatalf("shadow decision must record switch off and never execute: %+v", d)
	}
	if !d.Eligible || !d.MergedOnly || d.WouldDelete != 1 {
		t.Fatalf("merged fixture should be shadow-eligible: %+v", d)
	}
	if len(d.Gates) != 6 {
		t.Fatalf("gates=%d want the fixed six", len(d.Gates))
	}
	for _, name := range []string{GateAncestry, GateProtected} {
		if g := mergedGateResult(t, d, name); !g.OK {
			t.Fatalf("ancestry/protected gate %s failed: %+v", name, g)
		}
	}
}

func TestMergedGateBlocksEachCriticalGate(t *testing.T) {
	t.Run("ancestry", func(t *testing.T) {
		in := gateFixture(t)
		delete(in.Ancestry, "fix/merged")
		d := EvaluateMergedGate(in)
		if d.Eligible || d.WouldDelete != 0 {
			t.Fatalf("missing ancestry proof must block: %+v", d)
		}
		if g := mergedGateResult(t, d, GateAncestry); g.OK {
			t.Fatalf("ancestry gate passed without proof: %+v", g)
		}
	})
	t.Run("protected list", func(t *testing.T) {
		in := gateFixture(t)
		in.Protected = []string{"fix/*"}
		d := EvaluateMergedGate(in)
		if d.Eligible || d.WouldDelete != 0 {
			t.Fatalf("protected candidate must block: %+v", d)
		}
		if g := mergedGateResult(t, d, GateProtected); g.OK {
			t.Fatalf("protected gate passed for protected branch: %+v", g)
		}
	})
	t.Run("denied 403", func(t *testing.T) {
		in := gateFixture(t)
		in.Denied = []DeniedRef{{Branch: "fix/merged", Status: 403, Reason: "delete-denied"}}
		d := EvaluateMergedGate(in)
		if d.Eligible || d.WouldDelete != 0 {
			t.Fatalf("denied branch must block: %+v", d)
		}
		if g := mergedGateResult(t, d, GateDenied403); g.OK {
			t.Fatalf("denied gate passed for a 403 branch: %+v", g)
		}
	})
}

func TestMergedGateRejectsNonMergedDeletable(t *testing.T) {
	in := gateFixture(t)
	for i := range in.Manifest.Candidates {
		c := &in.Manifest.Candidates[i]
		if c.Branch == "fix/unmerged" {
			c.Deletable = true
		}
	}
	d := EvaluateMergedGate(in)
	if d.Eligible || d.MergedOnly || d.WouldDelete != 0 {
		t.Fatalf("unmerged deletable candidate must block merged-only: %+v", d)
	}
	if !strings.Contains(d.Reason, "tier") {
		t.Fatalf("reason does not name the tier mismatch: %q", d.Reason)
	}
}

func TestMergedGateNoMergedCandidate(t *testing.T) {
	in := gateFixture(t)
	for i := range in.Manifest.Candidates {
		c := &in.Manifest.Candidates[i]
		if c.Branch == "fix/merged" {
			c.Tier = TierUnmerged
			c.TierLabel = TierLabels[TierUnmerged]
			c.Deletable = false
		}
	}
	d := EvaluateMergedGate(in)
	if d.Eligible || d.MergedOnly || d.MergedCandidates != 0 || d.WouldDelete != 0 {
		t.Fatalf("no merged candidate must not be eligible: %+v", d)
	}
	if !strings.Contains(d.Reason, "no tier-B") {
		t.Fatalf("reason does not name the missing merged candidate: %q", d.Reason)
	}
}

func TestMergedGateJSONCarriesShadowVerdict(t *testing.T) {
	raw, err := json.Marshal(EvaluateMergedGate(gateFixture(t)))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"shadow", "execute", "eligible", "would_delete", "merged_only", "gates"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("machine-readable decision lacks %q: %s", key, raw)
		}
	}
	if got["shadow"] != true || got["execute"] != false {
		t.Fatalf("shadow/execute verdict wrong: %s", raw)
	}
}
