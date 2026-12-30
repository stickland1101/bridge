package execcap

import "testing"

func shadowManifest(id, os string) Manifest {
	return Manifest{NodeID: id, Kind: "executor", Capability: Capability{OS: os}}
}

var shadowReq = ManifestRequirement{Kind: "executor", Capability: Capability{OS: "linux"}}

func TestShadowReconcileScenarios(t *testing.T) {
	linuxA := shadowManifest("a", "linux")
	linuxB := shadowManifest("b", "linux")
	win := shadowManifest("w", "windows")
	cases := []struct {
		name        string
		legacy      string
		ms          []Manifest
		wantPick    string
		wantVerdict string
		wantState   string
	}{
		{"agree_first_accepted", "a", []Manifest{linuxA, linuxB}, "a", "agree", "accepted"},
		{"disagree_earlier_accepted", "b", []Manifest{linuxA, linuxB}, "a", "disagree", "accepted"},
		{"disagree_legacy_rejected_alt_exists", "w", []Manifest{win, linuxA}, "a", "disagree", "rejected"},
		{"disagree_legacy_rejected_no_alt", "w", []Manifest{win}, "", "disagree", "rejected"},
		{"unknown_legacy_absent", "ghost", []Manifest{linuxA}, "a", "unknown", "absent"},
		{"unknown_no_legacy_with_pick", "", []Manifest{linuxA}, "a", "unknown", "none"},
		{"unknown_no_legacy_no_pick", "", []Manifest{win}, "", "unknown", "none"},
		{"unknown_empty_candidates", "a", nil, "", "unknown", "absent"},
		{"duplicate_first_governs_accepted", "a", []Manifest{linuxA, shadowManifest("a", "windows")}, "a", "agree", "accepted"},
		{"duplicate_first_governs_rejected", "a", []Manifest{shadowManifest("a", "windows"), linuxA}, "a", "disagree", "rejected"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := ShadowReconcile(tc.legacy, tc.ms, shadowReq)
			if row.Mode != "shadow" || row.Applied {
				t.Fatalf("mode/applied = %q/%v, want shadow/false", row.Mode, row.Applied)
			}
			if row.LegacyPick != tc.legacy || row.ShadowPick != tc.wantPick {
				t.Fatalf("legacy/shadow = %q/%q, want %q/%q", row.LegacyPick, row.ShadowPick, tc.legacy, tc.wantPick)
			}
			if row.Verdict != tc.wantVerdict || row.LegacyState != tc.wantState {
				t.Fatalf("verdict/state = %q/%q, want %q/%q", row.Verdict, row.LegacyState, tc.wantVerdict, tc.wantState)
			}
			if len(row.Decisions) != len(tc.ms) {
				t.Fatalf("decisions = %d, want %d", len(row.Decisions), len(tc.ms))
			}
			for i, d := range row.Decisions {
				if d.NodeID != tc.ms[i].NodeID {
					t.Fatalf("decision[%d].NodeID = %q, want input order %q", i, d.NodeID, tc.ms[i].NodeID)
				}
			}
		})
	}
}

func TestShadowReconcileDecisionReasonsPreserved(t *testing.T) {
	row := ShadowReconcile("w", []Manifest{shadowManifest("w", "windows")}, shadowReq)
	if len(row.Decisions) != 1 || row.Decisions[0].Accepted {
		t.Fatalf("decisions = %+v, want one rejected", row.Decisions)
	}
	found := false
	for _, r := range row.Decisions[0].Reasons {
		if r == "os_mismatch" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reasons = %v, want os_mismatch preserved", row.Decisions[0].Reasons)
	}
	if row.Decisions == nil {
		t.Fatal("decisions must be non-nil for decision-row replay")
	}
	empty := ShadowReconcile("a", nil, shadowReq)
	if empty.Decisions == nil || len(empty.Decisions) != 0 {
		t.Fatalf("empty decisions = %+v, want non-nil empty", empty.Decisions)
	}
}
