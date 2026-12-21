package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// Freeze the migration metadata recorded by beta b08e759, not checksums
// recalculated from the candidate when seeding a pre-v5 database.
var betaMigrations = [...]struct{ name, checksum string }{
	{"initial_unified_schema", "bc68f4796e230c5b88b655c4ffcb7729f5c2a9e92a09a094911ca71c5fb17eda"},
	{"cross_executor_mailbox_v1", "0051da94efe963be5a74a6df7e572be5248a22a11f282b878a5ad64003e1224a"},
	{"lane_queue_attempt_epoch", "1a9a9a72e5c7d8e26feecde6391435c09b12476339d77602e1be248368ae2b66"},
	{"source_observations", "eaa3cfcb5bbc965f25904b4a40ce8683b61ccb4c04e637a91abc5ede185c38f3"},
}

func openBetaSchemaFixture(t *testing.T, path string, version int) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	for i, want := range betaMigrations[:version] {
		m := migrations[i]
		if m.Version != i+1 || m.Name != want.name || fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL))) != want.checksum {
			t.Fatalf("beta migration %d changed", i+1)
		}
		if _, err := db.Exec(m.SQL); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
			VALUES(?,?,?,1,'beta')`, i+1, want.name, want.checksum); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestLaneAuthorityMigrationAndAdmission(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	db := openBetaSchemaFixture(t, path, 3)
	if _, err := db.Exec(`INSERT INTO lane_queue(ticket_id,dispatch_id,priority,state,epoch,claim_token_hash,lease_expires_at,enqueued_at,updated_at)
		VALUES('old-q','old-queued',100,'queued',0,'',0,1000,1000),
		      ('old-g','old-granted',200,'granted',2,?,999999,1000,2000)`, tokenHash("old-token")); err != nil {
		t.Fatal(err)
	}

	ro, err := Open(ctx, Options{Path: path, ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	rows, err := ro.QueryLaneQueue(ctx, LaneQueueQuery{})
	if err != nil || len(rows) != 2 || rows[0].Authority != LaneAuthorityUnclassified {
		t.Fatalf("v3 read: %+v err=%v", rows, err)
	}
	oldGrant, err := ro.GetLaneTicket(ctx, "old-granted")
	if err != nil || oldGrant.Epoch != 2 || oldGrant.Authority != LaneAuthorityUnclassified || oldGrant.ClaimToken != "" {
		t.Fatalf("v3 grant: %+v err=%v", oldGrant, err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("after read-only open version=%d err=%v", version, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	now := time.UnixMilli(3000)
	s, err := Open(ctx, Options{Path: path, NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if h := s.Health(ctx); h.Status != "ok" || h.SchemaVersion != latestSchemaVersionForCurrentBinary() || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("after migration: health=%+v", h)
	}
	if got, err := s.GetLaneTicket(ctx, "old-g"); err != nil || got != oldGrant {
		t.Fatalf("v5 unclassified = %+v err=%v want %+v", got, err, oldGrant)
	}
	mirrorQ := LaneTicket{TicketID: "mq", DispatchID: "mirror-q", Priority: 300, State: "queued", UpdatedAt: 1000, Authority: LaneAuthorityNative}
	if got, err := s.UpsertLaneTicket(ctx, mirrorQ); err != nil || got.Authority != LaneAuthorityLegacyMirror {
		t.Fatalf("imported queue = %+v err=%v", got, err)
	}
	mirrorG := LaneTicket{TicketID: "mg", DispatchID: "mirror-g", State: "granted", Epoch: 2, ClaimToken: "mirror-token", LeaseExpiresAt: 999999}
	if _, err := s.UpsertLaneTicket(ctx, mirrorG); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimLane(ctx, "worker", time.Minute); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("non-native rows claimable: %v", err)
	}
	for _, tc := range []struct{ id, token string }{{"old-g", "old-token"}, {"mg", "mirror-token"}} {
		if err := s.HeartbeatLaneFenced(ctx, tc.id, tc.token, 2, time.Minute); !errors.Is(err, ErrConflict) {
			t.Errorf("non-native %s heartbeat: %v", tc.id, err)
		}
		if err := s.CompleteLaneFenced(ctx, tc.id, tc.token, 2, "completed", ""); !errors.Is(err, ErrConflict) {
			t.Errorf("non-native %s completion: %v", tc.id, err)
		}
	}
	for _, id := range []string{"old-queued", "mirror-q"} {
		if _, _, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: id}); !errors.Is(err, ErrConflict) {
			t.Errorf("non-native %s enqueue dedup: %v", id, err)
		}
	}

	native, dedup, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "native", TicketID: "native-t"})
	if err != nil || dedup || native.Authority != LaneAuthorityNative {
		t.Fatalf("enqueue native = %+v dedup=%v err=%v", native, dedup, err)
	}
	claim, err := s.ClaimLane(ctx, "native-worker", time.Minute)
	if err != nil || claim.TicketID != native.TicketID || claim.Epoch != 1 || claim.ClaimToken == "" {
		t.Fatalf("claim = %+v err=%v", claim, err)
	}
	for _, row := range []LaneTicket{
		{TicketID: oldGrant.TicketID, DispatchID: oldGrant.DispatchID},
		{TicketID: claim.TicketID, DispatchID: claim.DispatchID},
		{TicketID: mirrorQ.TicketID, DispatchID: "different-dispatch"},
		{TicketID: "different-ticket", DispatchID: claim.DispatchID},
	} {
		row.State, row.Epoch, row.UpdatedAt = "completed", 100, 10000
		if _, err := s.UpsertLaneTicket(ctx, row); !errors.Is(err, ErrConflict) {
			t.Errorf("import conflict (%s/%s): %v", row.TicketID, row.DispatchID, err)
		}
	}
	if got, err := s.GetLaneTicket(ctx, oldGrant.TicketID); err != nil || got != oldGrant {
		t.Fatalf("unclassified row changed = %+v err=%v", got, err)
	}
	if err := s.HeartbeatLaneFenced(ctx, claim.TicketID, "wrong-token", claim.Epoch, time.Minute); !errors.Is(err, ErrConflict) {
		t.Fatalf("incorrect token accepted: %v", err)
	}
	now = time.UnixMilli(claim.LeaseExpiresAt - 1)
	if err := s.HeartbeatLaneFenced(ctx, claim.TicketID, claim.ClaimToken, claim.Epoch, time.Minute); err != nil {
		t.Fatalf("live heartbeat: %v", err)
	}
	now = now.Add(time.Minute)
	if err := s.HeartbeatLaneFenced(ctx, claim.TicketID, claim.ClaimToken, claim.Epoch, time.Minute); !errors.Is(err, ErrConflict) {
		t.Fatalf("heartbeat at expiry revived lease: %v", err)
	}
	if got, err := s.GetLaneTicket(ctx, claim.TicketID); err != nil || got.State != "granted" ||
		got.Epoch != claim.Epoch || got.OwnerInstanceID != "native-worker" || got.ClaimToken != "" || got.LeaseExpiresAt != now.UnixMilli() {
		t.Fatalf("native row changed or token leaked = %+v err=%v", got, err)
	}
}

func TestLaneAuthorityPreservesBetaV4(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	db := openBetaSchemaFixture(t, path, 4)
	now := time.UnixMilli(10000)
	// Seed real v4 relay rows and their source_observations watermark without
	// calling Open, which would upgrade this fixture before the test.
	beta := &Store{db: db, opts: Options{Now: func() time.Time { return now }}, instanceID: "beta-owner"}
	wantRelay, err := beta.PublishRelaySnapshot(ctx, RelaySnapshot{ObservedAtMS: now.UnixMilli(),
		Groups: []ObservedRelayGroup{{Port: 18881, Agents: 1, Members: []string{"worker"}, Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO lane_bindings(lane_id,lease_id,lease_epoch,updated_at_ms)
		VALUES('beta-lane','beta-lease',2,1000);
		INSERT INTO lane_queue(ticket_id,dispatch_id,state,epoch,enqueued_at,updated_at)
		VALUES('beta-ticket','beta-dispatch','queued',3,1000,2000)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	readOnly := Options{Path: path, ReadOnly: true, NoRegister: true}
	ro, err := Open(ctx, readOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if h := ro.Health(ctx); h.Status != "ok" || h.SchemaVersion != 4 || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("v4 read-only open: %+v", h)
	}
	rows, err := ro.QueryLaneQueue(ctx, LaneQueueQuery{})
	if err != nil || len(rows) != 1 || rows[0].Authority != LaneAuthorityUnclassified || rows[0].Epoch != 3 {
		t.Fatalf("v4 lane projection: %+v err=%v", rows, err)
	}
	if got, err := ro.LaneQueueStats(ctx); err != nil || got.Total != 1 || got.Queued != 1 || got.LegacyMirrors != 0 || got.OldestQueuedAt != 1000 {
		t.Fatalf("v4 lane stats: %+v err=%v", got, err)
	}
	if got, err := ro.ReadRelayObservation(ctx); err != nil || !reflect.DeepEqual(got, wantRelay) {
		t.Fatalf("v4 relay observation: %+v err=%v want %+v", got, err, wantRelay)
	}

	owner, err := Open(ctx, Options{Path: path, ExclusiveWriter: true, NoRegister: true, Now: beta.opts.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if h := owner.Health(ctx); h.Status != "ok" || h.SchemaVersion != latestSchemaVersionForCurrentBinary() || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("v4 → v5 upgrade: %+v", h)
	}
	if other, err := Open(ctx, Options{Path: path, NoRegister: true}); !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		_ = other.Close()
		t.Fatalf("exclusive owner did not reject a second writer: %v", err)
	}
	for i, want := range betaMigrations {
		var name, checksum, appliedBy string
		var appliedAt int64
		err := owner.db.QueryRow(`SELECT name,checksum,applied_at,applied_by FROM schema_migrations WHERE version=?`, i+1).
			Scan(&name, &checksum, &appliedAt, &appliedBy)
		if err != nil || name != want.name || checksum != want.checksum || appliedAt != 1 || appliedBy != "beta" {
			t.Fatalf("beta migration record %d not preserved: %q %q %d %q err=%v", i+1, name, checksum, appliedAt, appliedBy, err)
		}
	}
	var leaseEpoch int64
	if err := owner.db.QueryRow(`SELECT lease_epoch FROM lane_bindings WHERE lane_id='beta-lane' AND lease_id='beta-lease'`).Scan(&leaseEpoch); err != nil || leaseEpoch != 2 {
		t.Fatalf("v2 mailbox binding lost: epoch=%d err=%v", leaseEpoch, err)
	}
	if got, err := owner.GetLaneTicket(ctx, "beta-dispatch"); err != nil || got != rows[0] {
		t.Fatalf("migrated beta ticket changed: %+v err=%v want %+v", got, err, rows[0])
	}
	if _, err := owner.ClaimLane(ctx, "v5-worker", time.Minute); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("old queue row became claimable: %v", err)
	}
	if got, err := owner.ReadRelayObservation(ctx); err != nil || !reflect.DeepEqual(got, wantRelay) {
		t.Fatalf("upgraded relay observation: %+v err=%v want %+v", got, err, wantRelay)
	}
	now = now.Add(time.Second)
	if got, err := owner.PublishRelaySnapshot(ctx, RelaySnapshot{ObservedAtMS: now.UnixMilli(), Groups: []ObservedRelayGroup{}}); err != nil ||
		got.Revision != wantRelay.Revision+1 || got.Groups == nil || len(got.Groups) != 0 {
		t.Fatalf("upgraded relay snapshot write: %+v err=%v", got, err)
	}
	if _, _, err := owner.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "v5-native"}); err != nil {
		t.Fatal(err)
	}
	if got, err := ro.GetLaneTicket(ctx, "v5-native"); err != nil || got.Authority != LaneAuthorityUnclassified {
		t.Fatalf("old reader did not retain its conservative projection: %+v err=%v", got, err)
	}
	reopened, err := Open(ctx, readOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := reopened.GetLaneTicket(ctx, "v5-native"); err != nil || got.Authority != LaneAuthorityNative {
		t.Fatalf("reopened reader missed persisted v5 authority: %+v err=%v", got, err)
	}
}

func TestLaneAuthorityRejectsSourceBranchV4(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	db := openBetaSchemaFixture(t, path, 3)
	// The unmerged feature branch shipped the authority SQL at version 4
	// instead of beta's source_observations. Do not silently rewrite history.
	if _, err := db.Exec(schemaV8); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at)
		VALUES(4,'lane_queue_authority',?,1)`, fmt.Sprintf("%x", sha256.Sum256([]byte(schemaV8)))); err != nil {
		t.Fatal(err)
	}
	if got, err := Open(ctx, Options{Path: path, NoRegister: true}); !errors.Is(err, ErrMigrationChanged) {
		_ = got.Close()
		t.Fatalf("source-only v4 DB did not fail closed: %v", err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 4 {
		t.Fatalf("source-only migration history modified: version=%d err=%v", version, err)
	}
}
