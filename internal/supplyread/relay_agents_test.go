package supplyread

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestReadRelayAgentsFreshStaleMissing(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PublishRelaySnapshot(ctx, bridgedb.RelaySnapshot{
		ObservedAtMS: now.UnixMilli(),
		Groups: []bridgedb.ObservedRelayGroup{
			{Port: 18881, Enabled: true, Agents: 2, Members: []string{"colab-a", "colab-b"}},
			{Port: 18882, Enabled: true, Agents: 1, Members: []string{"local-a"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	fresh, err := ReadRelayAgents(ctx, path, now.UnixMilli(), 5*60*1000)
	if err != nil || fresh.Status != StatusOK || fresh.ByPool[PoolColab] != 2 || fresh.ByPool[PoolResident] != 1 {
		t.Fatalf("fresh=%+v err=%v", fresh, err)
	}
	stale, err := ReadRelayAgents(ctx, path, now.Add(10*time.Minute).UnixMilli(), 5*60*1000)
	if err != nil || stale.Status != StatusStale || len(stale.ByPool) != 0 || stale.Total != 0 {
		t.Fatalf("stale=%+v err=%v", stale, err)
	}
	missing, err := ReadRelayAgents(ctx, filepath.Join(t.TempDir(), "none.db"), now.UnixMilli(), 5*60*1000)
	if err != nil || missing.Status != StatusNoData || len(missing.ByPool) != 0 {
		t.Fatalf("missing=%+v err=%v", missing, err)
	}
}
