package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/lanelledger"
)

func TestLaneLedgerAPIEmptyAndPopulated(t *testing.T) {
	col, _, _ := newTestCollector(t)
	col.cfg.LaneLedgerPath = filepath.Join(t.TempDir(), "missing-bridge.db")
	h := col.Handler("admin:apw")

	if w := doReq(h, "GET", "/api/lane-ledger", "", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d want 401", w.Code)
	}
	w := doReq(h, "GET", "/api/lane-ledger", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("empty status=%d body=%s", w.Code, w.Body.String())
	}
	var empty lanelledger.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &empty); err != nil {
		t.Fatal(err)
	}
	if !empty.Empty || empty.Lanes == nil || empty.Evaluations == nil || len(empty.Lanes) != 0 {
		t.Fatalf("empty snapshot = %+v", empty)
	}

	path := filepath.Join(t.TempDir(), "bridge.db")
	l, err := lanelledger.Open(context.Background(), lanelledger.Options{Path: path, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Register(context.Background(), lanelledger.RegisterInput{
		LaneID: "lane-dash-1", State: "running", Model: "claude-opus",
		TaskClass: "post", Branch: "feat/x", Marker: "LANE-DASH-DONE",
	}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	col.cfg.LaneLedgerPath = path

	w = doReq(h, "GET", "/api/lane-ledger", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", w.Code, w.Body.String())
	}
	var snap lanelledger.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Empty || len(snap.Lanes) != 1 || snap.Lanes[0].LaneID != "lane-dash-1" || snap.Counts["running"] != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}

	if w = doReq(h, "GET", "/api/lane-ledger/events?limit=5", "view", "vpw", ""); w.Code != http.StatusOK {
		t.Fatalf("events status=%d body=%s", w.Code, w.Body.String())
	}
	if w = doReq(h, "GET", "/api/lane-ledger/export.md?view=all", "view", "vpw", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "lane-dash-1") {
		t.Fatalf("export status=%d body=%s", w.Code, w.Body.String())
	}

	w = doReq(h, "GET", "/api/lane-ledger/lanes?state=running&model=claude-opus&limit=5", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("lanes status=%d body=%s", w.Code, w.Body.String())
	}
	var lanes []lanelledger.Lane
	if err := json.Unmarshal(w.Body.Bytes(), &lanes); err != nil {
		t.Fatal(err)
	}
	if len(lanes) != 1 || lanes[0].LaneID != "lane-dash-1" {
		t.Fatalf("lanes=%+v", lanes)
	}
	w = doReq(h, "GET", "/api/lane-ledger/lanes?state=settled", "view", "vpw", "")
	if err := json.Unmarshal(w.Body.Bytes(), &lanes); err != nil || len(lanes) != 0 {
		t.Fatalf("filtered lanes=%+v err=%v", lanes, err)
	}

	w = doReq(h, "GET", "/api/lane-ledger/lane?id=lane-dash-1", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("lane status=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, "GET", "/api/lane-ledger/lane?id=nope", "view", "vpw", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing lane status=%d want 404", w.Code)
	}
	w = doReq(h, "GET", "/api/lane-ledger/evaluations", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("evals status=%d body=%s", w.Code, w.Body.String())
	}
	var evs []lanelledger.Evaluation
	if err := json.Unmarshal(w.Body.Bytes(), &evs); err != nil || len(evs) != 0 {
		t.Fatalf("evals=%+v err=%v", evs, err)
	}
	if wp := doReq(h, "POST", "/api/lane-ledger", "admin", "apw", `{}`); wp.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d want 405", wp.Code)
	}
}
