package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestSupplyStaleDetail(t *testing.T) {
	now := time.Unix(1800000000, 0).UnixMilli()
	fresh := bridgedb.SupplySummary{Pools: []bridgedb.SupplyPoolSummary{
		{Pool: "colab", ObservedAtMS: now - 60_000, RelayObserved: true},
		{Pool: "kaggle", ObservedAtMS: now - 2*60_000, RelayObserved: true},
		{Pool: "resident", ObservedAtMS: now - 60_000, RelayObserved: true},
	}}
	if got := supplyStaleDetail(fresh, now, 0); got != "" {
		t.Fatalf("max-age=0 is display only, got %q", got)
	}
	if got := supplyStaleDetail(fresh, now, 5*time.Minute); got != "" {
		t.Fatalf("fresh supply reported stale: %q", got)
	}
	if got := supplyStaleDetail(fresh, now, time.Minute); !strings.Contains(got, "kaggle") {
		t.Fatalf("old pool must be named: %q", got)
	}
	if got := supplyStaleDetail(bridgedb.SupplySummary{}, now, time.Minute); got == "" {
		t.Fatal("no rows must be stale, not a fresh zero")
	}
	missing := bridgedb.SupplySummary{Pools: []bridgedb.SupplyPoolSummary{{Pool: "resident"}}}
	if got := supplyStaleDetail(missing, now, time.Minute); !strings.Contains(got, "resident") {
		t.Fatalf("missing observation must be named: %q", got)
	}
}

func newSupplyCLIFixture(t *testing.T, pool string, agents int, relayObserved bool) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	observed := 0
	if relayObserved {
		observed = 1
	}
	if _, err := st.SQL().ExecContext(ctx, `INSERT INTO pool_watermark
		(observed_at_ms,pool,relay_agents,relay_observed) VALUES(?,?,?,?)`,
		time.Now().UnixMilli(), pool, agents, observed); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDBSupplyTextUnknownNotZero(t *testing.T) {
	path := newSupplyCLIFixture(t, "kaggle", 0, false)
	out := captureStdout(t, func() { dbSupply(path, false, 0) })
	if strings.Contains(out, "kaggle=0") {
		t.Fatalf("unobserved relay rendered as zero: %q", out)
	}
	if !strings.Contains(out, "kaggle=UNKNOWN") {
		t.Fatalf("unobserved relay must be UNKNOWN: %q", out)
	}
	for _, pool := range []string{"colab", "resident"} {
		if !strings.Contains(out, pool+"=UNKNOWN") {
			t.Fatalf("missing pool %s must be UNKNOWN, not omitted: %q", pool, out)
		}
	}
}

func TestSupplyStaleDetailRequiresEveryDefaultPool(t *testing.T) {
	now := time.Unix(1800000000, 0).UnixMilli()
	sum := bridgedb.SupplySummary{Pools: []bridgedb.SupplyPoolSummary{
		{Pool: "colab", ObservedAtMS: now - 60_000, RelayObserved: true},
		{Pool: "resident", ObservedAtMS: now - 60_000, RelayObserved: true},
	}}
	got := supplyStaleDetail(sum, now, time.Minute)
	if !strings.Contains(got, "kaggle") {
		t.Fatalf("a missing default pool must be stale, not silently fresh: %q", got)
	}
}

func TestSupplyStaleDetailUnobservedRelayIsUnknown(t *testing.T) {
	now := time.Unix(1800000000, 0).UnixMilli()
	sum := bridgedb.SupplySummary{Pools: []bridgedb.SupplyPoolSummary{
		{Pool: "colab", ObservedAtMS: now - 60_000, RelayObserved: true},
		{Pool: "kaggle", ObservedAtMS: now - 60_000, RelayObserved: false},
		{Pool: "resident", ObservedAtMS: now - 60_000, RelayObserved: true},
	}}
	got := supplyStaleDetail(sum, now, time.Minute)
	if !strings.Contains(got, "kaggle") || !strings.Contains(got, "UNKNOWN") {
		t.Fatalf("an unobserved relay row is UNKNOWN and must be stale: %q", got)
	}
}

func TestSupplyStaleDetailOptionalUnobservedDoesNotFail(t *testing.T) {
	now := time.Unix(1800000000, 0).UnixMilli()
	sum := bridgedb.SupplySummary{Pools: []bridgedb.SupplyPoolSummary{
		{Pool: "colab", ObservedAtMS: now - 60_000, RelayObserved: true},
		{Pool: "kaggle", ObservedAtMS: now - 60_000, RelayObserved: true},
		{Pool: "resident", ObservedAtMS: now - 60_000, RelayObserved: true},
		{Pool: "modelscope", ObservedAtMS: now - 60_000, RelayObserved: false},
	}}
	if got := supplyStaleDetail(sum, now, time.Minute); got != "" {
		t.Fatalf("an optional pool without relay evidence must not fail the default-pool gate: %q", got)
	}
}
