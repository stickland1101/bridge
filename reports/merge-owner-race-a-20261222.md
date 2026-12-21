# merge-owner-race-a-20261222

- Lane: `fix/merge-owner-race-a-20261222`
- Marker: `MERGE-OWNER-RACE-A-DONE`
- Repo: `bridge`
- Baseline beta (pre-merge): `7bb058bfc0cedad05926c56ad8201cd08d8541c3`
- Reviewed source: `fix/owner-entrypoint-race-a-20261221` @ `6217a43651b6ec111157cd331bb8c9f041b3ae41`
- Control branch (NOT merged): `fix/owner-entrypoint-race-b-20261221` @ `8c4708c45a3536e275a90869baad358699227ae0`
- Beta merge commit: `77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2`
- Verdict: **PASS**, merged into `beta` and pushed once (successful push).

## 0. Gate0

| Item | Result |
|---|---|
| Host | `hostname` = `bc69f98ffcbe` (not `hcss-ecs-47d5`; 12-hex shown for record only, not treated as proof of sandbox) |
| `/work` / target repo | PASS: `/work` exists; `/work/bridge` is a git repo. Dirty shared checkout was not modified; work done in isolated clone `/work/merge-owner-race-a-20261222` |
| Checkout / insteadOf | PASS: checkout exists; no manual rewrite needed. `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` covers `https://github.com/` and `git@github.com:`; clone/fetch through broker succeeded |
| Remote | PASS: broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; no anonymous direct private GitHub access; no credential value in logs/report/commits |
| Disk | PASS: overlay 108G, 105G available before work |
| Docker CLI | ABSENT: `command -v docker` rc=1. Docker-daemon `compose up` remains UNKNOWN and is not claimed PASS |

## 1. Independent source verification (6217a43)

Exact pre-review remote check:

```text
git ls-remote origin refs/heads/beta refs/heads/fix/owner-entrypoint-race-a-20261221 refs/heads/fix/owner-entrypoint-race-b-20261221
7bb058bfc0cedad05926c56ad8201cd08d8541c3  refs/heads/beta
6217a43651b6ec111157cd331bb8c9f041b3ae41  refs/heads/fix/owner-entrypoint-race-a-20261221
8c4708c45a3536e275a90869baad358699227ae0  refs/heads/fix/owner-entrypoint-race-b-20261221
```

- Source head matches expected `6217a43`; `git rev-list --left-right --count 7bb058b...6217a43` = `0 3` (unique commits present, >0).
- Diff from beta is exactly 13 files, 1006 insertions / 5 deletions; no unrelated files.
- `git merge-base --is-ancestor 8c4708c 6217a43` rc=1: race-B is **not** included and was not merged.

### Real fix diff review

- `cmd/bridge/reconciler_owner.go` (+51): `acquireReconcilerOwnerLock` takes non-blocking exclusive `fslock.TryLock` next to canonical DB before first tick (including `-once`); second owner fails closed `single-writer lock busy` rc=1; lock released on exit.
- `deploy/deploy_chain/common.py` (+9): `DEFAULT_CREATE_MISSING = ("reconciler-owner",)`; required default resident service auto-created without `--include-missing`; profile-gated services remain opt-in.
- `deploy/deploy_chain/switch.py` (+12/-1): absent owner emits `reconciler-owner:auto-create` and is `up -d`'d; dedicated `service_probe` runs container `healthcheck-reconciler-owner` fail-closed.
- `deploy/docker/entrypoint-reconciler-owner.sh` (+22): `BRIDGE_RECONCILER_ENABLED` default ON (`1`); disabled values keep resident container alive without invoking bridge; invalid values rc=2.
- `deploy/docker/healthcheck-reconciler-owner.sh` (+14): disabled state returns healthy-disabled 0; invalid value fails closed; enabled path keeps stale/zero-row/non-shadow fail-closed.
- `deploy/docker/compose.control.yml` (+1): owner service passes `BRIDGE_RECONCILER_ENABLED: "${BRIDGE_RECONCILER_ENABLED:-1}"`; remains profile-less resident (`profiles=None`), restart `unless-stopped`, entrypoint/healthcheck present. `deploy/docker/run-control-compose.sh` already stops/disables host unit before `up -d` and runs owner healthcheck after `up -d` (lines 75-78, 154-160; verified).
- `deploy/docker/Dockerfile` copies/chmods entrypoint + healthcheck (verified lines 370-381).
- Docs/tests/smoke/report added under source branch.

### Fail-first reproduction on baseline beta `7bb058b`

Baseline worktree `/tmp/race-a-base` at `7bb058b`; baseline binary built `BASE_BUILD_RC=0`. Repro script `/tmp/race-a-base-repro.py` imports baseline `deploy_chain.switch`, uses fake `docker` only to log switch `up` calls, snapshot has all existing services present and `reconciler-owner` absent; then runs baseline `bridge db migrate -db <cold-empty-db> -json`.

```text
python3 /tmp/race-a-base-repro.py
prefix_switch_rc=0
prefix_up_services=cred-broker,cred-lease,relay,mcp-relay,mcp-bridge,dash,dash-tasks,ui-proxy,a2a-server,executor-link,transcript-sync
prefix_owner_up_invoked=False
# checks include: "name": "reconciler-owner:skipped", "detail": "container absent; --include-missing to create"
/tmp/race-a-review-bin/bridge-base db migrate -db <cold-empty-db> -json  # BASE_MIGRATE_RC=0
prefix_count_lanes=0
prefix_count_lane_queue=0
prefix_count_lane_events=0
prefix_count_lane_bindings=0
prefix_count_dynconc_ticks=0
prefix_count_dynconc_state=0
prefix_count_lane_evaluations=0
prefix_count_lane_inbox=0
```

Baseline red confirmed: absent owner skipped, no owner up, eight tables 0 rows.

### Post-fix verification on source `6217a43` (isolated clone)

| Module / check | Exact command | Result |
|---|---|---|
| Whole-tree build | `go build ./...` | `BUILD_RC=0` |
| Whole-tree vet | `go vet ./...` | `VET_RC=0` (zero output) |
| Bridge binary | `go build -o /tmp/race-a-review-bin/bridge ./cmd/bridge` | `BRIDGE_BUILD_RC=0` |
| Race-A deploy-form smoke | `BRIDGE_BIN=/tmp/race-a-review-bin/bridge bash scripts/owner-entrypoint-race-a-smoke.sh` | `SMOKE_RC=0`, `SMOKE_PASS` |
| Existing cold-start smoke | `BRIDGE_BIN=/tmp/race-a-review-bin/bridge bash scripts/reconciler-owner-coldstart-smoke.sh` | `COLDSTART2_RC=0` |
| Go single-writer/restart tests | `go test ./cmd/bridge -run 'TestReconcilerOwner' -count=1 -v -timeout 180s` | `GO_TEST_RC=0`, 2 tests PASS |
| Race-A wiring/escape unit tests | `python3 deploy/test_owner_entrypoint_race_a.py` | `RC=0`, 8 tests OK |
| Existing deploy tests | `python3 deploy/test_reconciler_owner_deploy.py` / `test_deploy_chain.py` / `test_laneq_deploy_owner.py` / `test_container_memory_limits.py` / `test_deploy_manifest.py` | all `RC=0` |

Source smoke exact verbatim key output (`rc=0`):

```text
fixture_work=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.jsGrXI
db_before=ABSENT
first_resident_healthcheck_rc=0
second_owner_once_rc=1
bridge reconciler-owner serve: single-writer lock busy: another reconciler-owner is already running for /tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.jsGrXI/state/bridge.db (/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.jsGrXI/state/bridge.db.reconciler-owner.lock)
first_resident_sigterm_rc=0
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.jsGrXI/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797870691251-d1270871729f desired=13 clamped=13 errors=0 mode=shadow
restart_sigterm_rc=0
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.jsGrXI/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797870694133-eb6b4a981299 desired=13 clamped=13 errors=0 mode=shadow
count lanes=1
count lane_events=1
count dynconc_ticks=2
count dynconc_state=1
count dynconc_metrics=8
count lane_inbox=1
count lane_evaluations=1
count lane_queue=1
count lane_bindings=1
count sessions=1
count leases=1
count events=1
distinct_dynconc_ticks=2
restart_idempotent=PASS
disabled_once_rc=0
reconciler-owner: disabled via BRIDGE_RECONCILER_ENABLED=0; no ticks will run
healthcheck-reconciler-owner: disabled via BRIDGE_RECONCILER_ENABLED
disabled_healthcheck_rc=0
SMOKE_PASS
```

Eight-table check from smoke: lanes, lane_queue, lane_events, lane_bindings, dynconc_ticks, dynconc_state, lane_evaluations, lane_inbox all >=1; restart idempotent; second owner rc=1; disabled escape rc=0 with no DB creation; `dynconc_metrics=8`; sessions/leases/events preserved 1/1/1.

## 2. Merge into beta (pre-condition exception)

```text
BASE_BETA=7bb058bfc0cedad05926c56ad8201cd08d8541c3
git merge --no-ff --no-edit -m 'merge(beta): race-A owner auto-create, escape hatch, single-writer lock (MERGE-OWNER-RACE-A)' 6217a43651b6ec111157cd331bb8c9f041b3ae41
MERGE_RC=0
# merge commit:
# 77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2
# parents: 7bb058bfc0cedad05926c56ad8201cd08d8541c3 6217a43651b6ec111157cd331bb8c9f041b3ae41
git diff --stat HEAD 6217a43651b6ec111157cd331bb8c9f041b3ae41  # empty, TREE_DIFF_RC=0
```

### Push beta once (successful push)

```text
# Pre-push ls-remote: beta = 7bb058bfc0cedad05926c56ad8201cd08d8541c3
# First attempt failed transiently:
git push origin HEAD:beta
error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502
send-pack: unexpected disconnect while reading sideband packet
PUSH_BETA_RC=1
git ls-remote origin refs/heads/beta  # still 7bb058bfc0cedad05926c56ad8201cd08d8541c3 (no partial update)
# Retried only after confirming remote unchanged:
git push origin HEAD:beta
   7bb058b..77e0890  HEAD -> beta
PUSH_BETA_RETRY_RC=0
git ls-remote origin refs/heads/beta
77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2  refs/heads/beta
```

Only one successful push to `beta`; no force, no `main` push, no deploy.

## 3. Post-merge smoke on beta `77e0890`

Exact commands and key results:

```text
HEAD=77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2
git diff --stat HEAD 6217a43  # empty, TREE_DIFF_RC=0
go build ./...                # BUILD_RC=0
go vet ./...                  # VET_RC=0
go build -o /tmp/race-a-review-bin/bridge-beta ./cmd/bridge  # BIN_RC=0
BRIDGE_BIN=/tmp/race-a-review-bin/bridge-beta bash scripts/owner-entrypoint-race-a-smoke.sh  # SMOKE_RC=0
python3 deploy/test_owner_entrypoint_race_a.py  # PY_RC=0, Ran 8 tests OK
go test ./cmd/bridge -run 'TestReconcilerOwner' -count=1 -timeout 180s  # GOTEST_RC=0, ok ... 68.654s
```

Post-merge smoke key verbatim output (`rc=0`):

```text
fixture_work=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.3gM1qd
db_before=ABSENT
first_resident_healthcheck_rc=0
second_owner_once_rc=1
bridge reconciler-owner serve: single-writer lock busy: another reconciler-owner is already running for /tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.3gM1qd/state/bridge.db (/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.3gM1qd/state/bridge.db.reconciler-owner.lock)
first_resident_sigterm_rc=0
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.3gM1qd/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797871179949-e58c789d48b2 desired=13 clamped=13 errors=0 mode=shadow
restart_sigterm_rc=0
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.3gM1qd/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797871180468-14c2f936fb0a desired=13 clamped=13 errors=0 mode=shadow
count lanes=1
count lane_events=1
count dynconc_ticks=2
count dynconc_state=1
count dynconc_metrics=8
count lane_inbox=1
count lane_evaluations=1
count lane_queue=1
count lane_bindings=1
count sessions=1
count leases=1
count events=1
distinct_dynconc_ticks=2
restart_idempotent=PASS
disabled_once_rc=0
reconciler-owner: disabled via BRIDGE_RECONCILER_ENABLED=0; no ticks will run
healthcheck-reconciler-owner: disabled via BRIDGE_RECONCILER_ENABLED
disabled_healthcheck_rc=0
SMOKE_PASS
```

## 4. PR material / handoff

- Source branch @ head: `fix/owner-entrypoint-race-a-20261221` @ `6217a43651b6ec111157cd331bb8c9f041b3ae41` (merged into beta as `77e0890`, then deleted; task branch @ head recorded in done receipt).
- Beta merge @ head: `77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2` (`beta`).
- Rollback point: `53f7c50853d79db53b334b8c034315c16dfea26e` (`main` deployed baseline / pre-PR-#52 main); pre-merge beta baseline `7bb058bfc0cedad05926c56ad8201cd08d8541c3`.
- Deployment checklist / manifest:
  1. Build `bridge-control` image from beta `77e0890` (Dockerfile must include `entrypoint-reconciler-owner.sh` and `healthcheck-reconciler-owner.sh`; verified).
  2. Compose: profile-less resident `reconciler-owner` service with `BRIDGE_RECONCILER_ENABLED` default `1`, shadow mode/interval, entrypoint + healthcheck; `run-control-compose.sh` stops/disables host `bridge-reconciler-owner.service` before `up -d` and runs healthcheck after `up -d`.
  3. Deploy-chain switch: `DEFAULT_CREATE_MISSING` auto-creates absent `reconciler-owner`; dedicated `service_probe` runs container healthcheck fail-closed.
  4. Post-deploy verify on control-plane host: container Up/healthy, `docker exec bridge-reconciler-owner /usr/local/bin/healthcheck-reconciler-owner` rc=0, fresh tick log, eight tables (`lanes`, `lane_queue`, `lane_events`, `lane_bindings`, `dynconc_ticks`, `dynconc_state`, `lane_evaluations`, `lane_inbox`) >0 rows.
  5. Escape hatch: set `BRIDGE_RECONCILER_ENABLED=0` (container idle healthy, no ticks); invalid value fails closed; single-writer lock prevents duplicate owners.

## 5. Source branch deletion attempt

```text
git push origin --delete fix/owner-entrypoint-race-a-20261221
 - [deleted]         fix/owner-entrypoint-race-a-20261221
DELETE_RC=0
git ls-remote --heads origin fix/owner-entrypoint-race-a-20261221  # 0 lines, LS_SOURCE_RC=0
```

Race-B control branch was not touched: `git ls-remote --heads origin fix/owner-entrypoint-race-b-20261221` still `8c4708c45a3536e275a90869baad358699227ae0`.

## 6. New problems

1. **Transient beta push HTTP 502**: first `git push origin HEAD:beta` failed rc=1 with `HTTP 502` / unexpected disconnect; immediate `ls-remote` confirmed `beta` still `7bb058b` (no partial update). Retried after remote check; retry rc=0 `7bb058b..77e0890`. No force/no duplicate successful push.
2. **Docker CLI absent in sandbox**: `command -v docker` rc=1, so Docker-daemon `docker compose up -d` and container-level health/probe remain **UNKNOWN**; deploy-form real entrypoint + built binary + cold SQLite DB smoke and deploy-chain switch tests are real and rc=0, not claimed as compose PASS.
3. **Production deployment not performed**: production/control-plane DB eight-table rows and runtime owner process remain **UNKNOWN**; no deploy/cron/systemd/production state changes were made.
4. **Control-plane `deploy-bridge-with-acpbin.py` outside repo**: if it uses an embedded stale service list instead of repo deploy chain/compose, refresh it before production rollout (debt carried from source report).
5. First combined build+vet command hit the tool's 300s timeout during cold dependency download/vet; `go build ./...` had already returned rc=0 and a separate `go vet ./...` rerun returned rc=0 with zero output. Not a code failure.

## 7. Full-process section

- **Resources touched**:
  - Isolated clone `/work/merge-owner-race-a-20261222` (clean separate from shared `/work/bridge`); baseline review worktree `/tmp/race-a-base`; disposable temp smoke/test dirs under `/tmp/.pi/agent/sessions/tmp/` and `/tmp/race-a-*`.
  - Repo files in source diff (13 files listed in §1) now on `beta` via merge `77e0890`; lane report `reports/merge-owner-race-a-20261222.md` on lane branch only.
  - Remote: pushed lane checkpoint branch, pushed `beta` once successfully (after failed 502 attempt), deleted source branch `fix/owner-entrypoint-race-a-20261221` rc=0. Did not push `main`, did not merge race-B, did not deploy, did not change production DB/systemd/cron, did not copy credential values.
- **What if absent / playbook**:
  - Absent `bridge-reconciler-owner` during switch: `DEFAULT_CREATE_MISSING` auto-creates it and probe/health fail-closed if image/entrypoint/binary/rows broken.
  - Absent state dir/`bridge.db`: entrypoint/owner cold-start creates parent, schema, and real rows (verified).
  - Missing entrypoint/healthcheck/binary: entrypoint exits non-zero / healthcheck fails; compose health fails, deploy refuses to claim complete.
  - Disabled escape `BRIDGE_RECONCILER_ENABLED=0`: resident container stays Up idle, healthcheck returns healthy-disabled, no DB/no tick; invalid values fail closed.
  - Duplicate owner (compose + host systemd or manual): exclusive `.reconciler-owner.lock` makes second exit rc=1 `single-writer lock busy`; `run-control-compose.sh` also stops/disables host unit first.
  - Missing transcript/inbox/tasks/codeg/legacy sources: owner still ticks from dispatch ledger; smoke proves minimal cold-start rows without fabricating settled rows.
- **PLAN / follow-up debts**:
  - On Docker-capable approved deploy host, run real `docker compose -f deploy/docker/compose.control.yml up -d` (or deploy-chain switch), verify container health/probe and production eight-table counts/tick logs; Docker-daemon and production rows remain UNKNOWN until then.
  - Confirm/update control-plane `deploy-bridge-with-acpbin.py` uses repo deploy chain/compose so auto-create path is actually executed.
  - Keep `reconciler-owner-shadow-tick` lifecycle review at 2026-12-28 as noted in source report.
  - Race-B remains separate in-flight control and must not be double-merged.

`MERGE-OWNER-RACE-A-DONE`
