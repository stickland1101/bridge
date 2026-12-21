# Dynamic concurrency controller (shadow) — 20261221

Status: shadow only. The controller observes and records; it never dispatches,
grants, kills or reorders a lane, and it never changes the queue's enforced slot
limit. `Applied` is always `false`.

## Scope

`internal/dynconc` aggregates four metric groups from existing bridge state,
computes a desired concurrency with AIMD + a circuit breaker, clamps it into the
user's frame, and writes one decision row per tick to `bridge.db`.

User frame (hard): **8..18**, baseline **13**, hard ceiling **18**. 13 is a
setpoint, not a ceiling. Going above 18 requires a new explicit user order; the
controller only records `needs_user_order` and never widens the frame itself.
`escape=true` returns to the fixed 13.

`MemAvailable < 100MB` is a hard dispatch hold: the tick records
`mem_below_hard_floor`, `dispatch_hold=true`, and a fast decrease. Nothing is
dispatched in shadow mode anyway.

## Reuse (no second model, poller, or state table)

| Need | Existing source reused |
| --- | --- |
| executor liveness/lease/stability | in-flight 7414 branch: `execmodel` + `executor_heartbeat_state` (read with tolerant column names; gap-only integration) |
| executor memory/load/sessions | `executor_telemetry_current` / `telemetry.Snapshot` (nullable values, never fabricated zero) |
| lease kind/expiry | `leases` |
| old executors with no frames | `relay_agents` / `sessions` (connectivity known, resources UNKNOWN) |
| ready depth | `lane_queue`, legacy `lane-queue.db` tickets, lanes queued rows, plan/ledger/keeper files |
| in-flight | `lanes`, `sessions`, `dispatches` |
| spawn health | `dispatches.accepted_at - started_at` |
| 429 / OOM edges | existing `events` rows (rate-limit / OOM text) |
| control plane | `/proc/meminfo`, `/proc/loadavg`, `statfs` |

There is no TCP probe and no new background poller: a tick is one read pass on
demand (`tick`, `serve` interval). Heartbeat decoding reuses 7414's table rather
than defining a second executor state model.

## Metric groups

- **supply**: per-executor cores, memory total/available, load, running,
  source class (resident vs leased), lease remaining life, stability,
  connectivity. A stale frame is `UNKNOWN` and cannot justify a raise.
- **demand**: ready depth, priority max, P0 count, weighted ready, head wait and
  p95 wait. Each candidate is tagged with source + freshness. The queue becomes
  truth as soon as it has rows or is fresh; legacy sources remain for
  reconciliation. An empty queue DB is *not* demand=0. A missing source is
  named in the reason codes (`demand_source_unknown:<source>`).
- **inflight**: strictly live count (fresh heartbeat), long-stop rate, spawn
  success rate and latency, model-channel in-flight, 429 count.
- **control**: MemAvailable, df free, load1.

Missing values are `nil`/`UNKNOWN`, never zero. `UNKNOWN` never passes a
raise predicate.

## Policy

Stored in `dynconc_policy` (single row) and reloaded every tick, so changes need
no restart. Defaults:

```
baseline=13 min=8 hard_max=18 user_min=8 user_max=18
aimd_increase=1 aimd_decrease_factor=0.25 aimd_decrease_min=2 cooldown_s=120
backlog_high=4 backlog_low=0 p0_priority=1000 wait_timeout_s=600
mem_hard_floor_mb=100 mem_reserve_mb=768 max_load_per_cpu=1.0
stale_after_s=45 queue_fresh_s=600
spawn_success_floor=0.70 spawn_success_rise=0.20
long_stop_ceiling=0.50 long_stop_rise=0.20
oom_decrease=true model_429_decrease=true
canary_reserve=1 backtest_share=2 subq_limit=10 ds2_limit=2
queue_truth=auto escape=false shadow=true
```

Subq 10 is the provider's official limit and DS2 2 is the deployment's hard
limit; these are external contract limits, not invented caps. The model plan is
advisory only: `overflow_to_fill` when subq is full, never a dispatch.

## Decision

```
desired = metric result
clamped = clamp(desired, max(min,user_min), min(hard_max,user_max))
```

Increase (slow): heavy backlog/P0/wait timeout **and** fresh measured headroom
→ `+aimd_increase`.
Decrease (fast): memory floor, 429, OOM, spawn-failure rate/rise, long-stop
rate/rise → `-max(aimd_decrease_min, ceil(old*factor))`, breaker opens for
`cooldown_s`.
No backlog → baseline 13. Breaker open → hold the reduced level until cooldown.
Stale/UNKNOWN supply or demand vetoes any raise.

Every tick writes `dynconc_ticks` (timestamp, old target, desired, clamped,
reason codes, breaker state, input summary, policy revision, full metrics JSON)
plus four `dynconc_metrics` rows. The CLI also prints a structured line or
`-json` document.

## Commands

```
bridge dynconc tick   [-db PATH] [-plan FILE] [-ledger FILE] [-keeper-ready FILE] [-lane-queue DB] [-json]
bridge dynconc status [-db PATH] [-limit N] [-json]
bridge dynconc policy [-db PATH] [-policy-json JSON] [-set k=v]... [-escape] [-show] [-json]
bridge dynconc serve  [-db PATH] [-interval 30s] [-once] [-json] [paths...]
bridge dynconc demo   [-dir DIR] [-json]
```

Examples:

```
bridge dynconc policy -set backlog_high=6 -set cooldown_s=90
bridge dynconc policy -escape          # back to fixed 13
bridge dynconc policy -set escape=false
bridge dynconc serve -db /var/lib/bridge/bridge.db -interval 30s
```

## Acceptance / smoke

Fixtures are real end-to-end runs: a real isolated `bridge.db`, real collector
queries, real `Decide`, real decision rows. Five checks:

| Fixture | Expectation |
| --- | --- |
| `heavy_backlog_headroom` | clamped > 13, `backlog_heavy` + `supply_headroom` |
| `memory_tight_decreases` | clamped < 13, `mem_below_hard_floor` |
| `no_backlog_baseline` | clamped == 13, `backlog_none` |
| `stale_supply_never_raises` | clamped == 13, `supply_unknown_no_raise` |
| `escape_switch_13` | clamped == 13, `escape_switch` |

Exact smoke commands and expected rc:

```
go test ./internal/dynconc ./internal/bridgedb ./cmd/bridge   # rc=0
bridge dynconc demo                                           # rc=0
TMP=$(mktemp -d)
bridge dynconc tick -db "$TMP/bridge.db"                       # rc=0
bridge dynconc status -db "$TMP/bridge.db"                     # rc=0
bridge dynconc serve -db "$TMP/bridge.db" -once                # rc=0
bridge dynconc policy -db "$TMP/bridge.db" -set escape=true    # rc=0
bridge dynconc tick -db "$TMP/bridge.db"                       # rc=0
```

`UNKNOWN` is not `PASS`: fixture predicates require a known value for raises,
and the stale/unknown tests assert a hold.

## Credentials

The controller reads no credentials and writes no secrets. Only names, counts,
resource numbers, reason codes and file paths are persisted.
