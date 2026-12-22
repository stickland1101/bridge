package dashcollect

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func branchMetricMap(rows []bridgedb.DashBranchMetric) map[string]int64 {
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.Metric] = r.Value
	}
	return out
}

func TestParseBranchRefs(t *testing.T) {
	raw := "refs/heads/main\x001111\x001700000000\n" +
		"refs/remotes/origin/HEAD\x002222\x001700000001\n" +
		"refs/remotes/origin/fix/a\x003333\x001700000002\n" +
		"\n"
	refs, err := ParseBranchRefs(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 3 {
		t.Fatalf("refs=%+v want 3", refs)
	}
	if refs[0].Name != "refs/heads/main" || refs[0].SHA != "1111" || refs[0].CommittedAtMS != 1700000000000 {
		t.Fatalf("first ref=%+v", refs[0])
	}
	if _, err := ParseBranchRefs("refs/heads/x\x00only-two\n"); err == nil {
		t.Fatal("malformed line must fail, not be treated as zero")
	}
}

func TestSummarizeBranchRefs(t *testing.T) {
	now := time.Unix(1700000000, 0)
	stale := 30 * 24 * time.Hour
	old := now.Add(-40 * 24 * time.Hour).UnixMilli()
	fresh := now.Add(-24 * time.Hour).UnixMilli()
	refs := []BranchRef{
		{Name: "refs/heads/main", SHA: "1", CommittedAtMS: fresh},
		{Name: "refs/heads/fix/a", SHA: "2", CommittedAtMS: old},
		{Name: "refs/heads/weird", SHA: "3", CommittedAtMS: 0},
		{Name: "refs/remotes/origin/fix/a", SHA: "2", CommittedAtMS: old},
		{Name: "refs/remotes/origin/HEAD", SHA: "1", CommittedAtMS: fresh},
	}
	got := branchMetricMap(SummarizeBranchRefs(refs, now.UnixMilli(), stale))
	want := map[string]int64{
		"branches_local":       3,
		"branches_remote":      1,
		"branches_total":       4,
		"branches_protected":   1,
		"branches_stale":       2,
		"branches_age_unknown": 1,
		"branches_type_fix":    2,
		"branches_type_feat":   0,
		"branches_type_merge":  0,
		"branches_type_wip":    0,
		"branches_type_trunk":  1,
		"branches_type_other":  1,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%d want %d (all=%v)", k, got[k], v, got)
		}
	}
}

func TestCollectOnceBranchMetricsMissingRepoStaysNoData(t *testing.T) {
	opts := writeFixtures(t)
	opts.BranchRepo = filepath.Join(t.TempDir(), "missing-repo")
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("missing optional branch repo must not fail the pass: %v", err)
	}
	if res.BranchMetrics.Present || res.BranchMetrics.Observation != nil {
		t.Fatalf("missing branch repo published metrics: %+v", res.BranchMetrics)
	}
	store, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: opts.DBPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, _, err := store.ListDashBranchMetrics(context.Background()); !errors.Is(err, bridgedb.ErrNotFound) {
		t.Fatalf("missing branch repo wrote an observation: %v", err)
	}
}

func TestCollectOnceBranchMetricsWriterReaderReconcile(t *testing.T) {
	opts := writeFixtures(t)
	opts.BranchRepo = t.TempDir()
	opts.BranchRefs = func(context.Context, string) ([]BranchRef, error) {
		return []BranchRef{
			{Name: "refs/heads/main", SHA: "1", CommittedAtMS: 1699990000000},
			{Name: "refs/heads/fix/a", SHA: "2", CommittedAtMS: 1699990000000},
		}, nil
	}
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.BranchMetrics.Present || res.BranchMetrics.Observation == nil {
		t.Fatalf("branch metrics not published: %+v", res.BranchMetrics)
	}
	if res.BranchMetrics.Reconcile == nil || res.BranchMetrics.Reconcile.Status != bridgedb.BranchMetricsReconcileMatch {
		t.Fatalf("branch metrics reconcile=%+v want match", res.BranchMetrics.Reconcile)
	}
	if got := branchMetricMapFromStore(t, opts.DBPath); got["branches_local"] != 2 || got["branches_total"] != 2 {
		t.Fatalf("stored metrics=%v", got)
	}

	// A later complete scan replaces the snapshot; the removed metric cannot
	// linger as a stale nonzero row.
	opts.BranchRefs = func(context.Context, string) ([]BranchRef, error) {
		return []BranchRef{{Name: "refs/heads/main", SHA: "1", CommittedAtMS: 1699990000000}}, nil
	}
	res, err = CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.BranchMetrics.Reconcile == nil || res.BranchMetrics.Reconcile.Status != bridgedb.BranchMetricsReconcileMatch {
		t.Fatalf("second reconcile=%+v", res.BranchMetrics.Reconcile)
	}
	if got := branchMetricMapFromStore(t, opts.DBPath); got["branches_local"] != 1 || got["branches_remote"] != 0 {
		t.Fatalf("stored metrics after prune=%v", got)
	}
}

func TestCollectOnceBranchMetricsReadErrorLeavesNoObservation(t *testing.T) {
	opts := writeFixtures(t)
	opts.BranchRepo = t.TempDir()
	opts.BranchRefs = func(context.Context, string) ([]BranchRef, error) {
		return nil, errors.New("git unavailable")
	}
	res, err := CollectOnce(context.Background(), opts)
	if err == nil {
		t.Fatal("source read error should be reported after publishing other domains")
	}
	if res.BranchMetrics.Present || res.BranchMetrics.Observation != nil {
		t.Fatalf("read error published branch metrics: %+v", res.BranchMetrics)
	}
	store, openErr := bridgedb.Open(context.Background(), bridgedb.Options{Path: opts.DBPath, Role: "test"})
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer store.Close()
	if _, _, err := store.ListDashBranchMetrics(context.Background()); !errors.Is(err, bridgedb.ErrNotFound) {
		t.Fatalf("read error wrote an observation: %v", err)
	}
}

func branchMetricMapFromStore(t *testing.T, path string) map[string]int64 {
	t.Helper()
	store, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: path, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, _, err := store.ListDashBranchMetrics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return branchMetricMap(rows)
}
