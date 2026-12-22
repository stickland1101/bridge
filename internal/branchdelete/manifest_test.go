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

func fixedNow() time.Time {
	return time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC)
}

func TestBuildManifestProtectedHeadMovedUnmergedUnknown(t *testing.T) {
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
		default:
			return 0, 0, nil
		}
	}
	events := map[string]EventState{
		"fix/recent": {LatestKind: "create", LatestHead: "recent1", LatestAt: now.Add(-time.Minute)},
		"fix/recreated": {LatestKind: "recreate", LatestHead: "recreated1", LatestAt: now.Add(-time.Hour)},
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
		{Branch: "fix/gone", ExpectedHead: "gone1"},
		{Branch: "fix/recent", ExpectedHead: "recent1", LiveHead: "recent1"},
		{Branch: "fix/recreated", ExpectedHead: "recreated1", LiveHead: "recreated1"},
	})

	wantTier := map[string]string{
		"main": "A", "beta": "A", "crawl/full": "A", "backup/2026": "A",
		"fix/merged": "B", "fix/merged-same-head": "B",
		"fix/moved": "C", "fix/unmerged": "D", "fix/boom": "F",
		"fix/gone": "E", "fix/recent": "H", "fix/recreated": "G",
	}
	for _, c := range m.Candidates {
		if got := wantTier[c.Branch]; got != c.Tier {
			t.Fatalf("%s: tier=%s want %s (%s)", c.Branch, c.Tier, got, c.Reason)
		}
		if c.Tier != TierMerged && c.Deletable {
			t.Fatalf("%s: non-merged tier %s marked deletable", c.Branch, c.Tier)
		}
	}
	if compareCalls != 3 {
		// merged1 is shared by two branches and must be compared once.
		t.Fatalf("compare calls=%d want 3 (merged1 shared, unmerged1, boom1)", compareCalls)
	}
	if m.Tiers[TierMerged] != 2 || m.Deletable != 2 || m.Unknown != 1 {
		t.Fatalf("summary wrong: tiers=%v deletable=%d unknown=%d", m.Tiers, m.Deletable, m.Unknown)
	}
	if m.Execute || !m.Shadow {
		t.Fatalf("manifest must be shadow-only: %+v", m)
	}
	if m.ExpiresAt.Sub(m.CreatedAt) != DefaultTTL {
		t.Fatalf("TTL=%s want %s", m.ExpiresAt.Sub(m.CreatedAt), DefaultTTL)
	}
	if m.HeadLock["refs/heads/fix/merged"] != "merged1" {
		t.Fatalf("head lock missing: %v", m.HeadLock)
	}
	var restore Restore
	for _, c := range m.Candidates {
		if c.Branch == "fix/merged" {
			restore = c.Restore
		}
	}
	if restore.Ref != "refs/heads/fix/merged" || restore.Head != "merged1" || !strings.Contains(restore.Command, "git push origin merged1:refs/heads/fix/merged") {
		t.Fatalf("restore fields wrong: %+v", restore)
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

func TestSQLStoreManifestInvalidateAndExpire(t *testing.T) {
	ctx := context.Background()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: filepath.Join(t.TempDir(), "bridge.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := NewSQLStore(db.SQL())
	st.Now = fixedNow
	m := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "t1", Now: fixedNow(),
		Compare: func(_, _ string) (int, int, error) { return 0, 1, nil },
	}, []CandidateInput{{Branch: "fix/x", ExpectedHead: "h1", LiveHead: "h1"}})
	if err := st.SaveManifest(ctx, m); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/x")
	if err != nil || len(rows) != 1 || rows[0].Tier != TierMerged {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	// Same-name recreate invalidates the old manifest.
	if n, err := st.InvalidateBranch(ctx, "owner/demo.git", "fix/x", "branch-recreated"); err != nil || n != 1 {
		t.Fatalf("invalidate n=%d err=%v", n, err)
	}
	if rows, _ := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/x"); len(rows) != 0 {
		t.Fatalf("manifest still active after recreate: %v", rows)
	}
	// A TTL-elapsed shadow row is expired, never returned as active.
	m2 := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "t1", Now: fixedNow().Add(time.Hour),
		Compare: func(_, _ string) (int, int, error) { return 0, 1, nil },
	}, []CandidateInput{{Branch: "fix/y", ExpectedHead: "h2", LiveHead: "h2"}})
	if err := st.SaveManifest(ctx, m2); err != nil {
		t.Fatal(err)
	}
	if n, err := st.ExpireManifests(ctx, m2.ExpiresAt); err != nil || n != 1 {
		t.Fatalf("expire n=%d err=%v", n, err)
	}
	if rows, _ := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/y"); len(rows) != 0 {
		t.Fatalf("expired manifest still active: %v", rows)
	}
}
