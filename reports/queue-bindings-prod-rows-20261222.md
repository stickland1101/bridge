# Queue bindings production real rows — deploy-form wiring — 2026-12-22

Task: `fix/queue-bindings-prod-rows-20261222`
Branch base: `176a35c2306f5471f85a649a5bd854db14a2e241` (`origin/beta`, includes 7702/8562fc3c)
Branch: `fix/queue-bindings-prod-rows-20261222`
Marker: `QUEUE-BINDINGS-PROD-ROWS-DONE`
Scope: branch only. No merge into frozen `beta`, no merge to `main`, no deploy,
no production DB edits, no credential values read or copied.

## 1. Gate0 positive check

Resumed executor Gate0 re-check (the session migrated to a fresh executor
mid-task; local unpushed state was restored from the new clone and the branch
was reconstructed from `origin/beta`):

```
$ hostname
7387b249ed67                    # != control-plane hcss-ecs-47d5
$ df -h /work | tail -1
overlay 108G 1.6G 107G 2% /     # sufficient disk
$ git remote get-url origin
https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
$ git config --get-regexp 'url\..*\.insteadof'
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

`/work` exists and `/work/bridge` is a git worktree. `git ls-remote` confirmed
`refs/heads/beta=176a35c2306f5471f85a649a5bd854db14a2e241`. No anonymous direct
GitHub connection and no credential values were used in reports/commits/logs.

## 2. Base audit: writer was merged, deploy-form wiring was missing

On `beta@176a35c2`, the 7702/8562fc3c owner materialization writer is present
and default-ON (`-materialize-queue-bindings` defaults to
`envBool("BRIDGE_OWNER_MATERIALIZE", true)`; `reconcile.go` invokes
`materializeQueueBindings`). It is not shadow-only.

However the actual deploy form still had these gaps:

1. `deploy/docker/compose.control.yml`, `deploy/systemd/bridge-reconciler-owner.service`,
   `deploy/docker/containers.spec.json`, and `control.env.example` did not expose
   `BRIDGE_OWNER_MATERIALIZE`. A host-level escape value could not cross the
   container boundary, and the deploy chain did not pin the key.
2. `deploy/docker/entrypoint-reconciler-owner.sh` mentioned the escape in a
   comment but did not validate it or pass an explicit
   `-materialize-queue-bindings=true|false` flag. Go `envBool` falls back to the
   default `true` for invalid values, so invalid config did not fail closed.
3. `deploy/docker/healthcheck-reconciler-owner.sh` and `reconciler-owner status`
   only checked `lanes`, `lane_events`, `dynconc_ticks`, `dynconc_state`
   (+ `dynconc_metrics`), not `lane_queue`/`lane_bindings`. A deploy could report
   health green with `lane_queue=0` and `lane_bindings=0`, exactly the production
   symptom.

## 3. Failing-first fixture (committed before fix)

Commit `b68910f9 test(queue-bindings): add failing prod deploy-shape fixture`
adds `scripts/queue-bindings-prod-rows-deploy-smoke.sh`. It renders the
container environment strictly from the compose service allowlist, runs the
real entrypoint + built binary from an absent DB, checks the default cold-start,
the `BRIDGE_OWNER_MATERIALIZE=0` escape, and fail-closed healthcheck behavior.

RED baseline on `beta@176a35c2`:

```
$ cd /work/bridge && bash scripts/queue-bindings-prod-rows-deploy-smoke.sh; echo "FIXTURE_RC=$?"
FAIL compose.materialize: BRIDGE_OWNER_MATERIALIZE=None
FAIL systemd.materialize: unit must expose Environment=BRIDGE_OWNER_MATERIALIZE=1
FAIL containers.spec.materialize: generated spec must carry the materialization key
FAIL doc.env_example: control.env.example must document BRIDGE_OWNER_MATERIALIZE
FAIL doc.readme: README.control-compose.md must document BRIDGE_OWNER_MATERIALIZE
PASS coldstart.db_absent: db_before=ABSENT
entrypoint[on]_rc=0
counts[on]={'lanes': 1, 'lane_events': 1, 'dynconc_ticks': 1, 'lane_queue': 1, 'lane_bindings': 1}
PASS coldstart.on_rc: rc=0
PASS coldstart.on_rows: lanes/events/ticks/queue/bindings must all be >=1
entrypoint[off]_rc=0
counts[off]={'lanes': 1, 'lane_events': 1, 'dynconc_ticks': 1, 'lane_queue': 1, 'lane_bindings': 1}
PASS escape.entrypoint_rc: rc=0
FAIL escape.zero_queue_bindings: queue=1 bindings=1 (want 0/0)
PASS escape.still_ticks: lanes/events/ticks must remain >=1
healthcheck[on_zero_queue]_rc=0 stderr=
FAIL healthcheck.fail_closed_zero_rows: rc=0 stderr=''
healthcheck[off_zero_queue]_rc=0
PASS healthcheck.escape_healthy_idle: rc=0 stderr=''
RESULT=FAIL queue_bindings_deploy_contract failures=7
FIXTURE_RC=1
```

The original 7702 failing fixture (`7d6fe70`, `scripts/queue-bindings-realrows-coldstart-smoke.sh`)
also remains in history/final branch and pins empty-DB `lane_queue=0/lane_bindings=0`
before the writer fix.

## 4. Fix (commit `ced99763`)

- `deploy/docker/compose.control.yml`: expose
  `BRIDGE_OWNER_MATERIALIZE: "${BRIDGE_OWNER_MATERIALIZE:-1}"` on the default
  resident `reconciler-owner` service; document real five canary tables and
  escape behavior.
- `deploy/systemd/bridge-reconciler-owner.service`: set
  `Environment=BRIDGE_OWNER_MATERIALIZE=1`.
- `deploy/docker/containers.spec.json`: regenerated from compose with
  `python3 deploy/generate_container_spec.py`; now carries the escape key and
  updated container hash.
- `deploy/docker/control.env.example` and `deploy/docker/README.control-compose.md`:
  document default-ON materialization and `BRIDGE_OWNER_MATERIALIZE=0` escape.
- `deploy/docker/entrypoint-reconciler-owner.sh`: parse/validate
  `BRIDGE_OWNER_MATERIALIZE` (fail closed on invalid value), translate it into
  explicit `-materialize-queue-bindings=true|false`, and log
  `materialize=true|false` on startup.
- `deploy/docker/healthcheck-reconciler-owner.sh`: validate the same escape;
  when materialization is ON, fail closed unless status reports
  `lane_queue>=1` and `lane_bindings>=1` in addition to the existing tables;
  when explicitly OFF, keep healthy-idle for those two tables.
- `cmd/bridge/reconciler_owner.go`: include `lane_queue` and `lane_bindings` in
  `status` counts and human-readable output.
- `deploy/test_reconciler_owner_deploy.py`,
  `deploy/test_owner_entrypoint_race_a.py`: pin compose/systemd/docs/entrypoint
  flag/escape validation/healthcheck fail-closed behavior.
- `scripts/reconciler-owner-coldstart-smoke.sh`: assert real
  `lane_queue`/`lane_bindings` rows in the existing cold-start smoke.

## 5. GREEN verification (exact commands + rc)

Built binary used by smokes: `go build -o /tmp/bridge-prod-rows ./cmd/bridge` → `rc=0`.

### Deploy-shape RED→GREEN fixture

```
$ cd /work/bridge && BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/queue-bindings-prod-rows-deploy-smoke.sh; echo "PROD_ROWS_DEPLOY_RC=$?"
...
counts[on]={'lanes': 1, 'lane_events': 1, 'dynconc_ticks': 1, 'lane_queue': 1, 'lane_bindings': 1}
PASS coldstart.on_rows: lanes/events/ticks/queue/bindings must all be >=1
counts[off]={'lanes': 1, 'lane_events': 1, 'dynconc_ticks': 1, 'lane_queue': 0, 'lane_bindings': 0}
PASS escape.zero_queue_bindings: queue=0 bindings=0 (want 0/0)
healthcheck[on_zero_queue]_rc=1 stderr=healthcheck-reconciler-owner: lane_queue rows=0 (want >=1); lane_bindings rows=0 (want >=1)
PASS healthcheck.fail_closed_zero_rows
healthcheck[off_zero_queue]_rc=0
PASS healthcheck.escape_healthy_idle
RESULT=PASS queue_bindings_deploy_contract
PROD_ROWS_DEPLOY_RC=0
```

### Required cold-start realrows fixture + restart idempotency

```
$ cd /work/bridge && BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/queue-bindings-realrows-coldstart-smoke.sh; echo "QUEUE_BINDINGS_REALROWS_RC=$?"
db_before=ABSENT
owner_round_1_rc=0
count lanes=1
count lane_events=1
count dynconc_ticks=1
count lane_queue=1
count lane_bindings=1
row lane_queue=('disp-queue-realrows-20261222', 'disp-queue-realrows-20261222', 'lane-queue-realrows-20261222', 'dispatched')
row lane_bindings=('lane-queue-realrows-20261222', 'reconciler-owner:lane-queue-realrows-20261222', 1, '')
owner_round_2_rc=0
count lanes=1
count lane_events=1
count dynconc_ticks=2
count lane_queue=1
count lane_bindings=1
row lane_bindings_after_restart=('lane-queue-realrows-20261222', 'reconciler-owner:lane-queue-realrows-20261222', 1, '')
RESULT=PASS queue_bindings_realrows_coldstart
QUEUE_BINDINGS_REALROWS_RC=0
```

### Owner cold-start deploy-form smoke (real resident loop + healthcheck)

```
$ cd /work/bridge && BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/reconciler-owner-coldstart-smoke.sh; echo "RECONCILER_OWNER_COLDSTART_RC=$?"
db_before=ABSENT
resident_alive_after_tick=YES
healthcheck_rc=0
entrypoint_terminated_rc=0
count lanes=1
count lane_events=1
count lane_queue=1
count lane_bindings=1
count dynconc_ticks=1
count dynconc_state=1
count dynconc_metrics=4
row lane_queue=('disp-coldstart-20261221', 'disp-coldstart-20261221', 'lane-coldstart-smoke-20261221', 'dispatched')
row lane_bindings=('lane-coldstart-smoke-20261221', 'reconciler-owner:lane-coldstart-smoke-20261221', 1, '')
RECONCILER_OWNER_COLDSTART_RC=0
```

### PASS_TO_PASS owner five tables + sessions/leases/events/restart/escape

```
$ cd /work/bridge && BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/owner-entrypoint-race-a-smoke.sh; echo "OWNER_ENTRYPOINT_RACE_A_RC=$?"
db_before=ABSENT
first_resident_healthcheck_rc=0
second_owner_once_rc=1          # single-writer lock busy (expected fail closed)
first_resident_sigterm_rc=0
seeded_sessions_leases_events=1,1,1_lane_queue_lane_bindings=1,1
restart_sigterm_rc=0
count lanes=1
count lane_events=1
count dynconc_ticks=2
count dynconc_state=1
count lane_queue=1
count lane_bindings=1
count sessions=1
count leases=1
count events=1
distinct_dynconc_ticks=2
restart_idempotent=PASS
disabled_once_rc=0
healthcheck-reconciler-owner: disabled via BRIDGE_RECONCILER_ENABLED
disabled_healthcheck_rc=0
SMOKE_PASS
OWNER_ENTRYPOINT_RACE_A_RC=0
```

Owner's five canary tables (`lanes`, `lane_queue`, `lane_events`,
`lane_bindings`, `dynconc_ticks`) all have real rows and did not regress;
`sessions`/`leases`/`events` remain `1/1/1` and restart is idempotent.

### Deploy wiring tests + container spec sync

```
$ cd /work/bridge && python3 -m unittest deploy/test_reconciler_owner_deploy.py deploy/test_owner_entrypoint_race_a.py deploy/test_deploy_agent.py -q
----------------------------------------------------------------------
Ran 42 tests in 5.190s
OK
DEPLOY_UNIT_RC=0

$ python3 deploy/generate_container_spec.py --check
container spec up to date: 13 services
SPEC_CHECK_RC=0
```

### Whole-tree build + vet

```
$ cd /work/bridge && go build ./...; echo WHOLE_TREE_BUILD_RC=$?
WHOLE_TREE_BUILD_RC=0

$ go vet ./...; echo WHOLE_TREE_VET_RC=$?
WHOLE_TREE_VET_RC=0
```

### Module/package tests (real interface/critical-path coverage)

```
$ cd /work/bridge && go test ./internal/lanelledger ./internal/mailbox ./internal/bridgedb -count=1; echo CORE_PKG_TESTS_RC=$?
ok  	github.com/stickland1101/bridge/internal/lanelledger	3.231s
ok  	github.com/stickland1101/bridge/internal/mailbox	2.208s
ok  	github.com/stickland1101/bridge/internal/bridgedb	11.060s
CORE_PKG_TESTS_RC=0

$ go test ./cmd/bridge -run 'TestReconcilerOwner|TestLaneq' -count=1; echo CMD_OWNER_TESTS_RC=$?
ok  	github.com/stickland1101/bridge/cmd/bridge	21.797s
CMD_OWNER_TESTS_RC=0

$ go test ./cmd/bridge -count=1; echo CMD_BRIDGE_FULL_TESTS_RC=$?
ok  	github.com/stickland1101/bridge/cmd/bridge	62.341s
CMD_BRIDGE_FULL_TESTS_RC=0
```

## 6. Module real smoke summary

| Modified module | Real start / critical path / interface call | Exact command | rc |
|---|---|---|---|
| `deploy/docker/entrypoint-reconciler-owner.sh` + compose/systemd/spec | Compose-allowlist env rendered; real entrypoint starts built binary on absent DB; default materializes rows; `BRIDGE_OWNER_MATERIALIZE=0` suppresses only queue/bindings; real healthcheck called | `BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/queue-bindings-prod-rows-deploy-smoke.sh` | `0` |
| `deploy/docker/entrypoint-reconciler-owner.sh` + `cmd/bridge/reconciler_owner.go` | Resident cold-start loop, real tick, healthcheck while alive, SIGTERM clean exit, real rows in all seven owner tables | `BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/reconciler-owner-coldstart-smoke.sh` | `0` |
| `cmd/bridge/reconciler_owner.go` + owner entrypoint | Two owner rounds on absent DB, real SQLite rows, restart idempotency, no epoch bump | `BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/queue-bindings-realrows-coldstart-smoke.sh` | `0` |
| Owner single writer + five-table PASS_TO_PASS | Resident owner + second process lock fail-closed + healthcheck + restart + disabled escape + sessions/leases/events non-regression | `BRIDGE_BIN=/tmp/bridge-prod-rows bash scripts/owner-entrypoint-race-a-smoke.sh` | `0` |
| `deploy/docker/healthcheck-reconciler-owner.sh` + status | Fail-closed on zero `lane_queue`/`lane_bindings` when materialization ON; healthy-idle when OFF | `python3 -m unittest deploy/test_reconciler_owner_deploy.py` (included above) | `0` |
| `cmd/bridge` full package | Real binary command tests including materialize default/escape/idempotency and single-writer | `go test ./cmd/bridge -count=1` | `0` |

## 7. New problems

1. `changes` / `trains` / `pipeline_events` tables remain absent in the
   production schema context. That is pipeline-batch work outside this
   queue/bindings writer/deploy-wiring branch and is recorded below as PLAN
   debt; it was not silently marked PASS.
2. Deploy healthcheck was previously a false-green gate for
   `lane_queue`/`lane_bindings`; fixed in this branch and pinned by the new
   deploy-shape fixture (now fails closed with rc=1 and explicit table errors
   when materialization is ON and rows are 0).
3. The executor session migrated mid-task and the initial unpushed local
   commits were lost with the old executor clone. Work was reconstructed from
   `origin/beta@176a35c2` on the new executor; the final branch contains the
   clean failing-first commit `b68910f9` followed by fix `ced99763` and this
   report. No pushed branch or production state was altered by that migration.
4. No merge to `beta`/`main` and no deploy were performed by brief. Production
   `bridge.db` rows remain `UNKNOWN` until the merge/deploy batch ships this
   branch; `UNKNOWN != PASS`.

## 8. Full-process: touched resources, missing behavior, PLAN debts

| Resource | Touched / change | What if nonexistent or missing | PLAN debt |
|---|---|---|---|
| `deploy/docker/entrypoint-reconciler-owner.sh` | Parses/validates `BRIDGE_OWNER_MATERIALIZE`; passes explicit CLI bool; logs it | Missing file means compose cannot start owner; invalid value exits rc=2 instead of defaulting ON | Keep entrypoint flag in lockstep if binary CLI flag is renamed |
| `deploy/docker/compose.control.yml` | Adds `${BRIDGE_OWNER_MATERIALIZE:-1}` to default resident service | Missing key would make escape unreachable through container boundary; now fixture fails | None |
| `deploy/systemd/bridge-reconciler-owner.service` | Adds `Environment=BRIDGE_OWNER_MATERIALIZE=1` | Missing unit means host systemd path unavailable; compose path unaffected | None |
| `deploy/docker/containers.spec.json` | Regenerated from compose | Stale spec blocks deploy-agent validation (`test_deploy_agent` / `--check`) | Keep generator as single source of truth |
| `deploy/docker/healthcheck-reconciler-owner.sh` | Requires `lane_queue`/`lane_bindings >=1` when materialize ON; validates escape | Missing healthcheck disables deploy gate; compose test catches missing wiring | Add same fail-closed assertion to any future status exporter |
| `cmd/bridge/reconciler_owner.go` | Status counts/output now include queue/bindings | Missing counts cause healthcheck to see 0 and fail closed | None |
| `deploy/docker/control.env.example`, `deploy/docker/README.control-compose.md` | Document materialization default and escape | Missing docs makes operator rollback unclear; fixture pins key presence | None |
| `deploy/test_reconciler_owner_deploy.py`, `deploy/test_owner_entrypoint_race_a.py` | Pin wiring/escape/healthcheck behavior | Missing tests lets deploy gate regress to false green | None |
| `scripts/reconciler-owner-coldstart-smoke.sh` | Asserts real `lane_queue`/`lane_bindings` rows | Missing smoke loses real resident-loop regression coverage | None |
| `scripts/queue-bindings-prod-rows-deploy-smoke.sh` | New failing-first deploy-shape fixture | Missing fixture loses RED baseline proof for deploy wiring/healthcheck | Keep in merge/deploy acceptance batch |
| `reports/queue-bindings-prod-rows-20261222.md` | This settlement report | Missing report means settlement incomplete | None |

PLAN debts carried forward (no root PLAN file exists in this repo at this
base; tracked here for the unified merge/deploy batch):

1. Add `changes` / `trains` / `pipeline_events` schema/materialization in the
   pipeline batch; this branch only pins owner five tables + dynconc tables.
2. Full legacy/dispatch ledger scan per 60s tick remains the owner materializer
   source; plan incremental cursor if production ledger grows large.
3. After merge/deploy, run the canary acceptance on the actual production DB
   and confirm the five owner tables (especially `lane_queue`/`lane_bindings`)
   have real rows and `changes`/`trains`/`pipeline_events` debt is separately
   tracked; until then production status is UNKNOWN.
4. No deploy/merge/production write was done here, per frozen-beta branch-only
   scope.

QUEUE-BINDINGS-PROD-ROWS-DONE
