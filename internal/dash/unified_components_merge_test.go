package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// TestUnifiedComponentsKeepDynamicCards 覆盖 components 统一读启用后，
// 租约卡与 provider discovery 卡不能被 components 表整表替换丢掉。
func TestUnifiedComponentsKeepDynamicCards(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := st.SyncDashComponents(ctx, []bridgedb.DashComponent{
		{
			Name: "local", Kind: "local", URL: "http://127.0.0.1:1",
			Priority: 1, SessionEnabled: true, State: "active", UpdatedAt: now,
		},
		{
			Name: "colab-a", Kind: "leased", URL: "http://127.0.0.1:2",
			Priority: 2, SessionEnabled: true, State: "active", UpdatedAt: now,
		},
	}, now*1000); err != nil {
		t.Fatal(err)
	}
	leaseMeta, _ := json.Marshal(map[string]any{
		"lease": map[string]any{
			"backend":    "colab-a",
			"kind":       "colab",
			"id":         "lease-colab-a",
			"status":     "active",
			"expires_at": now + 3600,
			"updated":    now,
		},
	})
	if _, err := st.SyncDashLeases(ctx, []bridgedb.DashLease{{
		LeaseID: "lease-colab-a", Kind: "colab", Source: "bridge",
		Backend: "colab-a", State: "active", UpdatedAt: now,
		MetadataJSON: string(leaseMeta),
	}}, now*1000); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	providerDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, providerDir, "acme.json", fmt.Sprintf(`{
  "provider": "acme", "kind": "resident", "updated_at": %d,
  "backends": [{"name":"acme-a","state":"healthy","health_ok":true,"load":0.2,"mem_pct":30,
    "sessions":{"active":1,"max":2},"priority":4}]
}`, now))

	t.Setenv(bridgedb.ReadEnv, "components,leases")
	cfg := Config{
		History: 5, BridgeDBPath: dbPath, LegacySQLiteReads: true,
		ProviderStatusDir: providerDir,
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	snap := New(loadRouter(t, ""), cfg).Refresh(ctx)

	byName := cardsByName(snap)
	for _, want := range []string{"local", "colab-a", "acme-a"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing card %q; got %+v", want, snap.Backends)
		}
	}
	if got := len(snap.Backends); got != 3 {
		t.Fatalf("card count=%d want 3 (dedupe colab-a), got %+v", got, snap.Backends)
	}
	if byName["colab-a"].Kind != "colab" {
		t.Fatalf("colab-a should be the dynamic lease card, got %+v", byName["colab-a"])
	}
	if byName["acme-a"].Kind != "provider" {
		t.Fatalf("acme-a should be the provider discovery card, got %+v", byName["acme-a"])
	}
}
