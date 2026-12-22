# Spawn orphan / accounting / skip-no-followup S0 rate probe

Fail-first acceptance contract for the "lost task" S0 rates (orphan rate,
accounting rate, skip-no-followup rate). The probe reads real rows from the
unified `bridge.db` schema and never infers identity from cwd, title or trace.

Branch: `fix/spawn-orphan-rate-s0-20261223`
Marker: `SPAWN-ORPHAN-RATE-S0-DONE`

## Run

```bash
# current bad shape (expected FAIL on the rate checks)
scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --self-test --keep-tmp

# target shape (expected PASS)
scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --target

# read-only query on an existing DB (no seeding)
scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --db /path/to/bridge.db --json
```

`BRIDGE_BIN=/path/to/bridge` reuses a prebuilt binary. Without it the script
builds `./cmd/bridge` in an isolated temp dir, creates a throwaway DB with the
real `bridge db migrate`, seeds rows, then reopens the DB **read-only** for the
measurement. It never reads or writes production state.

Exit codes: `0` all checks PASS, `1` at least one FAIL/UNKNOWN, `2` setup
failure. A zero denominator or missing table is reported `UNKNOWN` and fails --
it is never rendered as a vacuous 0% rate.

## Rate definitions

Unit is one `lane_queue` ticket with `queue_kind='lane'`; all joins use
carried identity (`lane_id`, `dispatch_id`, `session_id`).

| rate | numerator | denominator | S0 target |
| --- | --- | --- | --- |
| `orphan_rate` | spawn attempts with empty `lane_id` or no `lanes` row | spawn attempts older than the grace window | `<= 0.02` |
| `accounting_rate` | spawn attempts whose `lanes` row carries real evidence | same | `>= 0.95` |
| `skip_no_followup_rate` | skipped tickets with zero follow-up rows | skipped tickets older than the grace window | `<= 0.05` |

- spawn attempt: `granted_at>0` or state in
  `granted/dispatched/completed/cancelled/expired/failed/unknown`.
- accounting evidence: non-empty `external_id`/`dispatch_id`/`session_id`/
  `transcript_path`, a delivered terminal state, a `lane_events` row, or a
  `sessions` row joined by `lane_id`. An existing but empty `lanes` row is
  **not** accounted.
- orphan: a `sessions` row is a clue, not an account, so it does not rescue an
  orphan.
- follow-up after a skip: later queued/granted/dispatched ticket, `lane_events`,
  `lane_inbox`, accepted/receipt/turn_end dispatch, session start/heartbeat, or
  a `lanes` row that moved to running/settled/merged/deployed.

## True-row criteria

1. `criterion.spawn_identity`: every spawn attempt carries a non-empty
   `lane_id`; unjoinable rows are counted and displayed, never dropped.
2. `criterion.orphan_no_lane`: each counted orphan really has no `lanes` row.
3. `criterion.accounted_evidence`: each accounted row really has evidence.
4. `criterion.skip_followup`: each counted skip really has zero follow-up rows
   across all six follow-up sources.
5. `criterion.*_exact` (fixture modes): exact membership, so the criteria are
   proven non-vacuous against decoys (empty `lanes` row, skip with one
   follow-up event, skip with a later queued ticket, skip with a moved lane).

## Registration surface

- **registry**: none. No production command, route or metric registry entry is
  added; this is an S0 acceptance-only package.
- **env**: none. `BRIDGE_BIN` is the existing test-wrapper convention, not a
  new runtime setting.
- **double-write surface**: none. The probe opens the DB read-only for every
  measurement; fixtures are written only to a throwaway temp DB.
- **conflict surface**: none. All files are new and self-contained under
  `scripts/acceptance/spawn-orphan-rate-s0-20261223/` plus the settlement
  report; no shared file (and no file expected on the 8063/8072 lanes) is
  edited.
- **schema**: none. The probe consumes the existing v18 unified schema
  (`lanes`, `lane_queue`, `lane_events`, `lane_inbox`, `sessions`,
  `dispatches`) read-only; no migration is added.
