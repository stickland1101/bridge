package main

import (
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func waterPool(name string, relay int, relayObs bool, prov int, provObs bool, atMS int64) bridgedb.SupplyPoolSummary {
	return bridgedb.SupplyPoolSummary{Pool: name, RelayAgents: relay, RelayObserved: relayObs,
		ProviderActive: prov, ProviderObserved: provObs, ObservedAtMS: atMS}
}

func waterCodes(sum bridgedb.SupplySummary, nowMS int64, maxAge time.Duration) []string {
	var out []string
	for _, a := range supplyWaterAlerts(sum, nowMS, maxAge) {
		out = append(out, a.Severity+":"+a.Code+":"+a.Pool)
	}
	return out
}

func eqWater(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

func healthyWater(atMS int64) bridgedb.SupplySummary {
	return bridgedb.SupplySummary{Pools: []bridgedb.SupplyPoolSummary{
		waterPool("colab", 1, true, 0, true, atMS),
		waterPool("kaggle", 2, true, 1, true, atMS),
		waterPool("resident", 1, true, 0, true, atMS),
	}}
}

func TestSupplyWaterHealthyBoundary(t *testing.T) {
	// live exactly 1 is not low water; age exactly maxAge is not stale
	eqWater(t, waterCodes(healthyWater(700_000), 1_000_000, 300*time.Second), nil)
	if got := formatSupplyWaterAlerts(nil); got != "water=ok" {
		t.Fatalf("format empty = %q", got)
	}
}

func TestSupplyWaterLowUnknownStale(t *testing.T) {
	sum := healthyWater(1_000_000)
	sum.Pools[0].RelayAgents = 0 // observed zero = low water, not unknown
	sum.Pools[1].RelayObserved = false
	sum.Pools[1].ProviderObserved = false
	sum.Pools[2].ObservedAtMS = 699_000 // 301s old > 300s
	eqWater(t, waterCodes(sum, 1_000_000, 300*time.Second), []string{
		"critical:low_water:colab",
		"critical:unknown_live:kaggle",
		"warning:unknown_warm:kaggle",
		"warning:stale:resident",
	})
}

func TestSupplyWaterMissingRequiredPoolNamed(t *testing.T) {
	sum := bridgedb.SupplySummary{Pools: []bridgedb.SupplyPoolSummary{
		waterPool("colab", 3, true, 1, true, 1_000_000),
		waterPool("resident", 1, true, 0, true, 1_000_000),
	}}
	eqWater(t, waterCodes(sum, 1_000_000, 300*time.Second), []string{
		"warning:stale:kaggle",
		"critical:unknown_live:kaggle",
		"warning:unknown_warm:kaggle",
	})
}

func TestSupplyWaterDefaultMaxAgeAndExtraPool(t *testing.T) {
	sum := healthyWater(699_000)
	sum.Pools = append(sum.Pools, waterPool("modelscope", 0, true, 0, true, 1_000_000))
	// maxAge<=0 defaults to 300s: 301s-old required pools stale, extra pool low
	eqWater(t, waterCodes(sum, 1_000_000, 0), []string{
		"warning:stale:colab",
		"warning:stale:kaggle",
		"critical:low_water:modelscope",
		"warning:stale:resident",
	})
	// custom wider maxAge clears stale, low water remains (critical severity
	// is sorted by pool, global alerts last)
	eqWater(t, waterCodes(sum, 1_000_000, 600*time.Second), []string{
		"critical:low_water:modelscope",
	})
}

func TestFormatSupplyWaterAlerts(t *testing.T) {
	sum := healthyWater(1_000_000)
	sum.Pools[0].RelayAgents = 0
	got := formatSupplyWaterAlerts(supplyWaterAlerts(sum, 1_000_000, 300*time.Second))
	if got != "water=[critical:low_water:colab]" {
		t.Fatalf("format = %q", got)
	}
}
