# Task tracking S1: unified schema contract (checkpoint)

Date: 2026-12-23 · Branch: `fix/task-tracking-s1-schema-shadow-20261223`
Marker: `TASK-TRACKING-S1-SCHEMA-SHADOW-DONE`

Inputs: `feat/task-tracking-state-machine-20261223@f67929a`,
`fix/lane-queue-enable-r2-20261223@5f934fe`, frozen S0 contract
`docs/investigations/20261222/task-tracking-s0.md`.

## Conflict matrix

| Surface | `f67929a` | `5f934fe` / current DB | S1 unified decision |
| --- | --- | --- | --- |
| tasks authority | rebuilds `tasks`, keeps `tasks_v13_legacy` | legacy `tasks` (PK `trace_id`, 6 states) | one `tasks` authority (PK `task_id`); legacy archive-only or dropped; no live `tasks_v*_legacy` |
| state vocabulary | 8 machine + 6 legacy in one CHECK | 6 legacy states | CHECK exactly the 8 machine states; map legacy once |
| journal | `task_events` append-only, no dedupe key | `lane_events`; no task journal | `task_events` only; never overload `lane_events`; `dedupe_key` UNIQUE |
| attempts | none on `tasks` | `lane_queue/dispatches/outbox/message_deliveries.attempts` | `tasks.attempts` + `max_attempts`; outbox attempts are delivery-only, namespaced by `source`; no `task_attempts` table |
| claim fencing | token/owner/expiry/epoch + unique active claim | `lane_queue` token/lease/epoch, `lane_bindings`/`message_acks` lease_epoch | one active claim per task, monotonic epoch, running/claimed guards; task claims never written to `lane_queue` |
| dedupe | event id only | `events/outbox.dedupe_key`, `idempotency_keys`, `lane_inbox`, message uniques | `task:<task_id>:<kind>:<epoch>` UNIQUE on `task_events` and mirrored as outbox dedupe key; replay appends zero |
| shadow | owner materializes tasks and reconciles | schedule shadow writes zero `lane_queue` | observation-vs-authority diff view; diff = 0 before cutover; no dual write |
| migration identity | `20261222180129_task_tracking_state_machine` | zero DDL | unified registry, full timestamp id; never reuse v14 or hand-pick |

No two tables may carry the same authority. Backups are inert; projections are
views or one-way mirrors, never a second writer.

## Acceptance

`scripts/acceptance/task-tracking-s1-20261223/` asserts the contract:
`--self-test` is red on the current fixture (0 pass / 9 fail) and green on the
unified target fixture (9 pass / 0 fail); `--db` checks a copy of a real
migrated DB without mutating it. Details and raw output:
`reports/task-tracking-s1-schema-shadow-20261223.md`.
