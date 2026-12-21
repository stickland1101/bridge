package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestRelaySnapshotRollback(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "owner.db"), ExclusiveWriter: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Now().UnixMilli()
	in := RelaySnapshot{ObservedAtMS: at, Groups: []ObservedRelayGroup{{Port: 18881, Agents: 1, Enabled: true}}}
	first, err := db.PublishRelaySnapshot(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER fail_event BEFORE INSERT ON events
		BEGIN SELECT RAISE(ABORT,'forced event failure'); END`); err != nil {
		t.Fatal(err)
	}
	in.ObservedAtMS++
	in.Groups = []ObservedRelayGroup{}
	if _, err := db.PublishRelaySnapshot(ctx, in); err == nil {
		t.Fatal("unexpected commit after event failure")
	}
	if got, err := db.ReadRelayObservation(ctx); err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("rows and watermark not rolled back: %+v, %v; want %+v", got, err, first)
	}
	if events, err := db.QueryEvents(ctx, EventQuery{Kind: "relay.snapshot_changed"}); err != nil || len(events) != 1 {
		t.Fatalf("unexpected events after rollback: %+v, %v", events, err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TRIGGER fail_event`); err != nil {
		t.Fatal(err)
	}
	if got, err := db.PublishRelaySnapshot(ctx, in); err != nil || got.Revision != 2 || got.Groups == nil || len(got.Groups) != 0 {
		t.Fatalf("deletion should create observed zero: %+v, %v", got, err)
	}
}

func TestRelaySnapshotRejectsAmbiguousOrUnsafeInput(t *testing.T) {
	at := time.Now().UnixMilli()
	for _, groups := range [][]ObservedRelayGroup{
		nil,
		{{Port: 0}},
		{{Port: 18881, Agents: -1}},
		{{Port: 18881}, {Port: 18881}},
		{{Port: 18881, Members: []string{"name", "name"}}},
		{{Port: 18881, Backends: []string{"https://user:secret@example.com/"}}},
	} {
		if _, _, err := normalizeRelaySnapshot(RelaySnapshot{ObservedAtMS: at, Groups: groups}, at); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted invalid relay groups: %v (%v)", groups, err)
		}
	}
}
