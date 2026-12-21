package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseDashOwnerEnabled(t *testing.T) {
	cases := []struct {
		raw     string
		want    bool
		wantErr bool
	}{
		{"", true, false},
		{"on", true, false},
		{"1", true, false},
		{"off", false, false},
		{"0", false, false},
		{"FALSE", false, false},
		{"maybe", false, true},
	}
	for _, tc := range cases {
		t.Setenv(dashOwnerSwitchEnv, tc.raw)
		got, _, err := parseDashOwnerEnabled()
		if (err != nil) != tc.wantErr {
			t.Fatalf("raw=%q err=%v wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("raw=%q enabled=%v want=%v", tc.raw, got, tc.want)
		}
	}
}

func TestParseDashOwnerIntervalPrecedence(t *testing.T) {
	t.Setenv(dashOwnerIntervalEnv, "")
	t.Setenv("BRIDGE_RECONCILER_INTERVAL", "")
	if d, err := parseDashOwnerInterval(); err != nil || d != 60*time.Second {
		t.Fatalf("default interval=%v err=%v", d, err)
	}
	t.Setenv("BRIDGE_RECONCILER_INTERVAL", "30s")
	if d, err := parseDashOwnerInterval(); err != nil || d != 30*time.Second {
		t.Fatalf("fallback interval=%v err=%v", d, err)
	}
	t.Setenv(dashOwnerIntervalEnv, "5s")
	if d, err := parseDashOwnerInterval(); err != nil || d != 5*time.Second {
		t.Fatalf("override interval=%v err=%v", d, err)
	}
	t.Setenv(dashOwnerIntervalEnv, "nope")
	if _, err := parseDashOwnerInterval(); err == nil {
		t.Fatalf("invalid interval must fail")
	}
}

func TestOwnerLeaderSingleWriterAndRelease(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "bridge.db")
	l1, err := tryAcquireOwnerLeader(db, "test")
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer l1.Close()
	if l2, err := tryAcquireOwnerLeader(db, "test"); !errors.Is(err, errOwnerLeaderBusy) || l2 != nil {
		t.Fatalf("second acquire must be busy, lock=%v err=%v", l2, err)
	}
	if err := l1.Close(); err != nil {
		t.Fatalf("release: %v", err)
	}
	l3, err := tryAcquireOwnerLeader(db, "test")
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	_ = l3.Close()
}

func TestEmbeddedDashOwnerColdStartFollowerAndDisable(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".local", "state", "bridge")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(state, "dispatches.jsonl")
	fixture := `{"dispatch_id":"disp-unit-embedded","execution_ref":"exec-unit-1","seq":1,"ts_ms":1766316000000,"kind":"started","agent":"pi","lane_id":"lane-unit-embedded","external_id":"ext-unit-embedded"}` + "\n"
	if err := os.WriteFile(ledger, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_DASH_OWNER", "")
	t.Setenv("BRIDGE_DASH_OWNER_INTERVAL", "50ms")
	t.Setenv("BRIDGE_RECONCILER_INTERVAL", "")
	t.Setenv("BRIDGE_DISPATCH_LEDGER", ledger)
	t.Setenv("BRIDGE_TASKS", filepath.Join(state, "missing-tasks.jsonl"))
	t.Setenv("CODEG_ACP_TRANSCRIPTS", filepath.Join(home, "missing-transcripts"))
	t.Setenv("BRIDGE_LANE_INBOX", filepath.Join(state, "lane-inbox"))
	t.Setenv("CODEG_DB", filepath.Join(home, "missing-codeg.db"))
	t.Setenv("BRIDGE_LANE_QUEUE", filepath.Join(state, "missing-lane-queue.db"))
	t.Setenv("BRIDGE_PLAN_PATH", "")
	db := filepath.Join(state, "bridge.db")

	ctx, cancel := context.WithCancel(context.Background())
	h, err := startEmbeddedDashOwner(ctx, db)
	if err != nil {
		cancel()
		t.Fatalf("start embedded owner: %v", err)
	}
	if h == nil {
		cancel()
		t.Fatal("default-on must return a running embedded owner")
	}
	waitFor := func(cond func() bool) bool {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return true
			}
			time.Sleep(50 * time.Millisecond)
		}
		return false
	}
	// Follower must not write or error.
	ctx2, cancel2 := context.WithCancel(context.Background())
	h2, err := startEmbeddedDashOwner(ctx2, db)
	if err != nil || h2 == nil {
		cancel2()
		cancel()
		t.Fatalf("follower start: h=%v err=%v", h2, err)
	}
	if !waitFor(func() bool {
		_, statErr := os.Stat(db + ".owner-leader.lock")
		return statErr == nil
	}) {
		cancel2()
		cancel()
		t.Fatal("leader lock file not created")
	}
	cancel2()
	h2.Wait(2 * time.Second)
	cancel()
	if !h.Wait(5 * time.Second) {
		t.Fatal("owner did not stop gracefully")
	}

	// With the kill switch off the owner must not start or create the lock.
	homeOff := t.TempDir()
	t.Setenv("HOME", homeOff)
	t.Setenv("BRIDGE_DASH_OWNER", "off")
	off, err := startEmbeddedDashOwner(context.Background(), "")
	if err != nil || off != nil {
		t.Fatalf("disabled owner: h=%v err=%v", off, err)
	}
	if _, statErr := os.Stat(filepath.Join(homeOff, ".local", "state", "bridge", "bridge.db.owner-leader.lock")); statErr == nil {
		t.Fatal("disabled owner must not create leader lock")
	}
}
