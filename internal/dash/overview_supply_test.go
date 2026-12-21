package dash

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func writeSupplyWatermarkFixture(t *testing.T, dbPath string, nowMS int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE pool_watermark (
			sample_id INTEGER PRIMARY KEY AUTOINCREMENT,
			observed_at_ms INTEGER NOT NULL,
			pool TEXT NOT NULL,
			relay_agents INTEGER NOT NULL DEFAULT 0,
			relay_observed INTEGER NOT NULL DEFAULT 0,
			provider_active INTEGER NOT NULL DEFAULT 0,
			provider_observed INTEGER NOT NULL DEFAULT 0,
			active_minus_agents INTEGER NOT NULL DEFAULT 0,
			cooldown_until_max INTEGER NOT NULL DEFAULT 0,
			successor_state TEXT,
			telemetry_bytes INTEGER NOT NULL DEFAULT 0,
			telemetry_observed INTEGER NOT NULL DEFAULT 0,
			df_free_bytes INTEGER NOT NULL DEFAULT 0,
			df_observed INTEGER NOT NULL DEFAULT 0,
			UNIQUE(pool, observed_at_ms)
		)`,
		`CREATE TABLE supply_alerts (
			alert_id TEXT PRIMARY KEY,
			dedupe_key TEXT NOT NULL,
			rule TEXT NOT NULL,
			object TEXT NOT NULL,
			state TEXT NOT NULL,
			severity TEXT NOT NULL DEFAULT 'warn',
			opened_at_ms INTEGER NOT NULL,
			last_seen_at_ms INTEGER NOT NULL,
			closed_at_ms INTEGER NOT NULL DEFAULT 0,
			observed_value REAL NOT NULL DEFAULT 0,
			threshold_value REAL NOT NULL DEFAULT 0,
			summary TEXT NOT NULL DEFAULT '',
			updated_at_ms INTEGER NOT NULL
		)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO pool_watermark
		(observed_at_ms,pool,relay_agents,relay_observed,provider_active,provider_observed,active_minus_agents,successor_state)
		VALUES(?,?,?,?,?,?,?,?)`, nowMS-30_000, "colab", 3, 1, 2, 1, -1, "warm"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO pool_watermark
		(observed_at_ms,pool,relay_agents,relay_observed,provider_active,provider_observed,active_minus_agents,successor_state)
		VALUES(?,?,?,?,?,?,?,?)`, nowMS-30_000, "kaggle", 1, 1, 1, 1, 0, "active"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO pool_watermark
		(observed_at_ms,pool,relay_agents,relay_observed,provider_active,provider_observed,active_minus_agents,successor_state)
		VALUES(?,?,?,?,?,?,?,?)`, nowMS-30_000, "resident", 2, 1, 2, 1, 0, "none"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO pool_watermark
		(observed_at_ms,pool,relay_agents,relay_observed,provider_active,provider_observed,active_minus_agents)
		VALUES(?,?,?,?,?,?,?)`, nowMS-30_000, "modelscope", 4, 1, 4, 1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO supply_alerts
		(alert_id,dedupe_key,rule,object,state,severity,opened_at_ms,last_seen_at_ms,observed_value,threshold_value,summary,updated_at_ms)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		"alert-1", "pool_agents_low:kaggle", "pool_agents_low", "kaggle", "open", "warn",
		nowMS-60_000, nowMS-30_000, 1, 2, "kaggle relay_agents=1", nowMS-30_000); err != nil {
		t.Fatal(err)
	}
}

func TestOverviewSupplyWatermarkPerPoolReconciliation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	nowMS := time.Now().UnixMilli()
	writeSupplyWatermarkFixture(t, dbPath, nowMS)

	cfg := Config{
		History: 5, BridgeDBPath: dbPath,
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	col := New(loadRouter(t, ""), cfg)
	snap := col.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("overview missing")
	}
	// Exercise the real API encoding too (verbatim overview fields).
	raw, err := json.Marshal(snap.Overview)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Pools []map[string]any `json:"pools"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Pools) != 4 {
		t.Fatalf("pools=%d", len(decoded.Pools))
	}
	byPool := map[string]map[string]any{}
	for _, p := range decoded.Pools {
		byPool[p["pool"].(string)] = p
	}
	wantAgents := map[string]float64{"colab": 3, "kaggle": 1, "local": 2}
	for pool, want := range wantAgents {
		p := byPool[pool]
		if p["supply_status"] != "ok" {
			t.Errorf("%s supply_status=%v want ok (pool=%v)", pool, p["supply_status"], p)
		}
		if got, ok := p["relay_agents"].(float64); !ok || got != want {
			t.Errorf("%s relay_agents=%v want %v", pool, p["relay_agents"], want)
		}
		if age, ok := p["supply_age_s"].(float64); !ok || age < 0 || age > 120 {
			t.Errorf("%s supply_age_s=%v not fresh age", pool, p["supply_age_s"])
		}
	}
	if _, present := byPool["device"]["relay_agents"]; present {
		t.Errorf("device pool has no supply mapping, must not synthesize relay_agents: %v", byPool["device"])
	}
	if st, _ := byPool["device"]["supply_status"].(string); st != "no_data" {
		t.Errorf("device supply_status=%v want no_data", byPool["device"]["supply_status"])
	}
}

func TestOverviewSupplyMissingPoolIsNoDataNotZero(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	nowMS := time.Now().UnixMilli()
	writeSupplyWatermarkFixture(t, dbPath, nowMS)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Remove kaggle from latest watermark epoch: missing must be no_data, not 0.
	if _, err := db.Exec(`DELETE FROM pool_watermark WHERE pool='kaggle'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	cfg := Config{
		History: 5, BridgeDBPath: dbPath,
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	snap := New(loadRouter(t, ""), cfg).Refresh(context.Background())
	raw, err := json.Marshal(snap.Overview)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Pools []map[string]any `json:"pools"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, p := range decoded.Pools {
		if p["pool"] != "kaggle" {
			continue
		}
		if p["supply_status"] != "no_data" {
			t.Fatalf("missing kaggle supply_status=%v want no_data", p["supply_status"])
		}
		if _, zero := p["relay_agents"]; zero {
			t.Fatalf("missing kaggle must omit relay_agents, not report 0: %v", p)
		}
		return
	}
	t.Fatal("kaggle pool missing")
}

func TestOverviewSupplyStaleAndMissingDB(t *testing.T) {
	dir := t.TempDir()
	// Missing DB: all mapped pools no_data, never synthetic 0; overview still 200.
	cfg := Config{
		History: 5, BridgeDBPath: filepath.Join(dir, "absent.db"),
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	col := New(loadRouter(t, ""), cfg)
	snap := col.Refresh(context.Background())
	raw, err := json.Marshal(snap.Overview)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Pools []map[string]any `json:"pools"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, p := range decoded.Pools {
		pool, _ := p["pool"].(string)
		if pool != OverviewPoolColab && pool != OverviewPoolKaggle && pool != OverviewPoolLocal {
			continue
		}
		if p["supply_status"] != "no_data" {
			t.Fatalf("missing DB %s supply_status=%v agents=%v, want no_data", pool, p["supply_status"], p["relay_agents"])
		}
		if _, has := p["relay_agents"]; has {
			t.Fatalf("missing DB %s must omit relay_agents not report 0: %v", pool, p)
		}
	}
	// Real handler path returns JSON with no_data.
	h := col.Handler("admin:apw")
	w := doReq(h, "GET", "/api/state", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state status=%d", w.Code)
	}

	// Stale row (older than 5m) keeps last known value but marks stale.
	dbPath := filepath.Join(dir, "stale.db")
	oldMS := time.Now().Add(-10 * time.Minute).UnixMilli()
	writeSupplyWatermarkFixture(t, dbPath, oldMS)
	cfg.BridgeDBPath = dbPath
	cfg.SessionEventsPath = filepath.Join(dir, "missing-events.jsonl")
	snap2 := New(loadRouter(t, ""), cfg).Refresh(context.Background())
	raw2, err := json.Marshal(snap2.Overview)
	if err != nil {
		t.Fatal(err)
	}
	var decoded2 struct {
		Pools []map[string]any `json:"pools"`
	}
	if err := json.Unmarshal(raw2, &decoded2); err != nil {
		t.Fatal(err)
	}
	for _, p := range decoded2.Pools {
		if p["pool"] != OverviewPoolColab {
			continue
		}
		if p["supply_status"] != "stale" || p["relay_agents"] != float64(3) {
			t.Fatalf("stale colab supply_status=%v agents=%v, want stale/3", p["supply_status"], p["relay_agents"])
		}
		return
	}
	t.Fatal("colab pool missing")
}

func TestOverviewSupplyStaleRelayObservationIsStaleNotFresh(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	nowMS := time.Now().UnixMilli()
	writeSupplyWatermarkFixture(t, dbPath, nowMS)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE pool_watermark SET relay_observed=0 WHERE pool='colab'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	cfg := Config{
		History: 5, BridgeDBPath: dbPath,
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	snap := New(loadRouter(t, ""), cfg).Refresh(context.Background())
	raw, err := json.Marshal(snap.Overview)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Pools []map[string]any `json:"pools"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, p := range decoded.Pools {
		if p["pool"] != OverviewPoolColab {
			continue
		}
		if p["supply_status"] != "stale" {
			t.Fatalf("relay_observed=0 colab supply_status=%v want stale", p["supply_status"])
		}
		if p["relay_agents"] != float64(3) || p["relay_observed"] == true {
			t.Fatalf("stale last-known colab=%v", p)
		}
		return
	}
	t.Fatal("colab pool missing")
}
