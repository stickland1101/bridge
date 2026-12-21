package bridgedb

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSupplyWatermarkTelemetryAndDiskAlerts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	pol := DefaultSupplyPolicy()
	pol.TelemetryMinSpanMS = 60_000
	pol.TelemetryBytesPerDay = 2 << 20
	pol.DFFreeMinBytes = 5 << 30
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC).UnixMilli()
	in := SupplyWatermarkInput{
		TelemetryObserved: true, DFObserved: true, Policy: pol,
	}

	in.ObservedAtMS = base
	in.TelemetryBytes = 1 << 20
	in.DFFreeBytes = 10 << 30
	if tr, err := st.RecordSupplyWatermark(ctx, in); err != nil || len(tr) != 0 {
		t.Fatalf("initial sample: transitions=%v err=%v", tr, err)
	}

	in.ObservedAtMS = base + 10*60*1000
	in.TelemetryBytes = 10 << 20
	in.DFFreeBytes = 1 << 30
	tr, err := st.RecordSupplyWatermark(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !hasSupplyTransition(tr, SupplyRuleTelemetry, "telemetry", SupplyAlertOpen) {
		t.Fatalf("telemetry growth did not open: %v", tr)
	}
	if !hasSupplyTransition(tr, SupplyRuleDiskFree, "disk", SupplyAlertOpen) {
		t.Fatalf("low disk did not open: %v", tr)
	}

	in.ObservedAtMS = base + 20*60*1000
	in.DFFreeBytes = 10 << 30
	tr, err = st.RecordSupplyWatermark(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !hasSupplyTransition(tr, SupplyRuleDiskFree, "disk", SupplyAlertClosed) {
		t.Fatalf("disk recovery did not close: %v", tr)
	}

	sum, err := st.SupplySummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Pools) < 3 {
		t.Fatalf("summary pools=%v, want at least colab/kaggle/resident", sum.Pools)
	}
	if !hasOpenSupplyAlert(sum, "telemetry_growth:telemetry") {
		t.Fatalf("summary open alerts=%v, want telemetry alert", sum.OpenAlerts)
	}
}

func hasSupplyTransition(trs []SupplyAlertTransition, rule, object, state string) bool {
	for _, tr := range trs {
		if tr.Rule == rule && tr.Object == object && tr.State == state {
			return true
		}
	}
	return false
}

func hasOpenSupplyAlert(sum SupplySummary, dedupe string) bool {
	for _, a := range sum.OpenAlerts {
		if a.DedupeKey == dedupe {
			return true
		}
	}
	return false
}

func TestSupplyRelayFreshnessFromImportedGroupUpdatedAt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC).UnixMilli()
	meta := `{"port":18881,"enabled":true,"agents":1,"members":["colab-a"],"backends":["colab-a"]}`
	group := RelayGroup{Name: "18881", Listen: "127.0.0.1:18881", Enabled: true,
		ControlState: "active", UpdatedAt: base - 10*60*1000, MetadataJSON: meta}
	if err := st.SyncRelayGroups(ctx, []RelayGroup{group}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordSupplyWatermark(ctx, SupplyWatermarkInput{ObservedAtMS: base}); err != nil {
		t.Fatal(err)
	}
	sum, err := st.SupplySummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := supplyPoolByName(sum, "colab"); p == nil || p.RelayObserved {
		t.Fatalf("stale imported relay group must not be relay_observed: %+v", p)
	}
	if len(sum.OpenAlerts) != 0 {
		t.Fatalf("stale relay must not open alerts: %+v", sum.OpenAlerts)
	}

	group.UpdatedAt = base
	if err := st.SyncRelayGroups(ctx, []RelayGroup{group}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordSupplyWatermark(ctx, SupplyWatermarkInput{ObservedAtMS: base + 1000}); err != nil {
		t.Fatal(err)
	}
	sum, err = st.SupplySummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := supplyPoolByName(sum, "colab"); p == nil || !p.RelayObserved || p.RelayAgents != 1 {
		t.Fatalf("fresh imported relay group must be relay_observed with agents=1: %+v", p)
	}
	if !hasOpenSupplyAlert(sum, "pool_agents_low:colab") {
		t.Fatalf("fresh imported relay group should open colab low alert: %+v", sum.OpenAlerts)
	}
}

func TestSupplyRelayObservedIsPerPool(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC).UnixMilli()
	meta := `{"port":18881,"enabled":true,"agents":1,"members":["colab-a"],"backends":["colab-a"]}`
	group := RelayGroup{Name: "18881", Listen: "127.0.0.1:18881", Enabled: true,
		ControlState: "active", UpdatedAt: base, MetadataJSON: meta}
	if err := st.SyncRelayGroups(ctx, []RelayGroup{group}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordSupplyWatermark(ctx, SupplyWatermarkInput{ObservedAtMS: base + 1000}); err != nil {
		t.Fatal(err)
	}
	sum, err := st.SupplySummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := supplyPoolByName(sum, SupplyPoolColab); p == nil || !p.RelayObserved || p.RelayAgents != 1 {
		t.Fatalf("colab is covered by relay and must be observed: %+v", p)
	}
	for _, pool := range []string{SupplyPoolKaggle, SupplyPoolResident} {
		p := supplyPoolByName(sum, pool)
		if p == nil {
			t.Fatalf("%s row missing: %+v", pool, sum.Pools)
		}
		if p.RelayObserved {
			t.Fatalf("%s was not covered by relay and must not publish relay_observed: %+v", pool, p)
		}
	}
}

func supplyPoolByName(sum SupplySummary, name string) *SupplyPoolSummary {
	for i := range sum.Pools {
		if sum.Pools[i].Pool == name {
			return &sum.Pools[i]
		}
	}
	return nil
}
