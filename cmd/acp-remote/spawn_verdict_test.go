//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/spawnverdict"
	"github.com/stickland1101/bridge/internal/stateowner"
)

// startSpawnVerdictOwner runs a real single-writer owner on a private socket
// and points the spawn path at it. This is the same boundary production uses.
func startSpawnVerdictOwner(t *testing.T) (socket, db string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket = filepath.Join(dir, "owner.sock")
	db = filepath.Join(dir, "state.db")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- stateowner.Serve(ctx, socket, bridgedb.Options{Path: db, NoRegister: true}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("owner: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("owner did not shut down")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("owner socket did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Setenv("BRIDGE_DB_SOCKET", socket)
	return socket, db
}

func containsName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

// TestSpawnVerdictFourWaveAllDead replays four waves where every candidate is
// in the short breaker window. Each attempt must produce one durable verdict
// row with external_present=false and the real candidate set, never a
// provider-status-derived "active" resurrection.
func TestSpawnVerdictFourWaveAllDead(t *testing.T) {
	socket, _ := startSpawnVerdictOwner(t)
	t.Setenv("BRIDGE_SPAWN_BREAKER", filepath.Join(t.TempDir(), "spawn-breaker.json"))

	r, tasksFile := testRunner(t, nil)
	r.cfg.trace = "trace-four-wave"
	r.rec.Trace = r.cfg.trace
	r.spawnAttemptAt = time.Now()
	r.setSpawnCandidates(twoTargets())

	for wave := 1; wave <= 4; wave++ {
		r.beginSpawnWave()
		for _, target := range twoTargets() {
			if _, err := markSpawnBreaker(target, "backend_dead", errors.New("relay agent gone")); err != nil {
				t.Fatalf("mark breaker: %v", err)
			}
		}
		if kept, skipped := filterSpawnBreakerTargets(twoTargets(), time.Now()); len(kept) != 0 || len(skipped) != 2 {
			t.Fatalf("wave %d: breaker kept=%d skipped=%d", wave, len(kept), len(skipped))
		}
		for _, name := range []string{"agent", "colab"} {
			r.rec.Backend = name
			r.endAttempt(1, "relay agent gone", "backend_dead")
		}
	}

	ctx := context.Background()
	rows, err := spawnverdict.NewClient(socket).List(ctx, r.cfg.trace, 50)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 8 {
		t.Fatalf("want 8 verdicts (4 waves x 2 candidates), got %d", len(rows))
	}
	perWave := map[int]int{}
	seenAttempt := map[int]bool{}
	for _, v := range rows {
		perWave[v.Wave]++
		if seenAttempt[v.Attempt] {
			t.Fatalf("attempt reused: %+v", v)
		}
		seenAttempt[v.Attempt] = true
		if v.ExternalPresent || v.ExternalID != "" {
			t.Fatalf("dead spawn must be external-absent: %+v", v)
		}
		if v.Outcome != spawnverdict.OutcomeFailed || v.FailureType != "backend_dead" {
			t.Fatalf("unexpected verdict: %+v", v)
		}
		if len(v.CandidateBackends) != 2 || !containsName(v.CandidateBackends, "agent") || !containsName(v.CandidateBackends, "colab") {
			t.Fatalf("candidates must come from the spawn target list: %+v", v)
		}
		if v.DurMS < 0 || v.ObservedAtMS <= 0 {
			t.Fatalf("bad measurement: %+v", v)
		}
	}
	for wave := 1; wave <= 4; wave++ {
		if perWave[wave] != 2 {
			t.Fatalf("wave %d rows = %d, want 2 (all: %v)", wave, perWave[wave], perWave)
		}
	}

	// A real external id is the only thing that flips external_present.
	r.beginSpawnWave()
	r.spawnAttemptAt = time.Now()
	r.conversationIDValue.Store("conv-live")
	r.noteSpawnExternal()
	r.rec.Backend = "agent"
	r.endAttempt(0, "", "")
	rows, err = spawnverdict.NewClient(socket).List(ctx, r.cfg.trace, 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list success: %+v err=%v", rows, err)
	}
	if got := rows[0]; got.Outcome != spawnverdict.OutcomeSpawned || !got.ExternalPresent ||
		got.ExternalID != "conv-live" || got.ConversationID != "conv-live" || got.FailureType != "" {
		t.Fatalf("success verdict: %+v", got)
	}

	recs := readTaskPhases(t, tasksFile)
	if len(recs) < 9 {
		t.Fatalf("tasklog end records missing: %d", len(recs))
	}
	if _, ok := recs[len(recs)-1]["conversation_id"]; !ok {
		t.Fatalf("tasklog end record must carry conversation_id: %+v", recs[len(recs)-1])
	}
}

func TestSpawnVerdictDecisionLogThreadsConversationID(t *testing.T) {
	r, tasksFile := testRunner(t, nil)
	r.decision = openDispatchDecisionLog(tasksFile, r.cfg.trace)
	r.conversationIDValue.Store("conv-abc")
	r.decisionf("spawn", "fail", "backend_dead", "backend=agent")
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(tasksFile), "dispatch-decision.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "conversation_id=conv-abc") {
		t.Fatalf("decision log missing conversation id: %s", raw)
	}
}
