package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// import-dash must honor the same Kaggle lease path contract as collect-dash:
// a kaggle-only source is imported and published as an observed lease snapshot.
func TestImportDashHonorsKaggleLeasePath(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	kaggle := filepath.Join(dir, "kaggle-lease.json")
	body := `{"version":1,"leases":[{"id":"kg1","backend":"kaggle-a","status":"active","role":"active","started":1700000000,"updated":1700000006,"expires_at":1700003600}]}`
	if err := os.WriteFile(kaggle, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := func(name string) string { return filepath.Join(dir, name) }
	dbImportDash(dashImportOptions{
		dbPath:          dbPath,
		backendsPath:    missing("no-backends.json"),
		leasesPath:      missing("no-leases.json"),
		colabLease:      missing("no-colab.json"),
		kaggleLease:     kaggle,
		modelScopeLease: missing("no-modelscope.json"),
		sessionsPath:    missing("no-sessions.jsonl"),
		laneqPath:       missing("no-laneq.db"),
		jsonOut:         true,
	})

	ctx := context.Background()
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test", ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, obs, err := st.ListDashLeases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].LeaseID != "kg1" {
		t.Fatalf("kaggle lease not imported: %+v", rows)
	}
	if obs.Source != bridgedb.SourceDashLeases || obs.RowCount != 1 {
		t.Fatalf("lease observation=%+v", obs)
	}
}
