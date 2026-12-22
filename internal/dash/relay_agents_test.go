package dash

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestSnapshotReadsRelayAgentsStaleUnknown(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PublishRelaySnapshot(ctx, bridgedb.RelaySnapshot{
		ObservedAtMS: now.UnixMilli(),
		Groups:       []bridgedb.ObservedRelayGroup{{Port: 18881, Enabled: true, Agents: 1, Members: []string{"colab-a"}}},
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	c := &Collector{cfg: Config{BridgeDBPath: path}}
	snap := c.Snapshot()
	if snap.RelayAgents.Status != "ok" || snap.RelayAgents.ByPool["colab"] != 1 {
		t.Fatalf("fresh snapshot relay_agents=%+v", snap.RelayAgents)
	}
	// Rewind observation beyond the freshness window: reader must say stale
	// and omit by_pool (UNKNOWN, never a last-known count).
	st, err = bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	old := now.Add(-30 * time.Minute).UnixMilli()
	if _, err := st.SQL().ExecContext(ctx, `UPDATE relay_agents SET last_seen_at=?, metadata_json='{"pool":"colab","by_pool":"colab","observed_at_ms":0,"freshness":"stale"}'`, old); err != nil {
		t.Fatal(err)
	}
	st.Close()
	snap2 := c.Snapshot()
	if snap2.RelayAgents.Status != "stale" || len(snap2.RelayAgents.ByPool) != 0 || snap2.RelayAgents.Total != 0 {
		t.Fatalf("stale snapshot relay_agents=%+v", snap2.RelayAgents)
	}
}
