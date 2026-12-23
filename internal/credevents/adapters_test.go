package credevents

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

func countLines(b []byte) int {
	n := 0
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) > 0 {
			n++
		}
	}
	return n
}

func TestBrokerAuditDualWriteAndJSONLOff(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	spool := filepath.Join(dir, "spool.jsonl")
	auditPath := filepath.Join(dir, "audit.jsonl")
	sink := OpenSink(Options{Path: dbPath, Spool: spool})
	defer sink.Close()
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(NewBrokerAuditSink(sink))
	ctx := context.Background()
	secret := "cbt" + "_SecretToken_0123456789"
	ts := time.Date(2026, 12, 16, 5, 1, 2, 3, time.UTC).Format(time.RFC3339Nano)
	if err := audit.Write(credbroker.Event{
		TS: ts, Actor: "lane", Event: "use.git", TokenID: "0123456789ab",
		Entry: "gh", Kind: "git", Trace: "tr-1", Session: "s-1", Lane: "lane-a",
		Lease: "lease-a", Backend: "remote", Op: "push", Scope: "refs/heads/fix/x",
		Repo: "acme/repo", Ref: "refs/heads/fix/x", GrantType: "standard",
		TargetRef: "refs/heads/fix/x", Decision: "deny", Code: "ref-denied",
		Result: "denied", Detail: "denied token=" + secret,
	}); err != nil {
		t.Fatalf("audit.Write dual: %v", err)
	}
	rawFile, err := os.ReadFile(auditPath)
	if err != nil || countLines(rawFile) != 1 {
		t.Fatalf("audit.jsonl lines=%d err=%v", countLines(rawFile), err)
	}
	if bytes.Contains(rawFile, []byte(secret)) {
		t.Fatal("audit.jsonl leaked token")
	}
	st := sink.Store()
	if st == nil {
		t.Fatal("sink not on DB")
	}
	evs, err := st.QueryEvents(ctx, EventQuery{Event: "use.git", Code: "ref-denied"})
	if err != nil || len(evs) != 1 {
		t.Fatalf("cred_events rows=%+v err=%v", evs, err)
	}
	got := evs[0]
	if got.Capability != "0123456789ab" || got.Repo != "acme/repo" || got.Ref != "refs/heads/fix/x" ||
		got.Trace != "tr-1" || got.Lane != "lane-a" || got.Reason != "ref-denied" || got.Decision != "deny" {
		t.Fatalf("mapped event = %+v", got)
	}
	if strings.Contains(got.Detail, secret) || got.TS == 0 {
		t.Fatalf("event detail/ts = %q %d", got.Detail, got.TS)
	}
	if strings.Contains(string(rawFile), secret) || bytes.Contains(readDBFamily(t, dbPath), []byte(secret)) {
		t.Fatal("secret landed in audit/db bytes")
	}

	// Cutover: JSONL disabled; new rows go only to cred_events.
	audit.SetFileEnabled(false)
	if err := audit.Write(credbroker.Event{Event: "cap.issue", TokenID: "0123456789ab", Trace: "tr-2",
		Lane: "lane-a", Lease: "lease-a", Repo: "acme/repo", Decision: "allow", Result: "ok"}); err != nil {
		t.Fatalf("audit.Write after jsonl off: %v", err)
	}
	rawAfter, _ := os.ReadFile(auditPath)
	if countLines(rawAfter) != 1 {
		t.Fatalf("audit.jsonl changed while disabled: %d lines", countLines(rawAfter))
	}
	all, _ := st.QueryEvents(ctx, EventQuery{Trace: "tr-2"})
	if len(all) != 1 || all[0].Event != "cap.issue" {
		t.Fatalf("cred_events after cutover = %+v", all)
	}

	// A new JSONL-off audit log must not create a file at all.
	offPath := filepath.Join(dir, "off-audit.jsonl")
	offAudit, err := credbroker.OpenAuditLog("")
	if err != nil {
		t.Fatal(err)
	}
	offAudit.SetSink(NewBrokerAuditSink(sink))
	offAudit.SetFileEnabled(false)
	if err := offAudit.Write(credbroker.Event{Event: "cap.revoke", Trace: "tr-3", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(offPath); !os.IsNotExist(err) {
		t.Fatalf("JSONL-off audit created file: %v", err)
	}
}

func TestBrokerAuditSpoolsWithoutDBPeerAndReplays(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(blocker, "bridge.db")
	spool := filepath.Join(dir, "state", "cred-events-spool.jsonl")
	auditPath := filepath.Join(dir, "audit.jsonl")
	sink := OpenSink(Options{Path: dbPath, Spool: spool})
	defer sink.Close()
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(NewBrokerAuditSink(sink))

	if err := audit.Write(credbroker.Event{Event: "cap.issue", TokenID: "abc", Trace: "tr-spool",
		Lane: "lane-a", Lease: "lease-a", Repo: "acme/repo", Decision: "allow", Result: "ok"}); err != nil {
		t.Fatalf("broker audit with no DB peer failed: %v", err)
	}
	if _, err := os.Stat(spool); err != nil {
		t.Fatalf("spool not written: %v", err)
	}
	if h := sink.Health(); h["db_available"] != false || h["spooled"] != int64(1) {
		t.Fatalf("health while degraded = %+v", h)
	}

	// Recover DB peer and replay.
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if n, err := sink.Flush(context.Background()); err != nil || n != 1 {
		t.Fatalf("replay Flush = %d, %v", n, err)
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Fatalf("spool still present after replay: %v", err)
	}
	evs, err := sink.Store().QueryEvents(context.Background(), EventQuery{Trace: "tr-spool"})
	if err != nil || len(evs) != 1 || evs[0].Event != "cap.issue" || evs[0].Repo != "acme/repo" {
		t.Fatalf("replayed broker event = %+v err=%v", evs, err)
	}
}

func TestBrokerCapabilityAdapterAndHooks(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	sink := OpenSink(Options{Path: dbPath, Spool: filepath.Join(dir, "spool.jsonl")})
	defer sink.Close()
	ctx := context.Background()

	base := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	store, err := credbroker.OpenStore(filepath.Join(dir, "capabilities.json"))
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(func() time.Time { return base })
	store.SetCapabilitySink(NewBrokerCapabilitySink(sink))

	token, cap, err := store.Issue(credbroker.IssueInput{
		Kind: "git", Trace: "tr-issue", Session: "s1", Lane: "lane-a", Lease: "lease-a",
		Backend: "remote", Repo: "acme/repo", TTL: 5 * time.Minute, MaxTTL: 30 * time.Minute,
		Grants: []credbroker.Grant{{
			Entry: "gh", Ops: []string{"fetch", "push"}, RefAllow: []string{"refs/heads/fix/*"},
			RefDeny: []string{"refs/heads/main"},
		}},
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if token == "" || cap.ID == "" {
		t.Fatal("empty issue result")
	}
	st := sink.Store()
	rec, err := st.GetCapability(ctx, cap.ID)
	if err != nil {
		t.Fatalf("capability not mirrored: %v", err)
	}
	if rec.Status != "active" || rec.Repo != "acme/repo" || rec.Lease != "lease-a" ||
		rec.Trace != "tr-issue" || rec.Kind != "git" || rec.RenewCount != 0 {
		t.Fatalf("mirrored capability = %+v", rec)
	}
	if strings.Join(rec.Entries, ",") != "gh" || strings.Join(rec.Ops, ",") != "fetch,push" ||
		strings.Join(rec.RefAllow, ",") != "refs/heads/fix/*" || strings.Join(rec.RefDeny, ",") != "refs/heads/main" {
		t.Fatalf("mirrored scope = %+v", rec)
	}
	// No token/hash value in the database family.
	fam := readDBFamily(t, dbPath)
	for _, bad := range []string{token, cap.TokenSHA256} {
		if bytes.Contains(fam, []byte(bad)) {
			t.Fatalf("db contains token material %q", bad)
		}
	}

	// Renew hook updates current-state counters.
	base = base.Add(time.Minute)
	if _, err := store.RenewLease(token, "lease-a", "lane-a", 5*time.Minute); err != nil {
		t.Fatalf("RenewLease: %v", err)
	}
	rec, _ = st.GetCapability(ctx, cap.ID)
	if rec.RenewCount != 1 || rec.LastRenewAtMS == 0 || rec.ExpiresAtMS == 0 {
		t.Fatalf("renew mirror = %+v", rec)
	}

	// Revoke hook updates status.
	if _, err := store.Revoke(token, "test-revoke"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	rec, _ = st.GetCapability(ctx, cap.ID)
	if rec.Status != "revoked" || rec.RevokeReason != "test-revoke" || rec.RevokedAtMS == 0 {
		t.Fatalf("revoke mirror = %+v", rec)
	}

	// Startup backfill for pre-existing capabilities.json.
	store2, err := credbroker.OpenStore(filepath.Join(dir, "capabilities.json"))
	if err != nil {
		t.Fatal(err)
	}
	store2.SetCapabilitySink(NewBrokerCapabilitySink(sink))
	if err := store2.SyncCapabilities(); err != nil {
		t.Fatalf("SyncCapabilities: %v", err)
	}
	list, _ := st.QueryCapabilities(ctx, CapabilityQuery{Status: "revoked"})
	if len(list) != 1 || list[0].ID != cap.ID {
		t.Fatalf("synced revoked caps = %+v", list)
	}

	// Adapter drops TokenSHA256 even if caller passes it directly.
	s := sink.Store()
	if err := NewBrokerCapabilitySink(sink).WriteCapability(credbroker.Capability{
		ID: "direct123456", TokenSHA256: "feedfacefeedfacefeedfacefeedface", Status: "active",
		Repo: "acme/repo", Grants: []credbroker.Grant{{Entry: "b", Ops: []string{"fetch"}}, {Entry: "a", Ops: []string{"fetch"}}},
	}); err != nil {
		t.Fatal(err)
	}
	rec2, _ := s.GetCapability(ctx, "direct123456")
	if strings.Join(rec2.Entries, ",") != "a,b" {
		t.Fatalf("entries not dedup/sorted: %+v", rec2)
	}
	if bytes.Contains(readDBFamily(t, dbPath), []byte("feedfacefeedfacefeedfacefeedface")) {
		t.Fatal("direct adapter persisted token hash")
	}
	// Verify JSON round-trip of capability record has no token fields.
	b, _ := json.Marshal(rec2)
	low := strings.ToLower(string(b))
	if strings.Contains(low, "token") || strings.Contains(low, "secret") {
		t.Fatalf("capability JSON has credential field: %s", b)
	}
}

// The AI relay's settled usage row for the InstaBox entry must land in
// cred_events with the entry name intact: that is the DB meter the dash reads.
func TestAIUsageMetersInstaBoxEntryIntoDB(t *testing.T) {
	dir := t.TempDir()
	sink := OpenSink(Options{Path: filepath.Join(dir, "bridge.db"), Spool: filepath.Join(dir, "spool.jsonl")})
	defer sink.Close()
	audit, err := credbroker.OpenAuditLog("")
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(NewBrokerAuditSink(sink))
	audit.SetFileEnabled(false)
	if err := audit.Write(credbroker.Event{
		Event: "ai.usage", Entry: "cloud/instabox", Kind: "ai", TokenID: "0123456789ab",
		Trace: "tr-ib", Session: "s-ib", Lane: "instabox-lane", Op: "chat",
		Detail: "model=gpt-4o-mini tokens=15 reserved=0 stream=false upstream_status=200",
	}); err != nil {
		t.Fatalf("audit.Write: %v", err)
	}
	evs, err := sink.Store().QueryEvents(context.Background(), EventQuery{Event: "ai.usage", Entry: "cloud/instabox"})
	if err != nil || len(evs) != 1 {
		t.Fatalf("ai.usage rows=%+v err=%v", evs, err)
	}
	got := evs[0]
	if got.Entry != "cloud/instabox" || got.Lane != "instabox-lane" || got.Op != "chat" ||
		!strings.Contains(got.Detail, "tokens=15") || got.TS == 0 {
		t.Fatalf("metered event = %+v", got)
	}
}
