# Lease supply watermark + alert derivation (2026-12-20)

Lane: `fix/lease-supply-watermark-20261220`
Repo: `bridge` (branch only; main/beta not merged, nothing deployed, no live config changed)
Head check at start: `main=426434bc2fdb547e970fec41e57c817d85afdb2d` (2026-12-20T11:16:27+08:00), isolated clone from `origin/main`.

## 1. What was added

One mechanism: **sample the supply watermark each collect round, then derive alerts from the samples.** No automatic replacement/spawn, no spawn key or `spawn_attempts`, no scheduler/backoff changes.

Schema (`internal/bridgedb/schema.go`, migration v9 `pool_supply_watermark`):

`pool_watermark` (one row per pool per collect round)

| column | meaning |
|---|---|
| `observed_at_ms` | collect round timestamp |
| `pool` | `colab`, `kaggle`, `resident`; `modelscope` only when that source is present |
| `relay_agents` | **primary supply watermark**: relay-accepted executor registrations (`relay-status.json` `groups[].agents` / `members`) |
| `relay_observed` | relay evidence is fresh (or a phase-1 relay mirror exists); stale relay data is stored but cannot fire a low alert |
| `provider_active` | diagnostic only: `provider_status` rows with `state=active` |
| `provider_observed` | a provider-status row exists for this pool |
| `active_minus_agents` | `provider_active - relay_agents` (the 09:18 false-positive column) |
| `cooldown_until_max` | max `colab-health.json` cooldown for backends classified into this pool |
| `successor_state` | `warm`/`warm_expected`/`active`/`pool`/`lease`/`none`; NULL when the source is unavailable |
| `telemetry_bytes` | size of `sessions.jsonl` (the telemetry stream consumed by collect), not the DB/transcript size |
| `telemetry_observed` | the telemetry file existed |
| `df_free_bytes` | free bytes from `statfs` on the directory containing the DB |
| `df_observed` | `statfs` succeeded |

`supply_alerts` keeps open/closed history. `dedupe_key = rule + ":" + object`; a partial unique index allows at most one **open** row per key, while closed history is retained.

### Caliber notes (why relay agents, not provider active)

- `provider_status active` means a runtime was allocated and the kernel is ready. It does **not** prove bootstrap registration, relay mount, or checkout readiness. The 09:18 record (`active=1`, `health_ok`, `sessions 0/28`) coexisted with dispatch seeing relay 503 on every Colab backend.
- Therefore the watermark and every low-supply alert use `relay_agents`. `provider_active` is recorded only so the difference can be alerted on.
- Missing/stale relay is treated as unknown: `relay_observed=0`; an existing alert is neither closed nor newly opened from unknown data. An observed zero relay set is different and does alert.
- Backend-to-pool classification uses explicit provider, then lease/backend kind, then name prefix (`colab`, `kaggle`, `modelscope`, local/agent -> resident). Unknown local names default to resident. This heuristic is best effort and can misattribute an unusually named backend; the raw names remain in the source tables.

## 2. Alert rules

Thresholds are alert thresholds, **not capacity caps**; no slot/concurrency limit was introduced. All are configurable through `BRIDGE_SUPPLY_*` env vars (`internal/dashcollect/supply.go`).

| rule (dedupe key) | condition | default |
|---|---|---|
| `total_relay_agents_low:total` | total relay agents `<= 1` sustained | 15 min |
| `pool_agents_low:<pool>` | any pool `< 2` immediately, or `< 3` sustained | 2 immediate / 3 for 10 min |
| `active_agents_gap:<pool>` | `provider_active - relay_agents >= 1` sustained | 10 min |
| `telemetry_growth:telemetry` | `sessions.jsonl` growth rate | `> 200 MiB/day` (average over a span of at least 1 h) |
| `disk_free_low:disk` | free disk on the DB filesystem | `< 5 GiB` |

Default basis: on 2026-12-19 Colab held 3-5 machines with zero total wipeouts. `<3` is the low line; `<2` is the last single-leg state before the 2026-12-20 four all-dead waves. The active-gap rule exists specifically because active was a false positive at 09:18.

Alerts are also written as lane-inbox events (`milestone`, marker `SUPPLY-...-OPEN/CLOSED`) through the existing inbox shape. The table is authoritative; inbox delivery is best effort after commit.

## 3. Wiring

- **Who runs collect after deploy**: the existing `bridge db collect-dash` loop (every minute). In service mode it posts the typed dash snapshot to the state owner; the owner commits the domain snapshot first and then calls `RecordSupplyWatermark` in the same process. A watermark error is returned as `supply_error` and does not roll back the dash domains. In direct mode collect calls the same method after the domain sync and records `supply:<error>` in `skipped`.
- **Keeper one-line read**: new subcommand
  `bridge db supply -db <bridge.db>` (or `-json`).
  Example from the smoke run:
  `supply ts=2026-12-20T11:11:33Z colab=2 kaggle=1 resident=2 open=1 [pool_agents_low:kaggle]`
- **Alert consumer**: lane-inbox events are written under `supply-watermark-alerts/`; no automatic remediation is performed.

### Wiring gaps / UNKNOWN (must be checked before merge/deploy)

1. The production collect supervisor/cron was not inspected from this isolated lane. The branch assumes the existing `bridge db collect-dash` loop is the writer; UNKNOWN whether it runs in direct or state-owner mode on the target host.
2. Keeper does **not** yet call `bridge db supply`; it must be wired into the keeper loop (or read the table itself) for the one-line view to be automatic.
3. No alert consumer beyond the inbox files is wired in this branch. Who pages/reads them is UNKNOWN.
4. Inbox notification happens after the DB commit. A crash in that window loses the inbox hint while the alert row remains open; the next round does not re-emit an already-open edge.
5. Relay freshness is 5 min by default. `provider_status` has no freshness filter in this branch; stale active rows can still affect the diagnostic difference.
6. Cooldown is read only from `colab-health.json`; other pools' health sources, if any, are not sampled.
7. Pool attribution is heuristic for names without provider/kind metadata.
8. Migration v9 raises `CurrentSchemaVersion` to 9. Older binaries opening the DB will degrade with `schema_newer`; deploy/rollback must keep binary and schema in the supported direction.

## 4. Failing acceptance before the fix

The replay test was written against the old tree using only pre-existing APIs/raw SQL, then run before implementation. The first watermark query failed exactly as the current deployment would (no watermark table, hence no alert):

```
--- FAIL: TestSupplyWatermarkReplay (1.11s)
    supply_watermark_acceptance_test.go:188: count pool_watermark: SQL logic error: no such table: pool_watermark (1)
FAIL
FAIL	github.com/stickland1101/bridge/internal/dashcollect	1.188s
FAIL
```

## 5. Replay results after the fix

`go test ./internal/dashcollect -run TestSupplyWatermarkReplay -count=1` -> PASS.

| fixture segment | expected | actual |
|---|---|---|
| 01:00 thin `1+1+1` | pool alert at thinning, not after all-dead | `pool_agents_low:colab` open at 01:00; PASS |
| 03:33 -> 03:48 all dead | total `<=1` for 15 min opens | `total_relay_agents_low:total` open; PASS |
| 06:33 / 09:03 all dead | no duplicate open row | same open row updated; PASS |
| 09:18 `provider active=1`, relay `0` | watermark stays 0; difference alerts | colab `agents=0 active=1 diff=1`; `active_agents_gap:colab` open at 09:28; PASS |
| 10:35 all dead | alert remains | PASS |
| 11:00 recovery `3+3+3` | every alert auto-closes | open set empty; PASS |
| 11:10 healthy repeat | no reopen/duplicate | one history row per dedupe key; PASS |

Telemetry/disk derivation has a separate unit test (`TestSupplyWatermarkTelemetryAndDiskAlerts`, PASS): a 9 MiB jump over 10 min opens telemetry growth and disk-free alerts; restoring free disk closes the disk alert.

## 6. Smoke (real binary)

`go build -o /tmp/lane-watermark-20261220/bridge ./cmd/bridge` -> `build_rc=0`.
Because this isolated session has no reachable production relay socket, relay observation used the fixture `relay-status.json` imported through the real `bridge db import-relay` path (noted here explicitly). The collect binary and DB path are real.

Commands (abridged to reusable form; all rc=0):

```
bridge db import-relay -db smoke/bridge.db -relay-status smoke/relay-status.json
bridge db collect-dash -db smoke/bridge.db -backends smoke/backends.json -leases smoke/leases.json \
  -colab-lease smoke/colab-lease.json -kaggle-lease smoke/kaggle-lease.json \
  -modelscope-lease smoke/missing-modelscope.json -sessions smoke/sessions.jsonl -once -json
# same command a second time
bridge db supply -db smoke/bridge.db
```

`bridge db supply` output:

```
supply ts=2026-12-20T11:11:33Z colab=2 kaggle=1 resident=2 open=1 [pool_agents_low:kaggle]
```

Two rounds of `pool_watermark` (sample_id, pool, relay_agents, provider_active, diff, cooldown, successor):

```
(1, 'colab', 2, 0, -2, 0, 'active')
(2, 'kaggle', 1, 0, -1, 0, 'lease')
(3, 'resident', 2, 0, -2, 0, 'lease')
(4, 'colab', 2, 0, -2, 0, 'active')
(5, 'kaggle', 1, 0, -1, 0, 'lease')
(6, 'resident', 2, 0, -2, 0, 'lease')
```

Relay reconciliation: fixture groups were 18881 `agents=2` (colab-a/b), 18882 `agents=1` (kaggle-a), 18883 `agents=2` (local-a/b); the latest watermark is exactly `colab=2 kaggle=1 resident=2`. The one open alert is `pool_agents_low:kaggle` (`kaggle relay_agents=1 (<2 immediate or <3 for 10m0s)`), and repeated rounds did not duplicate it.

The `sqlite3` CLI is not installed in this container; the row dump above used the Python `sqlite3` module against the same DB file (`python3 -c 'import sqlite3; ...'`). `df_free` was ~103.19 GB, `telemetry_bytes=0` from the empty sessions fixture.

## 7. Regression checks

- `go test ./internal/bridgedb ./internal/laneinbox ./internal/dashcollect -count=1` -> rc=0
- `go test ./internal/stateowner ./cmd/bridge -count=1` -> rc=0
- `go build ./cmd/bridge` -> rc=0
- Existing 45-table collect path is unchanged; the new migration is additive. `collect` watermark failures do not fail the dash domains (owner returns `supply_error`; direct mode records a skip).

## 8. Open questions / new issues

- Keeper integration and alert consumption are not wired (see §3).
- The provider-active freshness policy is not defined; active rows are recorded as-is.
- The relay fixture path was used in smoke because the real relay was unreachable from the isolated session.
- Pool attribution for unlabelled backend names needs operator confirmation against the production naming set.
- The inbox hint is not transactional with the alert table.
