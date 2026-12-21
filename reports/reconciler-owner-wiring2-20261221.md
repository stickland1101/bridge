# Reconciler owner wiring2 — 2026-12-21

Task: `fix/reconciler-owner-wiring2-20261221`
Branch head base: `53f7c50853d79db53b334b8c034315c16dfea26e` (`origin/main`, already deployed)
Marker: `RECONCILER-OWNER-WIRING2-DONE`
Scope: one mechanism only — the missing resident owner startup/wiring that left
`bridge.db` tables `lanes` / `lane_events` / `dynconc_ticks` / `dynconc_state` /
`dynconc_metrics` empty while existing containers were healthy. No overlap with
7537 dash-shadow or 7494 merge-queue (`b535f34`). Branch only; **no merge to
`beta`** (`402346e6` freeze) and **no deploy**.

## 1. Root cause (evidence, not guess)

1. `cmdServe` (`cmd/bridge/serve.go`) is only the reverse-tunnel executor agent.
   It never hosts any lane reconciler or dynconc loop.
2. The reconciler/dynconc had one-shot/watch CLIs (`bridge lane-ledger
   reconcile-lanes`, `bridge dynconc serve`) but **no resident reconciler-owner
   command** in `cmd/bridge/main.go` (`unknown command: reconciler-owner`).
3. Deploy inventory has 9 resident + 3 profile services: only profile `laneq`
   has `laneq-owner`, and it launches `laneq sink` + `laneq serve` only. No
   resident unit invokes lane reconciliation or dynconc. In default production
   `run-control-compose.sh` does not even add `--profile laneq` unless host
   `0600 laneq.env` exists.
4. Even when `laneq-owner` starts, default shadow isolation requires isolated
   `/tmp/laneq-shadow/*` paths and `BRIDGE_DB_WRITE=0`; the existing scan loop is
   additionally gated by `bridgedb.WriteEnabledFor("lane_queue")` and
   `control.env.example` documents no `BRIDGE_DB_*` keys. Therefore production
   `/home/bridge/.local/state/bridge/bridge.db` stays 0 rows.

Fix: add the real resident owner entrypoint
`bridge reconciler-owner serve|status` as a single writer over existing modules
(`lanelledger.ReconcileLanes` → dispatch-ledger sync, task/codeg clues, inbox
first then transcript scan per `Scan`; `dynconc.RunTick` → ticks/state/metrics).
Missing `bridge.db` is an explicit empty state (schema created/migrated, not an
error). Each tick logs an explicit `reconciler-owner shadow tick` line and
`status` prints `mode=shadow`.

## 2. Files / resources touched

| Resource | Change | What if absent |
|---|---|---|
| `cmd/bridge/reconciler_owner.go` | New CLI: `serve` (`-once`, `-interval 60s`, `-db`, `-transcript-root`, `-inbox-root`, `-dispatch-ledger`, `-tasks`, `-codeg-db`, `-legacy-db`, `-plan`, `-json`) and `status` (`-db`, `-max-age 5m`, `-json`). Reuses `lanelledger`/`dynconc`/`bridgedb`; journals first reconcile observation per lane as `lane_events` kind `reconcile` (bounded, not every tick). | n/a |
| `cmd/bridge/main.go` | Dispatch `case "reconciler-owner"` + one usage line. | Old binary returns `unknown command: reconciler-owner` (red baseline). |
| `cmd/bridge/reconciler_owner_test.go` | Cold-start acceptance fixture: `os.Stat` precondition asserts `bridge.db` absent; creates real binary via `buildBridgeBinary`; starts `reconciler-owner serve -once`; asserts 5 tables ≥1 row, dispatch-ledger lane registered, `mode=shadow` status. | Missing DB would fail precondition, not silently pass. |
| `reports/reconciler-owner-wiring2-20261221.md` | This report. | n/a |
| Missing sources at runtime | — | `bridge.db` absent/empty → 0-row/empty state, opens+migrates; missing `dispatches.jsonl` → sync returns 0 rows; missing `tasks.jsonl` → `tasklog.Read` returns `nil,nil`; missing `codeg.db` → source unavailable/UNKNOWN; missing transcript/inbox dirs → 0 scanned; missing legacy queue → skipped when `-legacy-db ""`; missing plan → dynconc demand unknown. DB open/permission failure fails closed exit 1, not degraded PASS. |

Not touched: `beta`, deploy compose/entrypoint/env/Dockerfile/systemd, dash-shadow,
merge-queue, `/work/bridge` reference checkout. No credentials printed, copied or
committed.

## 3. Acceptance — RED baseline (captured before fix, prior sandbox session)

Command (600 s budget): `cd /work/bridge-ownerwiring2-1713 && go test ./cmd/bridge -run TestReconcilerOwnerColdStartTickWritesRealRows -count=1`

```
--- FAIL: TestReconcilerOwnerColdStartTickWritesRealRows (31.63s)
    reconciler_owner_test.go:51: reconciler-owner serve -once failed: exit status 2
unknown command: reconciler-owner
...
commit: 53f7c50853d79db53b334b8c034315c16dfea26e
```
rc=1. Genuine failure (binary compiled, unknown subcommand), not dependency or timeout noise.

## 4. Acceptance — GREEN after fix

Environment note: a gateway error migrated the session to a new sandbox
(`ec2b7b6e0af7`), where the old isolated workspace did not exist. Gate0 was
re-verified there (hostname is not `hcss-ecs-47d5`; `/work` exists; broker
`insteadOf` rewrites present; `df` 106G free). The isolated checkout was
re-cloned from the already-pushed checkpoint branch at `53f7c50`; fixture and
implementation were recreated from recorded state, no history rewrite.

### Fixture (real binary, cold start with DB absent)

```
$ cd /work/bridge-ownerwiring2-1713 && go test ./cmd/bridge -run TestReconcilerOwnerColdStartTickWritesRealRows -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	44.025s
rc=0
```

Touched package regressions:

```
$ go test ./internal/lanelledger ./internal/dynconc -count=1
ok  	github.com/stickland1101/bridge/internal/lanelledger	12.209s
ok  	github.com/stickland1101/bridge/internal/dynconc	15.176s
rc=0
```

### Cold-start smoke — real start, DB absent precondition

```
$ test ! -e /tmp/lane-ownerwiring2-1713/smoke/bridge.db && echo "precondition: db absent"
precondition: db absent
$ env -u BRIDGE_DB -u BRIDGE_DB_WRITE -u BRIDGE_LANE_ALLOW_REAL \
  /tmp/lane-ownerwiring2-1713/bridge reconciler-owner serve -once \
  -db /tmp/lane-ownerwiring2-1713/smoke/bridge.db \
  -transcript-root /tmp/lane-ownerwiring2-1713/smoke/transcripts \
  -inbox-root /tmp/lane-ownerwiring2-1713/smoke/inbox \
  -dispatch-ledger /tmp/lane-ownerwiring2-1713/smoke/dispatches.jsonl \
  -tasks /tmp/lane-ownerwiring2-1713/smoke/missing-tasks.jsonl \
  -codeg-db /tmp/lane-ownerwiring2-1713/smoke/missing-codeg.db \
  -legacy-db "" -plan ""
reconciler-owner shadow tick: db=/tmp/lane-ownerwiring2-1713/smoke/bridge.db lanes=1 lane_events=1 tick=dyn-1797849393684-ee9ecd36b35c desired=9 clamped=9 errors=0 mode=shadow
serve rc=0

$ env -u BRIDGE_DB -u BRIDGE_DB_WRITE -u BRIDGE_LANE_ALLOW_REAL \
  /tmp/lane-ownerwiring2-1713/bridge reconciler-owner status \
  -db /tmp/lane-ownerwiring2-1713/smoke/bridge.db -max-age 5m
reconciler-owner status: mode=shadow path=/tmp/lane-ownerwiring2-1713/smoke/bridge.db status=ok lanes=1 lane_events=1 dynconc_ticks=1 dynconc_state=1 latest_tick=dyn-1797849393684-ee9ecd36b35c fresh=true age=0s max_age=5m0s
status rc=0
```

Smoke result: real start created an absent DB, registered dispatch-ledger lane
`lane-smoke-1`, wrote `lanes`/`lane_events` rows plus `dynconc_ticks`,
`dynconc_state`, `dynconc_metrics`, and status reports fresh `mode=shadow`.

## 5. Shadow exit policy (explicit)

- `reconciler-owner` has **only shadow/observation mode** and has no code path
  that dispatches, resumes, kills or mutates queue slots. It records desired /
  clamped / reason codes and lane reconciliation rows only.
- Exit from shadow for real dispatch is a separate, explicit cutover in the
  `laneq` sink (0600 `laneq.env` / container env):
  `BRIDGE_LANE_SINK_MODE=real` **and** `BRIDGE_LANE_ALLOW_REAL=1` **and**
  `CODEG_TOKEN` present; entrypoint fails closed if any is missing.
  Shadow isolation also requires replacing isolated `/tmp/laneq-shadow/*` paths
  with production paths and enabling unified DB writes (`BRIDGE_DB` plus
  `BRIDGE_DB_ENABLE`/`BRIDGE_DB_WRITE`) for laneq itself.
- The owner writes its explicitly configured `-db` path (default
  `bridge.db`), analogous to `bridge lane-ledger`, and does not require
  `BRIDGE_LANE_ALLOW_REAL`. Real dispatch still remains gated by the laneq sink
  switches above.

## 6. New problems / PLAN debts (new-problem section)

1. **Production resident startup still needs a deploy hookup**: this branch
   delivers the resident owner command and proves a real cold start, but no
   compose/systemd/entrypoint unit was changed or deployed here (branch-only,
   no deploy; adding a 10th compose service would break the 9 resident + 3
   profile invariant and deploy tests). PLAN: wire `bridge reconciler-owner
   serve` into the resident owner unit/entrypoint (or a dedicated unit) and pick
   its DB explicitly; validate with docker/systemd smoke on the control host.
   Current runtime deploy state remains UNKNOWN until that rollout.
2. **Schema v14 collision risk**: `origin/fix/check-tracking-db-20261221`
   claims v14 `check_tracking`; later merges must renumber competing schema
   claims.
3. **Dynconc document/code mismatch**: docs still describe `8..18` range while
   current policy uses `0 = unlimited`; needs alignment without changing this
   mechanism.
4. **`run-control-compose.sh` perms-only profile gating**: only checks
   `laneq.env` is 0600/0400, not content completeness/DB mode; documented debt
   from `reports/laneq-deploy-owner-verify-20261219.md`.
5. **Deploy files lack state/env documentation**: `control.env.example` has no
   `BRIDGE_DB_*` keys and deployed files do not configure transcript root,
   lane-inbox root or codeg DB path; owner defaults rely on container HOME
   mounts. PLAN: document explicit paths in deploy env examples during rollout.
6. **Shadow isolation vs owner write gate**: owner is an explicit single-writer
   CLI (like `lane-ledger`) and writes its `-db` path regardless of
   `BRIDGE_DB_WRITE`; if embedded later into the shadow-supervised entrypoint,
   add a fail-closed path guard so shadow cannot accidentally target shared
   production state unless explicitly cut over.
7. **Lane notify dual-write debt**: lane-inbox vs mailbox-events dual-write is
   still pending due 2027-01-04; untouched here.
8. **Sandbox limitations**: no docker daemon/compose smoke performed in this
   sandbox; deployment/runtime verification is reported as UNKNOWN, not PASS.

Marker: `RECONCILER-OWNER-WIRING2-DONE`
