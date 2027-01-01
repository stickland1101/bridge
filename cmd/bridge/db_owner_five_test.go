package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// trunk-gate-9 wiring: gate-run-record writes gate_runs, owner-five
// probe reads it back; empty other tables keep owner_five_ok=false.
func TestDBOwnerFiveAndGateRunRecordWiring(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// Invalid verdict / missing fields: rc1, no row.
	if code := dbGateRunRecord(path, []string{"-run-id", "r1"}, false); code != 1 {
		t.Fatalf("invalid record code=%d want 1", code)
	}
	// Unknown flag: rc2.
	if code := dbGateRunRecord(path, []string{"-bogus"}, false); code != 2 {
		t.Fatalf("bogus flag code=%d want 2", code)
	}
	// Valid record: rc0 both output modes.
	args := []string{"-run-id", "r1", "-parent", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"-head", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"-tree", "cccccccccccccccccccccccccccccccccccccccc", "-verdict", "GREEN"}
	if code := dbGateRunRecord(path, args, false); code != 0 {
		t.Fatalf("record code=%d want 0", code)
	}
	// Same run-id with a new timestamp is an immutable-evidence conflict.
	if code := dbGateRunRecord(path, args, true); code != 1 {
		t.Fatalf("replay conflict code=%d want 1", code)
	}
	args[1] = "r2"
	if code := dbGateRunRecord(path, args, true); code != 0 {
		t.Fatalf("json record code=%d want 0", code)
	}
	// Owner-five: gate_runs present but other four empty -> rc1.
	if code := dbOwnerFive(path, false); code != 1 {
		t.Fatalf("owner-five code=%d want 1 (missing tables)", code)
	}
	if code := dbOwnerFive(path, true); code != 1 {
		t.Fatalf("owner-five json code=%d want 1", code)
	}
	// Missing DB file: rc1, not fabricated ok.
	if code := dbOwnerFive(filepath.Join(t.TempDir(), "nope.db"), false); code != 1 {
		t.Fatalf("owner-five missing db code=%d want 1", code)
	}
}
