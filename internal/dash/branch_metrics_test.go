package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/branchmetrics"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

func decodeBranchMetricsView(t *testing.T, body []byte) BranchMetricsView {
	t.Helper()
	var v BranchMetricsView
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode branch metrics: %v\n%s", err, body)
	}
	return v
}

func TestBranchMetricsDashReadsDBOnlyFiveRepos(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test", Source: bridgedb.SourceBridge})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := now.Add(-time.Hour).UnixMilli()
	if _, err := store.RecordBranchMetrics(ctx, bridgedb.BranchMetrics{
		Repo: "bridge", ObservedAtMS: old, RemoteObservedAtMS: old, RemoteFreshness: branchmetrics.FreshnessFresh,
		Total: int64Ptr(3), OverSLA: int64Ptr(6), OldestAgeS: int64Ptr(90000), OldestBranch: "fix/old",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordBranchMetrics(ctx, bridgedb.BranchMetrics{
		Repo: "okx", ObservedAtMS: now.UnixMilli(), RemoteObservedAtMS: now.UnixMilli(), RemoteFreshness: branchmetrics.FreshnessFresh,
		Total: int64Ptr(0),
	}); err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	c := &Collector{cfg: Config{BranchMetricsDBPath: dbPath}}
	req := httptest.NewRequest(http.MethodGet, "/api/branch-metrics", nil)
	rec := httptest.NewRecorder()
	c.Handler("").ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	view := decodeBranchMetricsView(t, rec.Body.Bytes())
	if !view.DBPresent || len(view.Repos) != 5 {
		t.Fatalf("view = %+v, want five repos from DB", view)
	}
	byName := map[string]branchmetrics.Metrics{}
	for _, m := range view.Repos {
		byName[m.Repo] = m
	}
	if m := byName["bridge"]; m.Total == nil || *m.Total != 3 || m.RemoteFreshness.Status != branchmetrics.FreshnessStale {
		t.Fatalf("bridge = %+v, want real counts and stale freshness", m)
	}
	if m := byName["okx"]; m.Total == nil || *m.Total != 0 {
		t.Fatalf("okx = %+v, want observed zero", m)
	}
	if m := byName["newapi"]; m.Total != nil || m.RemoteFreshness.Status != branchmetrics.FreshnessUnknown {
		t.Fatalf("missing repo = %+v, want UNKNOWN (not 0)", m)
	}
	if len(view.Keeper) != 1 || !strings.Contains(view.Keeper[0].Pointer, "bridge") {
		t.Fatalf("keeper = %+v", view.Keeper)
	}
}

func TestBranchMetricsDashMissingDBIsUnknown(t *testing.T) {
	c := &Collector{cfg: Config{BranchMetricsDBPath: filepath.Join(t.TempDir(), "absent.db")}}
	req := httptest.NewRequest(http.MethodGet, "/api/branch-metrics", nil)
	rec := httptest.NewRecorder()
	c.Handler("").ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	view := decodeBranchMetricsView(t, rec.Body.Bytes())
	if view.DBPresent || len(view.Repos) != 5 {
		t.Fatalf("view = %+v", view)
	}
	for _, m := range view.Repos {
		if m.Total != nil {
			t.Fatalf("%s total = %v, want UNKNOWN", m.Repo, m.Total)
		}
	}
}

func int64Ptr(v int64) *int64 { return &v }
