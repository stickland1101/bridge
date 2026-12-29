package metrics5

// plan-metrics5 红测 (then_hash ef0d8791408a4f484395f5612770fcdf23baf7d84edd85add664b256f048dd0a)
// change_kind=infra 必需 integration/acceptance/regression (unit 选跑)
// S1 Then: 五数机器生成 metrics_generated_by=machine 且五字段齐全(颜色迁移/真行Δ/新句柄率/假阻塞率/磁盘)
// S2 Then: 真行Δ 与新句柄率有分母 true_row_delta 为 int 且 handle_rate_denominator>0(L2)
// S3 Then: 磁盘 df_pct<=70 且 keeper 汇报引用机器输出 report_ref 非空(L3)

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)

func f64(v float64) *float64 { return &v }

func goodInput() Input {
	return Input{
		Rows: []Row{
			{ID: "a", State: "done", Handle: "run1"},
			{ID: "b", State: "done", Handle: "run2"},
			{ID: "c", State: "blocked", NextStep: ""},
			{ID: "d", State: "blocked", NextStep: "wait-ssh"},
			{ID: "e", State: "ready"},
		},
		PrevDone:    1,
		PrevColors:  map[string]int{"done": 1, "blocked": 1, "ready": 3},
		DfPct:       f64(36),
		ReportRef:   "keeper-report-20261229",
		SourceHost:  "8.221.108.244",
		CollectedAt: testNow.Add(-time.Hour),
	}
}

func TestMetrics5S1FiveFieldsMachine(t *testing.T) {
	rep, err := Compute(goodInput())
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if rep.MetricsGeneratedBy != "machine" {
		t.Fatalf("metrics_generated_by=%q want machine", rep.MetricsGeneratedBy)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, k := range []string{"color_migration", "true_row_delta", "new_handle_rate", "false_blocked_rate", "df_pct"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing five-field %s in %s", k, raw)
		}
	}
	if rep.ColorMigration.Current["done"] != 2 || rep.ColorMigration.Current["blocked"] != 2 || rep.ColorMigration.Current["ready"] != 1 {
		t.Fatalf("color current=%v", rep.ColorMigration.Current)
	}
	if rep.ColorMigration.Delta["done"] != 1 || rep.ColorMigration.Delta["blocked"] != 1 || rep.ColorMigration.Delta["ready"] != -2 {
		t.Fatalf("color delta=%v", rep.ColorMigration.Delta)
	}
	// 假阻塞率: blocked 无下一步 / blocked 总数 = 1/2
	if rep.FalseBlockedRate != 0.5 {
		t.Fatalf("false_blocked_rate=%v want 0.5", rep.FalseBlockedRate)
	}
	if err := rep.Validate(testNow); err != nil {
		t.Fatalf("Validate good: %v", err)
	}
}

func TestMetrics5S2Denominators(t *testing.T) {
	rep, err := Compute(goodInput())
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if rep.TrueRowDelta != 1 { // done2 - prev1
		t.Fatalf("true_row_delta=%d want 1", rep.TrueRowDelta)
	}
	if rep.HandleRateDenominator != 5 {
		t.Fatalf("handle_rate_denominator=%d want 5", rep.HandleRateDenominator)
	}
	if rep.NewHandleRate != 0.4 { // 2 有句柄 / 5
		t.Fatalf("new_handle_rate=%v want 0.4", rep.NewHandleRate)
	}
	// 边界: denominator=1 过, delta=0 过, delta 负为 int 过
	in := goodInput()
	in.Rows = []Row{{ID: "x", State: "done", Handle: "h"}}
	in.PrevDone = 1
	rep, err = Compute(in)
	if err != nil || rep.HandleRateDenominator != 1 || rep.TrueRowDelta != 0 {
		t.Fatalf("denom1/delta0: rep=%+v err=%v", rep, err)
	}
	if err := rep.Validate(testNow); err != nil {
		t.Fatalf("Validate denom1: %v", err)
	}
	in.PrevDone = 3
	rep, err = Compute(in)
	if err != nil || rep.TrueRowDelta != -2 {
		t.Fatalf("delta negative: rep=%+v err=%v", rep, err)
	}
	// 空行集分母 0: 显式报错, 不填假数
	in.Rows = nil
	if _, err := Compute(in); err == nil {
		t.Fatal("empty rows must error (denominator 0)")
	}
}

func TestMetrics5S3DiskAndReportRef(t *testing.T) {
	for _, tc := range []struct {
		name string
		df   float64
		ok   bool
	}{
		{"df70", 70, true},
		{"df70.01", 70.01, false},
		{"df36", 36, true},
	} {
		in := goodInput()
		in.DfPct = f64(tc.df)
		rep, err := Compute(in)
		if err != nil {
			t.Fatalf("%s Compute: %v", tc.name, err)
		}
		if got := rep.Validate(testNow) == nil; got != tc.ok {
			t.Fatalf("%s Validate ok=%v want %v", tc.name, got, tc.ok)
		}
	}
	// df 缺失: Compute 显式报错, 不透传假数
	in := goodInput()
	in.DfPct = nil
	if _, err := Compute(in); err == nil {
		t.Fatal("nil df_pct must error")
	}
	// report_ref 空 -> Validate 红
	in = goodInput()
	in.ReportRef = "  "
	rep, err := Compute(in)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if err := rep.Validate(testNow); err == nil {
		t.Fatal("empty report_ref must fail Validate")
	}
}

func TestMetrics5AcceptanceInvalidEvidence(t *testing.T) {
	base, err := Compute(goodInput())
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Report)
	}{
		{"human", func(r *Report) { r.MetricsGeneratedBy = "human" }},
		{"bad-host", func(r *Report) { r.SourceHost = "127.0.0.1" }},
		{"stale-49h", func(r *Report) { r.CollectedAt = testNow.Add(-49 * time.Hour) }},
		{"denominator-0", func(r *Report) { r.HandleRateDenominator = 0 }},
		{"df-null", func(r *Report) { r.DfPct = nil }},
		{"rate-out-of-range", func(r *Report) { r.NewHandleRate = 1.5 }},
	}
	for _, tc := range cases {
		rep := base
		tc.mutate(&rep)
		if err := rep.Validate(testNow); err == nil {
			t.Fatalf("%s must fail Validate", tc.name)
		}
	}
	// 恰 48h 内过
	rep := base
	rep.CollectedAt = testNow.Add(-48 * time.Hour)
	if err := rep.Validate(testNow); err != nil {
		t.Fatalf("48h boundary must pass: %v", err)
	}
}

func TestMetrics5IntegrationJSONRoundTrip(t *testing.T) {
	rep, err := Compute(goodInput())
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	raw, err := rep.JSON()
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	if !strings.Contains(string(raw), `"metrics_generated_by":"machine"`) {
		t.Fatalf("json missing machine marker: %s", raw)
	}
	var back Report
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("round trip unmarshal: %v", err)
	}
	if err := back.Validate(testNow); err != nil {
		t.Fatalf("round trip Validate: %v", err)
	}
	if back.TrueRowDelta != rep.TrueRowDelta || back.HandleRateDenominator != rep.HandleRateDenominator {
		t.Fatalf("round trip mismatch %+v vs %+v", back, rep)
	}
}

func TestMetrics5ValidateBoundaries(t *testing.T) {
	base, err := Compute(goodInput())
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	valid := []struct {
		name   string
		mutate func(*Report)
	}{
		{"df-0", func(r *Report) { r.DfPct = f64(0) }},
		{"df-max", func(r *Report) { r.DfPct = f64(MaxDfPct) }},
		{"rate-0", func(r *Report) { r.NewHandleRate = 0; r.FalseBlockedRate = 0 }},
		{"rate-1", func(r *Report) { r.NewHandleRate = 1; r.FalseBlockedRate = 1 }},
		{"age-minus-1h", func(r *Report) { r.CollectedAt = testNow.Add(time.Hour) }},
		{"age-max", func(r *Report) { r.CollectedAt = testNow.Add(-MaxEvidenceAge) }},
		{"denominator-1", func(r *Report) { r.HandleRateDenominator = 1 }},
	}
	for _, tc := range valid {
		rep := base
		tc.mutate(&rep)
		if err := rep.Validate(testNow); err != nil {
			t.Fatalf("%s boundary must pass: %v", tc.name, err)
		}
	}
	invalid := []struct {
		name   string
		mutate func(*Report)
	}{
		{"df-neg", func(r *Report) { r.DfPct = f64(-0.1) }},
		{"df-over", func(r *Report) { r.DfPct = f64(MaxDfPct + 0.1) }},
		{"rate-neg", func(r *Report) { r.NewHandleRate = -0.1 }},
		{"false-rate-over", func(r *Report) { r.FalseBlockedRate = 1.1 }},
		{"age-future-over-1h", func(r *Report) { r.CollectedAt = testNow.Add(time.Hour + time.Second) }},
		{"age-over-max", func(r *Report) { r.CollectedAt = testNow.Add(-MaxEvidenceAge - time.Second) }},
		{"denominator-neg", func(r *Report) { r.HandleRateDenominator = -1 }},
		{"report-ref-blank", func(r *Report) { r.ReportRef = "  " }},
	}
	for _, tc := range invalid {
		rep := base
		tc.mutate(&rep)
		if err := rep.Validate(testNow); err == nil {
			t.Fatalf("%s must fail Validate", tc.name)
		}
	}
}
