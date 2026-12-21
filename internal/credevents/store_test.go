package credevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T, now time.Time) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(context.Background(), Options{Path: path, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

func TestOpenCreatesMissingDBAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "bridge.db")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("test precondition: db exists")
	}
	st, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("Open missing DB: %v", err)
	}
	if st.DegradedReason() != "" {
		t.Fatalf("unexpected degraded: %s", st.DegradedReason())
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		t.Fatalf("db not created: %v", err)
	}
	if h := st.Health(context.Background()); h["cred_schema_version"] != int64(CredSchemaVersion) {
		t.Fatalf("health after open = %+v", h)
	}
	var uv int
	if err := st.db.QueryRow(`PRAGMA user_version`).Scan(&uv); err != nil || uv != CredSchemaVersion {
		t.Fatalf("user_version = %d err=%v, want %d", uv, err, CredSchemaVersion)
	}
	if _, err := st.AppendEvent(context.Background(), Event{Event: "use.git", Decision: "allow", Repo: "a/b"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	_ = st.Close()

	// Reopen: migration must be idempotent and data preserved.
	st2, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	evs, err := st2.QueryEvents(context.Background(), EventQuery{Repo: "a/b"})
	if err != nil {
		t.Fatalf("query after reopen: %v", err)
	}
	if len(evs) != 1 || evs[0].Event != "use.git" {
		t.Fatalf("events after reopen = %+v", evs)
	}
	// A schema with no credential columns only: no token/secret columns.
	assertNoSecretColumns(t, st2)
}

func assertNoSecretColumns(t *testing.T, st *Store) {
	t.Helper()
	for _, table := range []string{"cred_events", "cred_capabilities"} {
		rows, err := st.db.Query(`PRAGMA table_info(` + table + `)`)
		if err != nil {
			t.Fatalf("table_info %s: %v", table, err)
		}
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull, pk int
			var dflt any
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			low := strings.ToLower(name)
			for _, bad := range []string{"token", "secret", "hash", "password", "private", "cipher"} {
				if strings.Contains(low, bad) {
					t.Fatalf("%s has forbidden credential column %q", table, name)
				}
			}
		}
		_ = rows.Close()
	}
}

func TestAppendQueryEventsAndSanitize(t *testing.T) {
	now := time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)
	st, path := openTemp(t, now)
	ctx := context.Background()

	token := "cbt" + "_AbCdEfGh_1234567890"
	ghp := "ghp" + "_0123456789abcdefghijABCDEFGHIJklmn"
	urlSecret := "https://" + "alice:sup3rsecret@" + "github.com/acme/repo.git"
	ev, err := st.AppendEvent(ctx, Event{
		Actor: "lane", Event: "use.git", Entry: "gh", Trace: "tr-1", Lane: "lane-a",
		Lease: "lease-a", Repo: "acme/repo", Ref: "refs/heads/fix/x", Op: "push",
		Decision: "deny", Code: "ref-denied", Result: "denied",
		Detail: "token=" + token + " ghp=" + ghp + " u=" + urlSecret,
	})
	if err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if ev.ID == 0 || ev.EventID == "" {
		t.Fatalf("missing id: %+v", ev)
	}
	for _, bad := range []string{token, ghp, "sup3rsecret"} {
		if strings.Contains(ev.Detail, bad) {
			t.Fatalf("detail leaked %q: %s", bad, ev.Detail)
		}
	}
	if !strings.Contains(ev.Detail, "[redacted]") {
		t.Fatalf("detail was not redacted: %s", ev.Detail)
	}

	// Idempotent event_id replay.
	ev2, err := st.AppendEvent(ctx, Event{EventID: ev.EventID, Event: "use.git", Decision: "deny", Repo: "acme/repo"})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if ev2.ID != ev.ID {
		t.Fatalf("replay id = %d want %d", ev2.ID, ev.ID)
	}

	// More events across decisions/times for filters and stats.
	now = now.Add(time.Second)
	st.SetClock(func() time.Time { return now })
	for i, e := range []Event{
		{Event: "use.git", Entry: "gh", Trace: "tr-1", Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/beta", Op: "push", Decision: "allow", Code: "", Result: "ok"},
		{Event: "deny", Entry: "gh", Trace: "tr-2", Lane: "lane-b", Lease: "lease-b", Repo: "acme/other", Ref: "refs/heads/main", Op: "push", Decision: "deny", Code: "protected-ref", Result: "denied", Reason: "ref-denied"},
		{Event: "cap.renew", Capability: "0123456789ab", Lane: "lane-b", Lease: "lease-b", Decision: "deny", Code: "renew-too-soon", Result: "denied"},
	} {
		now = now.Add(time.Second)
		e.Actor = "lane"
		if _, err := st.AppendEvent(ctx, e); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	// Missing event is invalid.
	if _, err := st.AppendEvent(ctx, Event{Actor: "lane"}); err == nil {
		t.Fatal("AppendEvent without event succeeded")
	}

	denied, err := st.QueryEvents(ctx, EventQuery{Decision: "deny", Code: "ref-denied", Trace: "tr-1"})
	if err != nil || len(denied) != 1 {
		t.Fatalf("filtered deny = %+v err=%v", denied, err)
	}
	if denied[0].Repo != "acme/repo" || denied[0].Ref != "refs/heads/fix/x" {
		t.Fatalf("repo/ref not persisted: %+v", denied[0])
	}
	all, err := st.QueryEvents(ctx, EventQuery{Limit: 10})
	if err != nil || len(all) != 4 {
		t.Fatalf("all events len=%d err=%v", len(all), err)
	}
	// Newest first.
	if all[0].Event != "cap.renew" {
		t.Fatalf("ordering newest-first: %+v", all)
	}

	// Raw DB/WAL must not contain any original secret literal.
	raw := readDBFamily(t, path)
	for _, bad := range []string{token, ghp, "sup3rsecret"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Fatalf("database bytes contain secret %q", bad)
		}
	}

	// Denial distribution.
	ds, err := st.DenialStats(ctx, now.Add(-time.Minute).UnixMilli(), 10)
	if err != nil {
		t.Fatalf("DenialStats: %v", err)
	}
	if ds.Total != 4 || ds.Allowed != 1 || ds.Denied != 3 {
		t.Fatalf("totals = %+v", ds)
	}
	if !hasBucket(ds.ByCode, "ref-denied", 1) || !hasBucket(ds.ByCode, "protected-ref", 1) || !hasBucket(ds.ByCode, "renew-too-soon", 1) {
		t.Fatalf("ByCode = %+v", ds.ByCode)
	}
	if !hasBucket(ds.ByEntry, "gh", 2) || !hasBucket(ds.ByRepo, "acme/repo", 1) || !hasBucket(ds.ByLane, "lane-b", 2) {
		t.Fatalf("buckets entry=%+v repo=%+v lane=%+v", ds.ByEntry, ds.ByRepo, ds.ByLane)
	}
	// Since filter excludes old rows.
	ds2, err := st.DenialStats(ctx, all[0].TS, 10)
	if err != nil || ds2.Denied != 1 {
		t.Fatalf("since-filtered stats = %+v err=%v", ds2, err)
	}
}

func hasBucket(bs []Bucket, key string, count int64) bool {
	for _, b := range bs {
		if b.Key == key && b.Count == count {
			return true
		}
	}
	return false
}

func readDBFamily(t *testing.T, path string) []byte {
	t.Helper()
	var out []byte
	matches, _ := filepath.Glob(path + "*")
	for _, m := range matches {
		b, _ := os.ReadFile(m)
		out = append(out, b...)
	}
	return out
}

func TestCapabilitiesUpsertQueryAndRenewalHealth(t *testing.T) {
	now := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	st, path := openTemp(t, now)
	ctx := context.Background()

	exp := now.Add(30 * time.Minute)
	c1 := CapabilityRecord{
		ID: "aaaaaaaaaaaa", Kind: "git", Status: "active",
		Entries: []string{"gh"}, Ops: []string{"fetch", "push"},
		RefAllow: []string{"refs/heads/fix/*"}, RefDeny: []string{"refs/heads/main"},
		Repo: "acme/repo", Trace: "tr-1", Session: "s1", Lane: "lane-a", Lease: "lease-a",
		Backend: "remote", DerivedFrom: "bbbbbbbbbbbb",
		IssuedAtMS: now.UnixMilli(), ExpiresAtMS: exp.UnixMilli(), MaxExpiresAtMS: now.Add(2 * time.Hour).UnixMilli(),
		RenewCount: 1, LastRenewAtMS: now.UnixMilli(), RenewIntervalS: 60, MaxRenews: 3,
	}
	if err := st.UpsertCapability(ctx, c1); err != nil {
		t.Fatalf("UpsertCapability: %v", err)
	}
	got, err := st.GetCapability(ctx, c1.ID)
	if err != nil {
		t.Fatalf("GetCapability: %v", err)
	}
	if got.Repo != c1.Repo || len(got.Ops) != 2 || got.RefAllow[0] != "refs/heads/fix/*" || got.RenewCount != 1 || got.MaxRenews != 3 {
		t.Fatalf("capability roundtrip = %+v", got)
	}
	// Update same id (upsert current state).
	c1.Status = "revoked"
	c1.RevokedAtMS = now.Add(time.Minute).UnixMilli()
	c1.RevokeReason = "lease-end"
	c1.RenewCount = 2
	if err := st.UpsertCapability(ctx, c1); err != nil {
		t.Fatalf("UpsertCapability update: %v", err)
	}
	got, _ = st.GetCapability(ctx, c1.ID)
	if got.Status != "revoked" || got.RenewCount != 2 || got.RevokeReason != "lease-end" {
		t.Fatalf("updated capability = %+v", got)
	}

	// Additional rows for health buckets.
	recs := []CapabilityRecord{
		{ID: "cccccccccccc", Status: "active", Repo: "acme/repo", Lane: "lane-b", Lease: "lease-b",
			IssuedAtMS: now.UnixMilli(), ExpiresAtMS: now.Add(10 * time.Minute).UnixMilli(),
			RenewCount: 3, MaxRenews: 3, RenewIntervalS: 60},
		{ID: "dddddddddddd", Status: "active", Repo: "acme/other",
			IssuedAtMS: now.Add(-time.Hour).UnixMilli(), ExpiresAtMS: now.Add(-time.Minute).UnixMilli(), RenewCount: 1},
		{ID: "eeeeeeeeeeee", Status: "revoked", Repo: "acme/other", IssuedAtMS: now.Add(-time.Hour).UnixMilli(),
			ExpiresAtMS: now.Add(time.Hour).UnixMilli(), RevokedAtMS: now.UnixMilli(), RevokeReason: "admin"},
	}
	for _, r := range recs {
		if err := st.UpsertCapability(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	// Failed renewal events in the last 24h.
	for i := 0; i < 2; i++ {
		if _, err := st.AppendEvent(ctx, Event{Event: "cap.renew", Decision: "deny", Code: "renew-too-soon", Result: "denied", Lease: "lease-b", Lane: "lane-b", Capability: "cccccccccccc"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AppendEvent(ctx, Event{Event: "cap.renew", Decision: "deny", Code: "renew-cap-reached", Result: "denied"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(ctx, Event{Event: "cap.renew", Decision: "deny", Code: "old", Result: "denied", TS: now.Add(-48 * time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}

	h, err := st.RenewalHealth(ctx, now.UnixMilli(), int64(time.Hour/time.Millisecond))
	if err != nil {
		t.Fatalf("RenewalHealth: %v", err)
	}
	if h.Total != 4 || h.Active != 1 || h.Expired != 1 || h.Revoked != 2 {
		t.Fatalf("health counts = %+v", h)
	}
	if h.ExpiringSoon != 1 || h.LeaseScoped != 2 || h.RenewalsTotal != 6 || h.NearMaxRenews != 1 {
		t.Fatalf("health metrics = %+v", h)
	}
	if h.FailedRenews != 3 || !hasBucket(h.FailedRenewCodes, "renew-too-soon", 2) || !hasBucket(h.FailedRenewCodes, "renew-cap-reached", 1) {
		t.Fatalf("failed renews = %+v", h)
	}
	if h.LastRenewAtMS != now.UnixMilli() {
		t.Fatalf("last renew = %d", h.LastRenewAtMS)
	}

	// QueryCapabilities filters.
	active, err := st.QueryCapabilities(ctx, CapabilityQuery{Status: "active", Lane: "lane-b"})
	if err != nil || len(active) != 1 || active[0].ID != "cccccccccccc" {
		t.Fatalf("QueryCapabilities = %+v err=%v", active, err)
	}
	if _, err := st.GetCapability(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing capability err = %v", err)
	}
	// Raw DB stores no token-hash column/data. Also invalid arrays.
	if err := st.UpsertCapability(ctx, CapabilityRecord{ID: "ffffffffffff", Entries: []string{strings.Repeat("x", maxMetadataBytes)}}); err == nil {
		t.Fatal("oversized metadata accepted")
	}
	// Overview combines both payloads.
	ov := st.Overview(ctx, now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli(), int64(time.Hour/time.Millisecond))
	if !ov.OK || ov.Denials.Denied != 3 || ov.Renewals.Total != 4 {
		t.Fatalf("Overview = %+v", ov)
	}
	raw := readDBFamily(t, path)
	if bytes.Contains(raw, []byte(c1.Repo)) == false {
		// Sanity: data actually hit the db family (never assert a secret here).
		t.Fatal("repo metadata missing from raw db")
	}
}

func TestSinkSpoolsWhenDBUnavailableAndReplays(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(blocker, "bridge.db") // parent is a file: Open must fail
	spool := filepath.Join(dir, "spool", "cred-events-spool.jsonl")
	sink := OpenSink(Options{Path: dbPath, Spool: spool})
	defer sink.Close()
	if sink.Store() != nil {
		t.Fatal("Open unexpectedly succeeded against a file parent")
	}
	ctx := context.Background()
	if err := sink.WriteEvent(ctx, Event{
		Event: "use.git", Decision: "deny", Code: "ref-denied",
		Detail: "token cbt" + "_AbCdEfGh_1234567890", Repo: "acme/repo", Ref: "refs/heads/main",
	}); err != nil {
		t.Fatalf("WriteEvent to spool: %v", err)
	}
	if err := sink.WriteCapability(ctx, CapabilityRecord{
		ID: "aaaaaaaaaaaa", Repo: "acme/repo", Lease: "lease-a", Lane: "lane-a",
		Entries: []string{"gh"}, Ops: []string{"fetch"}, Status: "active",
	}); err != nil {
		t.Fatalf("WriteCapability to spool: %v", err)
	}
	fi, err := os.Stat(spool)
	if err != nil {
		t.Fatalf("spool missing: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("spool mode = %04o", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(spool)
	if bytes.Contains(raw, []byte("cbt"+"_AbCdEfGh_1234567890")) {
		t.Fatal("spool contains plaintext token")
	}
	if h := sink.Health(); h["spooled"] != int64(2) {
		t.Fatalf("health spooled = %+v", h)
	}

	// DB peer becomes available: replace blocker file with a directory.
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	n, err := sink.Flush(ctx)
	if err != nil || n != 2 {
		t.Fatalf("Flush = %d, %v", n, err)
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Fatalf("spool not removed after replay: %v", err)
	}
	if h := sink.Health(); h["spooled"] != int64(0) || h["db_available"] != true {
		t.Fatalf("health after replay = %+v", h)
	}
	st := sink.Store()
	evs, err := st.QueryEvents(ctx, EventQuery{Decision: "deny", Code: "ref-denied"})
	if err != nil || len(evs) != 1 || evs[0].Repo != "acme/repo" || evs[0].Ref != "refs/heads/main" {
		t.Fatalf("replayed events = %+v err=%v", evs, err)
	}
	cap, err := st.GetCapability(ctx, "aaaaaaaaaaaa")
	if err != nil || cap.Lease != "lease-a" || len(cap.Ops) != 1 {
		t.Fatalf("replayed capability = %+v err=%v", cap, err)
	}

	// Same spooled EventID replays idempotently even if a crash left it behind.
	dup := Event{EventID: evs[0].EventID, Event: "use.git", Decision: "deny", Code: "ref-denied"}
	if _, err := st.AppendEvent(ctx, dup); err != nil {
		t.Fatal(err)
	}
	after, _ := st.QueryEvents(ctx, EventQuery{Code: "ref-denied"})
	if len(after) != 1 {
		t.Fatalf("duplicate EventID created %d rows", len(after))
	}
}

func TestSinkFlushKeepsUnappliedRowsAndHandlesClosed(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	spool := filepath.Join(dir, "spool.jsonl")
	// Write one valid and one malformed line; Flush applies the valid one then
	// preserves the malformed line (and anything after it) instead of dropping.
	ev := Event{EventID: "ev-fixed", Event: "use.git", Decision: "allow", Actor: "lane"}
	line, _ := json.Marshal(spoolEntry{Version: 1, Type: "event", Event: &ev})
	if err := os.WriteFile(spool, append(append(line, '\n'), []byte("{bad json\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	sink := OpenSink(Options{Path: dbPath, Spool: spool})
	n, err := sink.Flush(context.Background())
	if err == nil || n != 1 {
		t.Fatalf("Flush partial = %d, err=%v", n, err)
	}
	raw, _ := os.ReadFile(spool)
	if !strings.Contains(string(raw), "{bad json") {
		t.Fatalf("unapplied row lost: %q", raw)
	}
	// The applied row is in the DB and not duplicated in the spool.
	if bytes.Contains(raw, []byte("ev-fixed")) {
		t.Fatalf("applied row kept in spool: %q", raw)
	}
	_ = sink.Close()
	if err := sink.WriteEvent(context.Background(), Event{Event: "x"}); err == nil {
		t.Fatal("WriteEvent on closed sink succeeded")
	}
}

func TestOpenNewerCredSchemaDegradesReadOnly(t *testing.T) {
	now := time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(context.Background(), Options{Path: path, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(context.Background(), Event{Event: "use.git", Decision: "allow", Repo: "kept/repo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO cred_schema_migrations(version,name,checksum,applied_at,applied_by) VALUES(99,'future','x',1,'test')`); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// Newer domain schema must not fail startup: read-only degraded store.
	ro, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("Open newer schema: %v", err)
	}
	defer ro.Close()
	if ro.DegradedReason() != "schema_newer" || !strings.HasPrefix(ro.Health(context.Background())["degraded_reason"].(string), "schema_newer") {
		t.Fatalf("degraded reason = %q health=%+v", ro.DegradedReason(), ro.Health(context.Background()))
	}
	evs, err := ro.QueryEvents(context.Background(), EventQuery{Repo: "kept/repo"})
	if err != nil || len(evs) != 1 {
		t.Fatalf("read query in degraded mode = %+v err=%v", evs, err)
	}
	if _, err := ro.AppendEvent(context.Background(), Event{Event: "use.git", Decision: "allow"}); !errors.Is(err, ErrDegraded) {
		t.Fatalf("write in degraded mode err = %v", err)
	}
	if err := ro.UpsertCapability(context.Background(), CapabilityRecord{ID: "aaaaaaaaaaaa"}); !errors.Is(err, ErrDegraded) {
		t.Fatalf("capability write in degraded mode err = %v", err)
	}
}
