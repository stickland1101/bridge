package dash

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/placement"
	"github.com/stickland1101/bridge/internal/telemetry"
)

func telemetryPtrI64(v int64) *int64     { return &v }
func telemetryPtrF64(v float64) *float64 { return &v }

func TestApplyHealthProjectsAndPersistsExecutorTelemetry(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	c := New(loadRouter(t, ""), Config{History: 5, ExecutorTelemetryDBPath: dbPath})
	captured := time.Now().Add(-5 * time.Second).UnixMilli()
	snap := telemetry.Snapshot{
		Backend: "exec-a", CapturedAtMS: telemetryPtrI64(captured), Source: telemetry.SourceMeasured,
		MemTotalMB: telemetryPtrI64(4096), MemAvailMB: nil,
		Load1: telemetryPtrF64(0), ACPSessions: telemetryPtrI64(0),
	}
	card := Backend{Name: "exec-a"}
	c.applyHealth(&card, client.Health{
		OK: true, Name: "exec-a", Sessions: 0, Telemetry: &snap,
	})
	if card.Telemetry == nil {
		t.Fatal("card telemetry projection missing")
	}
	v := card.Telemetry
	if v.Source != telemetry.SourceMeasured || v.Stale || v.StaleReason != "" {
		t.Fatalf("view source/staleness wrong: %+v", v)
	}
	if v.MemTotalMB == nil || *v.MemTotalMB != 4096 || v.MemAvailMB != nil {
		t.Fatalf("memory null distinction lost: %+v", v)
	}
	if v.Load1 == nil || *v.Load1 != 0 || v.ACPSessions == nil || *v.ACPSessions != 0 {
		t.Fatalf("explicit zero lost: %+v", v)
	}
	if v.Complete {
		t.Fatalf("missing MemAvailMB must remain incomplete: %+v", v)
	}

	ro, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: dbPath, Role: "test", Source: bridgedb.SourceBridge, ReadOnly: true})
	if err != nil {
		t.Fatalf("open telemetry db: %v", err)
	}
	defer ro.Close()
	got, err := ro.GetExecutorTelemetry(context.Background(), "exec-a")
	if err != nil {
		t.Fatalf("read persisted telemetry: %v", err)
	}
	if got.Snapshot.MemTotalMB == nil || *got.Snapshot.MemTotalMB != 4096 ||
		got.Snapshot.MemAvailMB != nil || got.Snapshot.Load1 == nil || *got.Snapshot.Load1 != 0 {
		t.Fatalf("persisted telemetry wrong: %+v", got.Snapshot)
	}
}

func TestApplyHealthTelemetryPersistFailureIsBestEffort(t *testing.T) {
	c := New(loadRouter(t, ""), Config{History: 5, ExecutorTelemetryDBPath: "/dev/null/bridge.db"})
	captured := time.Now().UnixMilli()
	snap := telemetry.NewMeasured("exec-b", captured, 2048, true, 1024, true, 1.5, true, 2, true)
	card := Backend{Name: "exec-b"}
	c.applyHealth(&card, client.Health{OK: true, Name: "exec-b", Sessions: 2, Telemetry: &snap})
	if card.Telemetry == nil || !card.OK || card.Telemetry.MemTotalMB == nil || *card.Telemetry.MemTotalMB != 2048 {
		t.Fatalf("probe/card must still work when DB write fails: %+v", card)
	}
}

func TestProviderTelemetryMarksStaleAndSyntheticProjection(t *testing.T) {
	now := time.UnixMilli(1_797_500_000_000)
	oldSec := now.Add(-10 * time.Minute).Unix()
	cards := providerCards([]ProviderStatus{{
		Provider: "colab", Kind: "leased", UpdatedAt: oldSec,
		Backends: []ProviderBackendStatus{{
			Name: "colab-a", State: "healthy", HealthOK: true,
			Load: 1.25, MemPct: 55,
			Sessions: ProviderSessions{Active: 2, Max: 4},
		}},
	}}, nil, now)
	if len(cards) != 1 || cards[0].Telemetry == nil {
		t.Fatalf("provider telemetry missing: %+v", cards)
	}
	v := cards[0].Telemetry
	if v.Source != telemetry.SourceProviderStatus || !v.Stale || v.StaleReason != "age_exceeded" {
		t.Fatalf("provider telemetry stale/source wrong: %+v", v)
	}
	if v.MemTotalMB != nil || v.MemAvailMB != nil || v.MemPct == nil || *v.MemPct != 55 {
		t.Fatalf("provider raw memory must stay nil while mem_pct carried: %+v", v)
	}
	if v.Complete {
		t.Fatalf("provider-status projection cannot be complete measured telemetry: %+v", v)
	}
	est := providerTelemetryView("colab-a", 0, 0.5, 40, now)
	if !est.Stale || est.StaleReason != "missing_timestamp" || est.Source != telemetry.SourceProviderStatus {
		t.Fatalf("missing provider timestamp must be stale: %+v", est)
	}
}

func TestPlacementViewCarriesReadOnlyTelemetryWithoutChangingPins(t *testing.T) {
	rt := loadRouter(t, `{"name":"exec-a","url":"http://127.0.0.1:1","priority":1}`)
	path := filepath.Join(t.TempDir(), "placement.json")
	st, err := placement.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set("cwd:/work", "exec-a", "keep"); err != nil {
		t.Fatal(err)
	}
	c := New(rt, Config{History: 5, Placement: st})
	v := telemetry.Evaluate(telemetry.NewMeasured("exec-a", time.Now().UnixMilli(), 4096, true, 2048, true, 0.4, true, 1, true), time.Now(), telemetry.DefaultStaleAfter)
	c.mu.Lock()
	c.snap = Snapshot{Backends: []Backend{{Name: "exec-a", Telemetry: &v}}}
	c.mu.Unlock()

	pv := c.placementView()
	if len(pv.Backends) != 1 || pv.Backends[0].Name != "exec-a" || pv.Backends[0].Telemetry == nil {
		t.Fatalf("placement telemetry projection missing: %+v", pv)
	}
	if pv.Backends[0].Telemetry.MemTotalMB == nil || *pv.Backends[0].Telemetry.MemTotalMB != 4096 {
		t.Fatalf("placement telemetry values wrong: %+v", pv.Backends[0].Telemetry)
	}
	foundPin := false
	for _, pin := range pv.Pins {
		if pin.Key == "cwd:/work" {
			foundPin = true
			if pin.Backend != "exec-a" || pin.Note != "keep" {
				t.Fatalf("placement pin altered by telemetry: %+v", pin)
			}
		}
	}
	if !foundPin {
		t.Fatalf("placement pin disappeared: %+v", pv.Pins)
	}
}
