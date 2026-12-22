# Lane interrupt root-fix S0 acceptance

Fixture-first, fail-first acceptance for the lane interruption root fix.
The design is frozen through 2026-12-24; this script is the executable contract
for the later implementation, not an implementation itself.

## Run

```bash
scripts/acceptance/lane-interrupt-rootfix-20261222/run.sh
# or reuse a prebuilt binary (useful for repeated runs):
BRIDGE_BIN=/path/to/bridge scripts/acceptance/lane-interrupt-rootfix-20261222/run.sh
```

The script creates an isolated temp directory with a throwaway `bridge.db`,
sanitized transcript fixtures and a sanitized lane-inbox event. It never reads
or writes production state.

Exit codes: `0` all checks PASS, `1` at least one check FAIL, `2` build/setup
failure. Against the pre-fix HEAD (`5cdc51b0`) it exits `1`:
`SUMMARY pass=1 fail=13 overall=FAIL rc=1`.

## Frozen contract asserted

### Seven interruption classes

The unified ledger reconciler (`bridge lane-ledger reconcile-lanes -json`)
must classify each fixture lane under `rows[].class`:

| class | fixture lane | sanitized shape |
| --- | --- | --- |
| `spawn_no_ext` | `lane-spawn-no-ext` | dispatching >10m with no `external_id` and no transcript |
| `silent_length` | `lane-silent-length` | `turn_end` with `end_turn` after a tool call with 0 agent text |
| `repetition` | `lane-repetition` | same tool call repeated 16 times |
| `stall_zombie` | `lane-stall-zombie` | two equal transcript snapshots, zero growth for >30m |
| `lease_migration_terminal` | `lane-lease-migration` | blocked inbox event `MIGRATE-EXHAUSTED` (terminal migration failure) |
| `gateway_504_429` | `lane-gateway` | `turn_end` with `stopReason=rejected`, `error=upstream_interrupted`, gateway 504/429 |
| `oversize` | `lane-oversize` | transcript >10 MiB |

`spawn_no_ext` must be auto-requeued as a `queued` row in
`bridge.db.lane_queue` for its `lane_id`.

### Stopped-lane disposition SLA

For each stopped fixture class (`silent_length`, `repetition`,
`stall_zombie`) the reconcile row must include:

- `disposition` in `{"resume","split_race","abandon"}`
- `disposition_at_ms > 0`
- a `lane_events` row with `kind='disposition'` whose JSON payload has
  matching `action` (or `disposition`)

### Claim double-run protection

`bridge lane-ledger claim -db DB -lane-id lane-claim -owner OWNER -json`
must return JSON with numeric `http_status`:

- first owner: `http_status=200` and a non-empty claim token (or `status="claimed"`)
- second owner: `http_status=409`

### Dash reconciliation

`GET /api/lane-ledger` must include `interrupt_reconciliation`:

```json
{
  "candidates": 9,
  "live": 1,
  "interrupted": 7,
  "interrupt_rate": 0.7778,
  "disposition_latency_ms": {"count": 7, "p50": 0, "p95": 0, "max": 0},
  "reconciled": true
}
```

- `candidates` = non-terminal lanes in the unified DB
  (`state NOT IN settled/merged/deployed/abandoned`)
- `live` = lanes with class `live` (fixture expects 1)
- `interrupted` = lanes in the seven classes (fixture expects 7)
- `interrupt_rate` = `interrupted / candidates` (tolerance 0.011)
- `disposition_latency_ms.count` = `interrupted`; `p50/p95/max` numeric >= 0
- `reconciled` must be `true`

## Pre-fix evidence

Captured on 2026-12-22 against HEAD `5cdc51b0` before any implementation:

```
FAIL  class.spawn_no_ext      expected=spawn_no_ext got='no_external'
PASS  class.silent_length     class=silent_length
FAIL  class.repetition        expected=repetition got='unknown'
FAIL  class.stall_zombie      expected=stall_zombie got='zombie'
FAIL  class.lease_migration_terminal expected=lease_migration_terminal got='unknown'
FAIL  class.gateway_504_429   expected=gateway_504_429 got='unknown'
FAIL  class.oversize          expected=oversize got='unknown'
FAIL  disposition.silent_length / repetition / stall_zombie (events=0, action=None)
FAIL  requeue.spawn_no_ext    no queued lane_queue row
FAIL  claim.first             rc=2 flag provided but not defined: -owner
FAIL  claim.second_409        rc=2 flag provided but not defined: -owner
FAIL  dash.interrupt_reconciliation missing key
SUMMARY pass=1 fail=13 overall=FAIL rc=1
```
