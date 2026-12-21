package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dashcollect"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

type dashImportOptions struct {
	dbPath            string
	backendsPath      string
	leasesPath        string
	colabLease        string
	kaggleLease       string
	modelScopeLease   string
	modelScopeAILease string
	sessionsPath      string
	laneqPath         string
	jsonOut           bool
	dryRun            bool
}

// dbImportDash snapshots legacy dash inputs into the unified DB. Legacy files
// remain authoritative; missing files are skipped (never recorded as an
// observed empty set), while an existing empty file publishes an observed
// empty snapshot.
func dbImportDash(o dashImportOptions) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(bridgedb.ModeEnv)), "service") {
		fmt.Fprintln(os.Stderr, "bridge db import-dash: BRIDGE_DB_MODE=service 在 phase 1 未实现")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	result := map[string]any{"ok": true, "dry_run": o.dryRun, "skipped": []string{}}
	skipped := []string{}
	now := time.Now().UnixMilli()

	// Read every legacy source before opening the target so dry-run and parse
	// errors never create or mutate the unified DB.
	compsPresent, comps, err := dashcollect.ReadComponents(o.backendsPath, now)
	if err != nil {
		dbImportErr("import-dash/backends", err, o.jsonOut)
	} else if compsPresent {
		result["components"] = len(comps)
	} else {
		skipped = append(skipped, "components:"+o.backendsPath)
	}

	leasesPresent, leases, err := dashcollect.ReadLeases(o.leasesPath, now)
	if err != nil {
		dbImportErr("import-dash/leases", err, o.jsonOut)
	} else if leasesPresent {
		result["shim_leases"] = len(leases)
	} else {
		skipped = append(skipped, "leases:"+o.leasesPath)
	}
	colabSources := dashcollect.LeaseSources(o.colabLease, o.kaggleLease, o.modelScopeLease, o.modelScopeAILease)
	colabPresent, err := dashcollect.LeaseSourcesPresent(colabSources)
	if err != nil {
		dbImportErr("import-dash/colab-leases", err, o.jsonOut)
	}
	before := len(leases)
	if err := dashcollect.AppendColabLeases(colabSources, now, &leases); err != nil {
		dbImportErr("import-dash/colab-leases", err, o.jsonOut)
	}
	if colabPresent {
		leasesPresent = true
	}
	result["colab_leases"] = len(leases) - before

	events, sessionsPresent, err := dashcollect.ReadSessionlog(o.sessionsPath)
	if err != nil {
		dbImportErr("import-dash/sessions", err, o.jsonOut)
	}
	var dashSessions []bridgedb.DashSession
	if sessionsPresent {
		dashSessions = dashcollect.SessionsFromEvents(events, now)
		result["sessions"] = len(dashSessions)
		result["events"] = len(events)
	} else {
		skipped = append(skipped, "sessions:"+o.sessionsPath)
		skipped = append(skipped, "events:"+o.sessionsPath)
	}

	var laneExp *lanequeue.Export
	if _, err := os.Stat(o.laneqPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			skipped = append(skipped, "lane_queue:"+o.laneqPath)
		} else {
			dbImportErr("import-dash/laneq", err, o.jsonOut)
		}
	} else {
		exp, err := lanequeue.ExportSnapshot(ctx, o.laneqPath)
		if err != nil {
			dbImportErr("import-dash/laneq", err, o.jsonOut)
		}
		laneExp = exp
		result["lane_queue_tickets"] = len(exp.Tickets)
		result["lane_queue_events"] = len(exp.Events)
	}
	result["skipped"] = skipped
	if o.dryRun {
		if o.jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("dry-run: 未写入\n%v\n", result)
		}
		return
	}
	if len(comps)+len(leases)+len(events)+len(dashSessions) == 0 && laneExp == nil {
		dbImportErr("import-dash", fmt.Errorf("没有任何可导入的 legacy 数据源"), o.jsonOut)
	}

	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: o.dbPath, Role: "db-cli"})
	if err != nil {
		dbImportErr("import-dash", err, o.jsonOut)
	}
	defer store.Close()
	if h := store.Health(ctx); h.Status != "ok" {
		dbImportErr("import-dash", fmt.Errorf("统一 DB degraded=%s，拒绝部分导入", h.DegradedReason), o.jsonOut)
	}
	watermarks := map[string]bridgedb.SourceObservation{}
	if compsPresent {
		obs, err := store.SyncDashComponents(ctx, comps, now)
		if err != nil {
			dbImportErr("import-dash/components", err, o.jsonOut)
		}
		watermarks["components"] = obs
	}
	if leasesPresent {
		obs, err := store.SyncDashLeases(ctx, leases, now)
		if err != nil {
			dbImportErr("import-dash/leases", err, o.jsonOut)
		}
		watermarks["leases"] = obs
	}
	if sessionsPresent {
		obs, err := store.SyncDashSessions(ctx, dashSessions, now)
		if err != nil {
			dbImportErr("import-dash/sessions", err, o.jsonOut)
		}
		watermarks["sessions"] = obs
		evInputs := dashcollect.EventInputs(events, now)
		eobs, err := store.SyncDashEvents(ctx, evInputs, now)
		if err != nil {
			dbImportErr("import-dash/events", err, o.jsonOut)
		}
		watermarks["events"] = eobs
	}
	if laneExp != nil {
		for _, t := range laneExp.Tickets {
			if _, err := store.UpsertLaneTicket(ctx, lanequeue.UnifiedLaneTicketForExport(t)); err != nil {
				dbImportErr("import-dash/laneq-ticket", fmt.Errorf("ticket %s: %w", t.TicketID, err), o.jsonOut)
			}
		}
		for _, e := range laneExp.Events {
			payload, _ := json.Marshal(map[string]any{
				"legacy_event_id": e.ID, "ticket_id": e.TicketID, "dispatch_id": e.DispatchID,
			})
			if _, err := store.AppendEvent(ctx, bridgedb.EventInput{
				OccurredAt: e.TSMS, Level: "info", Kind: "laneq_" + e.Kind,
				Trace: e.DispatchID, PayloadJSON: string(payload),
				DedupeKey: fmt.Sprintf("laneq-event:%d", e.ID),
				Message:   "legacy lanequeue event (detail intentionally not imported)",
			}); err != nil {
				dbImportErr("import-dash/laneq-event", fmt.Errorf("event %d: %w", e.ID, err), o.jsonOut)
			}
		}
		lobs, err := store.RecordDashLaneQueueObservation(ctx, now)
		if err != nil {
			dbImportErr("import-dash/laneq-observation", err, o.jsonOut)
		}
		watermarks["lane_queue"] = lobs
	}
	result["target"] = store.Path()
	result["watermarks"] = watermarks
	if o.jsonOut {
		writeJSON(os.Stdout, result)
		return
	}
	fmt.Printf("source -> %s\ncomponents=%v leases=%v sessions=%v events=%v lane_queue_tickets=%v skipped=%s\n",
		store.Path(), result["components"], result["leases"], result["sessions"],
		result["events"], result["lane_queue_tickets"], strings.Join(skipped, ","))
}
