# owner-entrypoint-verify2-20261221

Lane: `fix/owner-entrypoint-verify2-20261221`
Marker: `OWNER-ENTRYPOINT-VERIFY2-DONE`
Baseline isolated clone: `main` = `53f7c50`; branch starts from lane 7540
`fix/reconciler-owner-wiring2-20261221` = `25067a6`.

## Gate0 (positive checks)

- `hostname` = `e1a1f574e39e` (not control-plane `hcss-ecs-47d5`).
- `/work` exists; `/work/bridge` is a git repo (isolated clone also under
  `/tmp/lane-entry2-1933/bridge`).
- Remote rewrite present: `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof`
  covers `https://github.com/` and `git@github.com:`; clone succeeded through
  the broker.
- `df` sufficient (108G, ~107G available). No credential value written to logs,
  reports, commits, or settlement.

## Acceptance verdict on lane 7540 (`25067a6`)

**WIRING MISSING — not accepted on its own.**

`25067a6` adds the CLI/test/report only (`cmd/bridge/main.go` +3,
`cmd/bridge/reconciler_owner.go` +281, `cmd/bridge/reconciler_owner_test.go`
+92, `reports/reconciler-owner-wiring2-20261221.md` +169; 4 files / 545
insertions diff from `53f7c50`). It changes zero deploy/entrypoint/compose/
systemd/Dockerfile files:

```
git grep -n -E 'reconciler-owner|reconciler_owner|entrypoint-reconciler' \
  25067a6 -- deploy scripts Makefile
# rc=1, zero matches
```

The existing `laneq-owner` service is profile-gated (`laneq`, not started by
plain `up -d`) and runs `laneq sink` + `laneq serve`, not
`reconciler-owner serve`. Therefore a subcommand/test existing did not satisfy
the requirement that the default entrypoint/compose/deploy path actually starts
the owner and a real shadow tick. This branch adds that wiring and proves it with
a cold-start empty-directory deploy-form real smoke.

## Wiring added in this branch

- `deploy/docker/entrypoint-reconciler-owner.sh` (0755): shadow-only default
  entrypoint; passes canonical DB/transcript/inbox/dispatch-ledger/tasks/
  codeg-db/legacy-db/plan/interval flags to `bridge reconciler-owner serve`;
  resident loop by default; `BRIDGE_RECONCILER_ONCE=1` only for smoke;
  fail-closed on non-shadow mode, empty DB/interval, or missing binary.
- `deploy/docker/healthcheck-reconciler-owner.sh` (0755): parses
  `reconciler-owner status -json`, fails closed unless `status=ok`,
  `mode=shadow`, `fresh=true`, `latest_tick` non-empty, `lanes` /
  `lane_events` / `dynconc_ticks` / `dynconc_state` >= 1, and
  `dynconc_metrics` >= 1.
- `deploy/docker/compose.control.yml`: new **profile-less resident**
  `reconciler-owner` service (`<<: *control-image`, restart unless-stopped,
  `container_name: bridge-reconciler-owner`, state volume rw, codeg volume ro,
  `mem_limit: "${BRIDGE_RECONCILER_MEM_LIMIT:-0}"` (0 = unlimited convention),
  entrypoint + healthcheck). Default env fixes `BRIDGE_RECONCILER_MODE=shadow`,
  60s interval, and canonical paths; does not set `BRIDGE_DB_WRITE=0` or any
  real-dispatch flag. Header count is now 10 resident + 3 profile services.
- `deploy/docker/Dockerfile` control stage: COPY + chmod for the new entrypoint
  and healthcheck; OCI description updated.
- `deploy/docker/run-control-compose.sh`: before `up -d`, stops/disables host
  `bridge-reconciler-owner.service` to avoid two SQLite single writers; after
  `up -d`, runs `docker compose ... exec -T reconciler-owner
  /usr/local/bin/healthcheck-reconciler-owner` and exits 1 if the fresh shadow
  tick/rows check fails, so deploy cannot claim completion without real rows.
- `deploy/systemd/bridge-reconciler-owner.service`: resident shadow unit under
  `User=collin`, `Restart=always`, `MemoryAccounting=yes`,
  `NoNewPrivileges=true`, `UMask=0077`, no self-imposed MemoryMax/High.
- `deploy/deploy_chain/common.py`: `SERVICE_CONTAINERS["reconciler-owner"] =
  "bridge-reconciler-owner"` and appended to `DEFAULT_SWITCH_ORDER`.
- Docs/inventory: `deploy/docker/README.control-compose.md`,
  `deploy/docker/control.env.example`, `docs/container-memory-limits.md`,
  `docs/lifecycle-registry.md` (added `reconciler-owner-shadow-tick` shadow row
  with 2026-12-28 expiry/exit path).
- Tests: `deploy/test_reconciler_owner_deploy.py` (compose default/resident,
  Dockerfile/run-control-compose, systemd, inventory/docs, entrypoint
  once/resident/reject, healthcheck fresh/stale/non-shadow/zero-row/missing
  metrics); `deploy/test_container_memory_limits.py` updated; reusable real
  smoke `scripts/reconciler-owner-coldstart-smoke.sh` (0755).

## Module / real runtime smoke (exact command + rc verbatim)

Module is `cmd/bridge` (`reconciler-owner serve/status`, `internal/lanelledger`,
`internal/dynconc`, `internal/bridgedb` schema v12). Docker CLI is **not
installed in this sandbox**: `command -v docker` -> `docker_lookup_rc=1`.
Therefore the smoke is labeled deploy-form: it runs the real deploy entrypoint
shape + real built `bridge` binary + real DB path, not the Docker daemon.

Command:

```
bash scripts/reconciler-owner-coldstart-smoke.sh
```

Result: **rc=0**. Verbatim output:

```
fixture_work=/tmp/.pi/agent/sessions/tmp/reconciler-owner-coldstart.W4O6Vu
db_before=ABSENT
entrypoint_default_resident_pid=44477
resident_alive_after_tick=YES
healthcheck_rc=0
entrypoint_terminated_rc=0
reconciler-owner: starting mode=shadow db=/tmp/.pi/agent/sessions/tmp/reconciler-owner-coldstart.W4O6Vu/state/bridge.db interval=60s
reconciler-owner shadow tick: db=/tmp/.pi/agent/sessions/tmp/reconciler-owner-coldstart.W4O6Vu/state/bridge.db lanes=1 lane_events=1 tick=dyn-1797854160241-f4110c20f9f5 desired=9 clamped=9 errors=0 mode=shadow
count lanes=1
count lane_events=1
count dynconc_ticks=1
count dynconc_state=1
count dynconc_metrics=4
row lanes=('lane-coldstart-smoke-20261221', 'dispatching', 'external')
row lane_events=('lane-coldstart-smoke-20261221', 'reconcile', 'reconciler-owner', 'unknown: no decisive evidence')
row dynconc_ticks=('dyn-1797854160241-f4110c20f9f5', 'shadow', 9, 9)
row dynconc_state(id,target,breaker_level)=(1, 9, 9)
rows dynconc_metrics=[('control', 1, 'proc'), ('demand', 1, 'ledger'), ('inflight', 1, 'lanes'), ('supply', 0, 'unknown')]
```

This is a real start of the default resident loop (no `-once`), a real shadow
tick, real healthcheck while alive, clean SIGTERM exit 0, and real rows in all
five acceptance tables (`lanes`, `lane_events`, `dynconc_ticks`,
`dynconc_state`, `dynconc_metrics`) from an empty directory with `bridge.db`
absent before start.

Additional checks (all rc=0):

```
go test ./cmd/bridge -run 'ReconcilerOwner|RelayRebuildDeploy|DashDeploy' -count=1 -timeout=120s
ok   github.com/stickland1101/bridge/cmd/bridge 9.480s

go test ./cmd/a2a-server ./cmd/bridge -count=1 -timeout=180s
ok   github.com/stickland1101/bridge/cmd/a2a-server 0.360s
ok   github.com/stickland1101/bridge/cmd/bridge 74.805s

python3 deploy/test_reconciler_owner_deploy.py  # 11 tests, OK
python3 deploy/test_container_memory_limits.py  # 9 tests, OK
python3 deploy/test_dockerfile_control_cred_image.py  # 10 tests, OK
python3 deploy/test_deploy_chain.py  # 13 tests, OK
python3 deploy/test_laneq_deploy_owner.py  # 11 tests, OK
python3 deploy/test_laneq_shadow_wiring.py  # 4 tests, OK
python3 deploy/test_dockerfile_control_git.py  # 8 tests, OK
python3 deploy/test_dockerfile_install.py  # 2 tests, OK
python3 deploy/check_mcp_relay_override.py  # MCP-RELAY-OVERRIDE-CHECK-OK
python3 scripts/validate-lifecycle-registry.py  # GREEN rows=84 shadow=10
```

## New-issue section (immediate notify sent)

1. Lane 7540 `25067a6` had CLI/test/report only; zero deploy/entrypoint/compose/
   systemd wiring (fixed in this branch).
2. The prior report's per-service memory example (`256m`) is stale against the
   laneq-owner convention/test (`mem_limit == "${BRIDGE_*_MEM_LIMIT:-0}"`,
   0 = unlimited). New service uses the `:-0` convention and docs/test pin it.
3. Docker CLI is absent in this sandbox (`command -v docker` rc=1), so a real
   `docker compose up -d --build` cannot be executed here. Docker-daemon-level
   compose startup remains **UNKNOWN** until run on a host with Docker; the
   deploy-form entrypoint/binary/DB cold-start smoke above is real and rc=0.
   This is reported honestly, not counted as a compose PASS.
4. Production `/home/collin/.local/state/bridge/bridge.db` is absent in this
   sandbox; production five-table row state and canary remain **UNKNOWN**.
   No deploy and no merge to beta/main were performed.

## Full-process section

- **Resources touched**:
  - Repo files listed under "Wiring added in this branch" plus this report.
  - Isolated clone `/tmp/lane-entry2-1933/bridge` only; `/work/bridge` not
    modified. Temp smoke dirs under `/tmp/.pi/agent/sessions/tmp/` are
    disposable test state.
  - Remote: only branch `fix/owner-entrypoint-verify2-20261221` pushed; no merge,
    no deploy, no production DB/state/codeg/cron/systemd changes, no credential
    values copied.
- **What if absent**:
  - If `entrypoint-reconciler-owner.sh` or binary is absent: entrypoint exits 2
    fail-closed; compose container restarts and healthcheck fails.
  - If state volume/dir or `bridge.db` is absent: entrypoint creates DB parent;
    owner cold-start creates schema v12 and writes rows (proven above).
  - If codeg/transcript/missing tasks/legacy sources are absent: owner still
    ticks from dispatch ledger (and empty sources are tolerated), as in the
    smoke which used missing tasks/codeg/legacy paths.
  - If healthcheck/status is stale, non-shadow, or any of the five tables has
    0 rows: healthcheck exits non-zero and `run-control-compose.sh` exits 1
    instead of claiming deploy complete.
  - If host systemd unit and compose service both run: `run-control-compose.sh`
    stops/disables the host unit first; SQLite writer lock is the last guard.
- **PLAN / follow-up debts**:
  - Run host-level `docker compose ... up -d --build` + container healthcheck +
    five-table row query on a Docker-capable host once deploy is approved; until
    then Docker-daemon compose startup is UNKNOWN.
  - Revisit `reconciler-owner-shadow-tick` lifecycle row at 2026-12-28 (keep as
    observation loop or stop/remove service + unit); enforce remains governed
    by the existing `dynconc-controller-shadow` row.
  - After production deploy, capture real production five-table counts and
    canary decision; current production state remains UNKNOWN and no deploy was
    done here.
