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
)

func dbSupply(dbPath string, jsonOut bool) {
	ctx := context.Background()
	if _, err := os.Stat(dbPath); err != nil {
		if jsonOut {
			_ = json.NewEncoder(os.Stdout).Encode(bridgedb.SupplySummary{})
		} else {
			fmt.Printf("supply no-db path=%s\n", dbPath)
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
		return
	}
	var b strings.Builder
	b.WriteString("supply")
	if sum.ObservedAtMS > 0 {
		b.WriteString(" ts=")
		b.WriteString(time.UnixMilli(sum.ObservedAtMS).UTC().Format(time.RFC3339))
	}
	for _, p := range sum.Pools {
		fmt.Fprintf(&b, " %s=%d", p.Pool, p.RelayAgents)
	}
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
}
