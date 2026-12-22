package dash

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestBranchMetricsViewMissingIsNoDataNotZero(t *testing.T) {
	db := &unifiedDashSources{branchMetrics: unifiedDomainObs{enabled: true}}
	v := branchMetricsViewFrom(db, 2000)
	if v == nil || v.Status != DataSourceStatusNoData || v.Observed {
		t.Fatalf("missing branch metrics view=%+v", v)
	}
	if v.Metrics != nil {
		t.Fatalf("missing branch metrics must keep metrics nil, got %v", v.Metrics)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"metrics":null`) {
		t.Fatalf("missing metrics JSON=%s want null (never a synthetic zero map)", raw)
	}
}

func TestBranchMetricsViewObservedEmptyAndZeroValue(t *testing.T) {
	db := &unifiedDashSources{branchMetrics: unifiedDomainObs{
		enabled: true, observed: true, updatedAt: 1000, revision: 2, rowCount: 0,
	}}
	v := branchMetricsViewFrom(db, 2000)
	if v == nil || v.Status != DataSourceStatusOK || !v.Observed {
		t.Fatalf("observed-empty view=%+v", v)
	}
	if v.Metrics == nil || len(v.Metrics) != 0 {
		t.Fatalf("observed-empty metrics=%v want non-nil empty", v.Metrics)
	}
	if v.AgeS == nil || *v.AgeS != 1000 {
		t.Fatalf("age=%v want 1000", v.AgeS)
	}

	db.branchMetricRows = []bridgedb.DashBranchMetric{{Metric: "branches_stale", Value: 0}}
	db.branchMetrics.rowCount = 1
	v = branchMetricsViewFrom(db, 2000)
	if v.Status != DataSourceStatusOK {
		t.Fatalf("zero-valued metric status=%q", v.Status)
	}
	if got, ok := v.Metrics["branches_stale"]; !ok || got != 0 {
		t.Fatalf("zero-valued metric lost: %v", v.Metrics)
	}
}

func TestBranchMetricsViewWatermarkMismatchIsDiff(t *testing.T) {
	db := &unifiedDashSources{
		branchMetrics:    unifiedDomainObs{enabled: true, observed: true, updatedAt: 1000, revision: 2, rowCount: 2},
		branchMetricRows: []bridgedb.DashBranchMetric{{Metric: "branches_local", Value: 1}},
	}
	v := branchMetricsViewFrom(db, 2000)
	if v == nil || v.Status != BranchMetricsStatusDiff {
		t.Fatalf("watermark mismatch view=%+v want diff", v)
	}
	if v.Metrics["branches_local"] != 1 {
		t.Fatalf("read rows lost: %v", v.Metrics)
	}
}

func TestBranchMetricsViewErrorAndDisabled(t *testing.T) {
	db := &unifiedDashSources{branchMetrics: unifiedDomainObs{enabled: true, err: errors.New("boom")}}
	v := branchMetricsViewFrom(db, 2000)
	if v == nil || v.Status != DataSourceStatusError || v.Error == "" {
		t.Fatalf("error view=%+v", v)
	}
	db.branchMetrics.enabled = false
	if v := branchMetricsViewFrom(db, 2000); v != nil {
		t.Fatalf("disabled domain view=%+v want nil", v)
	}
}
