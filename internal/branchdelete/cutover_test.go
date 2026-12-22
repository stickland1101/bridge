package branchdelete

import (
	"testing"
	"time"
)

func cutoverFixture(t *testing.T) ShadowCutoverInput {
	t.Helper()
	g := gateFixture(t)
	return ShadowCutoverInput{
		GateInput:                 g,
		MergedNotDeleted:          1,
		InventoryMergedNotDeleted: 1,
		ShadowExitAt:              g.Now.Add(time.Hour),
	}
}

func cutoverCondition(t *testing.T, d ShadowCutoverDecision, name string) ShadowCutoverCondition {
	t.Helper()
	for _, c := range d.Conditions {
		if c.Condition == name {
			return c
		}
	}
	t.Fatalf("condition %s missing from decision: %+v", name, d.Conditions)
	return ShadowCutoverCondition{}
}

func TestShadowCutoverAllConditionsPassButNeverExecutes(t *testing.T) {
	in := cutoverFixture(t)
	in.Enabled = true
	d := EvaluateShadowCutover(in)
	if !d.Ready {
		t.Fatalf("fully evidenced input not ready: %+v", d)
	}
	if !d.Shadow || d.Execute {
		t.Fatalf("cutover must stay shadow-only: %+v", d)
	}
	if !d.TrueSwitch {
		t.Fatalf("true switch should be recorded: %+v", d)
	}
	if d.SixGates != 6 || len(d.Gates) != 6 {
		t.Fatalf("gates=%d want 6", d.SixGates)
	}
	if d.MergedNotDeleted != 1 || d.ManifestMerged != 1 {
		t.Fatalf("merged counts wrong: %+v", d)
	}
	if len(d.Conditions) != 3 {
		t.Fatalf("conditions=%d want 3", len(d.Conditions))
	}
	for _, name := range []string{CutoverSixGateChecklist, CutoverMergedNotDeleted, CutoverShadowExit} {
		if c := cutoverCondition(t, d, name); !c.OK || c.Code != "ok" {
			t.Fatalf("condition %s not green: %+v", name, c)
		}
	}
}

func TestShadowCutoverSixGateChecklistFailsClosed(t *testing.T) {
	in := cutoverFixture(t)
	in.Manifest.ManifestID = ""
	d := EvaluateShadowCutover(in)
	if d.Ready {
		t.Fatalf("failed gate must block cutover: %+v", d)
	}
	c := cutoverCondition(t, d, CutoverSixGateChecklist)
	if c.OK || c.Code != "gate-failed" {
		t.Fatalf("six-gate condition=%+v want gate-failed", c)
	}

	ok := GateResult{Gate: GateAncestry, OK: true, Code: "ok"}
	cases := map[string][]GateResult{
		"short": {ok},
		"duplicate": {
			ok, ok, ok, ok, ok, ok,
		},
		"unknown": {
			ok, ok, ok, ok, ok, ok,
			{Gate: "not-a-gate", OK: true, Code: "ok"},
		},
	}
	for name, gates := range cases {
		c := cutoverSixGateChecklist(gates)
		if c.OK || c.Code != "checklist-incomplete" {
			t.Fatalf("%s checklist=%+v want checklist-incomplete", name, c)
		}
	}
}

func TestShadowCutoverMergedCountFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		edit func(*ShadowCutoverInput)
		code string
	}{
		{"missing", func(in *ShadowCutoverInput) { in.MergedNotDeleted = 0 }, "merged-count-missing"},
		{"drift", func(in *ShadowCutoverInput) { in.MergedNotDeleted = 2 }, "merged-count-drift"},
		{"inventory-drift", func(in *ShadowCutoverInput) { in.InventoryMergedNotDeleted = 2 }, "inventory-count-drift"},
		{"manifest-zero", func(in *ShadowCutoverInput) { in.Manifest.Candidates = nil }, "manifest-merged-zero"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := cutoverFixture(t)
			tc.edit(&in)
			d := EvaluateShadowCutover(in)
			if d.Ready {
				t.Fatalf("cutover ready despite merged-count failure: %+v", d)
			}
			c := cutoverCondition(t, d, CutoverMergedNotDeleted)
			if c.OK || c.Code != tc.code {
				t.Fatalf("condition=%+v want code %s", c, tc.code)
			}
		})
	}
}

func TestShadowCutoverShadowExitFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		edit func(*ShadowCutoverInput)
		code string
	}{
		{"missing", func(in *ShadowCutoverInput) {
			in.ShadowExitAt = time.Time{}
			in.Manifest.ExpiresAt = time.Time{}
		}, "shadow-exit-missing"},
		{"expired", func(in *ShadowCutoverInput) { in.ShadowExitAt = in.Now.Add(-time.Minute) }, "shadow-expired"},
		{"too-far", func(in *ShadowCutoverInput) { in.ShadowExitAt = in.Now.Add(25 * time.Hour) }, "shadow-exit-too-far"},
		{"caller-cannot-widen", func(in *ShadowCutoverInput) {
			in.MaxShadowExitHours = 48
			in.ShadowExitAt = in.Now.Add(25 * time.Hour)
		}, "shadow-exit-too-far"},
		{"stricter-window", func(in *ShadowCutoverInput) {
			in.MaxShadowExitHours = 1
			in.ShadowExitAt = in.Now.Add(2 * time.Hour)
		}, "shadow-exit-too-far"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := cutoverFixture(t)
			tc.edit(&in)
			d := EvaluateShadowCutover(in)
			if d.Ready {
				t.Fatalf("cutover ready despite shadow-exit failure: %+v", d)
			}
			c := cutoverCondition(t, d, CutoverShadowExit)
			if c.OK || c.Code != tc.code {
				t.Fatalf("condition=%+v want code %s", c, tc.code)
			}
		})
	}
}

func TestShadowCutoverShadowExitBoundaryAndManifestDefault(t *testing.T) {
	in := cutoverFixture(t)
	in.ShadowExitAt = in.Now.Add(24 * time.Hour)
	d := EvaluateShadowCutover(in)
	if c := cutoverCondition(t, d, CutoverShadowExit); !c.OK {
		t.Fatalf("exactly 24h must pass the <=24h condition: %+v", c)
	}

	in = cutoverFixture(t)
	in.ShadowExitAt = time.Time{}
	in.Manifest.ExpiresAt = in.Now.Add(2 * time.Hour)
	d = EvaluateShadowCutover(in)
	c := cutoverCondition(t, d, CutoverShadowExit)
	if !c.OK || d.MaxShadowExitHours != 24 {
		t.Fatalf("manifest expiry should be the default exit: %+v decision=%+v", c, d)
	}
}
