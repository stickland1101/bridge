package credevents

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Impl3 query surface: lane/repo/ref/allow-deny/time filters, denial
// distribution scoped by lane/repo/ref, dual-limit retention, missing-DB
// empty state, and the no-plaintext-secret table assertion.

func seedQueryEvents(t *testing.T, st *Store, base int64) {
	t.Helper()
	ctx := context.Background()
	rows := []Event{
		{TS: base, Event: "use.git", Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/main", Entry: "gh", Decision: "deny", Code: "protected-ref", Result: "denied", Reason: "ref-denied"},
		{TS: base + 1000, Event: "use.git", Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/fix/x", Entry: "gh", Decision: "allow", Result: "ok"},
		{TS: base + 2000, Event: "use.git", Lane: "lane-b", Repo: "acme/other", Ref: "refs/heads/main", Entry: "gh", Decision: "deny", Code: "protected-ref", Result: "denied", Reason: "ref-denied"},
		{TS: base + 3000, Event: "use.git", Lane: "lane-a", Repo: "acme/other", Ref: "refs/heads/main", Entry: "aws", Decision: "deny", Code: "repo-denied", Result: "denied", Reason: "repo-not-allowed"},
	}
	for i, e := range rows {
		e.Actor = "lane"
		if _, err := st.AppendEvent(ctx, e); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
}

func TestQueryEventsRefLaneRepoDecisionTimeFilters(t *testing.T) {
	base := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC).UnixMilli()
	st, _ := openTemp(t, time.UnixMilli(base).UTC())
	seedQueryEvents(t, st, base)
	ctx := context.Background()

	cases := []struct {
		name string
		q    EventQuery
		want int
	}{
		{"ref", EventQuery{Ref: "refs/heads/main"}, 3},
		{"lane+repo+ref+deny", EventQuery{Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/main", Decision: "deny"}, 1},
		{"allow-only-via-decision", EventQuery{Decision: "allow"}, 1},
		{"deny", EventQuery{Decision: "deny"}, 3},
		{"time-window", EventQuery{SinceMS: base + 1000, UntilMS: base + 2000}, 2},
		{"until-excludes-later", EventQuery{UntilMS: base}, 1},
		{"no-match", EventQuery{Ref: "refs/heads/nope"}, 0},
	}
	for _, tc := range cases {
		got, err := st.QueryEvents(ctx, tc.q)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got) != tc.want {
			t.Fatalf("%s: got %d want %d (%+v)", tc.name, len(got), tc.want, got)
		}
	}
	if _, err := st.QueryEvents(ctx, EventQuery{SinceMS: base + 10, UntilMS: base}); err == nil {
		t.Fatal("until<since accepted")
	}
	// v2 migration index exists and schema version advanced.
	if h := st.Health(ctx); h["cred_schema_version"] != int64(CredSchemaVersion) || CredSchemaVersion != 5 {
		t.Fatalf("schema version = %+v (const %d)", h, CredSchemaVersion)
	}
	var idxName string
	err := st.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name='idx_cred_events_repo_ref'`).Scan(&idxName)
	if err != nil || idxName == "" {
		t.Fatalf("repo_ref index missing: %v", err)
	}
}

func TestDenialStatsForScopedByLaneRepoRef(t *testing.T) {
	base := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC).UnixMilli()
	st, _ := openTemp(t, time.UnixMilli(base).UTC())
	seedQueryEvents(t, st, base)
	ctx := context.Background()

	// Unscoped: 3 denials all on main ref; fix/x row is allowed so absent.
	all, err := st.DenialStatsFor(ctx, DenialQuery{SinceMS: base - 1})
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 4 || all.Allowed != 1 || all.Denied != 3 {
		t.Fatalf("unscoped totals = %+v", all)
	}
	if !hasBucket(all.ByRef, "refs/heads/main", 3) || hasBucket(all.ByRef, "refs/heads/fix/x", 1) {
		t.Fatalf("ByRef = %+v", all.ByRef)
	}
	if !hasBucket(all.ByCode, "protected-ref", 2) || !hasBucket(all.ByRepo, "acme/other", 2) {
		t.Fatalf("ByCode/ByRepo = %+v %+v", all.ByCode, all.ByRepo)
	}

	// Scoped to lane-a + acme/repo + main: exactly 1 deny in scope.
	scoped, err := st.DenialStatsFor(ctx, DenialQuery{
		SinceMS: base - 1, Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if scoped.Total != 1 || scoped.Denied != 1 || scoped.Allowed != 0 {
		t.Fatalf("scoped totals = %+v", scoped)
	}
	if !hasBucket(scoped.ByRef, "refs/heads/main", 1) || !hasBucket(scoped.ByLane, "lane-a", 1) {
		t.Fatalf("scoped buckets ref=%+v lane=%+v", scoped.ByRef, scoped.ByLane)
	}
	if len(scoped.Recent) != 1 || scoped.Recent[0].Code != "protected-ref" {
		t.Fatalf("scoped recent = %+v", scoped.Recent)
	}

	// Until bound excludes the third row (base+3000).
	win, err := st.DenialStatsFor(ctx, DenialQuery{SinceMS: base - 1, UntilMS: base + 2000})
	if err != nil {
		t.Fatal(err)
	}
	if win.Total != 3 || win.Denied != 2 {
		t.Fatalf("window totals = %+v", win)
	}
	if _, err := st.DenialStatsFor(ctx, DenialQuery{SinceMS: base + 5, UntilMS: base}); err == nil {
		t.Fatal("until<since accepted in DenialStatsFor")
	}
	// Legacy signature still works and now carries ByRef.
	legacy, err := st.DenialStats(ctx, base-1, 5)
	if err != nil || legacy.Denied != 3 || !hasBucket(legacy.ByRef, "refs/heads/main", 3) {
		t.Fatalf("legacy DenialStats = %+v err=%v", legacy, err)
	}
}

func TestPruneEventsDualLimitRetention(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st, _ := openTemp(t, base)
	ctx := context.Background()
	// 5 rows: ages (relative to base) 100d, 91d, 10d, 1d, 1d.
	for i, ageDays := range []int{100, 91, 10, 1, 1} {
		_, err := st.AppendEvent(ctx, Event{
			TS:    base.Add(-time.Duration(ageDays) * 24 * time.Hour).UnixMilli(),
			Event: "use.git", Actor: "lane", Decision: "deny", Code: "x",
			Detail: strings.Repeat("r", i+1),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Dry-run with 90d age + cap 2: would delete 2 by age, then 1 by cap.
	dry, err := st.PruneEvents(ctx, RetentionPolicy{
		MaxAgeMS: DefaultRetentionMaxAgeMS, MaxRows: 2, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dry.DeletedByAge != 2 || dry.DeletedByCap != 1 || dry.DeletedTotal != 3 || dry.Remaining != 2 || !dry.DryRun {
		t.Fatalf("dry prune = %+v", dry)
	}
	if got, _ := st.QueryEvents(ctx, EventQuery{Limit: 10}); len(got) != 5 {
		t.Fatalf("dry-run deleted rows: %d left", len(got))
	}
	// Real run: same numbers, 2 newest (1d) rows survive.
	res, err := st.PruneEvents(ctx, RetentionPolicy{
		MaxAgeMS: DefaultRetentionMaxAgeMS, MaxRows: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.DeletedByAge != 2 || res.DeletedByCap != 1 || res.Remaining != 2 {
		t.Fatalf("prune = %+v", res)
	}
	left, err := st.QueryEvents(ctx, EventQuery{Limit: 10})
	if err != nil || len(left) != 2 {
		t.Fatalf("left = %+v err=%v", left, err)
	}
	for _, e := range left {
		if e.TS < base.Add(-24*time.Hour).UnixMilli()-1 {
			t.Fatalf("old row survived prune: %+v (base %d)", e, base.UnixMilli())
		}
	}
	// Idempotent: second run deletes nothing. Zero limits = no-op.
	res2, err := st.PruneEvents(ctx, RetentionPolicy{MaxAgeMS: DefaultRetentionMaxAgeMS, MaxRows: 2})
	if err != nil || res2.DeletedTotal != 0 {
		t.Fatalf("second prune = %+v err=%v", res2, err)
	}
	noop, err := st.PruneEvents(ctx, RetentionPolicy{})
	if err != nil || noop.DeletedTotal != 0 || noop.Remaining != 2 {
		t.Fatalf("zero-policy prune = %+v err=%v", noop, err)
	}
	if _, err := st.PruneEvents(ctx, RetentionPolicy{MaxAgeMS: -1}); err == nil {
		t.Fatal("negative retention accepted")
	}
	if DefaultRetentionMaxAgeMS != int64(90*24*time.Hour/time.Millisecond) || DefaultRetentionMaxRows != 1_000_000 {
		t.Fatalf("defaults changed: %d %d", DefaultRetentionMaxAgeMS, DefaultRetentionMaxRows)
	}
}

func TestOpenForQueryMissingDBIsEmptyState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "bridge.db")
	st, existed, err := OpenForQuery(context.Background(), Options{Path: path})
	if err != nil || existed || st != nil {
		t.Fatalf("missing OpenForQuery = st=%v existed=%v err=%v", st, existed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("OpenForQuery created missing DB (stat err=%v)", err)
	}
	if DBExists(path) {
		t.Fatal("DBExists true for missing file")
	}
	empty := EmptyDenialStats(123, 456)
	if empty.Total != 0 || empty.ByRef == nil || empty.ByCode == nil || empty.Recent == nil {
		t.Fatalf("empty stats = %+v", empty)
	}
	// Existing DB opens normally through the query path.
	real, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	_ = real.Close()
	st2, existed, err := OpenForQuery(context.Background(), Options{Path: path})
	if err != nil || !existed || st2 == nil {
		t.Fatalf("existing OpenForQuery = existed=%v err=%v", existed, err)
	}
	defer st2.Close()
	if !DBExists(path) {
		t.Fatal("DBExists false for existing file")
	}
}

// The impl3 acceptance assertion: even when callers (accidentally) put
// secret-looking literals in EVERY event field, the stored table bytes and
// every query result contain none of them, and no secret column exists.
func TestSecretsNeverPersistInCredEventsTable(t *testing.T) {
	now := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC)
	st, path := openTemp(t, now)
	ctx := context.Background()
	fakes := []string{
		"cbt" + "_FakeToken_0123456789abcdef",
		"cbk" + "_FakeKey_0123456789abcdef",
		"ghp" + "_0123456789abcdefghijABCDEFGHIJ",
		"github_pat_" + "11AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"sk-" + "FakeSecret0123456789abcdef",
		"sup3rsecretvalue",
	}
	// Repo plausibly carries a credential-bearing git URL; the storage
	// sanitizer must strip its userinfo password (fakes[5]).
	secretURL := "https://alice:" + fakes[5] + "@github.com/acme/repo.git"
	ev := Event{
		Actor: "lane " + fakes[0], Event: "use.git", Entry: fakes[1],
		Kind: "git " + fakes[2], Capability: fakes[3], Trace: "tr-" + fakes[0],
		Session: fakes[1], Lane: "lane-" + fakes[2], Lease: "lease-" + fakes[3],
		Backend: fakes[4], Repo: secretURL, Ref: "refs/heads/" + fakes[0],
		Op: "push", Scope: fakes[1], GrantType: fakes[2], TargetRef: fakes[3],
		Decision: "deny", Code: "ref-denied " + fakes[4], Result: "denied",
		Reason: "token " + fakes[0], Detail: "u=" + secretURL + " tok=" + fakes[1],
		MetadataJSON: `{"note":"` + fakes[2] + `"}`,
	}
	saved, err := st.AppendEvent(ctx, ev)
	if err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	joined := strings.Join([]string{
		saved.Actor, saved.Entry, saved.Kind, saved.Capability, saved.Trace,
		saved.Session, saved.Lane, saved.Lease, saved.Backend, saved.Repo,
		saved.Ref, saved.Scope, saved.GrantType, saved.TargetRef, saved.Code,
		saved.Reason, saved.Detail, saved.MetadataJSON,
	}, " ")
	for _, bad := range append(fakes, secretURL) {
		if strings.Contains(joined, bad) {
			t.Fatalf("returned event leaks %q: %s", bad, joined)
		}
	}
	// DB main file + WAL/SHM bytes must not contain any planted literal.
	raw := readDBFamily(t, path)
	for _, bad := range fakes {
		if bytes.Contains(raw, []byte(bad)) {
			t.Fatalf("database bytes contain secret %q", bad)
		}
	}
	// Query results are equally clean, and no secret column exists.
	got, err := st.QueryEvents(ctx, EventQuery{Decision: "deny"})
	if err != nil || len(got) != 1 {
		t.Fatalf("query = %+v err=%v", got, err)
	}
	if !strings.Contains(got[0].Detail, "[redacted]") {
		t.Fatalf("detail not redacted: %q", got[0].Detail)
	}
	stats, err := st.DenialStatsFor(ctx, DenialQuery{SinceMS: now.UnixMilli() - 1000})
	if err != nil {
		t.Fatal(err)
	}
	statsJSON := ""
	for _, bs := range [][]Bucket{stats.ByCode, stats.ByReason, stats.ByEntry, stats.ByLane, stats.ByRepo, stats.ByRef} {
		for _, b := range bs {
			statsJSON += b.Key + " "
		}
	}
	for _, bad := range fakes {
		if strings.Contains(statsJSON, bad) {
			t.Fatalf("denial buckets leak %q: %s", bad, statsJSON)
		}
	}
	assertNoSecretColumns(t, st)
}

func TestEventBytesRoundTripAndValidation(t *testing.T) {
	base := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	st, _ := openTemp(t, base)
	ctx := context.Background()
	saved, err := st.AppendEvent(ctx, Event{
		Event: "traffic.git", Actor: "lane", Lane: "lane-a", Repo: "acme/repo",
		Op: "fetch", Decision: "allow", Result: "ok", BytesIn: 123, BytesOut: 4567,
	})
	if err != nil {
		t.Fatalf("AppendEvent with bytes: %v", err)
	}
	if saved.BytesIn != 123 || saved.BytesOut != 4567 {
		t.Fatalf("saved bytes = %+v", saved)
	}
	got, err := st.QueryEvents(ctx, EventQuery{Repo: "acme/repo"})
	if err != nil || len(got) != 1 {
		t.Fatalf("query = %+v err=%v", got, err)
	}
	if got[0].BytesIn != 123 || got[0].BytesOut != 4567 {
		t.Fatalf("round-tripped bytes = %+v", got[0])
	}
	if _, err := st.AppendEvent(ctx, Event{Event: "traffic.git", BytesIn: -1}); err == nil {
		t.Fatal("negative bytes_in accepted")
	}
	if _, err := st.AppendEvent(ctx, Event{Event: "traffic.git", BytesOut: -1}); err == nil {
		t.Fatal("negative bytes_out accepted")
	}
}

func hasTrafficBucket(bs []TrafficBucket, key string, requests, bytesIn, bytesOut int64) bool {
	for _, b := range bs {
		if b.Key == key {
			return b.Requests == requests && b.BytesIn == bytesIn && b.BytesOut == bytesOut
		}
	}
	return false
}

func TestTrafficStatsByRepoAndLane(t *testing.T) {
	base := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC).UnixMilli()
	st, _ := openTemp(t, time.UnixMilli(base).UTC())
	ctx := context.Background()
	for i, e := range []Event{
		{TS: base, Event: "traffic.git", Lane: "lane-a", Repo: "acme/repo", Op: "fetch", BytesIn: 100, BytesOut: 1000},
		{TS: base + 1, Event: "traffic.git", Lane: "lane-a", Repo: "acme/repo", Op: "fetch", BytesIn: 50, BytesOut: 500},
		{TS: base + 2, Event: "traffic.git", Lane: "lane-b", Repo: "acme/repo", Op: "push", BytesIn: 300, BytesOut: 30},
		{TS: base + 3, Event: "traffic.git", Lane: "lane-b", Repo: "acme/other", Op: "fetch", BytesIn: 7, BytesOut: 70},
		// Non-traffic rows carry bytes too, but aggregation is scoped to the
		// traffic event so authorization audit rows can never inflate it.
		{TS: base + 4, Event: "use.git", Lane: "lane-a", Repo: "acme/repo", Decision: "allow", BytesIn: 999, BytesOut: 9999},
	} {
		e.Actor = "lane"
		if _, err := st.AppendEvent(ctx, e); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	all, err := st.TrafficStatsFor(ctx, TrafficQuery{SinceMS: base - 1})
	if err != nil {
		t.Fatal(err)
	}
	// Traffic rows must not inflate the authorization denial totals.
	if denials, err := st.DenialStatsFor(ctx, DenialQuery{SinceMS: base - 1}); err != nil {
		t.Fatal(err)
	} else if denials.Total != 1 || denials.Allowed != 1 || denials.Denied != 0 {
		t.Fatalf("denial totals changed by traffic rows: %+v", denials)
	}
	if all.Requests != 4 || all.BytesIn != 457 || all.BytesOut != 1600 {
		t.Fatalf("totals = %+v", all)
	}
	if !hasTrafficBucket(all.ByRepo, "acme/repo", 3, 450, 1530) ||
		!hasTrafficBucket(all.ByRepo, "acme/other", 1, 7, 70) {
		t.Fatalf("ByRepo = %+v", all.ByRepo)
	}
	if !hasTrafficBucket(all.ByLane, "lane-a", 2, 150, 1500) ||
		!hasTrafficBucket(all.ByLane, "lane-b", 2, 307, 100) {
		t.Fatalf("ByLane = %+v", all.ByLane)
	}

	scoped, err := st.TrafficStatsFor(ctx, TrafficQuery{SinceMS: base - 1, Repo: "acme/other", Lane: "lane-b"})
	if err != nil {
		t.Fatal(err)
	}
	if scoped.Requests != 1 || scoped.BytesIn != 7 || scoped.BytesOut != 70 {
		t.Fatalf("scoped totals = %+v", scoped)
	}
	if !hasTrafficBucket(scoped.ByLane, "lane-b", 1, 7, 70) {
		t.Fatalf("scoped ByLane = %+v", scoped.ByLane)
	}

	byOp, err := st.TrafficStatsFor(ctx, TrafficQuery{SinceMS: base - 1, Op: "push"})
	if err != nil {
		t.Fatal(err)
	}
	if byOp.Requests != 1 || byOp.BytesIn != 300 || byOp.BytesOut != 30 {
		t.Fatalf("op-scoped totals = %+v", byOp)
	}

	window, err := st.TrafficStatsFor(ctx, TrafficQuery{SinceMS: base + 2, UntilMS: base + 3})
	if err != nil {
		t.Fatal(err)
	}
	if window.Requests != 2 || window.BytesOut != 100 {
		t.Fatalf("window totals = %+v", window)
	}
	if _, err := st.TrafficStatsFor(ctx, TrafficQuery{SinceMS: base + 5, UntilMS: base}); err == nil {
		t.Fatal("until<since accepted in TrafficStatsFor")
	}
}

func TestTrafficAttributionCompleteness(t *testing.T) {
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC).UnixMilli()
	st, _ := openTemp(t, time.UnixMilli(base).UTC())
	ctx := context.Background()
	for i, e := range []Event{
		{TS: base, Event: "traffic.git", Lane: "lane-a", Repo: "acme/repo", Op: "fetch", Decision: "allow", BytesOut: 10},
		{TS: base + 1, Event: "traffic.git", Repo: "acme/repo", Op: "fetch", Decision: "deny", BytesOut: 20},
		{TS: base + 2, Event: "traffic.git", Repo: "acme/other", Op: "push", Decision: "deny", BytesOut: 30},
		{TS: base + 3, Event: "traffic.git", Op: "push", Decision: "deny", BytesOut: 40},
	} {
		e.Actor = "lane"
		if _, err := st.AppendEvent(ctx, e); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	got, err := st.TrafficStatsFor(ctx, TrafficQuery{SinceMS: base - 1})
	if err != nil {
		t.Fatal(err)
	}
	if got.Requests != 4 || got.BytesOut != 100 {
		t.Fatalf("totals = %+v", got)
	}
	if got.Attribution.Lane != 1 || got.Attribution.Repo != 3 ||
		got.Attribution.LanePct != 25 || got.Attribution.RepoPct != 75 {
		t.Fatalf("attribution = %+v, want lane=1/4 25%% repo=3/4 75%%", got.Attribution)
	}
}
