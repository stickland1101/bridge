package branchmetrics

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

type fakeObserver struct {
	obs map[string]RepoObservation
}

func (f fakeObserver) Observe(_ context.Context, spec RepoSpec, now time.Time) RepoObservation {
	o, ok := f.obs[spec.Name]
	if !ok {
		return RepoObservation{Repo: spec.Name, Source: "ls-remote", ObservedAtMS: now.UnixMilli(), Err: "not configured"}
	}
	if o.ObservedAtMS == 0 {
		o.ObservedAtMS = now.UnixMilli()
	}
	return o
}

func openMetricsTestDB(t *testing.T) *bridgedb.Store {
	t.Helper()
	s, err := bridgedb.Open(context.Background(), bridgedb.Options{
		Path: filepath.Join(t.TempDir(), "bridge.db"), Role: "test", Source: bridgedb.SourceBridge,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestReconcileWritesRealRowsAndPreservesUnknown(t *testing.T) {
	ctx := context.Background()
	s := openMetricsTestDB(t)
	if _, err := s.AppendBranchDeletion(ctx, bridgedb.BranchDeletion{
		Repo: "bridge", Branch: "fix/recreated", HeadSHA: "old111", ReasonCode: "merged",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	notMerged := false
	observedAt := now.UnixMilli()
	obs := fakeObserver{obs: map[string]RepoObservation{
		"bridge": {
			Repo: "bridge", Source: "ls-remote", Present: true, ObservedAtMS: observedAt,
			IntegrationRef: "refs/heads/beta", IntegrationSHA: "tip",
			Branches: []Branch{
				{Name: "fix/recreated", HeadSHA: "new222", MergedIntoIntegration: &notMerged},
				{Name: "fix/unknown-age", HeadSHA: "ccc"},
			},
		},
		"colab-lab": {Repo: "colab-lab", Source: "ls-remote", Err: "remote down"},
	}}
	res, err := Reconcile(ctx, s, Options{
		Repos:    []RepoSpec{{Name: "bridge", Dir: "/work/bridge"}, {Name: "colab-lab", Dir: "/work/colab-lab"}},
		Observer: obs, Now: func() time.Time { return now }, Every: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Written != 2 || len(res.Errors) == 0 {
		t.Fatalf("result = %+v", res)
	}
	b, err := s.GetBranchMetrics(ctx, "bridge")
	if err != nil {
		t.Fatal(err)
	}
	if b.Total == nil || *b.Total != 2 || b.Orphans != nil || b.OverSLA != nil {
		t.Fatalf("bridge metrics = %+v (unknown ages must stay NULL)", b)
	}
	if b.DeleteRecreateEvents == nil || *b.DeleteRecreateEvents != 1 {
		t.Fatalf("delete/recreate = %v, want 1", b.DeleteRecreateEvents)
	}
	c, err := s.GetBranchMetrics(ctx, "colab-lab")
	if err != nil {
		t.Fatal(err)
	}
	if c.Total != nil || c.RemoteFreshness != FreshnessUnknown {
		t.Fatalf("failed observation = %+v, want UNKNOWN", c)
	}
	if _, err := s.GetBranchMetrics(ctx, "one-agent"); err == nil {
		t.Fatal("unconfigured repo must not be written")
	}

	// Throttle: the next pass within Every skips both repos and never
	// overwrites a fresh row with zeros.
	res, err = Reconcile(ctx, s, Options{
		Repos:    []RepoSpec{{Name: "bridge"}, {Name: "colab-lab"}},
		Observer: obs, Now: func() time.Time { return now.Add(time.Minute) }, Every: 5 * time.Minute,
	})
	if err != nil || res.Skipped != 2 || res.Written != 0 {
		t.Fatalf("throttled result = %+v err=%v", res, err)
	}
}

func TestPipelineOverlayInFlightAndPending(t *testing.T) {
	flags := pipelineByBranch(
		[]bridgedb.PipelineChange{
			{Repo: "bridge", Branch: "fix/a", State: "implementing"},
			{Repo: "bridge", Branch: "fix/b", State: "merged"},
			{Repo: "bridge", Branch: "fix/c", State: "awaiting-merge"},
		},
		[]bridgedb.PipelineTrain{
			{Repo: "bridge", Branch: "fix/d", State: "queued", Phase: "merge-queue"},
			{Repo: "bridge", Branch: "fix/e", State: "deployed"},
		})
	if f := flags["bridge\x00fix/a"]; !f.InFlight || f.PendingMerge {
		t.Fatalf("fix/a = %+v", f)
	}
	if f := flags["bridge\x00fix/b"]; f.InFlight || f.PendingMerge {
		t.Fatalf("terminal fix/b must not be in flight: %+v", f)
	}
	if f := flags["bridge\x00fix/c"]; !f.InFlight || !f.PendingMerge {
		t.Fatalf("fix/c = %+v", f)
	}
	if f := flags["bridge\x00fix/d"]; !f.InFlight || !f.PendingMerge {
		t.Fatalf("fix/d = %+v", f)
	}
	if f := flags["bridge\x00fix/e"]; f.InFlight || f.PendingMerge {
		t.Fatalf("deployed fix/e must not be in flight: %+v", f)
	}
}

func TestReconcile403DoesNotStoreFreshRemoteEnvelope(t *testing.T) {
	ctx := context.Background()
	s := openMetricsTestDB(t)
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	notMerged := false
	obs := fakeObserver{obs: map[string]RepoObservation{
		"bridge": {
			Repo: "bridge", Source: "ls-remote", Present: true, ObservedAtMS: now.UnixMilli(),
			Branches: []Branch{{Name: "fix/kept", HeadSHA: "aaa", MergedIntoIntegration: &notMerged}},
		},
	}}
	specs := []RepoSpec{{Name: "bridge"}}
	res, err := Reconcile(ctx, s, Options{Repos: specs, Observer: obs, Now: func() time.Time { return now }, Every: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Metrics) != 1 || res.Metrics[0].RemoteFreshness.Status != FreshnessFresh {
		t.Fatalf("successful envelope = %+v", res.Metrics)
	}

	next := now.Add(time.Minute)
	obs.obs["bridge"] = RepoObservation{
		Repo: "bridge", Source: "ls-remote", ObservedAtMS: next.UnixMilli(),
		Err: "fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git/': The requested URL returned error: 403",
	}
	res, err = Reconcile(ctx, s, Options{Repos: specs, Observer: obs, Now: func() time.Time { return next }, Every: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) == 0 || !strings.Contains(strings.Join(res.Errors, "\n"), "403") {
		t.Fatalf("403 must be reported: %+v", res.Errors)
	}
	if len(res.Metrics) != 1 || res.Metrics[0].RemoteFreshness.Status != FreshnessUnknown {
		t.Fatalf("reconcile CLI envelope = %+v, want UNKNOWN remote", res.Metrics)
	}
	row, err := s.GetBranchMetrics(ctx, "bridge")
	if err != nil {
		t.Fatal(err)
	}
	if row.RemoteFreshness != FreshnessUnknown {
		t.Fatalf("stored remote freshness = %q, want UNKNOWN", row.RemoteFreshness)
	}
	if row.Total == nil || *row.Total != 1 {
		t.Fatalf("last known counts must stay visible: %+v", row)
	}
	env := Refresh(MetricsFromRow(row), next, DefaultMaxAge)
	if env.RemoteFreshness.Status != FreshnessUnknown {
		t.Fatalf("show envelope = %+v, want UNKNOWN remote", env.RemoteFreshness)
	}
}
