package mergequeue

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// Writer+reader acceptance on a cold-start empty bridge.db: the merge queue
// writes merge_queue rows into the same file as bridgedb's schema/migrations,
// an independent bridgedb reader observes them, and reopening the Store reads
// the same state back. No sidecar queue DB is created.
func TestUnifiedBridgeDBWriterReaderAndReopen(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	head := strings.Repeat("a", 40)
	branch := "fix/unified-reader"
	smokePath := filepath.Join(dir, "smoke.json")
	raw, _ := json.Marshal(SmokeRegistration{Branch: branch, Head: head, Command: "go test ./...", Result: "pass"})
	if err := os.WriteFile(smokePath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(bridge.db): %v", err)
	}
	if s.Path() != path {
		t.Fatalf("Store.Path()=%q want %q", s.Path(), path)
	}
	e, err := s.Enqueue(ctx, EnqueueRequest{
		Repo: "repo", Entry: branch + "@" + head, LaneID: "lane-1",
		Priority: PriorityP0, Smoke: smokePath, Now: time.UnixMilli(1200),
	})
	if err != nil {
		t.Fatalf("Enqueue into bridge.db: %v", err)
	}
	if e.ID == 0 || e.State != StateQueued {
		t.Fatalf("enqueued=%+v", e)
	}

	// Independent unified-DB reader sees the merge row and the timestamped
	// migration ledger row.
	ro, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatalf("Open read-only unified bridge.db: %v", err)
	}
	var n int
	if err := ro.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM merge_queue WHERE repo=? AND branch=? AND head_sha=?`,
		"repo", branch, head).Scan(&n); err != nil {
		_ = ro.Close()
		t.Fatalf("read merge_queue through bridgedb handle: %v", err)
	}
	if n != 1 {
		_ = ro.Close()
		t.Fatalf("merge_queue rows through independent reader=%d want 1", n)
	}
	var ledgerName, ledgerChecksum string
	var ledgerVersion int
	if err := ro.SQL().QueryRowContext(ctx,
		`SELECT name, version, checksum FROM schema_migrations WHERE name LIKE '%_merge_queue'`,
	).Scan(&ledgerName, &ledgerVersion, &ledgerChecksum); err != nil {
		_ = ro.Close()
		t.Fatalf("merge_queue timestamp migration row missing: %v", err)
	}
	if !strings.HasSuffix(ledgerName, "_merge_queue") || !bridgedb.IsTimestampMigrationID(ledgerName) || ledgerVersion <= bridgedb.CurrentSchemaVersion {
		_ = ro.Close()
		t.Fatalf("merge_queue migration row name=%q version=%d checksum=%q", ledgerName, ledgerVersion, ledgerChecksum)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}

	if err := s.SetState(ctx, e.ID, StatePassed, "", "", `{"ok":true}`, time.UnixMilli(1300)); err != nil {
		t.Fatalf("SetState on unified bridge.db: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen a new handle on the same bridge.db: state persists.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen bridge.db: %v", err)
	}
	defer s2.Close()
	got, err := s2.List(ctx, "repo", "", 0)
	if err != nil {
		t.Fatalf("List after reopen: %v", err)
	}
	if len(got) != 1 || got[0].ID != e.ID || got[0].State != StatePassed || got[0].ResultJSON != `{"ok":true}` {
		t.Fatalf("reopened entries=%+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "lane-queue.db")); !os.IsNotExist(err) {
		t.Fatalf("legacy lane-queue.db created alongside bridge.db: %v", err)
	}
}
