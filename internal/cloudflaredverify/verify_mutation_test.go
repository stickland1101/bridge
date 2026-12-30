package cloudflaredverify

import (
	"reflect"
	"testing"
)

// Boundary/exact-failure cases added after blue run 52502618350:
// mutation efficacy 83.33% < 90% threshold, test_delta empty.
// then_hash a7a066d2d3f087f1ab96928895e17f6a948d14b804ce55c5b4014f9838271e97 unchanged.
func TestJudgeBoundariesExact(t *testing.T) {
	cases := []struct {
		name string
		mut  func([]Check, *Budget) []Check
		want []string
	}{
		{"cap_exact_10g_pass", func(c []Check, b *Budget) []Check {
			b.DailyCapBytes = ip(MaxDailyCapBytes)
			return c
		}, nil},
		{"cap_over_10g_exact", func(c []Check, b *Budget) []Check {
			b.DailyCapBytes = ip(MaxDailyCapBytes + 1)
			return c
		}, []string{"traffic_cap_over_10g"}},
		{"traffic_exact_90pct_pass", func(c []Check, b *Budget) []Check { return c }, nil},
		{"traffic_over_90pct_exact", func(c []Check, b *Budget) []Check {
			b.EstimateBytes = ip(801)
			return c
		}, []string{"traffic_budget_90pct"}},
		{"disk_exact_70pct_pass", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(3500)
			return c
		}, nil},
		{"disk_over_70pct_by_1_exact", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(3499)
			return c
		}, []string{"disk_over_70pct"}},
		{"disk_free_eq_need_no_disk_budget", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(500)
			return c
		}, []string{"disk_over_70pct"}},
		{"disk_free_below_need_exact", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(499)
			return c
		}, []string{"disk_budget", "disk_over_70pct"}},
		{"cap_zero_invalid_only", func(c []Check, b *Budget) []Check {
			b.DailyCapBytes = ip(0)
			return c
		}, []string{"budget_invalid"}},
		{"cap_negative_invalid_only", func(c []Check, b *Budget) []Check {
			b.DailyCapBytes = ip(-1000)
			return c
		}, []string{"budget_invalid"}},
		{"cap_one_traffic_only", func(c []Check, b *Budget) []Check {
			b.DailyCapBytes = ip(1)
			return c
		}, []string{"traffic_budget_90pct"}},
		{"estimate_zero_invalid_only", func(c []Check, b *Budget) []Check {
			b.EstimateBytes = ip(0)
			return c
		}, []string{"budget_invalid"}},
		{"estimate_negative_invalid_only", func(c []Check, b *Budget) []Check {
			b.EstimateBytes = ip(-1)
			return c
		}, []string{"budget_invalid"}},
		{"estimate_one_pass", func(c []Check, b *Budget) []Check {
			b.EstimateBytes = ip(1)
			return c
		}, nil},
		{"used_zero_pass", func(c []Check, b *Budget) []Check {
			b.UsedTodayBytes = ip(0)
			return c
		}, nil},
		{"used_negative_invalid_only", func(c []Check, b *Budget) []Check {
			b.UsedTodayBytes = ip(-1)
			return c
		}, []string{"budget_invalid"}},
		{"disk_total_zero_invalid_only", func(c []Check, b *Budget) []Check {
			b.DiskTotalBytes = ip(0)
			b.DiskFreeBytes = ip(0)
			b.DiskNeedBytes = ip(0)
			return c
		}, []string{"budget_invalid"}},
		{"disk_total_negative_invalid_only", func(c []Check, b *Budget) []Check {
			b.DiskTotalBytes = ip(-100)
			b.DiskFreeBytes = ip(0)
			b.DiskNeedBytes = ip(0)
			return c
		}, []string{"budget_invalid"}},
		{"disk_free_negative_exact", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(-1)
			return c
		}, []string{"budget_invalid", "disk_budget"}},
		{"disk_free_very_negative_no_over70", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(-9000)
			return c
		}, []string{"budget_invalid", "disk_budget"}},
		{"disk_free_over_total_invalid_only", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(10001)
			return c
		}, []string{"budget_invalid"}},
		{"disk_free_eq_total_pass", func(c []Check, b *Budget) []Check {
			b.DiskFreeBytes = ip(10000)
			b.DiskNeedBytes = ip(0)
			return c
		}, nil},
		{"disk_need_zero_pass", func(c []Check, b *Budget) []Check {
			b.DiskNeedBytes = ip(0)
			return c
		}, nil},
		{"disk_need_negative_invalid_only", func(c []Check, b *Budget) []Check {
			b.DiskNeedBytes = ip(-1)
			return c
		}, []string{"budget_invalid"}},
		{"empty_name_exact", func(c []Check, b *Budget) []Check {
			c[0].Name = ""
			return c
		}, []string{"check:"}},
		{"two_empty_names_no_duplicate", func(c []Check, b *Budget) []Check {
			c[0].Name = ""
			c[1].Name = ""
			return c
		}, []string{"check:", "check:"}},
		{"duplicate_exact", func(c []Check, b *Budget) []Check {
			c[1].Name = c[0].Name
			return c
		}, []string{"check_duplicate:a0"}},
		{"nil_ok_exact", func(c []Check, b *Budget) []Check {
			c[0].OK = nil
			return c
		}, []string{"check:a0"}},
		{"false_ok_exact", func(c []Check, b *Budget) []Check {
			c[0].OK = bp(false)
			return c
		}, []string{"check:a0"}},
		{"count36_exact", func(c []Check, b *Budget) []Check { return c[:36] },
			[]string{"check_count"}},
		{"count38_exact", func(c []Check, b *Budget) []Check {
			return append(c, Check{Name: "zz9", OK: bp(true)})
		}, []string{"check_count"}},
		{"writer_false_exact", func(c []Check, b *Budget) []Check {
			b.SingleWriter = false
			return c
		}, []string{"single_writer"}},
		{"writer_id_empty_exact", func(c []Check, b *Budget) []Check {
			b.WriterID = ""
			return c
		}, []string{"single_writer"}},
		{"writer_both_bad_single_entry", func(c []Check, b *Budget) []Check {
			b.SingleWriter = false
			b.WriterID = ""
			return c
		}, []string{"single_writer"}},
	}
	for _, tc := range cases {
		b := goodBudget()
		r := Judge(tc.mut(goodChecks(), &b), b)
		if tc.want == nil {
			if !r.OK || len(r.Failures) != 0 {
				t.Fatalf("%s should pass exactly, got ok=%v failures=%v", tc.name, r.OK, r.Failures)
			}
			continue
		}
		if r.OK || !reflect.DeepEqual(r.Failures, tc.want) {
			t.Fatalf("%s failures=%v want exactly %v", tc.name, r.Failures, tc.want)
		}
	}
}

func TestJudgeEachBudgetFieldMissing(t *testing.T) {
	fields := []struct {
		name string
		nilf func(*Budget)
	}{
		{"DailyCapBytes", func(b *Budget) { b.DailyCapBytes = nil }},
		{"UsedTodayBytes", func(b *Budget) { b.UsedTodayBytes = nil }},
		{"EstimateBytes", func(b *Budget) { b.EstimateBytes = nil }},
		{"DiskFreeBytes", func(b *Budget) { b.DiskFreeBytes = nil }},
		{"DiskTotalBytes", func(b *Budget) { b.DiskTotalBytes = nil }},
		{"DiskNeedBytes", func(b *Budget) { b.DiskNeedBytes = nil }},
	}
	for _, f := range fields {
		b := goodBudget()
		f.nilf(&b)
		r := Judge(goodChecks(), b)
		if r.OK || !reflect.DeepEqual(r.Failures, []string{"budget_missing"}) {
			t.Fatalf("%s missing failures=%v want exactly [budget_missing]", f.name, r.Failures)
		}
	}
}
