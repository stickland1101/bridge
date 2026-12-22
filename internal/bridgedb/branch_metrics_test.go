package bridgedb

import (
	"context"
	"errors"
	"testing"
)

func metricMap(rows []DashBranchMetric) map[string]int64 {
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.Metric] = r.Value
	}
	return out
}

func TestDashBranchMetricsMissingIsUnknownNotZero(t *testing.T) {
	ctx := context.Background()
	store := openTest(t, t.TempDir(), "test", SourceBridge)

	rows, obs, err := store.ListDashBranchMetrics(ctx)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListDashBranchMetrics missing err=%v want ErrNotFound", err)
	}
	if rows != nil || obs.Revision != 0 {
		t.Fatalf("missing domain returned rows=%v obs=%+v", rows, obs)
	}

	rec, err := store.ReconcileDashBranchMetrics(ctx, []DashBranchMetric{{Metric: "branches_local", Value: 0}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != BranchMetricsReconcileUnknown {
		t.Fatalf("reconcile without observation=%q want %q", rec.Status, BranchMetricsReconcileUnknown)
	}
	if len(rec.Missing) != 0 {
		t.Fatalf("unknown reconcile must not claim missing rows as zero: %+v", rec)
	}
}

func TestDashBranchMetricsObservedEmptyRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTest(t, t.TempDir(), "test", SourceBridge)

	obs, err := store.SyncDashBranchMetrics(ctx, nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if obs.RowCount != 0 || obs.Revision == 0 || obs.ObservedAtMS != 1000 {
		t.Fatalf("observed-empty watermark=%+v", obs)
	}
	rows, gotObs, err := store.ListDashBranchMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 || gotObs.RowCount != 0 || gotObs.Revision != obs.Revision {
		t.Fatalf("observed-empty read rows=%v obs=%+v", rows, gotObs)
	}
	rec, err := store.ReconcileDashBranchMetrics(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != BranchMetricsReconcileMatch {
		t.Fatalf("observed-empty reconcile=%+v want match", rec)
	}

	// A requested zero metric is absent from the observed-empty DB. It must
	// be reported missing, never silently compared as 0 == 0.
	rec, err = store.ReconcileDashBranchMetrics(ctx, []DashBranchMetric{{Metric: "branches_local", Value: 0}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != BranchMetricsReconcileDiff || len(rec.Missing) != 1 || rec.Missing[0] != "branches_local" {
		t.Fatalf("zero-vs-missing reconcile=%+v want diff with missing branches_local", rec)
	}
}

func TestDashBranchMetricsPruneFingerprintAndReconcile(t *testing.T) {
	ctx := context.Background()
	store := openTest(t, t.TempDir(), "test", SourceBridge)

	first := []DashBranchMetric{
		{Metric: "branches_remote", Value: 2},
		{Metric: "branches_local", Value: 1},
	}
	obs1, err := store.SyncDashBranchMetrics(ctx, first, 1000)
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := store.ListDashBranchMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := metricMap(rows); len(got) != 2 || got["branches_local"] != 1 || got["branches_remote"] != 2 {
		t.Fatalf("round trip=%v", got)
	}

	second := []DashBranchMetric{{Metric: "branches_local", Value: 3}}
	obs2, err := store.SyncDashBranchMetrics(ctx, second, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if obs2.Revision <= obs1.Revision {
		t.Fatalf("revision did not advance: %d -> %d", obs1.Revision, obs2.Revision)
	}
	rows, _, err = store.ListDashBranchMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := metricMap(rows); len(got) != 1 || got["branches_local"] != 3 {
		t.Fatalf("stale rows not pruned: %v", got)
	}

	rec, err := store.ReconcileDashBranchMetrics(ctx, []DashBranchMetric{{Metric: "branches_local", Value: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != BranchMetricsReconcileMatch {
		t.Fatalf("reconcile=%+v want match", rec)
	}
	rec, err = store.ReconcileDashBranchMetrics(ctx, []DashBranchMetric{
		{Metric: "branches_local", Value: 3},
		{Metric: "branches_remote", Value: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != BranchMetricsReconcileDiff || len(rec.Missing) != 1 || rec.Missing[0] != "branches_remote" {
		t.Fatalf("remote-zero reconcile=%+v want missing remote", rec)
	}
}

func TestDashBranchMetricsRejectsInvalidRows(t *testing.T) {
	ctx := context.Background()
	store := openTest(t, t.TempDir(), "test", SourceBridge)
	cases := [][]DashBranchMetric{
		{{Metric: "", Value: 1}},
		{{Metric: "x", Value: -1}},
		{{Metric: "x", Value: 1}, {Metric: "x", Value: 2}},
		{{Metric: "x", Value: 1, MetadataJSON: "not-json"}},
		{{Metric: "x", Value: 1, MetadataJSON: `{"v":"` + string(make([]byte, 20000)) + `"}`}},
	}
	for i, rows := range cases {
		if _, err := store.SyncDashBranchMetrics(ctx, rows, 1000); !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d err=%v want ErrInvalid", i, err)
		}
	}
}

func TestDashSnapshotPublishesAndReconcilesBranchMetrics(t *testing.T) {
	ctx := context.Background()
	store := openTest(t, t.TempDir(), "test", SourceBridge)
	out, err := store.SyncDashSnapshot(ctx, DashSnapshot{
		ObservedAtMS:         1000,
		BranchMetricsPresent: true,
		BranchMetrics: []DashBranchMetric{
			{Metric: "branches_local", Value: 4},
			{Metric: "branches_stale", Value: 0},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.BranchMetrics == nil || out.BranchMetrics.RowCount != 2 {
		t.Fatalf("snapshot result branch metrics=%+v", out.BranchMetrics)
	}
	if out.BranchMetricsCheck == nil || out.BranchMetricsCheck.Status != BranchMetricsReconcileMatch {
		t.Fatalf("snapshot reconcile=%+v want match", out.BranchMetricsCheck)
	}
}
