package dash

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// Empty observations must stay UNKNOWN: an absent source is not an observed
// zero and an empty metric set is not a converged pool.
func TestShadowStatusNeverPassesEmptyObservations(t *testing.T) {
	if got := shadowFreshness(nil).Status; got != DBReadShadowStatusUnknown {
		t.Fatalf("empty freshness=%s want UNKNOWN", got)
	}
	if got := aggregateShadowPoolStatus(nil); got != DBReadShadowStatusUnknown {
		t.Fatalf("empty pool metrics=%s want UNKNOWN", got)
	}
}

// A live DB session whose backend cannot be attributed to a pool makes every
// per-pool session count potentially incomplete, so it must surface UNKNOWN
// instead of being silently dropped and leaving the pool green.
func TestDBReadShadowUnattributedSessionIsUnknown(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	nowMS := time.Now().UnixMilli()
	ctx := context.Background()
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Source: bridgedb.SourceBridge, Role: "dash", NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	snap := bridgedb.DashSnapshot{
		ObservedAtMS: nowMS - 10_000, ComponentsPresent: true, LeasesPresent: true,
		SessionsPresent: true, EventsPresent: true,
		Components: []bridgedb.DashComponent{
			{Name: "colab-1", Kind: "leased", URL: "http://colab-1", State: "active", UpdatedAt: nowMS - 10_000, MetadataJSON: `{"provider":"colab"}`},
		},
		Sessions: []bridgedb.DashSession{
			{SessionID: "s-ghost", Backend: "ghost", State: "active", StartedAt: nowMS - 30_000, HeartbeatAt: nowMS - 10_000, MetadataJSON: `{}`},
		},
	}
	if _, err := st.SyncDashSnapshot(ctx, snap); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	rep := buildDBReadShadowReport(ctx, dbPath, shadowTestLegacyOverview(), nowMS)
	for _, p := range rep.Pools {
		for _, name := range []string{"sessions", "live_sessions"} {
			m := p.Metrics[name]
			if m.Status != DBReadShadowStatusUnknown || !strings.Contains(m.Detail, "unattributed=1") {
				t.Fatalf("pool %s %s=%+v, want UNKNOWN unattributed", p.Pool, name, m)
			}
		}
	}
}

func TestShadowSessionPoolAttribution(t *testing.T) {
	pools := map[string]string{"colab-1": OverviewPoolColab, "device-1": OverviewPoolDevice}
	if got, ok := shadowSessionPool("colab-1", pools); !ok || got != OverviewPoolColab {
		t.Fatalf("configured colab = (%q,%v)", got, ok)
	}
	if got, ok := shadowSessionPool("device-1", pools); !ok || got != OverviewPoolDevice {
		t.Fatalf("configured device = (%q,%v)", got, ok)
	}
	if got, ok := shadowSessionPool("kaggle-x", pools); !ok || got != OverviewPoolKaggle {
		t.Fatalf("name fallback kaggle = (%q,%v)", got, ok)
	}
	if got, ok := shadowSessionPool("ghost", pools); ok || got != "" {
		t.Fatalf("unknown backend = (%q,%v), want unattributed", got, ok)
	}
}
