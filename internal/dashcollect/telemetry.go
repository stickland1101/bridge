package dashcollect

// Scheduler phase-0 observation builder. It derives alive/dead/censoring
// lifecycle rows and drain/death -> replacement-ready replenish samples from
// the already collected lease snapshot. It never changes placement/admission.

import (
	"slices"
	"strings"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/sched"
)

type schedLeaseInfo struct {
	row      bridgedb.DashLease
	bornMS   int64
	dead     bool
	deadMS   int64
	readyMS  int64
	draining bool
}

func secondsMS(sec int64) int64 {
	if sec <= 0 {
		return 0
	}
	return sec * 1000
}

func leaseBornMS(l bridgedb.DashLease) int64 {
	if ms := secondsMS(l.RequestedAt); ms > 0 {
		return ms
	}
	if ms := secondsMS(l.UpdatedAt); ms > 0 {
		return ms
	}
	return 1
}

func leaseDeadMS(l bridgedb.DashLease) int64 {
	if ms := secondsMS(l.LostAt); ms > 0 {
		return ms
	}
	if ms := secondsMS(l.StoppedAt); ms > 0 {
		return ms
	}
	return secondsMS(l.UpdatedAt)
}

func leaseInfoOf(l bridgedb.DashLease) schedLeaseInfo {
	state := strings.ToLower(strings.TrimSpace(l.State))
	dead := state == "lost" || state == "stopped"
	born := leaseBornMS(l)
	ready := secondsMS(l.UpdatedAt)
	if ready < born {
		ready = born
	}
	return schedLeaseInfo{
		row: l, bornMS: born, dead: dead, deadMS: leaseDeadMS(l),
		readyMS: ready, draining: state == "draining",
	}
}

// rawColabTelemetryLeases materializes every raw colab/kaggle/modelscope lease
// record for observation only. The normal dash lease snapshot collapses
// historical rows per backend; scheduler telemetry must keep dead/expired
// (censored) records to account for lease life/death and replenish latency.
func rawColabTelemetryLeases(sources []sched.LeaseSource, now int64, legacy []bridgedb.DashLease) []bridgedb.DashLease {
	existing := make(map[string]bool, len(legacy))
	for _, l := range legacy {
		existing[l.LeaseID] = true
	}
	out := make([]bridgedb.DashLease, 0, len(sources))
	for _, cl := range sched.LoadColabLeaseRecordsFromSources(sources) {
		kind := cl.LeaseKind()
		if kind == "" {
			kind = sched.LeaseKindColab
		}
		source := "bridge"
		switch kind {
		case sched.LeaseKindColab:
			source = "colab-lab"
		case sched.LeaseKindKaggle:
			source = "kaggle"
		case sched.LeaseKindModelScope:
			source = "modelscope"
		}
		id := cl.ID
		if id == "" {
			id = cl.Backend
		}
		if id == "" {
			continue
		}
		if existing[id] {
			id = "colab:" + id
		}
		existing[id] = true
		state := leaseState(cl, now/1000)
		role := cl.Role
		if role != "warm" && role != "pool" {
			role = "active"
		}
		updated := cl.Updated
		if updated == 0 {
			updated = cl.Started
		}
		if updated == 0 {
			updated = now / 1000
		}
		row := bridgedb.DashLease{
			LeaseID: id, Kind: kind, Source: source, Backend: cl.Backend,
			Account: cl.Account, Provider: kind, Role: role, State: state,
			Generation: cl.Generation, RequestedAt: cl.Started, ActiveAt: cl.Started,
			ExpiresAt: cl.ExpiresAt, HeartbeatAt: cl.Updated, UpdatedAt: updated,
			RelayGroup: cl.Relay, Endpoint: cl.Endpoint,
		}
		if state == "draining" {
			row.DrainingAt = cl.DrainingSince
			if row.DrainingAt <= 0 {
				row.DrainingAt = updated
			}
		}
		if state == "lost" {
			row.LostAt = updated
		}
		if state == "stopped" {
			row.StoppedAt = updated
		}
		out = append(out, row)
	}
	return out
}

func buildSchedTelemetry(leases []bridgedb.DashLease, nowMS int64, complete bool) bridgedb.SchedTelemetryInput {
	in := bridgedb.SchedTelemetryInput{LeaseSourcesComplete: complete}
	infos := make([]schedLeaseInfo, 0, len(leases))
	for _, l := range leases {
		l.LeaseID = strings.TrimSpace(l.LeaseID)
		if l.LeaseID == "" {
			continue
		}
		info := leaseInfoOf(l)
		infos = append(infos, info)
		row := bridgedb.SchedLeaseLifecycle{
			LeaseID: l.LeaseID, Kind: l.Kind, Source: l.Source,
			Backend: l.Backend, Role: l.Role, State: l.State,
			BornAtMS: info.bornMS, Generation: l.Generation,
		}
		if info.dead {
			died := info.deadMS
			if died <= 0 {
				died = nowMS
			}
			row.LifeState = "dead"
			row.DiedAtMS = died
			if l.State == "stopped" {
				row.DeathReason = "lease_stopped"
			} else {
				row.DeathReason = "lease_lost"
			}
			row.Censored = false
		} else {
			row.LifeState = "alive"
			row.Censored = true
			row.CensorReason = "right_censored_alive_at_collect"
		}
		in.LeaseLifecycle = append(in.LeaseLifecycle, row)
	}
	slices.SortFunc(infos, func(a, b schedLeaseInfo) int {
		return strings.Compare(a.row.LeaseID, b.row.LeaseID)
	})
	for _, trig := range infos {
		triggerKind := ""
		triggerAt := int64(0)
		leaseID := trig.row.LeaseID
		switch {
		case trig.dead:
			triggerKind = "death"
			triggerAt = trig.deadMS
			if triggerAt <= 0 {
				triggerAt = trig.readyMS
			}
		case trig.draining:
			triggerKind = "drain"
			triggerAt = secondsMS(trig.row.DrainingAt)
			if triggerAt <= 0 {
				triggerAt = secondsMS(trig.row.UpdatedAt)
			}
			if triggerAt <= 0 {
				triggerAt = trig.bornMS
			}
		default:
			continue
		}
		if triggerAt <= 0 {
			triggerAt = nowMS
		}
		key := triggerKind + ":" + trig.row.Kind + ":" + leaseID
		obs := bridgedb.SchedReplenishObservation{
			ObservationKey: key, Kind: trig.row.Kind, Source: trig.row.Source,
			LeaseID: leaseID, TriggerKind: triggerKind, TriggerAtMS: triggerAt,
		}
		var best *schedLeaseInfo
		bestRank := int(^uint(0) >> 1)
		bestReady := false
		for i := range infos {
			cand := &infos[i]
			if cand.row.LeaseID == leaseID || cand.dead || cand.draining {
				continue
			}
			if cand.row.Kind != trig.row.Kind || cand.bornMS <= triggerAt {
				continue
			}
			ready := strings.ToLower(strings.TrimSpace(cand.row.State)) == "active"
			rank := 2
			role := strings.ToLower(strings.TrimSpace(cand.row.Role))
			if triggerKind == "drain" {
				if role == "warm" {
					rank = 0
				} else if role == "active" {
					rank = 1
				}
			} else {
				if role == "active" {
					rank = 0
				} else if role == "warm" {
					rank = 1
				}
			}
			if best == nil ||
				(ready && !bestReady) ||
				(ready == bestReady && rank < bestRank) ||
				(ready == bestReady && rank == bestRank && cand.bornMS < best.bornMS) ||
				(ready == bestReady && rank == bestRank && cand.bornMS == best.bornMS && cand.row.LeaseID < best.row.LeaseID) {
				best = cand
				bestRank = rank
				bestReady = ready
			}
		}
		if best == nil {
			obs.Status = "in_progress"
			obs.CensorReason = "no_replacement_ready"
		} else {
			obs.ReplacementLeaseID = best.row.LeaseID
			if !bestReady {
				obs.Status = "in_progress"
				obs.CensorReason = "replacement_not_ready"
			} else {
				readyAt := best.readyMS
				if readyAt <= triggerAt {
					readyAt = best.bornMS
				}
				dur := readyAt - triggerAt
				if dur < 0 {
					dur = 0
				}
				obs.Status = "completed"
				obs.ReadyAtMS = readyAt
				obs.DurationMS = &dur
			}
		}
		in.ReplenishObservations = append(in.ReplenishObservations, obs)
	}
	slices.SortFunc(in.LeaseLifecycle, func(a, b bridgedb.SchedLeaseLifecycle) int {
		return strings.Compare(a.LeaseID, b.LeaseID)
	})
	slices.SortFunc(in.ReplenishObservations, func(a, b bridgedb.SchedReplenishObservation) int {
		return strings.Compare(a.ObservationKey, b.ObservationKey)
	})
	return in
}
