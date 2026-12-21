package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// TestReconcilerOwnerColdStartTickWritesRealRows is the acceptance fixture for
// the production gap where bridge.db existed but lanes/lane_events/
// dynconc_ticks/dynconc_state stayed empty because no resident owner ran.
// The DB path must not exist before the real binary starts.
func TestReconcilerOwnerColdStartTickWritesRealRows(t *testing.T) {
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
	line := `{"dispatch_id":"disp-cold-1","execution_ref":"exec-1","seq":1,"ts_ms":1700000000000,` +
		`"kind":"started","agent":"pi","lane_id":"lane-cold-start-1","external_id":"ext-cold-1"}` + "\n"
	if err := os.WriteFile(dispatchLedger, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runBridge(t, bin,
		"reconciler-owner", "serve", "-once",
		"-db", dbPath,
		"-transcript-root", transcripts,
		"-inbox-root", inbox,
		"-dispatch-ledger", dispatchLedger,
		"-tasks", filepath.Join(dir, "missing-tasks.jsonl"),
		"-codeg-db", filepath.Join(dir, "missing-codeg.db"),
		"-legacy-db", "",
		"-plan", "",
	)
	if err != nil {
		t.Fatalf("reconciler-owner serve -once failed: %v\n%s", err, out)
	}
	text := string(out)
	if !strings.Contains(text, "reconciler-owner shadow tick") {
		t.Fatalf("owner tick must log explicit shadow mode, got:\n%s", text)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatalf("open cold-start db: %v", err)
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
			t.Fatalf("owner tick on empty DB wrote 0 rows to %s; counts=%v\n%s", table, counts, text)
		}
	}
	var gotLane string
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT lane_id FROM lanes WHERE lane_id=?`, "lane-cold-start-1").Scan(&gotLane); err != nil {
		t.Fatalf("dispatch ledger lane not registered: %v\n%s", err, text)
	}
	if gotLane != "lane-cold-start-1" {
		t.Fatalf("unexpected lane row %q", gotLane)
	}

	statusOut, err := runBridge(t, bin, "reconciler-owner", "status", "-db", dbPath, "-max-age", "5m")
	if err != nil {
		t.Fatalf("owner status failed: %v\n%s", err, statusOut)
	}
	if !strings.Contains(string(statusOut), "mode=shadow") {
		t.Fatalf("status must report shadow mode, got:\n%s", statusOut)
	}
}
