package dynconc

import (
	"context"
	"database/sql"
	"strings"

	"github.com/stickland1101/bridge/internal/execmodel"
)

// collectSupply reads executor supply from the existing heartbeat state table
// when present, else executor telemetry, else relay/session rows. It performs
// no network probe and starts no poller.
func (c *Collector) collectSupply(ctx context.Context) SupplyMetrics {
	pol := c.policy()
	nowMS := c.nowMS()
	out := SupplyMetrics{Status: StatusUnknown, MissingSources: []string{}}
	var db = c.sqlDB()
	var execs []ExecutorSupply

	hasHeartbeat := c.tableExists(ctx, db, "executor_heartbeat_state")
	hasTelemetry := c.tableExists(ctx, db, "executor_telemetry_current")
	if hasHeartbeat {
		rows, err := queryRowMaps(ctx, db, `SELECT * FROM executor_heartbeat_state`)
		if err == nil {
			for _, r := range rows {
				execs = append(execs, decodeHeartbeatRow(r, nowMS, pol.StaleAfterS))
			}
		} else {
			out.MissingSources = append(out.MissingSources, "heartbeat:error")
		}
	}
	// An existing but empty heartbeat table is not supply=0: fall through to
	// telemetry, then to relay/session rows.
	if len(execs) == 0 && hasTelemetry {
		rows, err := queryRowMaps(ctx, db, `SELECT * FROM executor_telemetry_current`)
		if err == nil {
			for _, r := range rows {
				execs = append(execs, decodeTelemetryRow(r, nowMS, pol.StaleAfterS))
			}
		} else {
			out.MissingSources = append(out.MissingSources, "telemetry:error")
		}
	}
	if !hasHeartbeat && !hasTelemetry {
		out.MissingSources = append(out.MissingSources, "heartbeat", "telemetry")
	}

	if c.tableExists(ctx, db, "leases") {
		mergeLeases(ctx, db, execs, nowMS)
	}

	// Old executors may exist only in relay/session rows even when the
	// heartbeat table has other entries: add them as UNKNOWN, never dropped.
	execs = c.appendRelayUnknowns(ctx, execs, nowMS, pol.StaleAfterS)

	out.Executors = execs
	if len(execs) == 0 {
		return out
	}

	healthyFresh := 0
	var totalCores int
	var coresSet bool
	var totalMem, totalAvail int64
	var memSet, availSet bool
	var loadSum float64
	var loadN int
	var running int64
	var runningSet bool
	var earliest int64
	for _, e := range execs {
		if e.Freshness.Fresh {
			healthyFresh++
			if e.CPUCores != nil {
				totalCores += *e.CPUCores
				coresSet = true
			}
			if e.MemTotalMB != nil {
				totalMem += *e.MemTotalMB
				memSet = true
			}
			if e.MemAvailMB != nil {
				totalAvail += *e.MemAvailMB
				availSet = true
			}
			if e.Load1 != nil {
				loadSum += *e.Load1
				loadN++
			}
			if e.Running != nil {
				running += *e.Running
				runningSet = true
			}
		}
		if e.LeaseExpiresAtMS != nil && *e.LeaseExpiresAtMS > 0 {
			if earliest == 0 || *e.LeaseExpiresAtMS < earliest {
				earliest = *e.LeaseExpiresAtMS
			}
		}
		switch e.State {
		case ExecutorHealthy:
			out.HealthyCount++
			if e.Freshness.Fresh {
				out.Known = true
			}
		case ExecutorUnknown, "":
			out.UnknownCount++
		}
		if e.Source == "resident" {
			out.ResidentCount++
		} else if e.Source != SourceUnknown {
			out.LeasedCount++
		}
	}
	if coresSet {
		out.TotalCPUCores = ptrInt(totalCores)
	}
	if memSet {
		out.TotalMemTotalMB = ptrInt64(totalMem)
	}
	if availSet {
		out.TotalMemAvailMB = ptrInt64(totalAvail)
		out.HeadroomKnown = true
	}
	if loadN > 0 {
		out.AvgLoad1 = ptrFloat(loadSum / float64(loadN))
	}
	if runningSet {
		out.Running = ptrInt64(running)
	}
	if earliest > 0 {
		out.EarliestLeaseEnd = ptrInt64(earliest)
	}
	out.ObservedAtMS = nowMS
	switch {
	case out.Known && out.UnknownCount > 0:
		out.Status = StatusPartial
	case out.Known:
		out.Status = StatusOK
	case healthyFresh == 0 && len(execs) > 0:
		// Rows exist but none is fresh: stale, not zero.
		allStale := true
		for _, e := range execs {
			if !e.Freshness.Stale {
				allStale = false
				break
			}
		}
		if allStale {
			out.Status = StatusStale
		} else {
			out.Status = StatusUnknown
		}
	default:
		out.Status = StatusUnknown
	}
	return out
}

func decodeHeartbeatRow(r rowMap, nowMS int64, staleAfterS int) ExecutorSupply {
	name := r.str("executor", "executor_id", "name", "backend", "backend_id")
	e := ExecutorSupply{
		Name:        name,
		Source:      classifySource(r.str("source", "executor_source", "provider"), r.str("lease_kind", "kind")),
		State:       strings.ToUpper(r.str("state", "exec_state", "status")),
		LeaseKind:   r.str("lease_kind", "kind"),
		LeaseID:     r.str("lease_id"),
		LeaseStatus: r.str("lease_status", "lease_state"),
	}
	activity, _ := r.int64("last_frame_at_ms", "last_frame_at", "updated_at_ms", "updated_at", "last_seen_at_ms", "last_seen_at")
	if v, ok := r.int64("lease_expires_at_ms", "lease_expires_at", "expires_at"); ok && v > 0 {
		e.LeaseExpiresAtMS = ptrInt64(v)
		rem := (v - nowMS) / 1000
		if rem < 0 {
			rem = 0
		}
		e.LeaseRemainingS = ptrInt64(rem)
	}
	if v, ok := r.int64("cpu_cores", "cores", "cpu_count"); ok {
		e.CPUCores = ptrInt(int(v))
	}
	if v, ok := r.int64("mem_total_mb", "mem_total", "memory_total_mb"); ok {
		e.MemTotalMB = ptrInt64(v)
	}
	if v, ok := r.int64("mem_avail_mb", "mem_available_mb", "mem_avail", "memory_available_mb"); ok {
		e.MemAvailMB = ptrInt64(v)
	}
	if v, ok := r.float64("load1", "load_1", "load"); ok {
		e.Load1 = ptrFloat(v)
	}
	if v, ok := r.int64("running", "sessions", "acp_sessions", "running_sessions"); ok {
		e.Running = ptrInt64(v)
	}
	e.Freshness = freshness(SourceHeartbeat, activity, nowMS, staleAfterS)
	e.Connected = r.bool("connected", "relay_connected") || e.State == ExecutorHealthy
	if since, ok := r.int64("healthy_since_ms", "healthy_since", "stable_since_ms"); ok && since > 0 && nowMS-since >= 60_000 {
		e.Stable = true
	}
	if n, ok := r.int64("consecutive_healthy", "healthy_frames"); ok && n >= 2 {
		e.Stable = true
	}
	switch {
	case e.State == ExecutorDead:
		e.State = ExecutorUnknown
		e.UnknownReason = "heartbeat_dead"
		e.Freshness.Fresh = false
	case e.Freshness.Stale:
		e.State = ExecutorUnknown
		e.UnknownReason = "heartbeat_stale"
	case e.State == "":
		e.State = ExecutorUnknown
		e.UnknownReason = "heartbeat_state_missing"
	}
	if name == "" {
		e.Name = "executor-unknown"
	}
	return e
}

func decodeTelemetryRow(r rowMap, nowMS int64, staleAfterS int) ExecutorSupply {
	name := r.str("backend", "backend_id", "name")
	e := ExecutorSupply{Name: name, Source: classifySource(r.str("source"), r.str("kind"))}
	activity, _ := r.int64("observed_at_ms", "observed_at")
	if v, ok := r.int64("mem_total_mb"); ok {
		e.MemTotalMB = ptrInt64(v)
	}
	if v, ok := r.int64("mem_avail_mb"); ok {
		e.MemAvailMB = ptrInt64(v)
	}
	if v, ok := r.float64("load1"); ok {
		e.Load1 = ptrFloat(v)
	}
	if v, ok := r.int64("acp_sessions", "sessions"); ok {
		e.Running = ptrInt64(v)
	}
	e.Freshness = freshness(SourceTelemetry, activity, nowMS, staleAfterS)
	e.State = ExecutorHealthy
	if r.bool("synthetic") || strings.EqualFold(r.str("source"), "synthetic") {
		e.State = ExecutorUnknown
		e.Freshness.Fresh = false
		e.UnknownReason = "synthetic_telemetry"
	} else if strings.EqualFold(r.str("source"), "missing") {
		e.State = ExecutorUnknown
		e.Freshness.Fresh = false
		e.UnknownReason = "telemetry_missing"
	} else if e.Freshness.Stale {
		e.State = ExecutorUnknown
		e.UnknownReason = "telemetry_stale"
	}
	if name == "" {
		e.Name = "executor-unknown"
	}
	return e
}

// appendRelayUnknowns degrades old executors without frames to the relay
// session table: connectivity is known, resources are UNKNOWN. Executors
// already decoded from heartbeat/telemetry are not duplicated.
func (c *Collector) appendRelayUnknowns(ctx context.Context, execs []ExecutorSupply, nowMS int64, staleAfterS int) []ExecutorSupply {
	var db = c.sqlDB()
	have := make(map[string]bool, len(execs))
	for _, e := range execs {
		have[e.Name] = true
	}
	out := execs
	if c.tableExists(ctx, db, "relay_agents") {
		rows, err := queryRowMaps(ctx, db, `SELECT * FROM relay_agents`)
		if err == nil {
			for _, r := range rows {
				name := r.str("name", "relay_agent_id")
				seen, _ := r.int64("last_seen_at", "connected_at")
				st := r.str("state")
				e := ExecutorSupply{
					Name: name, Source: SourceUnknown, State: ExecutorUnknown,
					Connected:     strings.EqualFold(st, "online"),
					Freshness:     freshness(SourceRelay, seen, nowMS, staleAfterS),
					UnknownReason: "no_heartbeat_frame",
				}
				out = append(out, e)
			}
		}
	}
	if len(out) == len(execs) && c.tableExists(ctx, db, "sessions") {
		rows, err := queryRowMaps(ctx, db, `SELECT backend, MAX(heartbeat_at) AS last_seen_at, COUNT(*) AS n
			FROM sessions WHERE state='active' GROUP BY backend`)
		if err == nil {
			for _, r := range rows {
				name := r.str("backend")
				seen, _ := r.int64("last_seen_at")
				out = append(out, ExecutorSupply{
					Name: name, Source: SourceUnknown, State: ExecutorUnknown, Connected: true,
					Freshness:     freshness(SourceSessions, seen, nowMS, staleAfterS),
					UnknownReason: "no_heartbeat_frame",
				})
			}
		}
	}
	return out
}

func mergeLeases(ctx context.Context, db *sql.DB, execs []ExecutorSupply, nowMS int64) {
	rows, err := queryRowMaps(ctx, db, `SELECT * FROM leases
		WHERE state IN ('requested','starting','active','draining')`)
	if err != nil {
		return
	}
	byBackend := make(map[string]rowMap, len(rows))
	for _, r := range rows {
		for _, k := range []string{r.str("backend"), r.str("backend_id")} {
			if k != "" {
				byBackend[k] = r
			}
		}
	}
	for i := range execs {
		r, ok := byBackend[execs[i].Name]
		if !ok {
			continue
		}
		e := &execs[i]
		if e.LeaseID == "" {
			e.LeaseID = r.str("lease_id")
		}
		if e.LeaseKind == "" {
			e.LeaseKind = r.str("kind")
		}
		if e.LeaseStatus == "" {
			e.LeaseStatus = r.str("state")
		}
		if e.Source == SourceUnknown {
			e.Source = classifySource(r.str("source"), r.str("kind"))
		}
		if e.LeaseExpiresAtMS == nil {
			if v, ok := r.int64("expires_at"); ok && v > 0 {
				e.LeaseExpiresAtMS = ptrInt64(v)
				rem := (v - nowMS) / 1000
				if rem < 0 {
					rem = 0
				}
				e.LeaseRemainingS = ptrInt64(rem)
			}
		}
	}
}

// classifySource maps existing source/lease labels onto the two supply
// classes the controller cares about: resident capacity vs leased capacity.
func classifySource(s, k string) string {
	for _, raw := range []string{k, s} {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if raw == "" || raw == "measured" || raw == "synthetic" || raw == "legacy" || raw == "provider_status" || raw == "missing" {
			continue
		}
		if raw == "bridge" {
			return string(execmodel.SourceResident)
		}
		switch n := execmodel.NormalizeSource(execmodel.Source(raw)); n {
		case execmodel.SourceResident, execmodel.SourceLocal, execmodel.SourceColab,
			execmodel.SourceKaggle, execmodel.SourceModelScope:
			return string(n)
		}
	}
	return SourceUnknown
}
