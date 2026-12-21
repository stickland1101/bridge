# Lane tracking state machine + single-truth reconciler

Date: 2026-12-21 · branch `feat/lane-tracking-reconciler-20261221`

## 1. Single truth

- `bridge.db` is the only writable lane truth. The reconciler is the single
  writer for lane rows in one pass (`internal/lanelledger`).
- `lane-queue.db` is **deprecated read-only compatibility**. It is read only
  when `-legacy-queue` points at an existing file, reported in
  `sources[]` as `lane_queue_legacy`, and never written. New tickets must be
  migrated into `lane_queue` in `bridge.db`.
- Missing `bridge.db` is an empty state: opening it migrates/creates the schema,
  it is not an error.

## 2. Identity join (breakpoint 1)

Identity is carried, never guessed:

- `sessionlog.Event` carries `lane_id`, `external_id`, `dispatch_id`
  (`internal/sessionlog/sessionlog.go`). `acp-remote` sets them from
  `laneInboxLaneID()`, the ACP session id and the dispatch marker id.
- `dashcollect` copies them into `DashSession`; the `sessions` upsert keeps a
  known value when a later observation has an empty identity
  (`internal/bridgedb/dash_sources.go`).
- The dispatch ledger claim carries `lane_id`
  (`internal/dispatch/ledger.go`, `internal/lanequeue/dispatcher.go`), so a
  direct dispatch that bypasses the queue is still joined.
- Empty string means **UNKNOWN**. Old rows are never backfilled or invented
  from cwd/trace/title.

Sessions stale closure: `dashcollect.SessionStaleAfter` (default 10m) marks a
session whose heartbeat is older than the threshold as `lost` with a
`heartbeat stale ...` reason. This is separate from the 90s
`sessionlog.StaleAfter` shim-liveness probe.

## 3. Three lane write points (breakpoint 2)

1. **Dispatch registration**: `syncDispatchLedger` joins
   `dispatches.jsonl` rows by `lane_id` + `dispatch_id` and registers one lane
   row. This is the minimal wiring: no second hook in the dispatcher, and
   direct dispatch is covered because the claim itself carries `lane_id`.
2. **Transcript heartbeat**: the existing scan tail read
   (`lanequeue.InspectTranscriptTail`) writes `heartbeat_bytes`,
   `heartbeat_mtime`, `heartbeat_at`, `heartbeat_live`. A growing transcript is
   always `running` and is never killed by the reconciler.
3. **Settlement writeback**: the existing settler writes `state=settled`,
   `settled_at`, `head`, `failure_class`; merge/deploy/verify states are
   written only from real evidence.

Illegal transitions are rejected by `CanTransition` and appended to
`lane_events` as `illegal_transition` (never silently swallowed).

## 4. State machine

`queued -> dispatched -> spawned -> running -> stalled|zombie|silent-length ->
settled -> merged -> deployed -> verified`

Side branches: `cancelled`, `blocked`, `abandoned`. `CanonicalState` maps the
legacy aliases (`dispatching`, `spawn`, `live`, ...) onto this machine.

## 5. Reconciliation cadence and sources

`bridge lane-ledger reconcile-lanes` runs one pass; `WatchReconcile` repeats on
an interval (default 60s, caller-adjustable). Each source reports
`available`, `rows`, `freshness_ms` and a reason. **Unavailable is UNKNOWN,
never zero.**

Sources: unified queue, deprecated legacy queue (read only), dispatch ledger,
`tasks.jsonl` (incremental read), codeg DB (SQLite `mode=ro`), lane inbox,
bounded transcript tail (256 KiB default), and cached `git ls-remote` heads
(≥5m TTL, `~/.local/state/bridge/lane-git-cache.json`).

Automatic classes: `live`, `stalled`, `silent_length`, `abandoned`
(no external id after spawn grace), `merge_overdue` (>2h), `merge_overdue_p0`
(>6h), `terminal`, `unknown`. Thresholds reuse the settler defaults
(`stall=10m`, `zombie=90m`, `spawn=15m`).

## 6. API / keeper contract

Read-only endpoints (auth as configured by dash):

- `GET /api/lane-ledger` → snapshot with `lanes`, `evaluations`, `counts`
  (`running_live`, `abnormal`, `overdue`, `overdue_p0`,
  `candidate_strict_growth`, `failure.<class>`) and `sources` when applicable.
- `GET /api/lane-ledger/lanes?state=&model=&limit=`
- `GET /api/lane-ledger/lane?id=`
- `GET /api/lane-ledger/events?lane_id=&limit=`
- `GET /api/lane-ledger/evaluations`
- `GET /api/lane-ledger/export.md?view=running|abnormal|all&limit=`
  (`export` is an alias; the CLI form is
  `bridge lane-ledger export-md -out FILE`).

Keeper may read the API counts and the markdown export; it must not write the
lane tables. The reconciler is the only writer. Every count is a snapshot with
a freshness source; a missing source is UNKNOWN and must not be rendered as 0.

## 7. Rollback

Schema v13 (renumbered from v11 during the merge with beta, which already uses
v11 executor heartbeat and v12 dynconc) adds only `lane_events` (plus indexes),
no `events` rebuild and no duplication of the 34 lanes columns. Rollback: drop
`lane_events`, then delete `schema_migrations` row 13 (see
`internal/bridgedb/schema_v9_test.go`).
