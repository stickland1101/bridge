package branchdelete

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func fixedNow() time.Time { return time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC) }

func TestBuildManifestShadowTiersHeadLockZeroDelete(t *testing.T) {
	now := fixedNow()
	compareCalls := 0
	compare := func(target, candidate string) (int, int, error) {
		compareCalls++
		switch candidate {
		case "merged1":
			return 0, 3, nil
		case "unmerged1":
			return 2, 1, nil
		case "boom1":
			return 0, 0, errors.New("upstream down")
		case "negative1":
			return -1, 0, nil
		default:
			return 0, 0, nil
		}
	}
	events := map[string]EventState{
		"fix/recent":    {LatestKind: KindCreate, LatestHead: "recent1", LatestAt: now.Add(-time.Minute)},
		"fix/recreated": {LatestKind: KindRecreate, LatestHead: "recreated1", LatestAt: now.Add(-time.Hour)},
		"fix/deleted":   {LatestKind: KindDelete, LatestHead: "deleted1", LatestAt: now.Add(-2 * time.Hour)},
	}
	m := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "target1",
		Now: now, Events: events, Compare: compare,
	}, []CandidateInput{
		{Branch: "main", ExpectedHead: "main1", LiveHead: "main1"},
		{Branch: "beta", ExpectedHead: "beta1", LiveHead: "beta1"},
		{Branch: "crawl/full", ExpectedHead: "crawl1", LiveHead: "crawl1"},
		{Branch: "backup/2026", ExpectedHead: "backup1", LiveHead: "backup1"},
		{Branch: "fix/merged", ExpectedHead: "merged1", LiveHead: "merged1"},
		{Branch: "fix/merged-same-head", ExpectedHead: "merged1", LiveHead: "merged1"},
		{Branch: "fix/moved", ExpectedHead: "old1", LiveHead: "new1"},
		{Branch: "fix/unmerged", ExpectedHead: "unmerged1", LiveHead: "unmerged1"},
		{Branch: "fix/boom", ExpectedHead: "boom1", LiveHead: "boom1"},
		{Branch: "fix/negative", ExpectedHead: "negative1", LiveHead: "negative1"},
		{Branch: "fix/gone", ExpectedHead: "gone1"},
		{Branch: "fix/recent", ExpectedHead: "recent1", LiveHead: "recent1"},
		{Branch: "fix/recreated", ExpectedHead: "recreated1", LiveHead: "recreated1"},
		{Branch: "fix/deleted", ExpectedHead: "deleted1", LiveHead: "deleted1"},
		{Branch: "fix/no-lock", LiveHead: "nolock1"},
	})
	wantTier := map[string]string{
		"main": TierProtected, "beta": TierProtected,
		"crawl/full": TierProtected, "backup/2026": TierProtected,
		"fix/merged": TierMerged, "fix/merged-same-head": TierMerged,
		"fix/moved": TierHeadMoved, "fix/unmerged": TierUnmerged,
		"fix/boom": TierUnknown, "fix/negative": TierUnknown,
		"fix/gone": TierAbsent, "fix/recent": TierInFlight,
		"fix/recreated": TierRecreated, "fix/deleted": TierRecreated,
		"fix/no-lock": TierUnknown,
	}
	for _, c := range m.Candidates {
		if got := wantTier[c.Branch]; got != c.Tier {
			t.Fatalf("%s: tier=%s want %s (%s)", c.Branch, c.Tier, got, c.Reason)
		}
		if c.Tier != TierMerged && c.Deletable {
			t.Fatalf("%s: non-merged tier %s marked deletable", c.Branch, c.Tier)
		}
		if c.Tier == TierMerged && c.Classification != "merged-eligible" {
			t.Fatalf("%s: classification=%q", c.Branch, c.Classification)
		}
	}
	if compareCalls != 4 {
		t.Fatalf("compare calls=%d want 4 (merged1 shared, unmerged1, boom1, negative1)", compareCalls)
	}
	if m.Tiers[TierMerged] != 2 || m.Deletable != 2 || m.Unknown != 3 {
		t.Fatalf("summary wrong: tiers=%v deletable=%d unknown=%d", m.Tiers, m.Deletable, m.Unknown)
	}
	if m.Execute || !m.Shadow || !m.KillSwitch {
		t.Fatalf("manifest must be shadow-only: %+v", m)
	}
	if m.ExpiresAt.Sub(m.CreatedAt) != DefaultTTL || m.TTLSeconds != int64(DefaultTTL/time.Second) {
		t.Fatalf("TTL wrong: %s / %d", m.ExpiresAt.Sub(m.CreatedAt), m.TTLSeconds)
	}
	if m.HeadLock["refs/heads/fix/merged"] != "merged1" {
		t.Fatalf("head lock missing: %v", m.HeadLock)
	}
	if _, ok := m.HeadLock["refs/heads/fix/moved"]; !ok {
		t.Fatalf("head lock must record the locked expected head even when live moved: %v", m.HeadLock)
	}
	var restore Restore
	for _, c := range m.Candidates {
		if c.Branch == "fix/merged" {
			restore = c.Restore
		}
	}
	if restore.Ref != "refs/heads/fix/merged" || restore.Head != "merged1" ||
		!strings.Contains(restore.Command, "git push origin merged1:refs/heads/fix/merged") {
		t.Fatalf("restore fields wrong: %+v", restore)
	}
}

func TestBuildManifestTargetHeadMissingFailsClosed(t *testing.T) {
	m := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "",
		Now: fixedNow(),
		Compare: func(_, _ string) (int, int, error) {
			return 0, 0, nil
		},
	}, []CandidateInput{{Branch: "fix/x", ExpectedHead: "h1", LiveHead: "h1"}})
	if len(m.Candidates) != 1 || m.Candidates[0].Tier != TierUnknown || m.Candidates[0].Deletable || m.Deletable != 0 {
		t.Fatalf("missing target head must fail closed: %+v", m.Candidates)
	}
}

func TestKillSwitchDefaultOff(t *testing.T) {
	for _, raw := range []string{"", "0", "false", "off", "no", "disabled", "garbage"} {
		env := map[string]string{EnvEnabled: raw}
		if Enabled(func(k string) string { return env[k] }) {
			t.Fatalf("%q enabled the kill switch", raw)
		}
	}
	if Enabled(nil) {
		t.Fatal("nil getenv enabled the kill switch")
	}
	for _, raw := range []string{"1", "true", "ON", " yes ", "shadow"} {
		env := map[string]string{EnvEnabled: raw}
		if !Enabled(func(k string) string { return env[k] }) {
			t.Fatalf("%q did not enable the shadow surface", raw)
		}
	}
}

func TestSQLStorePersistsManifestEventsAndDashMetrics(t *testing.T) {
	ctx := context.Background()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := NewSQLStore(db.SQL())
	st.Now = fixedNow
	now := fixedNow()
	m := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "t1", Now: now,
		Compare: func(_, candidate string) (int, int, error) {
			if candidate == "merged1" {
				return 0, 1, nil
			}
			return 2, 0, nil
		},
	}, []CandidateInput{
		{Branch: "fix/x", ExpectedHead: "merged1", LiveHead: "merged1"},
		{Branch: "fix/y", ExpectedHead: "unmerged1", LiveHead: "unmerged1"},
	})
	if err := st.SaveManifest(ctx, m); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/x")
	if err != nil || len(rows) != 1 || rows[0].Tier != TierMerged || rows[0].State != "shadow" {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	if n, err := st.EventCount(ctx, "owner/demo.git"); err != nil || n != 2 {
		t.Fatalf("event count=%d err=%v want 2 propose observations", n, err)
	}
	latest, err := st.LatestEvents(ctx, "owner/demo.git")
	if err != nil || latest["fix/x"].LatestKind != KindPropose || latest["fix/y"].LatestKind != KindPropose {
		t.Fatalf("latest=%v err=%v", latest, err)
	}
	metrics, err := st.ReadShadowMetrics(ctx, "owner/demo.git", m.ManifestID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, metric := range metrics {
		if metric.Subject != "owner/demo.git" || metric.ManifestID != m.ManifestID {
			t.Fatalf("metric identity wrong: %+v", metric)
		}
		got[metric.Metric] = metric.Value
	}
	want := map[string]float64{
		"branch_delete_shadow_candidates": 2,
		"branch_delete_shadow_deletable":  1,
		"branch_delete_shadow_held":       1,
		"branch_delete_shadow_unknown":    0,
		"branch_delete_shadow_tier_a":     0,
		"branch_delete_shadow_tier_b":     1,
		"branch_delete_shadow_tier_c":     0,
		"branch_delete_shadow_tier_d":     1,
		"branch_delete_shadow_tier_e":     0,
		"branch_delete_shadow_tier_f":     0,
		"branch_delete_shadow_tier_g":     0,
		"branch_delete_shadow_tier_h":     0,
	}
	if len(metrics) != len(want) {
		t.Fatalf("metric rows=%d want %d: %v", len(metrics), len(want), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("metric %s=%v want %v (all=%v)", k, got[k], v, got)
		}
	}
	var rawCount int
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM metrics_samples WHERE source=? AND subject=?`,
		ShadowMetricSource, "owner/demo.git").Scan(&rawCount); err != nil || rawCount != len(want) {
		t.Fatalf("metrics_samples count=%d err=%v want %d", rawCount, err, len(want))
	}
	if err := st.SaveManifest(ctx, m); err != nil {
		t.Fatal(err)
	}
	if rows, _ := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/x"); len(rows) != 1 {
		t.Fatalf("replay duplicated active rows: %v", rows)
	}
	if n, _ := st.EventCount(ctx, "owner/demo.git"); n != 2 {
		t.Fatalf("replay duplicated events: %d", n)
	}
	if metrics, _ := st.ReadShadowMetrics(ctx, "owner/demo.git", m.ManifestID); len(metrics) != len(want) {
		t.Fatalf("replay duplicated metrics: %d", len(metrics))
	}
	if rec, err := st.RecordEvent(ctx, BranchEvent{
		Repo: "owner/demo.git", Branch: "fix/x", Head: "merged1",
		Kind: KindDelete, Source: SourcePoll, ObservedAt: now.Add(time.Minute),
	}); err != nil || !rec.Inserted {
		t.Fatalf("delete event rec=%+v err=%v", rec, err)
	}
	rec, err := st.RecordEvent(ctx, BranchEvent{
		Repo: "owner/demo.git", Branch: "fix/x", Head: "newhead",
		Kind: KindCreate, Source: SourceWebhook, ObservedAt: now.Add(2 * time.Minute),
	})
	if err != nil || !rec.Inserted || rec.Event.Kind != KindRecreate || rec.InvalidatedManifests != 1 {
		t.Fatalf("recreate rec=%+v err=%v", rec, err)
	}
	if rows, _ := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/x"); len(rows) != 0 {
		t.Fatalf("manifest still active after recreate: %v", rows)
	}
	latest, _ = st.LatestEvents(ctx, "owner/demo.git")
	if latest["fix/x"].LatestKind != KindRecreate || latest["fix/x"].LatestHead != "newhead" {
		t.Fatalf("latest after recreate=%+v", latest["fix/x"])
	}
	m2 := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "t1", Now: now.Add(time.Hour),
		Compare: func(_, _ string) (int, int, error) { return 0, 1, nil },
	}, []CandidateInput{{Branch: "fix/z", ExpectedHead: "h2", LiveHead: "h2"}})
	if err := st.SaveManifest(ctx, m2); err != nil {
		t.Fatal(err)
	}
	if n, err := st.ExpireManifests(ctx, m2.ExpiresAt); err != nil || n != 2 {
		t.Fatalf("expire n=%d err=%v want 2", n, err)
	}
	if rows, _ := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/z"); len(rows) != 0 {
		t.Fatalf("expired manifest still active: %v", rows)
	}
}

func TestManifestExpired(t *testing.T) {
	m := Manifest{CreatedAt: fixedNow(), ExpiresAt: fixedNow().Add(DefaultTTL)}
	if m.Expired(fixedNow().Add(DefaultTTL - time.Second)) {
		t.Fatal("manifest expired early")
	}
	if !m.Expired(fixedNow().Add(DefaultTTL)) {
		t.Fatal("manifest not expired at TTL")
	}
}
