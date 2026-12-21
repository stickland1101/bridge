# Dash DB-read shadow (2026-12-21)

Status: shadow-only; legacy JSON + probe overview remains authoritative.
Branch: `fix/dash-db-read-shadow-20261221` (Wave A infrastructure: branch push
only, no beta merge / no traffic cutover).

## What is compared

The dashboard snapshot now computes the existing legacy overview and a
read-only unified-DB view from the same snapshot inputs:

- Legacy side: the existing `OverviewSummary` built from JSON + probes
  (`legacy_json_probe`).
- DB side: `bridge.db` dash collection rows (`backends`, `sessions`, `leases`,
  `events`) read through `bridgedb.OpenPassiveReadOnly` (`mode=ro&immutable=1`,
  no migrations, no registration, no `-wal`/`-shm` sidecar mutation).
- Output: `Snapshot.db_read_shadow` (also visible in `/api/state`,
  `/api/snapshot`). Per pool `colab`, `kaggle`, `local` (常驻) it compares:
  `components_total`, `components_online`, `sessions`, `live_sessions`.
- Per-source freshness is emitted for `components`, `leases`, `sessions`,
  `events` from `source_observations` with a 300s freshness window.

Missing DB/schema/watermark/metric is always `UNKNOWN` with a nil value for
that side. It is never coerced to `0`. An observed empty set
(`source_observations.row_count=0`) is a real observed zero and can `match`.
Legacy `sessions_status=no_data/error` is also treated as `UNKNOWN`.

## Traffic rule

`applied` is always `false`. The shadow only logs one bounded line:

`dash: db-read-shadow applied=false status=<...> ...`

It does not mutate `out.Backends`, `out.Overview`, routing, `BRIDGE_DB_READ`,
or any authority flag. There is no code path that applies the shadow.

## Exit conditions / observation window / legacy retirement

- Observation start: **2026-12-21**.
- Minimum observation: **7 days** (through **2026-12-28**).
- Exit criteria (also embedded in every report):
  1. For the observation window, `applied=false` remains true and shadow logs
     are recorded on every refresh (no cutover hidden in shadow).
  2. `colab`, `kaggle`, `local` all report `match` for the same-input compare,
     with no unexplained `diff` or `UNKNOWN`.
  3. All four DB collection sources are `ok` fresh (`<=300s`); missing/stale
     sources keep the report non-green.
  4. Any cutover requires a separate approved change that explicitly wires a
     read switch; this shadow lane does not flip it.
- Review date: **2026-12-28**. If criteria are not met, delete the shadow read
  path on review rather than leaving it indefinitely.
- Legacy retirement (拆旧): after a green cutover and no regression, retire the
  legacy JSON+probe overview read path by **2027-01-04**. Until then both sides
  remain observable; the single source of truth for displayed traffic stays
  legacy.
