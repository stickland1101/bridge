package main

// One-line keeper view of the supply watermark: per-pool relay agents plus
// open alert keys. The table, not the inbox, is authoritative.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/supplywater"
)

func dbSupply(dbPath string, jsonOut bool, maxAge time.Duration) {
	ctx := context.Background()
	if _, err := os.Stat(dbPath); err != nil {
		if jsonOut {
			_ = json.NewEncoder(os.Stdout).Encode(bridgedb.SupplySummary{})
		} else {
			fmt.Printf("supply no-db path=%s\n", dbPath)
		}
		if maxAge > 0 {
			fmt.Fprintf(os.Stderr, "bridge db supply: stale: no db at %s\n", dbPath)
			os.Exit(1)
		}
		return
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db supply: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	sum, err := store.SupplySummary(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db supply: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(sum)
		if detail := supplyStaleDetail(sum, time.Now().UnixMilli(), maxAge); detail != "" {
			fmt.Fprintf(os.Stderr, "bridge db supply: stale: %s\n", detail)
			os.Exit(1)
		}
		return
	}
	var b strings.Builder
	b.WriteString("supply")
	if sum.ObservedAtMS > 0 {
		b.WriteString(" ts=")
		b.WriteString(time.UnixMilli(sum.ObservedAtMS).UTC().Format(time.RFC3339))
	}
	writeSupplyPools(&b, sum)
	b.WriteString(" ")
	b.WriteString(formatSupplyWaterAlerts(supplyWaterAlerts(sum, time.Now().UnixMilli(), maxAge)))
	fmt.Fprintf(&b, " open=%d", len(sum.OpenAlerts))
	if len(sum.OpenAlerts) > 0 {
		keys := make([]string, 0, len(sum.OpenAlerts))
		for _, a := range sum.OpenAlerts {
			keys = append(keys, a.DedupeKey)
		}
		b.WriteString(" [")
		b.WriteString(strings.Join(keys, ","))
		b.WriteString("]")
	}
	fmt.Println(b.String())
	if detail := supplyStaleDetail(sum, time.Now().UnixMilli(), maxAge); detail != "" {
		fmt.Fprintf(os.Stderr, "bridge db supply: stale: %s\n", detail)
		os.Exit(1)
	}
}

// writeSupplyPools renders every default pool and every extra row the ledger
// has. A pool with no row, or a row whose relay source was not observed, is
// UNKNOWN: printing its stored relay_agents would turn missing into a zero.
func writeSupplyPools(b *strings.Builder, sum bridgedb.SupplySummary) {
	byPool := make(map[string]bridgedb.SupplyPoolSummary, len(sum.Pools))
	for _, p := range sum.Pools {
		byPool[p.Pool] = p
	}
	required := make(map[string]bool, len(bridgedb.RequiredSupplyPools()))
	for _, pool := range bridgedb.RequiredSupplyPools() {
		required[pool] = true
		p, ok := byPool[pool]
		appendSupplyPool(b, pool, p, ok)
	}
	for _, p := range sum.Pools {
		if required[p.Pool] {
			continue
		}
		appendSupplyPool(b, p.Pool, p, true)
	}
}

func appendSupplyPool(b *strings.Builder, pool string, p bridgedb.SupplyPoolSummary, ok bool) {
	fmt.Fprintf(b, " %s=", pool)
	if !ok || !p.RelayObserved {
		b.WriteString("UNKNOWN")
		return
	}
	fmt.Fprintf(b, "%d", p.RelayAgents)
}

// supplyStaleDetail returns an empty string when the newest sample for every
// pool is within maxAge and every default pool has fresh relay evidence.
// maxAge<=0 means display only. A pool with no row is stale, never a synthetic
// fresh zero; an unobserved relay source is UNKNOWN, not a zero. Optional pools
// (for example modelscope when its source is absent) are age-checked but do not
// fail the gate merely because relay did not report them.
func supplyStaleDetail(sum bridgedb.SupplySummary, nowMS int64, maxAge time.Duration) string {
	if maxAge <= 0 {
		return ""
	}
	if len(sum.Pools) == 0 {
		return "no pool_watermark rows"
	}
	limit := maxAge.Milliseconds()
	for _, p := range sum.Pools {
		if p.ObservedAtMS <= 0 {
			return fmt.Sprintf("pool %s has no observation", p.Pool)
		}
		age := nowMS - p.ObservedAtMS
		if age < 0 {
			age = 0
		}
		if age > limit {
			return fmt.Sprintf("pool %s age=%s > %s", p.Pool, time.Duration(age)*time.Millisecond, maxAge)
		}
	}
	present := make(map[string]bridgedb.SupplyPoolSummary, len(sum.Pools))
	for _, p := range sum.Pools {
		present[p.Pool] = p
	}
	for _, pool := range bridgedb.RequiredSupplyPools() {
		p, ok := present[pool]
		if !ok {
			return fmt.Sprintf("pool %s has no row in the latest watermark", pool)
		}
		if !p.RelayObserved {
			return fmt.Sprintf("pool %s relay unobserved (UNKNOWN)", pool)
		}
	}
	return ""
}

// supplyWaterAlerts is the production caller for internal/supplywater:
// it maps the latest pool watermark summary into water-level samples and
// evaluates low-water / unknown / stale alerts. An unobserved relay or
// provider source stays nil (UNKNOWN), never a synthetic zero; a required
// pool with no row is named with unknown/stale alerts instead of vanishing.
func supplyWaterAlerts(sum bridgedb.SupplySummary, nowMS int64, maxAge time.Duration) []supplywater.Alert {
	maxAgeSec := int64(300)
	if maxAge > 0 {
		maxAgeSec = int64(maxAge / time.Second)
	}
	required := bridgedb.RequiredSupplyPools()
	cfg := supplywater.Config{MinLive: 1, MaxAgeSec: maxAgeSec, MinPools: len(required)}
	return supplywater.Evaluate(supplyWaterSamples(sum, required), cfg, nowMS/1000)
}

func supplyWaterSamples(sum bridgedb.SupplySummary, required []string) []supplywater.Sample {
	seen := make(map[string]bool, len(sum.Pools))
	samples := make([]supplywater.Sample, 0, len(sum.Pools)+len(required))
	for _, pool := range sum.Pools {
		seen[pool.Pool] = true
		samples = append(samples, supplywater.Sample{
			Pool:      pool.Pool,
			Live:      observedCount(pool.RelayAgents, pool.RelayObserved),
			Warm:      observedCount(pool.ProviderActive, pool.ProviderObserved),
			SampledAt: pool.ObservedAtMS / 1000,
		})
	}
	for _, pool := range required {
		if !seen[pool] {
			samples = append(samples, supplywater.Sample{Pool: pool})
		}
	}
	return samples
}

func observedCount(n int, observed bool) *int {
	if !observed {
		return nil
	}
	return &n
}

func formatSupplyWaterAlerts(alerts []supplywater.Alert) string {
	if len(alerts) == 0 {
		return "water=ok"
	}
	parts := make([]string, 0, len(alerts))
	for _, a := range alerts {
		parts = append(parts, a.Severity+":"+a.Code+":"+a.Pool)
	}
	return "water=[" + strings.Join(parts, ",") + "]"
}
