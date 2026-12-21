package main

// Read-only scheduler phase-0 telemetry view: lease alive/dead/censoring rows
// and replenish end-to-end observations. A missing DB is an empty state and is
// never created by this query.

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

type schedTelemetryCLIResult struct {
	OK                    bool                                 `json:"ok"`
	SchemaVersion         int                                  `json:"schema_version"`
	LeaseLifecycle        []bridgedb.SchedLeaseLifecycle       `json:"lease_lifecycle"`
	ReplenishObservations []bridgedb.SchedReplenishObservation `json:"replenish_observations"`
}

func emptySchedTelemetryResult() schedTelemetryCLIResult {
	return schedTelemetryCLIResult{
		OK:                    true,
		SchemaVersion:         0,
		LeaseLifecycle:        []bridgedb.SchedLeaseLifecycle{},
		ReplenishObservations: []bridgedb.SchedReplenishObservation{},
	}
}

func dbSchedTelemetry(dbPath string, jsonOut bool) {
	out := emptySchedTelemetryResult()
	if _, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			if jsonOut {
				writeJSON(os.Stdout, out)
			} else {
				fmt.Printf("sched-telemetry no-db path=%s schema=0 lifecycle=0 replenish=0\n", dbPath)
			}
			return
		}
		fmt.Fprintf(os.Stderr, "bridge db sched-telemetry: %v\n", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db sched-telemetry: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	data, err := store.ReadSchedTelemetry(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db sched-telemetry: %v\n", err)
		os.Exit(1)
	}
	out.SchemaVersion = data.SchemaVersion
	out.LeaseLifecycle = data.LeaseLifecycle
	out.ReplenishObservations = data.ReplenishObservations
	if jsonOut {
		writeJSON(os.Stdout, out)
		return
	}
	fmt.Printf("sched-telemetry schema=%d lifecycle=%d replenish=%d\n",
		out.SchemaVersion, len(out.LeaseLifecycle), len(out.ReplenishObservations))
	for _, r := range out.LeaseLifecycle {
		fmt.Printf("lease %s kind=%s state=%s life=%s born_ms=%d died_ms=%d censored=%v reason=%s\n",
			r.LeaseID, r.Kind, r.State, r.LifeState, r.BornAtMS, r.DiedAtMS, r.Censored,
			firstNonEmpty(r.DeathReason, r.CensorReason))
	}
	for _, r := range out.ReplenishObservations {
		dur := int64(-1)
		if r.DurationMS != nil {
			dur = *r.DurationMS
		}
		fmt.Printf("replenish %s trigger=%s status=%s duration_ms=%d replacement=%s reason=%s\n",
			r.ObservationKey, r.TriggerKind, r.Status, dur, r.ReplacementLeaseID, r.CensorReason)
	}
}
