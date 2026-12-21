package dynconc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// collectInflight counts strictly-live work and spawn/model-channel health
// from existing lanes, sessions, dispatches and events rows.
func (c *Collector) collectInflight(ctx context.Context) InflightMetrics {
	pol := c.policy()
	nowMS := c.nowMS()
	out := InflightMetrics{Status: StatusUnknown, Source: SourceUnknown, MissingSources: []string{}}
	db := c.sqlDB()
	staleMS := int64(pol.StaleAfterS) * 1000

	live := 0
	longStopped := 0
	measuredLive := false
	seen := map[string]bool{}

	if c.tableExists(ctx, db, "lanes") {
		measuredLive = true
		out.Source = SourceLanes
		rows, err := queryRowMaps(ctx, db, `SELECT lane_id,state,heartbeat_live,heartbeat_at,dispatched_at,last_progress_at
			FROM lanes WHERE state IN ('dispatching','running','stalled')`)
		if err == nil {
			for _, r := range rows {
				laneID := r.str("lane_id")
				hb, _ := r.int64("heartbeat_at", "last_progress_at")
				liveFlag := r.bool("heartbeat_live")
				fresh := hb > 0 && nowMS-hb <= staleMS
				if liveFlag && fresh {
					live++
					seen["lane:"+laneID] = true
				} else if disp, ok := r.int64("dispatched_at"); ok && disp > 0 && nowMS-disp > staleMS {
					longStopped++
					seen["lane:"+laneID] = true
				}
			}
		}
	} else {
		out.MissingSources = append(out.MissingSources, SourceLanes)
	}

	if c.tableExists(ctx, db, "sessions") {
		rows, err := queryRowMaps(ctx, db, `SELECT session_id,lane_id,state,heartbeat_at FROM sessions WHERE state='active'`)
		if err == nil {
			for _, r := range rows {
				hb, _ := r.int64("heartbeat_at")
				if hb <= 0 || nowMS-hb > staleMS {
					continue
				}
				key := "lane:" + r.str("lane_id")
				if r.str("lane_id") == "" {
					key = "session:" + r.str("session_id")
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				live++
				measuredLive = true
			}
		}
	}

	if measuredLive {
		out.Live = ptrInt(live)
		if live+longStopped > 0 {
			out.LongStopped = ptrInt(longStopped)
			out.LongStopRate = ptrFloat(float64(longStopped) / float64(live+longStopped))
		}
		out.Known = true
		out.Status = StatusOK
	}

	// Spawn success/latency: accepted dispatches over the recent window.
	if c.tableExists(ctx, db, "dispatches") {
		rows, err := queryRowMaps(ctx, db, `SELECT state,started_at,accepted_at,updated_at,last_error
			FROM dispatches WHERE started_at>=? ORDER BY started_at DESC LIMIT 200`, nowMS-3600_000)
		if err == nil && len(rows) > 0 {
			attempts := len(rows)
			success := 0
			var latencySum int64
			var latencyN int64
			for _, r := range rows {
				started, _ := r.int64("started_at")
				accepted, _ := r.int64("accepted_at")
				if accepted > 0 || strings.EqualFold(r.str("state"), "accepted") {
					success++
					if accepted > started && started > 0 {
						latencySum += accepted - started
						latencyN++
					}
				}
			}
			out.SpawnAttempts = ptrInt(attempts)
			out.SpawnSuccessRate = ptrFloat(float64(success) / float64(attempts))
			if latencyN > 0 {
				out.SpawnLatencyMS = ptrFloat(float64(latencySum) / float64(latencyN))
			}
			out.Known = true
			out.Status = StatusOK
		}
	} else {
		out.MissingSources = append(out.MissingSources, "dispatches")
	}

	// Model channel in-flight comes from active session metadata (no new poller).
	if c.tableExists(ctx, db, "sessions") {
		rows, err := queryRowMaps(ctx, db, `SELECT metadata_json FROM sessions WHERE state='active'`)
		if err == nil {
			m := map[string]int{}
			for _, r := range rows {
				var meta map[string]any
				if json.Unmarshal([]byte(r.str("metadata_json")), &meta) != nil {
					continue
				}
				model := strings.ToLower(firstMapString(meta, "model", "model_channel", "channel"))
				switch {
				case model == "":
					continue
				case strings.Contains(model, "subq"):
					m["subq"]++
				case strings.Contains(model, "ds2") || strings.Contains(model, "deepseek"):
					m["DS2"]++
				default:
					m[model]++
				}
			}
			if len(m) > 0 {
				out.ModelInflight = m
			}
		}
	}

	// 429 and OOM edges from the existing events table, last 15 minutes.
	if c.tableExists(ctx, db, "events") {
		since := nowMS - 15*60*1000
		var n429 int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE occurred_at>=? AND (
			kind LIKE '%rate_limit%' OR kind LIKE '%429%' OR message LIKE '%429%' OR payload_json LIKE '%429%')`, since).Scan(&n429); err == nil {
			out.Model429 = ptrInt(n429)
		}
	} else {
		out.MissingSources = append(out.MissingSources, SourceEvents)
	}

	if !out.Known {
		out.Status = StatusUnknown
	}
	return out
}

// collectSignals reads explicit alarm edges (OOM, relay empty). It never
// treats a missing source as a signal.
func (c *Collector) collectSignals(ctx context.Context) Signals {
	var sig Signals
	db := c.sqlDB()
	nowMS := c.nowMS()
	if c.tableExists(ctx, db, "events") {
		since := nowMS - 15*60*1000
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE occurred_at>=? AND (
			kind LIKE '%oom%' OR message LIKE '%out of memory%' OR message LIKE '%OOM%' OR payload_json LIKE '%oom_kill%')`, since).Scan(&n); err == nil && n > 0 {
			sig.OOM = true
			sig.OOMSource = SourceEvents
		}
	}
	if c.tableExists(ctx, db, "relay_agents") && !c.tableExists(ctx, db, "executor_heartbeat_state") {
		var online int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM relay_agents WHERE state='online'`).Scan(&online); err == nil && online == 0 {
			sig.RelayEmpty = true
		}
	}
	return sig
}

// String renders one metric group compactly for CLI output.
func (d DemandMetrics) String() string {
	if d.Ready == nil || !d.Known {
		seen := "UNKNOWN"
		if d.Ready != nil {
			seen = fmt.Sprintf("%d(seen,untrusted)", *d.Ready)
		}
		return fmt.Sprintf("demand=UNKNOWN ready=%s src=%s transition=%s status=%s missing=%s",
			seen, d.Source, d.Transition, d.Status, strings.Join(d.MissingSources, ","))
	}
	p0 := 0
	if d.P0 != nil {
		p0 = *d.P0
	}
	return fmt.Sprintf("demand ready=%d p0=%d weighted=%.1f src=%s transition=%s status=%s",
		*d.Ready, p0, valueOrZero(d.WeightedReady), d.Source, d.Transition, d.Status)
}

func valueOrZero(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}
