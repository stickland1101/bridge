# owner-entrypoint-race-a-20261221

Lane: `fix/owner-entrypoint-race-a-20261221`
Marker: `OWNER-ENTRYPOINT-RACE-A-DONE`
Repo: `bridge`
Baseline: `origin/main` = `6e16c990f561f366b89eff60513c6ed94fa47a55` (2026-12-21 23:15 deploy)
Checkpoint commit: `92e26430f37066301d2c0589bead572669952ba0`

## Gate0 (positive checks)

- `hostname` = `446d0ea5206f` (not control-plane `hcss-ecs-47d5`).
- `/work` exists; target repo `/work/bridge-owner-a` is a git worktree
  (`git rev-parse --is-inside-work-tree` = `true`), isolated worktree used so
  `/work/bridge` dirty worktree owned by other lanes was not modified.
- Remote `origin` =
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`;
  `insteadOf` rewrites present for `https://github.com/`, `git@github.com:`,
  `https://cnb.cool/`, `git@cnb.cool:` (broker path; no credential value in
  logs/report/commit).
- `df -h /work`: 108G size, 103G available (sufficient).
- `docker` CLI absent in this sandbox (`command -v docker` rc=1), so
  Docker-daemon-level `compose up` is not claimed as PASS; deploy-form
  entrypoint/binary/DB smoke + deploy-chain switch unit/integration tests are
  real and rc=0 below.

## Root-cause findings (file-by-file, baseline `6e16c99`)

1. **Where the owner entry lives**: `cmd/bridge/reconciler_owner.go`
   (`reconcilerOwnerServe`, `runReconcilerOwnerTick`, `runOwnerReconcile`,
   subcommands `reconciler-owner serve|status`; flags `-db`, `-transcript-root`,
   `-inbox-root`, `-dispatch-ledger`, `-tasks`, `-codeg-db`, `-legacy-db`,
   `-plan`, `-interval`, `-once`, `-max-age`, `-json`). `main.go` routes the
   subcommand. 7540 (`25067a6`) added the CLI/test/report only; 7571 (`8c9cd79`)
   added the compose service `reconciler-owner` (profile-less resident),
   `deploy/docker/entrypoint-reconciler-owner.sh`,
   `deploy/docker/healthcheck-reconciler-owner.sh`, Dockerfile COPY,
   `deploy/systemd/bridge-reconciler-owner.service`, and deploy-chain
   `SERVICE_CONTAINERS["reconciler-owner"]` + `DEFAULT_SWITCH_ORDER` entry.
   `8c9cd79` is an ancestor of deploy commit `6e16c99` (verified
   `git merge-base --is-ancestor 8c9cd79 6e16c99` rc=0).
2. **Why the deployed 10-container form still had no owner**: the in-repo
   deploy chain (`deploy/deploy_chain/switch.py`) only calls `docker compose ...
   up` for services selected in the switch loop. Its snapshot gate was:
   `if not snap.get("exists") and not args.include_missing: skip`.
   On the deployed host `bridge-reconciler-owner` was absent, and the switch was
   invoked without `--include-missing`, so `switch.py` reported
   `reconciler-owner:skipped` and never created/started it — all ten existing
   containers were recreated with `sha-6e16c99`, while the owner remained
   absent. Therefore no owner process, no owner cmd/env in the ten containers,
   no owner tick logs, and `bridge.db` five tables stayed at 0 rows.
3. **`deploy-bridge-with-acpbin.py` is not in this repo** (only referenced in
   docs); it lives on the control plane. The in-repo manifests that can start
   the owner are the compose service (already profile-less) and the deploy-chain
   switch (which silently skipped an absent container before this fix).
4. **Single-writer gap**: `internal/lanelledger/store.go` `Open` calls
   `bridgedb.Open` without `ExclusiveWriter`, so two `reconciler-owner serve`
   processes could both tick the same DB. This branch adds a non-blocking
   exclusive `flock` beside the DB (`<canonical-db>.reconciler-owner.lock`) in
   `cmd/bridge/reconciler_owner.go`; the second owner fails closed with
   `single-writer lock busy` and exit 1. Kernel releases lock on exit; `status`
   remains read-only and lock-free.

## Fix summary (only this branch; no merge/deploy)

- `cmd/bridge/reconciler_owner.go`: single-writer lock in
  `reconcilerOwnerServe` (`acquireReconcilerOwnerLock` using
  `internal/fslock.TryLock`); lock taken before first tick including `-once`.
- `deploy/deploy_chain/common.py`: `DEFAULT_CREATE_MISSING =
  ("reconciler-owner",)` — required default resident owner is auto-created even
  without `--include-missing`; profile-gated first-enable services remain opt-in.
- `deploy/deploy_chain/switch.py`: absent `DEFAULT_CREATE_MISSING` service emits
  `reconciler-owner:auto-create` and is `up -d`'d; `service_probe` runs container
  `/usr/local/bin/healthcheck-reconciler-owner` fail-closed.
- `deploy/docker/entrypoint-reconciler-owner.sh`: new
  `BRIDGE_RECONCILER_ENABLED` switch, default ON (`1`); disabling
  (`0/false/no/off`) keeps container resident/Up idle without executing bridge
  (works with `BRIDGE_RECONCILER_ONCE=1` for deterministic smoke), invalid values
  fail rc=2; `MODE` still must be `shadow`.
- `deploy/docker/healthcheck-reconciler-owner.sh`: disabled state returns
  healthy-disabled 0 (so disabled idle container is not unhealthy); invalid
  switch fails closed 1; enabled path keeps stale/zero-row/non-shadow fail-closed.
- `deploy/docker/compose.control.yml`: pass
  `BRIDGE_RECONCILER_ENABLED: "${BRIDGE_RECONCILER_ENABLED:-1}"`; service remains
  profile-less resident, limits/mounts/healthcheck unchanged, compatible with
  existing container topology.
- Docs/env examples updated:
  `deploy/docker/control.env.example`, `deploy/docker/README.control-compose.md`,
  `deploy/deploy_chain/README.md`.
- Tests/smoke added:
  `cmd/bridge/reconciler_owner_race_a_test.go`,
  `deploy/test_owner_entrypoint_race_a.py`,
  `scripts/owner-entrypoint-race-a-smoke.sh`.

## Fail-first acceptance (baseline `6e16c99`, pre-fix)

Exact command: `cd /tmp/bridge-prefix-repro && python3 /tmp/prefix_repro.py`
(imports baseline `deploy_chain.switch`, fake `docker` only logs switch `up`
calls; snapshot has all existing services present and `reconciler-owner` absent;
then runs baseline binary `bridge db migrate -db <cold-empty-db> -json` to model
production cold start where owner was never started). rc=0.

Verbatim key output:

```
prefix_switch_rc=0
prefix_up_services=cred-broker,cred-lease,relay,mcp-relay,mcp-bridge,dash,dash-tasks,ui-proxy,a2a-server,executor-link,transcript-sync
prefix_owner_up_invoked=False
prefix_db_before=ABSENT exists=False
prefix_db_migrate_rc=0
prefix_count_lanes=0
prefix_count_lane_queue=0
prefix_count_lane_events=0
prefix_count_lane_bindings=0
prefix_count_dynconc_ticks=0
prefix_count_dynconc_state=0
prefix_count_lane_evaluations=0
prefix_count_lane_inbox=0
prefix_owner_tick_log_lines=0
```

Also baseline switch check in same JSON output:
`"name": "reconciler-owner:skipped", "detail": "container absent; --include-missing to create"`.

## Post-fix acceptance (same branch)

### 1) Production deploy-form cold start + restart + escape + single-writer + non-regression

Exact command:
`BRIDGE_BIN=/tmp/owner-race-a-bin ./scripts/owner-entrypoint-race-a-smoke.sh`
(binary built from branch with `go build -o /tmp/owner-race-a-bin ./cmd/bridge`).
rc=0. Verbatim output:

```
fixture_work=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.iHiccy
db_before=ABSENT
first_resident_healthcheck_rc=0
second_owner_once_rc=1
reconciler-owner: starting mode=shadow db=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.iHiccy/state/bridge.db interval=60s
bridge reconciler-owner serve: single-writer lock busy: another reconciler-owner is already running for /tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.iHiccy/state/bridge.db (/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.iHiccy/state/bridge.db.reconciler-owner.lock)
first_resident_sigterm_rc=0
first_tick_log_lines:
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.iHiccy/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797869486854-6470687566ba desired=13 clamped=13 errors=0 mode=shadow
seeded_sessions_leases_events=1,1,1_lane_queue_lane_bindings=1,1
restart_sigterm_rc=0
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/owner-race-a-smoke.iHiccy/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797869490942-59dad988114b desired=13 clamped=13 errors=0 mode=shadow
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

### 2) Existing 7571 cold-start smoke regression

Exact command:
`BRIDGE_BIN=/tmp/owner-race-a-bin ./scripts/reconciler-owner-coldstart-smoke.sh`
rc=0. Verbatim key output:

```
resident_alive_after_tick=YES
healthcheck_rc=0
entrypoint_terminated_rc=0
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/reconciler-owner-coldstart.DbJVX6/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797869633400-a125595bd77b desired=9 clamped=9 errors=0 mode=shadow
count lanes=1
count lane_events=1
count dynconc_ticks=1
count dynconc_state=1
count dynconc_metrics=4
row lanes=('lane-coldstart-smoke-20261221', 'dispatching', 'external')
row lane_events=('lane-coldstart-smoke-20261221', 'reconcile', 'reconciler-owner', 'unknown: no decisive evidence')
row dynconc_ticks=('dyn-1797869633400-a125595bd77b', 'shadow', 9, 9)
row dynconc_state(id,target,breaker_level)=(1, 9, 9)
rows dynconc_metrics=[('control', 1, 'proc'), ('demand', 1, 'ledger'), ('inflight', 1, 'lanes'), ('supply', 0, 'unknown')]
```

### 3) Go targeted tests (single-writer, fail-closed double owner, restart idempotence)

Exact command:
`cd /work/bridge-owner-a && go test ./cmd/bridge -run 'TestReconcilerOwner' -count=1 -v -timeout 90s`
rc=0:

```
=== RUN   TestReconcilerOwnerSingleWriterAndRestartIdempotent
--- PASS: TestReconcilerOwnerSingleWriterAndRestartIdempotent (51.82s)
=== RUN   TestReconcilerOwnerColdStartTickWritesRealRows
--- PASS: TestReconcilerOwnerColdStartTickWritesRealRows (15.81s)
PASS
ok  	github.com/stickland1101/bridge/cmd/bridge	67.706s
```

### 4) Deploy manifest/unit tests

Commands and results:

```
python3 deploy/test_reconciler_owner_deploy.py       rc=0
python3 deploy/test_owner_entrypoint_race_a.py       rc=0
python3 deploy/test_deploy_chain.py                  rc=0
python3 deploy/test_laneq_deploy_owner.py            rc=0
python3 deploy/test_container_memory_limits.py       rc=0
python3 deploy/test_deploy_manifest.py               rc=0
```

### 5) Whole-tree build + vet

Exact commands and results:

```
cd /work/bridge-owner-a && go build ./...   # BUILD_RC=0
cd /work/bridge-owner-a && go vet ./...     # VET_RC=0
```

## New-problems section

1. Session migration after gateway error occurred mid-task: `/work/bridge-owner-a`
   and `/tmp` scratch files disappeared; recovered from snapshot-preserved
   `.bridge-preserve/cd19d6e6/work.patch` + `untracked-files/` into a clean
   worktree at `6e16c99`, verified no loss, committed/pushed checkpoint `92e2643`.
   No credential values were involved.
2. `docker` CLI is unavailable in this sandbox, so real Docker-daemon
   `docker compose up -d` remains **UNKNOWN**; verified via real entrypoint +
   real binary + SQLite + deploy-chain switch mocked-docker tests, not claimed as
   Docker compose PASS.
3. Control-plane script `deploy-bridge-with-acpbin.py` is outside this repo.
   If it uses an embedded/stale container list instead of repo compose/deploy
   chain, it must be refreshed before production deploy; in-repo compose is
   profile-less resident and in-repo deploy-chain now auto-creates an absent
   owner. Production actual deployed row state remains UNKNOWN (no deploy here).
4. `reconciler-owner` shadow tick does not itself write `lane_queue` /
   `lane_bindings` (those are laneq/mailbox owner domains); the smoke seeded
   those two plus sessions/leases/events and verified restart preserves them
   unchanged while owner writes lanes/lane_events/dynconc_*/lane_inbox and
   settles/evaluates from transcript+inbox fixture.

## Full-process section

- **Resources touched**:
  - Repo files listed in "Fix summary" plus this report. No changes to
    production DB, systemd on host, cron, control plane, beta/main, or tags.
  - Local isolated worktree `/work/bridge-owner-a`; temp smoke/repro dirs under
    `/tmp/.pi/agent/sessions/tmp/` and `/tmp/bridge-prefix-repro` (disposable).
  - Remote: only branch `fix/owner-entrypoint-race-a-20261221` pushed; no merge
    to `beta`/`main`, no deploy.
- **What if absent / playbook**:
  - If `bridge-reconciler-owner` container is absent during switch: new
    `DEFAULT_CREATE_MISSING` auto-creates it; if compose image lacks entrypoint
    or binary, entrypoint exits 2 fail-closed and switch probe/health fails
    instead of silently claiming OK.
  - If `bridge.db` or state dir is absent: entrypoint `mkdir -p` parent and
    owner cold-start creates schema + real rows (proven above).
  - If `BRIDGE_RECONCILER_ENABLED=0`: entrypoint keeps container Up idle,
    healthcheck returns healthy-disabled, no DB rows/tick; invalid value fails
    closed.
  - If a second owner starts (compose + host systemd or duplicate): exclusive
    `.reconciler-owner.lock` makes second exit 1 `single-writer lock busy`;
    `run-control-compose.sh` also stops/disables host systemd unit first.
  - If eval transcript/inbox missing: owner still ticks from dispatch ledger
    (existing 7571 coldstart smoke proves minimal rows) without fabricating
    settled/evaluation rows.
- **PLAN / follow-up debts**:
  - On a Docker-capable host / approved deploy, run `docker compose -f
    deploy/docker/compose.control.yml up -d` (or deploy-chain switch) and capture
    real container health + production table counts; Docker-daemon and
    production row state remain UNKNOWN until then.
  - Confirm control-plane `deploy-bridge-with-acpbin.py` uses repo deploy chain /
    compose (or has been updated) so the new auto-create path is actually used.
  - After production rollout, query all eight tables (`lanes`, `lane_queue`,
    `lane_events`, `lane_bindings`, `dynconc_ticks`, `dynconc_state`,
    `lane_evaluations`, `lane_inbox`) and verify owner tick logs/healthcheck in
    real deployment, not just sandbox smoke.
