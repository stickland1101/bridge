package relayctl

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestUnifiedRelayStatusRoundTripPruneAndFallback(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	legacyPath := filepath.Join(dir, "relay-status.json")
	ctx := context.Background()

	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: dbPath, Role: "test", NoRegister: true,
	})
	if err != nil {
		t.Fatalf("open bridgedb: %v", err)
	}

	status := &StatusFile{
		Version: Version, PID: 4242, Updated: 1700000002,
		Groups: []GroupStatus{
			{
				ID: "18882", Listen: "127.0.0.1:18882", Enabled: true,
				Agents: 2, Members: []string{"member-a"}, Backends: []string{"backend-a"},
				Error:   strings.Repeat("e", 6000),
				Updated: 1700000002,
				BackendStates: []BackendStatus{
					{Name: "backend-a", Addr: "127.0.0.1:19001", Listen: true},
				},
			},
			{
				ID: "18881", Listen: "127.0.0.1:18881", Enabled: false,
				Agents: 0, Updated: 1700000001,
			},
		},
	}
	if err := WriteUnifiedStatus(ctx, store, status); err != nil {
		t.Fatalf("WriteUnifiedStatus: %v", err)
	}
	rows, err := store.ListRelayGroups(ctx)
	if err != nil {
		_ = store.Close()
		t.Fatalf("ListRelayGroups: %v", err)
	}
	if len(rows) != 2 {
		_ = store.Close()
		t.Fatalf("relay rows=%d, want 2", len(rows))
	}
	for _, row := range rows {
		if len(row.MetadataJSON) > unifiedRelayMetaLimit {
			_ = store.Close()
			t.Fatalf("metadata for %s has %d bytes, limit %d", row.Name, len(row.MetadataJSON), unifiedRelayMetaLimit)
		}
	}

	// A full relay snapshot replaces/prunes stale groups; repeated imports are
	// idempotent and the JSON file remains the authoritative fallback.
	finalStatus := &StatusFile{
		Version: Version, PID: 4243, Updated: 1700000003,
		Groups: []GroupStatus{{
			ID: "18881", Listen: "127.0.0.1:18881", Enabled: true,
			Agents: 1, Members: []string{"member-b"}, Updated: 1700000003,
		}},
	}
	if err := WriteUnifiedStatus(ctx, store, finalStatus); err != nil {
		_ = store.Close()
		t.Fatalf("WriteUnifiedStatus second: %v", err)
	}
	if err := WriteUnifiedStatus(ctx, store, finalStatus); err != nil {
		_ = store.Close()
		t.Fatalf("WriteUnifiedStatus repeated: %v", err)
	}
	rows, err = store.ListRelayGroups(ctx)
	if err != nil {
		_ = store.Close()
		t.Fatalf("ListRelayGroups after prune: %v", err)
	}
	if len(rows) != 1 || rows[0].Name != "18881" {
		_ = store.Close()
		t.Fatalf("pruned rows = %+v", rows)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close bridgedb: %v", err)
	}

	got, err := LoadUnifiedStatus(ctx, dbPath)
	if err != nil {
		t.Fatalf("LoadUnifiedStatus: %v", err)
	}
	if len(got.Groups) != 1 || got.Groups[0].ID != "18881" || !got.Groups[0].Enabled ||
		got.Groups[0].Agents != 1 || got.PID != 4243 {
		t.Fatalf("loaded status = %+v", got)
	}

	// Downgrade/newer-schema contract: reader returns an error so dash can use
	// the untouched legacy JSON file.
	if err := WriteStatus(legacyPath, finalStatus); err != nil {
		t.Fatalf("WriteStatus: %v", err)
	}
	if err := markNewerSchema(dbPath); err != nil {
		t.Fatalf("mark newer schema: %v", err)
	}
	if _, err := LoadUnifiedStatus(ctx, dbPath); err == nil ||
		!strings.Contains(err.Error(), "degraded") {
		t.Fatalf("LoadUnifiedStatus newer schema err=%v, want degraded error", err)
	}
	fallback, err := LoadStatus(legacyPath)
	if err != nil {
		t.Fatalf("legacy LoadStatus fallback: %v", err)
	}
	if len(fallback.Groups) != 1 || fallback.Groups[0].ID != "18881" ||
		fallback.Groups[0].Agents != 1 {
		t.Fatalf("legacy fallback = %+v", fallback)
	}
}

func markNewerSchema(dbPath string) error {
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=rw")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
		VALUES(999,'future_migration','deadbeef',1,'test')`)
	return err
}
