package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// TestReconcilerOwnerSingleWriterAndRestartIdempotent reproduces the P0 race:
// a resident owner starts on an empty DB, a second owner must fail closed on
// the single-writer lock, and after a clean stop/restart rows are not
// duplicated or lost. The DB path starts absent (cold start).
func TestReconcilerOwnerSingleWriterAndRestartIdempotent(t *testing.T) {
	bin := buildBridgeBinary(t)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state", "bridge.db")
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("fixture precondition: db must start absent, stat err=%v", err)
	}
	transcripts := filepath.Join(dir, "transcripts")
	inbox := filepath.Join(dir, "inbox")
	for _, d := range []string{transcripts, inbox} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	dispatchLedger := filepath.Join(dir, "dispatches.jsonl")
	line := `{"dispatch_id":"disp-race-1","execution_ref":"exec-race-1","seq":1,"ts_ms":1700000000000,` +
		`"kind":"started","agent":"pi","lane_id":"lane-race-1","external_id":"ext-race-1"}` + "\n"
	if err := os.WriteFile(dispatchLedger, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	baseArgs := []string{
		"reconciler-owner", "serve",
		"-db", dbPath,
		"-transcript-root", transcripts,
		"-inbox-root", inbox,
		"-dispatch-ledger", dispatchLedger,
		"-tasks", filepath.Join(dir, "missing-tasks.jsonl"),
		"-codeg-db", filepath.Join(dir, "missing-codeg.db"),
		"-legacy-db", "",
		"-plan", "",
	}

	logPath := filepath.Join(dir, "resident.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	firstArgs := append(append([]string(nil), baseArgs...), "-interval", "1h")
	first := exec.Command(bin, firstArgs...)
	first.Stdout = logFile
	first.Stderr = logFile
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		raw, _ := os.ReadFile(logPath)
		t.Fatalf("timeout waiting for %s; resident log:\n%s", what, raw)
	}
	waitFor("first resident shadow tick", func() bool {
		raw, _ := os.ReadFile(logPath)
		return strings.Contains(string(raw), "reconciler-owner shadow tick")
	})

	// status is read-only and must not require the serve writer lock.
	statusOut, err := runBridge(t, bin, "reconciler-owner", "status", "-db", dbPath, "-max-age", "5m")
	if err != nil || !strings.Contains(string(statusOut), "mode=shadow") {
		t.Fatalf("status while owner running: err=%v out=\n%s", err, statusOut)
	}

	// A concurrent second owner must fail closed before touching the DB.
	secondOut, err := runBridge(t, bin, append(append([]string(nil), baseArgs...), "-once")...)
	if err == nil {
		t.Fatalf("second owner unexpectedly succeeded while first was running:\n%s", secondOut)
	}
	if !strings.Contains(string(secondOut), "single-writer lock busy") {
		t.Fatalf("second owner must report single-writer lock busy, got:\n%s", secondOut)
	}

	if _, err := os.Stat(dbPath + ".reconciler-owner.lock"); err != nil {
		t.Fatalf("expected owner lock file next to db: %v", err)
	}

	// Clean SIGTERM release, then restart the same production form.
	if err := first.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		raw, _ := os.ReadFile(logPath)
		t.Fatalf("resident owner did not exit cleanly on SIGTERM: %v\n%s", err, raw)
	}
	_ = logFile.Close()

	restartOut, err := runBridge(t, bin, append(append([]string(nil), baseArgs...), "-once")...)
	if err != nil {
		t.Fatalf("restart owner after lock release failed: %v\n%s", err, restartOut)
	}
	if !strings.Contains(string(restartOut), "reconciler-owner shadow tick") {
		t.Fatalf("restart tick missing log line:\n%s", restartOut)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	counts := map[string]int{}
	for _, table := range []string{"lanes", "lane_events", "dynconc_ticks", "dynconc_state", "dynconc_metrics"} {
		var n int
		if err := db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = n
		if n < 1 {
			t.Fatalf("table %s has 0 rows after restart; counts=%v", table, counts)
		}
	}
	if counts["lanes"] != 1 {
		t.Fatalf("restart duplicated lanes: counts=%v", counts)
	}
	if counts["lane_events"] != 1 {
		t.Fatalf("restart duplicated first reconcile lane_events: counts=%v", counts)
	}
	var distinctTicks int
	if err := db.SQL().QueryRowContext(ctx, "SELECT COUNT(DISTINCT tick_id) FROM dynconc_ticks").Scan(&distinctTicks); err != nil {
		t.Fatal(err)
	}
	if distinctTicks != counts["dynconc_ticks"] || distinctTicks < 2 {
		t.Fatalf("restart tick ids not distinct/complete: distinct=%d counts=%v", distinctTicks, counts)
	}
	var laneState string
	if err := db.SQL().QueryRowContext(ctx, "SELECT state FROM lanes WHERE lane_id='lane-race-1'").Scan(&laneState); err != nil {
		t.Fatalf("restart lost lane row: %v", err)
	}
	if strings.TrimSpace(laneState) == "" {
		t.Fatal("restart lost lane state")
	}
}
