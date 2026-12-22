package branchdelete

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func openEventStore(t *testing.T) *SQLStore {
	t.Helper()
	db, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: filepath.Join(t.TempDir(), "bridge.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := NewSQLStore(db.SQL())
	st.Now = fixedNow
	return st
}

func TestRecordBranchEventDedupAndRecreateInvalidatesManifest(t *testing.T) {
	ctx := context.Background()
	st := openEventStore(t)
	m := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "t1", Now: fixedNow(),
		Compare: func(_, _ string) (int, int, error) { return 0, 1, nil },
	}, []CandidateInput{{Branch: "fix/x", ExpectedHead: "h1", LiveHead: "h1"}})
	if err := st.SaveManifest(ctx, m); err != nil {
		t.Fatal(err)
	}
	// The broker proposal is recorded in the same transaction.
	if n, err := st.EventCount(ctx, "owner/demo.git"); err != nil || n != 1 {
		t.Fatalf("broker event count=%d err=%v", n, err)
	}
	if rows, _ := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/x"); len(rows) != 1 {
		t.Fatalf("manifest not active after save: %v", rows)
	}

	create := BranchEvent{Repo: "owner/demo.git", Branch: "fix/x", Head: "h1", Kind: KindCreate, Source: SourceWebhook, ExternalID: "delivery-1"}
	rec, err := st.RecordEvent(ctx, create)
	if err != nil || !rec.Inserted || rec.Event.Kind != KindCreate {
		t.Fatalf("create rec=%+v err=%v", rec, err)
	}
	// Exact webhook retry: same key, zero new rows.
	rec, err = st.RecordEvent(ctx, create)
	if err != nil || rec.Inserted {
		t.Fatalf("retry must dedupe: rec=%+v err=%v", rec, err)
	}
	// A repeated create observation without an external id is also deduped
	// while the head is unchanged.
	rec, err = st.RecordEvent(ctx, BranchEvent{Repo: "owner/demo.git", Branch: "fix/x", Head: "h1", Kind: KindCreate, Source: SourcePoll})
	if err != nil || rec.Inserted {
		t.Fatalf("unchanged create must dedupe: rec=%+v err=%v", rec, err)
	}
	del, err := st.RecordEvent(ctx, BranchEvent{Repo: "owner/demo.git", Branch: "fix/x", Head: "h1", Kind: KindDelete, Source: SourceWebhook, ExternalID: "delivery-2"})
	if err != nil || !del.Inserted || del.Event.Kind != KindDelete {
		t.Fatalf("delete rec=%+v err=%v", del, err)
	}
	// Same-name recreate: raw create after delete is normalized, and the old
	// manifest incarnation is invalidated.
	rec, err = st.RecordEvent(ctx, BranchEvent{Repo: "owner/demo.git", Branch: "fix/x", Head: "h2", Kind: KindCreate, Source: SourcePoll})
	if err != nil || !rec.Inserted || rec.Event.Kind != KindRecreate {
		t.Fatalf("recreate rec=%+v err=%v", rec, err)
	}
	if rec.InvalidatedManifests != 1 {
		t.Fatalf("invalidated=%d want 1", rec.InvalidatedManifests)
	}
	if rows, _ := st.ActiveManifestRows(ctx, "owner/demo.git", "fix/x"); len(rows) != 0 {
		t.Fatalf("old manifest still active after recreate: %v", rows)
	}
}

func TestDiffLiveHeads(t *testing.T) {
	now := fixedNow()
	live := map[string]string{
		"refs/heads/same":    "s1",
		"refs/heads/moved":   "m2",
		"refs/heads/fresh":   "f1",
		"refs/heads/back":    "b2",
		"refs/heads/still":   "x1",
		"refs/heads/gone":    "",
		"refs/heads/unknown": "",
	}
	latest := map[string]EventState{
		"same":  {LatestKind: KindCreate, LatestHead: "s1"},
		"moved": {LatestKind: KindCreate, LatestHead: "m1"},
		"back":  {LatestKind: KindDelete, LatestHead: "b1"},
		"still": {LatestKind: KindDelete, LatestHead: "x1"}, // live again without create: recreate
		"gone":  {LatestKind: KindCreate, LatestHead: "g1"},
	}
	events := DiffLiveHeads("owner/demo.git", live, latest, now)
	got := map[string]string{}
	for _, e := range events {
		got[e.Branch] = e.Kind
		if e.Source != SourcePoll || !e.ObservedAt.Equal(now) {
			t.Fatalf("bad poll event: %+v", e)
		}
	}
	want := map[string]string{"moved": KindCreate, "fresh": KindCreate, "back": KindRecreate, "still": KindRecreate, "gone": KindDelete}
	for branch, kind := range want {
		if got[branch] != kind {
			t.Fatalf("%s kind=%q want %q (all=%v)", branch, got[branch], kind, got)
		}
	}
	if _, ok := got["same"]; ok {
		t.Fatalf("unchanged head emitted an event: %v", got)
	}
}
