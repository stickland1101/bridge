package cloudflaredverify

type Check struct {
	Name string
	OK   *bool
}

type Budget struct {
	DailyCapBytes  *int64
	UsedTodayBytes *int64
	EstimateBytes  *int64
	DiskFreeBytes  *int64
	DiskTotalBytes *int64
	DiskNeedBytes  *int64
	SingleWriter   bool
	WriterID       string
}

type Result struct {
	OK       bool
	Failures []string
}

const RequiredChecks = 37

// MaxDailyCapBytes is the 10GB/day hard limit for the new server.
const MaxDailyCapBytes = 10000000000

type failures struct{ list []string }

func (f *failures) add(cond bool, name string) {
	if cond {
		f.list = append(f.list, name)
	}
}

func (f *failures) checks(checks []Check) {
	f.add(len(checks) != RequiredChecks, "check_count")
	seen := make(map[string]bool, len(checks))
	for _, c := range checks {
		f.add(c.Name == "" || c.OK == nil || !*c.OK, "check:"+c.Name)
		f.add(c.Name != "" && seen[c.Name], "check_duplicate:"+c.Name)
		seen[c.Name] = true
	}
}

func (f *failures) budget(b Budget) {
	vals := []*int64{b.DailyCapBytes, b.UsedTodayBytes, b.EstimateBytes,
		b.DiskFreeBytes, b.DiskTotalBytes, b.DiskNeedBytes}
	for _, v := range vals {
		if v == nil {
			f.add(true, "budget_missing")
			return
		}
	}
	invalid := *b.DailyCapBytes <= 0 || *b.EstimateBytes <= 0 || *b.UsedTodayBytes < 0 ||
		*b.DiskTotalBytes <= 0 || *b.DiskFreeBytes < 0 ||
		*b.DiskFreeBytes > *b.DiskTotalBytes || *b.DiskNeedBytes < 0
	f.add(invalid, "budget_invalid")
	f.add(*b.DailyCapBytes > MaxDailyCapBytes, "traffic_cap_over_10g")
	f.add(!invalid && (*b.UsedTodayBytes+*b.EstimateBytes)*10 > *b.DailyCapBytes*9,
		"traffic_budget_90pct")
	f.add(*b.DiskFreeBytes < *b.DiskNeedBytes, "disk_budget")
	f.add(!invalid && (*b.DiskTotalBytes-*b.DiskFreeBytes+*b.DiskNeedBytes)*100 >
		*b.DiskTotalBytes*70, "disk_over_70pct")
}

// Judge is the single gate: 37 unique passing checks, migration budget
// computed before pulling (先算后拉), single writer. Missing != 0.
func Judge(checks []Check, b Budget) Result {
	var f failures
	f.checks(checks)
	f.budget(b)
	f.add(!b.SingleWriter || b.WriterID == "", "single_writer")
	return Result{OK: len(f.list) == 0, Failures: f.list}
}
