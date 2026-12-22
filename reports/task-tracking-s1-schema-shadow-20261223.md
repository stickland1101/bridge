# Task tracking S1: unified schema + shadow reconciliation (pre-merge checkpoint)

Date: 2026-12-23
Branch: `fix/task-tracking-s1-schema-shadow-20261223`
Marker: `TASK-TRACKING-S1-SCHEMA-SHADOW-DONE`
Status: checkpoint, settled pending merge. No production code or DDL changed in
this lane; this lane fixes the S1 contract that both pending branches must meet.

## Inputs under review

| Branch | Head | Surface |
| --- | --- | --- |
| `feat/task-tracking-state-machine-20261223` | `f67929a` | migration `20261222180129_task_tracking_state_machine`, `tasks` rebuild, `task_events`, claim fencing, reconcile/PLAN |
| `fix/lane-queue-enable-r2-20261223` | `5f934fe` | zero DDL; `lane_queue` claim/lease/epoch/attempts inventory + shadow/real scheduling spec |
| `fix/task-tracking-s0-20261222` | `07a49b8` | frozen S0 acceptance contract |

## Conflict matrix (the two schemas cannot land in parallel)

| Surface | `f67929a` | `5f934fe` / current DB | S1 unified decision |
| --- | --- | --- | --- |
| tasks authority | rebuilds `tasks`, renames old table to `tasks_v13_legacy` (kept as rollback backup) | legacy `tasks` (PK `trace_id`, 6 states) still the only table | one `tasks` authority (PK `task_id`); legacy is archive-only (`_archive`, no writer/reader/trigger) or dropped after contract. No live `tasks_v*_legacy` |
| state vocabulary | CHECK mixes 8 machine states + 6 legacy states | CHECK has the 6 legacy states | CHECK is exactly the 8 machine states; legacy rows are mapped once, not kept in the live CHECK |
| journal | `task_events` append-only, no `dedupe_key`, not linked to outbox | `lane_events` (queue/interrupt) ; no task journal | `task_events` is the only task journal; `lane_events` is never overloaded; `dedupe_key` UNIQUE |
| attempts | none on `tasks` (attempt info only implicit in events) | `lane_queue.attempts`, `outbox.attempts`, `dispatches.attempts`, `message_deliveries.attempts` | one attempt counter on `tasks` (`attempts`, `max_attempts`); outbox attempts stay delivery-only, namespaced by `source`; no `task_attempts` table |
| claim fencing | `claim_token_hash/owner/expires_at/epoch`, unique active claim, running-requires-claim | `lane_queue.claim_token_hash/lease_expires_at/epoch`, `lane_bindings.lease_epoch`, `message_acks.lease_epoch` | one active claim per task (unique partial index), monotonic epoch, guards; task claim namespace is isolated and never written into `lane_queue` |
| dedupe | event id only; no replay key | `events.dedupe_key`, `outbox.dedupe_key`, `idempotency_keys(scope,key)`, `lane_inbox(event_id,seq)`, message uniques | `dedupe_key = task:<task_id>:<kind>:<epoch>` UNIQUE on `task_events`; the same key is the outbox dedupe key; replay appends zero rows |
| shadow | owner materializes `tasks` from lane observations and reconciles | schedule shadow writes zero `lane_queue` rows; real mode adopts/claims | shadow diff view over latest observation vs authority; diff must be 0 before cutover; no dual write |
| migration identity | `20261222180129_task_tracking_state_machine` (compat version 19 at authoring time) | zero new migration | unified registry, full timestamp id, never reuse v14 or hand-pick a number |

Rule: no two tables may carry the same authority (tasks/attempts/outbox/claims).
A backup table must be inert; a projection must be a view or an explicitly
one-way mirror, never a second writer.

## Deliverable

`scripts/acceptance/task-tracking-s1-20261223/`:

- `acceptance.py` / `run.sh` -- fail-first checks for
  `s1.tasks.single_authority`, `s1.tasks.state_vocabulary`,
  `s1.task_events.append_only`, `s1.task_events.dedup`,
  `s1.claim.fencing`, `s1.attempts.single_counter`, `s1.outbox.linkage`,
  `s1.shadow.reconcile_diff_zero`, `s1.dedup.replay_zero`.
- `fixtures/current_legacy.sql` -- current shape reproduction (red).
- `fixtures/unified_target.sql` -- unified target shape (green).
- `README.md` -- usage and registration surface.

`--db` copies the DB with the SQLite backup API and runs every check on the
copy; the input DB is never written. Shadow/replay scenarios run in savepoints
that are rolled back.

## Verification (raw, desensitized)

Self-test (red on current, green on target):

```text
$ ./scripts/acceptance/task-tracking-s1-20261223/run.sh --self-test
SUMMARY[current] pass=0 fail=9 skip=0 overall=FAIL
SUMMARY[target] pass=9 fail=0 skip=0 overall=PASS
SELF-TEST current_fail=9 target_fail=0 RESULT=PASS
rc=0
```

Real migrated DB (built by the real CLI, then checked read-only via a copy):

```text
$ go build -o /tmp/tts1-schema-shadow/bridge ./cmd/bridge          # rc=0
$ /tmp/tts1-schema-shadow/bridge db migrate -db /tmp/tts1-schema-shadow/bridge.db -json
{"health":{"status":"ok","schema_version":18,"binary_schema_version":18,...},"ok":true}   # rc=0
$ ./scripts/acceptance/task-tracking-s1-20261223/run.sh --db /tmp/tts1-schema-shadow/bridge.db
FAIL s1.tasks.single_authority: tasks primary key is ['trace_id'], expected ['task_id']
FAIL s1.tasks.state_vocabulary: tasks.state CHECK=[...6 legacy...]; expected exactly the 8 machine states
FAIL s1.task_events.append_only: task_events table missing
FAIL s1.task_events.dedup: task_events table missing
FAIL s1.claim.fencing: tasks missing claim fencing columns: ['claim_expires_at', 'claim_owner', 'claim_token_hash', 'epoch']
FAIL s1.attempts.single_counter: tasks missing attempt counter columns: ['attempts', 'max_attempts']
FAIL s1.outbox.linkage: no task_events -> outbox dedupe linkage trigger
FAIL s1.shadow.reconcile_diff_zero: shadow reconcile needs table task_events
FAIL s1.dedup.replay_zero: dedupe replay needs table task_events
SUMMARY[db] pass=0 fail=9 skip=0 overall=FAIL
rc=1
```

Related module test: `go test ./internal/bridgedb -count=1` -> `ok ... 26.115s` rc=0.

Against `f67929a` the same script additionally rejects `tasks_v13_legacy`
(dual table) and the 13-value mixed state CHECK; against `5f934fe` it rejects
the absence of a task journal/claim/attempts authority. Neither branch has been
merged or modified by this lane.

## Registration surface

| Surface | This lane |
| --- | --- |
| registry | none (no env/flag/lifecycle row added) |
| env | none |
| dual-write | none; script forbids parallel authority tables |
| conflict surface | tasks vs lane_queue claim/attempt/epoch; task_events vs lane_events; outbox/events/idempotency dedupe; tasks legacy vs rebuilt |
| schema | no DDL applied by this lane; target contract documented and asserted |

## New problems

Reported by the fail-first run, to be resolved by the S1 implementation lane:

1. Neither pending branch provides a unified attempts counter on `tasks`.
2. `f67929a` keeps a live second tasks table (`tasks_v13_legacy`) and a mixed
   state CHECK; `5f934fe` has no task journal/claim authority.
3. `task_events` has no dedupe key and no outbox linkage, so replay and
   delivery dedupe cannot be proven.
4. No shadow observation diff view exists; diff=0 cannot be asserted before
   cutover.

TASK-TRACKING-S1-SCHEMA-SHADOW-DONE
