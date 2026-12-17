package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

// TestLaneqOwnerStartsOnMissingDatabase covers the deployment gap: the owner
// (`bridge laneq serve`) must start on a fresh host without a pre-created
// database directory or schema, and a paused queue must survive a serve tick.
func TestLaneqOwnerStartsOnMissingDatabase(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "backends.json")
	if err := os.WriteFile(cfgPath, []byte(`{"backends":[{"name":"local","local":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"BRIDGE_AFFINITY", "BRIDGE_COLAB_LEASE", "BRIDGE_COLAB_CONTROL",
		"BRIDGE_COLAB_HEALTH", "BRIDGE_KAGGLE_LEASE", "BRIDGE_MODELSCOPE_LEASE",
		"BRIDGE_EXECUTOR_DEAD", "BRIDGE_SCHED",
	} {
		t.Setenv(key, filepath.Join(home, strings.ToLower(key)+".json"))
	}
	const tokenEnv = "BRIDGE_LANE_DISPATCH_TEST_TOKEN"
	t.Setenv(tokenEnv, "test-token-not-real")

	dbPath := filepath.Join(home, "missing", "state", "lane-queue.db")
	ledgerPath := filepath.Join(home, "dispatch.jsonl")
	serveOnce := func() lanequeue.TickResult {
		t.Helper()
		out := captureStdout(t, func() {
			laneqServe(dbPath, ledgerPath, 26, 4, 5, "", 3*time.Second, true,
				"http://127.0.0.1:1/lane/dispatch", tokenEnv, 100*time.Millisecond,
				2*time.Minute, 45*time.Minute, 5*time.Second, 64, cfgPath,
				true, true, "", "", 60*time.Second)
		})
		var tick lanequeue.TickResult
		if err := json.Unmarshal([]byte(out), &tick); err != nil {
			t.Fatalf("decode serve -once JSON %q: %v", out, err)
		}
		if len(tick.Errors) > 0 {
			t.Fatalf("serve tick errors: %v", tick.Errors)
		}
		return tick
	}

	if tick := serveOnce(); tick.Paused || len(tick.Dispatched) != 0 {
		t.Fatalf("fresh serve tick = %+v, want active empty queue", tick)
	}
	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("serve did not create missing database: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("database mode = %o, want 600", fi.Mode().Perm())
	}
	if dir, err := os.Stat(filepath.Dir(dbPath)); err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("database parent dir = %v err=%v, want 0700", dir, err)
	}

	// Pause with the default CLI flag path; serve must report the persisted
	// paused state and dispatch nothing, then resume must roll it back.
	out := captureStdout(t, func() {
		laneqPause(nil, dbPath, ledgerPath, 26, "", "cutover pause", true, false)
	})
	if !strings.Contains(out, "paused=true") {
		t.Fatalf("pause output = %q", out)
	}
	if tick := serveOnce(); !tick.Paused || len(tick.Dispatched) != 0 {
		t.Fatalf("paused serve tick = %+v", tick)
	}
	out = captureStdout(t, func() {
		laneqPause(nil, dbPath, ledgerPath, 26, "", "rollback", false, false)
	})
	if !strings.Contains(out, "paused=false") {
		t.Fatalf("resume output = %q", out)
	}
	if tick := serveOnce(); tick.Paused {
		t.Fatalf("resumed serve tick = %+v", tick)
	}
}
