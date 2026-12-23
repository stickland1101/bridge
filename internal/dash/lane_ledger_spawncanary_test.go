package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/lanelledger"
)

// TestLaneLedgerSpawnCanaryEndpoint pins the dash surface to the same unified
// lanes truth as the CLI/keeper: a since cutoff excludes the old cancellation,
// while the unfiltered snapshot reports it as a break.
func TestLaneLedgerSpawnCanaryEndpoint(t *testing.T) {
	col, _, dir := newTestCollector(t)
	dbPath := filepath.Join(dir, "bridge.db")
	ctx := context.Background()
	l, err := lanelledger.Open(ctx, lanelledger.Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := l.Register(ctx, lanelledger.RegisterInput{
			LaneID: "lane-ok-" + string(rune('a'+i)), State: lanelledger.StateSettled,
			ExternalID: "ext-" + string(rune('a'+i)), DispatchedAt: int64(100 + i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Register(ctx, lanelledger.RegisterInput{
		LaneID: "lane-old-cancel", State: lanelledger.StateAbandoned, DispatchedAt: 50,
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	col.cfg.LaneLedgerPath = dbPath
	h := col.Handler("")

	w := doReq(h, "GET", "/api/lane-ledger/spawn-canary?since=110&window=20", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("spawn-canary status=%d body=%s", w.Code, w.Body.String())
	}
	var filtered lanelledger.SpawnCanary
	if err := json.Unmarshal(w.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if filtered.Verdict != lanelledger.SpawnCanaryVerdictHold || filtered.Streak != 10 ||
		filtered.Counts[lanelledger.SpawnOutcomeCancelledNoExt] != 0 {
		t.Fatalf("filtered spawn canary: %+v", filtered)
	}

	w = doReq(h, "GET", "/api/lane-ledger", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", w.Code, w.Body.String())
	}
	var snap lanelledger.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.SpawnCanary.Verdict != lanelledger.SpawnCanaryVerdictPass ||
		snap.SpawnCanary.Counts[lanelledger.SpawnOutcomeCancelledNoExt] != 1 {
		t.Fatalf("unfiltered snapshot spawn canary: %+v", snap.SpawnCanary)
	}

	// Missing DB is explicit UNKNOWN on both shapes, never zero/PASS.
	col.cfg.LaneLedgerPath = filepath.Join(dir, "absent.db")
	w = doReq(h, "GET", "/api/lane-ledger/spawn-canary", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("missing-db spawn-canary status=%d body=%s", w.Code, w.Body.String())
	}
	var missing lanelledger.SpawnCanary
	if err := json.Unmarshal(w.Body.Bytes(), &missing); err != nil {
		t.Fatalf("decode missing: %v", err)
	}
	if missing.Verdict != lanelledger.SpawnCanaryVerdictUnknown {
		t.Fatalf("missing-db spawn-canary: %+v", missing)
	}
	w = doReq(h, "GET", "/api/lane-ledger", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("missing-db snapshot status=%d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode missing snapshot: %v", err)
	}
	if snap.SpawnCanary.Verdict != lanelledger.SpawnCanaryVerdictUnknown {
		t.Fatalf("missing-db snapshot spawn canary: %+v", snap.SpawnCanary)
	}
}
