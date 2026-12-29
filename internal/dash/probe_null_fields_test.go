package dash

import (
	"encoding/json"
	"strings"
	"testing"
)

// plan-probe-fields: null 字段判读显式 reason 而非缺失。
func TestProbeNullFieldsExplicitReason(t *testing.T) {
	rep := unknownPoolsReport("", nil, 1000, "db path empty")
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"applied", "evidence_reason", "compare_mode", "error", "residuals", "db_path"} {
		if _, ok := m[k]; !ok {
			t.Errorf("report field %q missing (null must be explicit)", k)
		}
	}
	if m["evidence_reason"] == "" || m["evidence_reason"] == nil {
		t.Errorf("applied=false must carry evidence_reason, got %v", m["evidence_reason"])
	}
	pools, _ := m["pools"].([]any)
	if len(pools) == 0 {
		t.Fatal("no pools")
	}
	p0, _ := pools[0].(map[string]any)
	metrics, _ := p0["metrics"].(map[string]any)
	for name, v := range metrics {
		mm, _ := v.(map[string]any)
		if mm["legacy"] == nil || mm["db"] == nil {
			if d, _ := mm["detail"].(string); strings.TrimSpace(d) == "" {
				t.Errorf("metric %s null without detail reason: %v", name, mm)
			}
		}
		if _, ok := mm["delta"]; !ok {
			t.Errorf("metric %s delta missing", name)
		}
		if _, ok := mm["detail"]; !ok {
			t.Errorf("metric %s detail missing", name)
		}
	}
	fresh, _ := m["freshness"].(map[string]any)
	if _, ok := fresh["max_age_s"]; !ok {
		t.Errorf("freshness max_age_s missing")
	}
	srcs, _ := fresh["sources"].([]any)
	for _, s := range srcs {
		sm, _ := s.(map[string]any)
		for _, k := range []string{"observed_at_ms", "age_s", "row_count", "revision", "reason"} {
			if _, ok := sm[k]; !ok {
				t.Errorf("freshness source %v field %q missing", sm["source"], k)
			}
		}
		if sm["observed_at_ms"] == nil {
			if r, _ := sm["reason"].(string); strings.TrimSpace(r) == "" {
				t.Errorf("freshness source %v null without reason", sm["source"])
			}
		}
	}
	// unknownShadowMetric 空 detail 也不得无 reason
	u := unknownShadowMetric(nil, nil, "")
	if strings.TrimSpace(u.Detail) == "" {
		t.Errorf("unknownShadowMetric empty detail")
	}
}
