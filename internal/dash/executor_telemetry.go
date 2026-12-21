package dash

import (
	"context"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/telemetry"
)

// recordExecutorTelemetry mirrors one successful health probe into the unified
// DB on a best-effort basis. Health/JSON remains authoritative: open/write
// errors are swallowed (the lazy mirror open is attempted once), never
// changing probe success or card projection.
func (c *Collector) recordExecutorTelemetry(name string, snap telemetry.Snapshot, observedAt time.Time) {
	if c == nil || strings.TrimSpace(c.cfg.ExecutorTelemetryDBPath) == "" {
		return
	}
	snap = telemetry.Normalize(snap)
	snap.Backend = strings.TrimSpace(name)
	if snap.Backend == "" {
		return
	}
	c.telemetryDBOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		st, err := bridgedb.Open(ctx, bridgedb.Options{
			Path: c.cfg.ExecutorTelemetryDBPath, Role: "dash",
			Source: bridgedb.SourceBridge, Version: c.cfg.Version,
		})
		if err != nil {
			return
		}
		c.telemetryDB = st
	})
	if c.telemetryDB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = c.telemetryDB.UpsertExecutorTelemetry(ctx, snap, observedAt.UnixMilli())
}

// telemetryViewOf builds the read-only projection for a health response.
func telemetryViewOf(name string, h *telemetry.Snapshot, now time.Time) *telemetry.View {
	if h == nil {
		return nil
	}
	snap := telemetry.Normalize(*h)
	if strings.TrimSpace(name) != "" {
		snap.Backend = strings.TrimSpace(name)
	}
	v := telemetry.Evaluate(snap, now, telemetry.DefaultStaleAfter)
	return &v
}

// providerTelemetryView projects provider-status JSON into the read-only
// telemetry shape. updatedAt is the status file's Unix-second timestamp; if it
// is missing the projection is explicitly stale (missing_timestamp). Zero
// load/mem_pct are treated as absent because the provider JSON contract does
// not preserve field presence, avoiding a fabricated measured zero.
func providerTelemetryView(name string, updatedAtSec int64, load, memPct float64, now time.Time) *telemetry.View {
	snap := telemetry.Snapshot{Backend: strings.TrimSpace(name), Source: telemetry.SourceProviderStatus}
	if updatedAtSec > 0 {
		ms := updatedAtSec * 1000
		snap.CapturedAtMS = &ms
	}
	if load > 0 {
		v := load
		snap.Load1 = &v
	}
	v := telemetry.Evaluate(snap, now, telemetry.DefaultStaleAfter)
	v.Complete = false
	if memPct > 0 {
		p := memPct
		v.MemPct = &p
	}
	return &v
}
