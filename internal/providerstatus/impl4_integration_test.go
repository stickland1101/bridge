package providerstatus

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credevents"
	_ "modernc.org/sqlite"
)

// TestImpl4DualWriteQueryRetentionCoexist is the impl4 integration proof:
// on one physical bridge.db (bridgedb schema v3 in beta), the impl2
// provider-status dual-write (JSON file stays authoritative, DB mirrors it)
// and the impl3 cred/log events query surface coexist — query filtering and
// dual-limit retention operate only on cred_events and never disturb the
// mirrored provider_status current state.
func TestImpl4DualWriteQueryRetentionCoexist(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "provider-status.d", "colab-lab.json")
	dbPath := filepath.Join(dir, "state", "bridge.db")
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	// --- impl2: dual-write -------------------------------------------------
	w := NewWriter(Options{
		Path: statusPath, DBPath: dbPath,
		Now: func() time.Time { return now },
	})
	ctx := context.Background()
	st := sampleStatus("colab-lab", 1796497955)
	if err := w.Write(ctx, st); err != nil {
		t.Fatalf("dual Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("writer close: %v", err)
	}

	loaded, err := LoadFile(statusPath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if len(loaded.Backends) != len(st.Backends) {
		t.Fatalf("JSON backends=%d want %d", len(loaded.Backends), len(st.Backends))
	}

	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Dual-write consistency: every JSON backend has a DB current-state row
	// with the same state/health/load/sessions/instance.
	byBackend := map[string]bool{}
	rows, err := db.Query(`SELECT backend,state,health_ok,load,sessions_active,instance_id FROM provider_status ORDER BY backend`)
	if err != nil {
		t.Fatal(err)
	}
	type prow struct {
		backend, state, instance string
		health                   int
		load                     float64
		active                   int
	}
	var dbRows []prow
	for rows.Next() {
		var r prow
		if err := rows.Scan(&r.backend, &r.state, &r.health, &r.load, &r.active, &r.instance); err != nil {
			t.Fatal(err)
		}
		dbRows = append(dbRows, r)
		byBackend[r.backend] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(dbRows) != len(st.Backends) {
		t.Fatalf("DB provider_status rows=%d want %d (%v)", len(dbRows), len(st.Backends), dbRows)
	}
	for _, b := range st.Backends {
		if !byBackend[b.Name] {
			t.Fatalf("backend %s missing in DB mirror", b.Name)
		}
	}
	// Lifecycle/state mirror events landed in the generic events table.
	var psEvents int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind LIKE 'provider_status%'`).Scan(&psEvents); err != nil {
		t.Fatal(err)
	}
	if psEvents == 0 {
		t.Fatal("no provider_status events mirrored into events table")
	}
	db.Close()

	// --- impl3: query surface on the SAME file -----------------------------
	base := now.UnixMilli()
	cstore, err := credevents.Open(ctx, credevents.Options{
		Path: dbPath,
		Now:  func() time.Time { return time.UnixMilli(base).UTC() },
	})
	if err != nil {
		t.Fatalf("credevents open same db: %v", err)
	}
	defer cstore.Close()
	seed := []credevents.Event{
		{TS: base, Event: "use.git", Actor: "lane", Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/main", Entry: "gh", Decision: "deny", Code: "protected-ref", Result: "denied", Reason: "ref-denied"},
		{TS: base + 1000, Event: "use.git", Actor: "lane", Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/fix/x", Entry: "gh", Decision: "allow", Result: "ok"},
		{TS: base + 2000, Event: "use.git", Actor: "lane", Lane: "lane-b", Repo: "acme/other", Ref: "refs/heads/main", Entry: "gh", Decision: "deny", Code: "protected-ref", Result: "denied", Reason: "ref-denied"},
		{TS: base + 3000, Event: "use.git", Actor: "lane", Lane: "lane-a", Repo: "acme/other", Ref: "refs/heads/main", Entry: "aws", Decision: "deny", Code: "repo-denied", Result: "denied", Reason: "repo-not-allowed"},
	}
	for i, e := range seed {
		if _, err := cstore.AppendEvent(ctx, e); err != nil {
			t.Fatalf("seed cred event %d: %v", i, err)
		}
	}
	cases := []struct {
		name string
		q    credevents.EventQuery
		want int
	}{
		{"lane+repo+ref+deny", credevents.EventQuery{Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/main", Decision: "deny"}, 1},
		{"ref-only", credevents.EventQuery{Ref: "refs/heads/main"}, 3},
		{"allow", credevents.EventQuery{Decision: "allow"}, 1},
		{"window", credevents.EventQuery{SinceMS: base + 1000, UntilMS: base + 2000}, 2},
		{"no-match", credevents.EventQuery{Ref: "refs/heads/nope"}, 0},
	}
	for _, tc := range cases {
		got, err := cstore.QueryEvents(ctx, tc.q)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got) != tc.want {
			t.Fatalf("%s: got %d want %d", tc.name, len(got), tc.want)
		}
	}
	if _, err := cstore.QueryEvents(ctx, credevents.EventQuery{SinceMS: base + 10, UntilMS: base}); err == nil {
		t.Fatal("until<since accepted")
	}

	// --- impl3 retention: dual limit, dry-run first ------------------------
	dry, err := cstore.PruneEvents(ctx, credevents.RetentionPolicy{MaxRows: 2, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if dry.DeletedTotal != 2 || dry.Remaining != 2 || !dry.DryRun {
		t.Fatalf("dry-run prune = %+v want deleted_total=2 remaining=2 dry_run", dry)
	}
	if got, _ := cstore.QueryEvents(ctx, credevents.EventQuery{Limit: 10}); len(got) != 4 {
		t.Fatalf("dry-run deleted rows: %d", len(got))
	}
	res, err := cstore.PruneEvents(ctx, credevents.RetentionPolicy{MaxRows: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.DeletedTotal != 2 || res.Remaining != 2 {
		t.Fatalf("prune = %+v want deleted_total=2 remaining=2", res)
	}
	kept, err := cstore.QueryEvents(ctx, credevents.EventQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 || kept[0].TS != base+3000 || kept[1].TS != base+2000 {
		t.Fatalf("kept=%+v want newest two (ts+3000,+2000)", kept)
	}
	if err := cstore.Close(); err != nil {
		t.Fatal(err)
	}

	// Retention is scoped to cred_events: provider_status mirror survives.
	db2, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var psRows, psEventsAfter int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM provider_status`).Scan(&psRows); err != nil {
		t.Fatal(err)
	}
	if err := db2.QueryRow(`SELECT COUNT(*) FROM events WHERE kind LIKE 'provider_status%'`).Scan(&psEventsAfter); err != nil {
		t.Fatal(err)
	}
	if psRows != len(st.Backends) || psEventsAfter != psEvents {
		t.Fatalf("after cred prune: provider_status=%d (want %d) ps_events=%d (want %d)",
			psRows, len(st.Backends), psEventsAfter, psEvents)
	}

	// --- impl3 missing-DB contract on the integrated tree ------------------
	missing := filepath.Join(dir, "nope", "bridge.db")
	mstore, existed, err := credevents.OpenForQuery(ctx, credevents.Options{Path: missing})
	if err != nil || existed || mstore != nil {
		t.Fatalf("OpenForQuery missing = (%v,%v,%v)", mstore, existed, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("OpenForQuery created missing db file (stat err=%v)", err)
	}
}
