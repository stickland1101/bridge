package cloudflaredverify

import "testing"

// then_hash a7a066d2d3f087f1ab96928895e17f6a948d14b804ce55c5b4014f9838271e97
func rgbBudget() Budget {
	return Budget{DailyCapBytes: ip(10000000000), UsedTodayBytes: ip(100), EstimateBytes: ip(800),
		DiskFreeBytes: ip(5000), DiskTotalBytes: ip(10000), DiskNeedBytes: ip(500),
		SingleWriter: true, WriterID: "w1"}
}
func TestJudgeRGBGates(t *testing.T) {
	if r := Judge(goodChecks(), rgbBudget()); !r.OK {
		t.Fatalf("good should pass: %v", r.Failures)
	}
	cases := []struct {
		name string
		mut  func([]Check, *Budget) []Check
	}{
		{"duplicate_name", func(c []Check, b *Budget) []Check { c[1].Name = c[0].Name; return c }},
		{"cap_over_10g", func(c []Check, b *Budget) []Check { b.DailyCapBytes = ip(10000000001); return c }},
		{"disk_over_70pct", func(c []Check, b *Budget) []Check { b.DiskFreeBytes = ip(3400); return c }},
		{"disk_total_missing", func(c []Check, b *Budget) []Check { b.DiskTotalBytes = nil; return c }},
	}
	for _, tc := range cases {
		b := rgbBudget()
		if r := Judge(tc.mut(goodChecks(), &b), b); r.OK {
			t.Fatalf("%s should fail", tc.name)
		}
	}
}
