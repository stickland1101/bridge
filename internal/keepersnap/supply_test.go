package keepersnap

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func writeKeeperSupplyDB(t *testing.T, path string, observedMS int64, includeKaggle bool) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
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
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(pool string, agents, relayObs int, state string) {
		if _, err := db.Exec(`INSERT INTO pool_watermark
			(observed_at_ms,pool,relay_agents,relay_observed,provider_active,provider_observed,active_minus_agents,successor_state)
			VALUES(?,?,?,?,?,?,?,?)`, observedMS, pool, agents, relayObs, agents, 1, 0, state); err != nil {
			t.Fatal(err)
		}
	}
	insert("colab", 3, 1, "warm")
	if includeKaggle {
		insert("kaggle", 1, 1, "active")
	}
	insert("resident", 2, 1, "none")
	if _, err := db.Exec(`INSERT INTO supply_alerts
		(alert_id,dedupe_key,rule,object,state,severity,opened_at_ms,last_seen_at_ms,observed_value,threshold_value,summary,updated_at_ms)
		VALUES('a1','pool_agents_low:kaggle','pool_agents_low','kaggle','open','warn',?,?,1,2,'kaggle low',?)`,
		observedMS-1000, observedMS, observedMS); err != nil {
		t.Fatal(err)
	}
}

func TestCollectSupplyPerPoolAndMissingNotZero(t *testing.T) {
	root := t.TempDir()
	memPath := filepath.Join(root, "meminfo")
	writeTestFile(t, memPath, []byte("MemAvailable: 1048576 kB\n"), 0o600)
	dbPath := filepath.Join(root, "bridge.db")
	now := time.Unix(1800000000, 0)
	writeKeeperSupplyDB(t, dbPath, now.UnixMilli()-20_000, true)
	if err := os.MkdirAll(filepath.Join(root, "tr"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		DiskPath: root, MeminfoPath: memPath, StateDir: filepath.Join(root, "state"),
		TranscriptsPath: filepath.Join(root, "tr"), InboxPath: filepath.Join(root, "inbox"),
		BridgeDBPath: dbPath, Now: func() time.Time { return now },
	}
	snap := Collect(cfg)
	if snap.Supply.Status != "ok" {
		t.Fatalf("supply status=%q err=%q pools=%+v", snap.Supply.Status, snap.Supply.Error, snap.Supply.Pools)
	}
	for _, p := range snap.Supply.Pools {
		switch p.Pool {
		case "colab":
			if p.Status != "ok" || p.RelayAgents == nil || *p.RelayAgents != 3 || p.AgeS == nil || *p.AgeS != 20 {
				t.Fatalf("colab=%+v", p)
			}
		case "kaggle":
			if p.Status != "ok" || p.RelayAgents == nil || *p.RelayAgents != 1 {
				t.Fatalf("kaggle=%+v", p)
			}
		case "resident":
			if p.Status != "ok" || p.RelayAgents == nil || *p.RelayAgents != 2 {
				t.Fatalf("resident=%+v", p)
			}
		case "modelscope":
			if p.Status != "no_data" || p.RelayAgents != nil {
				t.Fatalf("modelscope=%+v must be no_data/nil", p)
			}
		}
	}
	if len(snap.Supply.OpenAlerts) != 1 || snap.Supply.OpenAlerts[0].Object != "kaggle" {
		t.Fatalf("alerts=%+v", snap.Supply.OpenAlerts)
	}
	if len(snap.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", snap.Errors)
	}
	b, err := Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Supply struct {
			Status string           `json:"status"`
			Pools  []map[string]any `json:"pools"`
		} `json:"supply"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, p := range raw.Supply.Pools {
		if p["pool"] == "modelscope" {
			if _, has := p["relay_agents"]; has {
				t.Fatalf("missing modelscope must omit relay_agents not 0: %v", p)
			}
		}
	}

	// Remove kaggle row: required pool missing => aggregate no_data and no
	// synthesized relay_agents, while colab/resident remain ok.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM pool_watermark WHERE pool='kaggle'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	snap2 := Collect(cfg)
	if snap2.Supply.Status != "no_data" {
		t.Fatalf("missing kaggle aggregate status=%q want no_data", snap2.Supply.Status)
	}
	for _, p := range snap2.Supply.Pools {
		if p.Pool == "kaggle" && (p.Status != "no_data" || p.RelayAgents != nil) {
			t.Fatalf("missing kaggle=%+v", p)
		}
	}
}

func TestCollectSupplyStaleAndMissingDB(t *testing.T) {
	root := t.TempDir()
	memPath := filepath.Join(root, "meminfo")
	writeTestFile(t, memPath, []byte("MemAvailable: 1048576 kB\n"), 0o600)
	now := time.Unix(1800000000, 0)
	if err := os.MkdirAll(filepath.Join(root, "tr"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Missing DB => no_data, no errors, no synthetic zero.
	cfg := Config{
		DiskPath: root, MeminfoPath: memPath, StateDir: filepath.Join(root, "state"),
		TranscriptsPath: filepath.Join(root, "tr"), InboxPath: filepath.Join(root, "inbox"),
		BridgeDBPath: filepath.Join(root, "missing.db"), Now: func() time.Time { return now },
	}
	snap := Collect(cfg)
	if snap.Supply.Status != "no_data" || len(snap.Supply.Pools) != 4 {
		t.Fatalf("missing db supply=%+v", snap.Supply)
	}
	for _, p := range snap.Supply.Pools {
		if p.Status != "no_data" || p.RelayAgents != nil {
			t.Fatalf("missing db pool=%+v want no_data/nil", p)
		}
	}
	if len(snap.Errors) != 0 {
		t.Fatalf("missing supply db must not fail snapshot: %v", snap.Errors)
	}

	// Stale row: last known number retained but marked stale; age reported.
	staleDB := filepath.Join(root, "stale.db")
	writeKeeperSupplyDB(t, staleDB, now.UnixMilli()-10*60*1000, true)
	cfg.BridgeDBPath = staleDB
	snap2 := Collect(cfg)
	if snap2.Supply.Status != "stale" {
		t.Fatalf("stale aggregate status=%q", snap2.Supply.Status)
	}
	if snap2.Supply.AgeS == nil || *snap2.Supply.AgeS != 600 {
		t.Fatalf("stale age=%v want 600", snap2.Supply.AgeS)
	}
	for _, p := range snap2.Supply.Pools {
		if p.Pool == "colab" {
			if p.Status != "stale" || p.RelayAgents == nil || *p.RelayAgents != 3 {
				t.Fatalf("stale colab=%+v", p)
			}
			return
		}
	}
	t.Fatal("colab missing")
}

func TestCollectSupplyOldSchemaIsNoData(t *testing.T) {
	root := t.TempDir()
	memPath := filepath.Join(root, "meminfo")
	writeTestFile(t, memPath, []byte("MemAvailable: 1048576 kB\n"), 0o600)
	dbPath := filepath.Join(root, "old.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE leases (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := os.MkdirAll(filepath.Join(root, "tr"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		DiskPath: root, MeminfoPath: memPath, StateDir: filepath.Join(root, "state"),
		TranscriptsPath: filepath.Join(root, "tr"), InboxPath: filepath.Join(root, "inbox"),
		BridgeDBPath: dbPath, Now: func() time.Time { return time.Now() },
	}
	snap := Collect(cfg)
	if snap.Supply.Status != "no_data" || len(snap.Errors) != 0 {
		t.Fatalf("old schema supply=%+v errors=%v", snap.Supply, snap.Errors)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatal(err)
	}
}
