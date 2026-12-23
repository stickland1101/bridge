package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// TestTempKeyGateSweepDoesNotReprojectIsolatedSibling is the fail-first fixture
// for the S3 projection writer: removing one row must not regenerate a provider
// for a sibling that is still isolated inside its grace window.
func TestTempKeyGateSweepDoesNotReprojectIsolatedSibling(t *testing.T) {
	tempKeyGateApplyEnv(t)
	c, _, _, modelsPath := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	for _, name := range []string{"iso", "exp"} {
		w := doReq(h, "POST", "/api/temp-keys", "admin", "apw",
			tempKeyAddBody(t, name, tempKeyGoodSecret, srv.URL+"/v1"))
		if w.Code != http.StatusOK {
			t.Fatalf("add %s status=%d body=%s", name, w.Code, w.Body.String())
		}
	}
	mutateTempKeyRow(t, c, "iso", func(row *bridgedb.TempKeyPoolEntry) {
		row.ProbeStatus, row.ConsecutiveFailures = "auth_disabled", 1
	})
	// Isolate in its own sweep: the fixture must not depend on the map
	// iteration order of two decisions in one tick.
	if errs := c.tempKeyGateSweep(context.Background()); len(errs) != 0 {
		t.Fatalf("isolation sweep errors = %v", errs)
	}
	if _, ok := readTempKeyModels(t, modelsPath)["temp-key-iso"]; ok {
		t.Fatal("isolated key stayed in models.json")
	}
	mutateTempKeyRow(t, c, "exp", func(row *bridgedb.TempKeyPoolEntry) {
		row.CreatedAtMS = time.Now().Add(-25 * time.Hour).UnixMilli()
		row.ExpiresAtMS = time.Now().Add(-time.Hour).UnixMilli()
	})
	if errs := c.tempKeyGateSweep(context.Background()); len(errs) != 0 {
		t.Fatalf("removal sweep errors = %v", errs)
	}
	models := readTempKeyModels(t, modelsPath)
	if _, ok := models["temp-key-exp"]; ok {
		t.Fatal("expired key stayed in models.json")
	}
	if _, ok := models["temp-key-iso"]; ok {
		t.Fatal("isolated sibling was re-projected into models.json by another row's removal")
	}
}

func writeTempKeyProviders(t *testing.T, path string, providers map[string]map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(map[string]any{"providers": providers}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestTempKeyColdStartReconcileRepairsProjection pins the startup reader/writer
// reconciliation: a stale projection must converge to the durable pool state
// without mutating rows or secrets. The generated provider keeps the cred://
// reference and never contains the plaintext key.
func TestTempKeyColdStartReconcileRepairsProjection(t *testing.T) {
	tempKeyGateApplyEnv(t)
	c, _, _, modelsPath := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	for _, name := range []string{"live", "iso"} {
		w := doReq(h, "POST", "/api/temp-keys", "admin", "apw",
			tempKeyAddBody(t, name, tempKeyGoodSecret, srv.URL+"/v1"))
		if w.Code != http.StatusOK {
			t.Fatalf("add %s status=%d body=%s", name, w.Code, w.Body.String())
		}
	}
	mutateTempKeyRow(t, c, "iso", func(row *bridgedb.TempKeyPoolEntry) {
		row.ProbeStatus, row.ConsecutiveFailures = "auth_disabled", 1
	})
	if errs := c.tempKeyGateSweep(context.Background()); len(errs) != 0 {
		t.Fatalf("isolation sweep errors = %v", errs)
	}

	// Simulate a projection left behind by a crash: the live provider is
	// missing while the isolated row still exists in the pool.
	providers := readTempKeyModels(t, modelsPath)
	delete(providers, "temp-key-live")
	writeTempKeyProviders(t, modelsPath, providers)

	if err := c.reconcileTempKeyModels(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	after := readTempKeyModels(t, modelsPath)
	if _, ok := after["temp-key-iso"]; ok {
		t.Fatal("cold-start reconcile re-projected an isolated key")
	}
	live, ok := after["temp-key-live"]
	if !ok {
		t.Fatal("cold-start reconcile did not restore the active key")
	}
	if got := live["apiKey"]; got != "cred://ai/live" {
		t.Fatalf("generated apiKey = %v, want cred://ai/live", got)
	}
	if _, ok := after["keep"]; !ok {
		t.Fatal("cold-start reconcile dropped an unrelated provider")
	}
	raw, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) {
		t.Fatal("models.json invalid after reconcile")
	}
	if strings.Contains(string(raw), tempKeyGoodSecret) {
		t.Fatal("models.json contains the plaintext secret")
	}
}

// TestTempKeyColdStartReconcileDropsOrphanAndSkipsUnrelated pins both sides of
// the startup decision: an orphan temp provider is dropped, but a models.json
// with no temp-key involvement is left byte-for-byte untouched.
func TestTempKeyColdStartReconcileDropsOrphanAndSkipsUnrelated(t *testing.T) {
	c, _, _, modelsPath := setupTempKeysDash(t)
	// A deployment has migrated the pool DB before dash starts. Open it once
	// so reconciliation sees the real empty table instead of a missing file.
	st, err := c.openTempKeyDBWrite()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	providers := readTempKeyModels(t, modelsPath)
	providers["temp-key-orphan"] = map[string]any{
		"name": "Temp Key orphan", "api": "openai-completions",
		"baseUrl": "https://orphan.example/v1", "apiKey": "cred://ai/orphan",
		"models": []any{map[string]any{"id": "orphan-model"}},
	}
	writeTempKeyProviders(t, modelsPath, providers)
	if err := c.reconcileTempKeyModels(context.Background()); err != nil {
		t.Fatalf("reconcile orphan: %v", err)
	}
	after := readTempKeyModels(t, modelsPath)
	if _, ok := after["temp-key-orphan"]; ok {
		t.Fatal("cold-start reconcile kept an orphan temp provider")
	}
	if _, ok := after["keep"]; !ok {
		t.Fatal("cold-start reconcile dropped an unrelated provider")
	}

	writeTempKeyProviders(t, modelsPath, map[string]map[string]any{
		"keep": {"api": "openai-completions", "apiKey": "$KEEP_KEY"},
	})
	before, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.reconcileTempKeyModels(context.Background()); err != nil {
		t.Fatalf("reconcile noop: %v", err)
	}
	afterRaw, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(afterRaw) {
		t.Fatalf("unrelated models.json was rewritten:\nbefore=%s\nafter=%s", before, afterRaw)
	}
}
