package dash

import "fmt"

// BranchMetricsStatusDiff means the DB rows and their committed watermark
// disagree. It is a reconciliation failure, not an okay empty set.
const BranchMetricsStatusDiff = "diff"

// BranchMetricsView is the read-only dash projection of the unified
// branch_metrics snapshot. Metrics is nil when the source was never observed
// (JSON null), and a non-nil map only after a committed observation.
type BranchMetricsView struct {
	Status        string           `json:"status"`
	Observed      bool             `json:"observed"`
	ObservedAtMS  int64            `json:"observed_at_ms,omitempty"`
	AgeS          *int64           `json:"age_s,omitempty"`
	Revision      int64            `json:"revision,omitempty"`
	WatermarkRows *int             `json:"watermark_rows,omitempty"`
	Rows          int              `json:"rows"`
	Metrics       map[string]int64 `json:"metrics"`
	Error         string           `json:"error,omitempty"`
	Detail        string           `json:"detail,omitempty"`
}

func branchMetricsViewFrom(db *unifiedDashSources, now int64) *BranchMetricsView {
	if db == nil || !db.branchMetrics.enabled {
		return nil
	}
	d := &db.branchMetrics
	v := &BranchMetricsView{Status: DataSourceStatusNoData, Rows: len(db.branchMetricRows)}
	if d.err != nil {
		v.Status = DataSourceStatusError
		v.Error = d.err.Error()
		return v
	}
	if !d.observed {
		v.Detail = "未观测"
		return v
	}
	v.Observed = true
	v.Revision = d.revision
	if d.updatedAt > 0 {
		v.ObservedAtMS = d.updatedAt * 1000
		v.AgeS = dataSourceAge(now, d.updatedAt)
	}
	wm := d.rowCount
	v.WatermarkRows = &wm
	v.Metrics = make(map[string]int64, len(db.branchMetricRows))
	for _, r := range db.branchMetricRows {
		v.Metrics[r.Metric] = r.Value
	}
	v.Status = DataSourceStatusOK
	if d.rowCount != len(db.branchMetricRows) {
		v.Status = BranchMetricsStatusDiff
		v.Detail = fmt.Sprintf("watermark rows=%d table rows=%d", d.rowCount, len(db.branchMetricRows))
	}
	return v
}
