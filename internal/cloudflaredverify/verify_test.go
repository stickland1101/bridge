package cloudflaredverify

import "testing"

func bp(b bool) *bool { return &b }
func ip(i int64) *int64 { return &i }
func goodChecks() []Check {
	c := make([]Check, RequiredChecks)
	for i := range c {
		c[i] = Check{Name: string(rune('a'+i%26)) + string(rune('0'+i/26)), OK: bp(true)}
	}
	return c
}
func goodBudget() Budget {
	return Budget{DailyCapBytes: ip(1000), UsedTodayBytes: ip(100), EstimateBytes: ip(800), DiskFreeBytes: ip(5000), DiskTotalBytes: ip(10000), DiskNeedBytes: ip(500), SingleWriter: true, WriterID: "w1"}
}
func TestJudge(t *testing.T) {
	if r := Judge(goodChecks(), goodBudget()); !r.OK {
		t.Fatalf("good at exactly 90%% should pass: %v", r.Failures)
	}
	cases := []struct {
		name string
		mut  func([]Check, *Budget) []Check
	}{
		{"count36", func(c []Check, b *Budget) []Check { return c[:36] }},
		{"nilcheck", func(c []Check, b *Budget) []Check { c[0].OK = nil; return c }},
		{"falsecheck", func(c []Check, b *Budget) []Check { c[0].OK = bp(false); return c }},
		{"missingbudget", func(c []Check, b *Budget) []Check { b.EstimateBytes = nil; return c }},
		{"over90", func(c []Check, b *Budget) []Check { b.EstimateBytes = ip(801); return c }},
		{"disk", func(c []Check, b *Budget) []Check { b.DiskFreeBytes = ip(499); return c }},
		{"writer", func(c []Check, b *Budget) []Check { b.SingleWriter = false; return c }},
		{"writerid", func(c []Check, b *Budget) []Check { b.WriterID = ""; return c }},
		{"zeroestimate", func(c []Check, b *Budget) []Check { b.EstimateBytes = ip(0); return c }},
	}
	for _, tc := range cases {
		b := goodBudget()
		if r := Judge(tc.mut(goodChecks(), &b), b); r.OK {
			t.Fatalf("%s should fail", tc.name)
		}
	}
}
