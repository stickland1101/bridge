package dash

import (
	"encoding/json"
	"strings"
	"testing"
)

// plan-probe-fields attempt6: probe JSON direct-read contract.
// S1 happy: unknown report every null carries sibling reason/detail.
// S2 boundary: base report (no pools observed) pools/sources/residuals are [] not null.
// S3 error: freshness aggregate max_age_s=null carries reason, never bare null.
// S4 wiring: production constructors unknownPoolsReport/dbReadShadowBaseReport.
// S5 regression: residual detail key present even when empty (no omitempty drop).
func probeNullWalk(t *testing.T, path string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if child == nil {
				reason := ""
				for _, rk := range []string{"detail", "reason", "evidence_reason", "error"} {
					if s, ok := x[rk].(string); ok && strings.TrimSpace(s) != "" {
						reason = s
					}
				}
				if reason == "" {
					t.Errorf("%s.%s is null without sibling detail/reason/evidence_reason/error: %v", path, k, x)
				}
			}
			probeNullWalk(t, path+"."+k, child)
		}
	case []any:
		for i, child := range x {
			probeNullWalk(t, path, child)
			_ = i
		}
	}
}

func TestProbeNullDirectRead(t *testing.T) {
	for name, rep := range map[string]DBReadShadowReport{
		"unknown": unknownPoolsReport("", nil, 1000, "db path empty"),
		"base":    dbReadShadowBaseReport("/x/db.sqlite", 4242),
	} {
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		probeNullWalk(t, name, m)
		for _, k := range []string{"pools", "residuals", "exit_criteria"} {
			if m[k] == nil {
				t.Errorf("%s.%s must be [] not null", name, k)
			}
		}
		fresh, _ := m["freshness"].(map[string]any)
		if fresh == nil {
			t.Fatalf("%s freshness missing", name)
		}
		if _, ok := fresh["reason"]; !ok {
			t.Errorf("%s freshness.reason key missing (max_age_s null must be judged)", name)
		}
		if fresh["max_age_s"] == nil {
			if r, _ := fresh["reason"].(string); strings.TrimSpace(r) == "" {
				t.Errorf("%s freshness max_age_s null without reason: %v", name, fresh)
			}
		}
		if fresh["sources"] == nil {
			t.Errorf("%s freshness.sources must be [] not null", name)
		}
		if res, _ := m["residuals"].([]any); res != nil {
			for _, e := range res {
				em, _ := e.(map[string]any)
				if _, ok := em["detail"]; !ok {
					t.Errorf("%s residual detail key missing: %v", name, em)
				}
			}
		}
	}
	if got := dbReadShadowResiduals(&DBReadShadowReport{}); got == nil {
		t.Errorf("residuals of empty report must be [] not nil")
	}
	if f := shadowFreshness(nil); f.Sources == nil {
		t.Errorf("empty freshness sources must be [] not nil: %+v", f)
	}
}
