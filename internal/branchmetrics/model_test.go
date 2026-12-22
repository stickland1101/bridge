package branchmetrics

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func i64(v int64) *int64 { return &v }

func TestMissingObservationIsUnknownNotZero(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	m := Evaluate(Input{
		Now: now, Repo: RepoSpec{Name: "bridge", Dir: "/work/bridge"},
		Observation: RepoObservation{Repo: "bridge", Source: "ls-remote"},
	})
	for name, v := range map[string]*int64{
		"total": m.Total, "in_flight": m.InFlight, "pending_merge": m.PendingMerge,
		"oldest_age_s": m.OldestAgeS, "merged_not_deleted": m.MergedNotDeleted,
		"orphans": m.Orphans, "over_sla": m.OverSLA, "delete_recreate_events": m.DeleteRecreateEvents,
	} {
		if v != nil {
			t.Fatalf("%s = %d, want UNKNOWN (nil)", name, *v)
		}
	}
	if m.RemoteFreshness.Status != FreshnessUnknown || m.ManifestFreshness.Status != FreshnessUnknown {
		t.Fatalf("dual-link freshness = %+v / %+v, want unknown", m.RemoteFreshness, m.ManifestFreshness)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"total":null`) {
		t.Fatalf("UNKNOWN must serialize as null, got %s", b)
	}
}

func TestFreshnessExpiredIsStaleAndMissingLinkUnknown(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	observed := now.Add(-10 * time.Minute).UnixMilli()
	m := Evaluate(Input{
		Now: now, MaxAge: 5 * time.Minute,
		Repo: RepoSpec{Name: "bridge"},
		Observation: RepoObservation{
			Repo: "bridge", Source: "ls-remote", Present: true,
			ObservedAtMS: observed, Branches: []Branch{{Name: "fix/a", HeadSHA: "abc"}},
		},
	})
	if m.RemoteFreshness.Status != FreshnessStale || m.RemoteFreshness.AgeS == nil || *m.RemoteFreshness.AgeS != 600 {
		t.Fatalf("remote freshness = %+v, want stale 600s", m.RemoteFreshness)
	}
	if m.ManifestFreshness.Status != FreshnessUnknown {
		t.Fatalf("manifest freshness = %+v, want unknown when unobserved", m.ManifestFreshness)
	}
	if m.Total == nil || *m.Total != 1 {
		t.Fatalf("total = %v, want observed 1", m.Total)
	}
}

func TestFailedReobserveKeepsLastCountsWithUnknownFreshness(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	prev := Metrics{
		Repo: "bridge", Total: i64(4), InFlight: i64(2), ObservedAtMS: now.Add(-time.Hour).UnixMilli(),
		RemoteObservedAtMS: now.Add(-time.Hour).UnixMilli(), OldestAgeS: i64(3600),
		OldestBranch: "fix/old",
	}
	m := Evaluate(Input{
		Now: now, MaxAge: 5 * time.Minute, Repo: RepoSpec{Name: "bridge"},
		Observation: RepoObservation{Repo: "bridge", Source: "ls-remote", Err: "network unreachable"},
		Previous:    &prev,
	})
	if m.Total == nil || *m.Total != 4 || m.InFlight == nil || *m.InFlight != 2 {
		t.Fatalf("last known counts not carried: %+v", m)
	}
	if m.RemoteFreshness.Status != FreshnessUnknown {
		t.Fatalf("remote freshness = %+v, want unknown after failed reobserve", m.RemoteFreshness)
	}
	if !strings.Contains(m.DetailJSON, "network unreachable") {
		t.Fatalf("failure reason missing from detail: %s", m.DetailJSON)
	}
}

func TestKeeperNamesOverSLAAndOldestBranch(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	old := now.Add(-20 * 24 * time.Hour).UnixMilli()
	notMerged := false
	var branches []Branch
	for i := 0; i < 5; i++ {
		branches = append(branches, Branch{
			Name: "fix/over-" + string(rune('a'+i)), HeadSHA: "sha", CommitAtMS: &old,
			MergedIntoIntegration: &notMerged,
		})
	}
	m := Evaluate(Input{
		Now: now, Repo: RepoSpec{Name: "bridge"},
		Observation: RepoObservation{
			Repo: "bridge", Source: "ls-remote", Present: true,
			ObservedAtMS: now.UnixMilli(), Branches: branches,
		},
	})
	if m.OverSLA == nil || *m.OverSLA != 5 {
		t.Fatalf("over_sla = %v, want 5", m.OverSLA)
	}
	if !strings.Contains(m.KeeperAlert, "over_sla=5") || m.KeeperPointer != "branch-metrics/bridge/over_sla" {
		t.Fatalf("keeper = %q / %q", m.KeeperAlert, m.KeeperPointer)
	}

	one := []Branch{{Name: "fix/oldest", HeadSHA: "sha", CommitAtMS: &old, MergedIntoIntegration: &notMerged}}
	m = Evaluate(Input{
		Now: now, Repo: RepoSpec{Name: "bridge"},
		Observation: RepoObservation{
			Repo: "bridge", Source: "ls-remote", Present: true,
			ObservedAtMS: now.UnixMilli(), Branches: one,
		},
	})
	if !strings.Contains(m.KeeperAlert, "oldest_age_s") ||
		!strings.Contains(m.KeeperPointer, "fix/oldest") {
		t.Fatalf("keeper oldest = %q / %q", m.KeeperAlert, m.KeeperPointer)
	}
}

func TestParseRepoSpecsDefaultFive(t *testing.T) {
	specs, err := ParseRepoSpecs("", "/work")
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 5 {
		t.Fatalf("default repos = %v, want five", specs)
	}
	if specs[0].Name != "bridge" || specs[0].Dir != "/work/bridge" {
		t.Fatalf("first default = %+v", specs[0])
	}
	if _, err := ParseRepoSpecs("bridge, bridge", "/work"); err == nil {
		t.Fatal("duplicate repo must be rejected")
	}
}

func TestFailedReobserveWithRecentRowIsNeverFresh(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	prev := Metrics{
		Repo: "bridge", Total: i64(4), InFlight: i64(2),
		ObservedAtMS:       now.Add(-time.Minute).UnixMilli(),
		RemoteObservedAtMS: now.Add(-time.Minute).UnixMilli(),
		RemoteFreshness:    Freshness{Source: "ls-remote", Status: FreshnessFresh},
	}
	// Production shape: broker denies the lane with HTTP 403 and git exits 128.
	denied := "fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git/': The requested URL returned error: 403"
	m := Evaluate(Input{
		Now: now, MaxAge: 5 * time.Minute, Repo: RepoSpec{Name: "bridge"},
		Observation: RepoObservation{Repo: "bridge", Source: "ls-remote", ObservedAtMS: now.UnixMilli(), Err: denied},
		Previous:    &prev,
	})
	if m.RemoteFreshness.Status == FreshnessFresh {
		t.Fatalf("failed 403 reobserve reported fresh remote: %+v", m.RemoteFreshness)
	}
	if m.RemoteFreshness.Status != FreshnessUnknown {
		t.Fatalf("failed 403 reobserve remote = %q, want %q", m.RemoteFreshness.Status, FreshnessUnknown)
	}
	if m.Total == nil || *m.Total != 4 {
		t.Fatalf("last known counts must stay visible: %+v", m)
	}
	// This is the exact CLI/dash read path: stored row -> Refresh envelope.
	env := Refresh(MetricsFromRow(RowFromMetrics(m)), now, 5*time.Minute)
	if env.RemoteFreshness.Status != FreshnessUnknown {
		t.Fatalf("CLI envelope resurrected %q from stored timestamp: %+v", env.RemoteFreshness.Status, env.RemoteFreshness)
	}
	if !strings.Contains(env.DetailJSON, "403") {
		t.Fatalf("403 failure must stay visible in detail: %s", env.DetailJSON)
	}
}
