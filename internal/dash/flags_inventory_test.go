package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestFlagsInventoryReadsTrueRegistryRows(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	ctx := context.Background()
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RegisterFlag(ctx, bridgedb.FlagRegisterInput{
		Key: "dash.smoke", Type: bridgedb.FlagTypeRelease, Owner: "dash",
		DefaultValue: "off", ExpiresAtMS: time.Now().Add(24 * time.Hour).UnixMilli(),
		CleanupLane: "flag-cleanup", Actor: "test", Reason: "fixture",
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	c := New(loadRouter(t, ""), Config{BridgeDBPath: dbPath, LegacySQLiteReads: true})
	rec := httptest.NewRecorder()
	c.handleFlagsInventory(rec, httptest.NewRequest(http.MethodGet, "/api/flags", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got flagsInventory
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.OK || len(got.Flags) != 1 || got.Flags[0].Key != "dash.smoke" || got.Metrics.Total != 1 {
		t.Fatalf("inventory=%+v", got)
	}
}

func TestFlagsInventoryRefusesLiveSQLiteWithoutExplicitRead(t *testing.T) {
	c := New(loadRouter(t, ""), Config{BridgeDBPath: "/tmp/does-not-matter.db"})
	rec := httptest.NewRecorder()
	c.handleFlagsInventory(rec, httptest.NewRequest(http.MethodGet, "/api/flags", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want 503", rec.Code)
	}
}
