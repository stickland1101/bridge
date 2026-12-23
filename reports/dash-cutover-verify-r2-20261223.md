# Dash cutover verification R2 — timer/compose + applied=true (2026-12-23)

Lane: `fix/dash-cutover-verify-r2-20261223`
Marker: `DASH-CUTOVER-VERIFY-R2-DONE`
Repo: `bridge` (isolated clone `/work/bridge-dashverify-r2-01a29fcd`, unique suffix `01a29fcd`, session temp `/tmp/bridge-dashverify-r2-01a29fcd`). Gate0 checked: host `6f82c4b397a9`, `/work/bridge` git worktree on `main@493e724`, broker-rewritten remote verified through `git config --get-regexp insteadOf`, `/work` + clone paths exist, 105G free (`df>=20G`). Production host configs and `/work/bridge` were not touched. Branch descends `a9965c0` (timer-solidify lineage) and adds the R2 verification/fail-closed fixes below.

## Verdict (explicit)

- **PASS — timer/compose repo form + isolated timer unit install/integrity.** Deployment entrypoints no longer enable in-process `-collect-interval`/`-collect-timeout`; `deploy-ensure` prefers the user systemd timer and forwards the cron disable escape through sudo; isolated `install.sh --ensure --systemd-dir ... --no-activate` writes one valid timer+service pair; container spec regenerates cleanly and deploy-entrypoint guard tests pass.
- **PASS — `applied=true` fail-first wiring + real disposable CLI smoke.** On `main@493e724` the verifier fails with `applied=False` and marker ABSENT; on this branch the real `bridge dash` fixture reports `applied=True` in `/api/state` and persists a `0600` marker, while malformed markers fail closed and real rollback clears the applied flag.
- **PASS — cutover status date gate fail-closed.** R2 found the shell status CLI accepted malformed `DASH_DB_READ_NOW_DATE` values as `state=enabled`; fixed by strict `YYYY-MM-DD` + canonical calendar validation matching Go `DashDBReadNow` fail-closed behavior.
- **UNKNOWN — production scheduler activation/freshness and production applied/diff state.** The lease has no host systemd bus/access to production state and we deliberately did not check or alter production. These are not promoted to PASS.
- **Not in this slice:** shadow-diff production convergence (in-flight applied/diff lane); merge is pending after branch push.

## Fail-first evidence

### 1. `applied=true` wiring fails on baseline `main@493e724`

Built `main@493e724` as `/tmp/bridge-dashverify-r2-01a29fcd/bridge-main`, then ran the R2 verifier (fixed status checks + real disposable fixture) against it:

```sh
BRIDGE_BIN=/tmp/bridge-dashverify-r2-01a29fcd/bridge-main \
  bash scripts/verify-dash-cutover-applied.sh
```

Raw desensitized result (rc=1):

```text
shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3
state=enabled date=2026-12-28 enable=1 disabled=0
marker_integrity=ABSENT (no writer/reader implemented)
GAP applied=False want true after explicit cutover enable; marker_exists=False
APPLIED_VERIFY_RC=1
```

### 2. Timer verification path fails on baseline `main@493e724` (missing `--systemd-dir`)

Installed the repo unit pair into the disposable system dir, then invoked baseline scripts:

```sh
(cd /tmp/bridge-dashverify-r2-01a29fcd/main-red && \
  bash scripts/acceptance-dash-collect-postdeploy-20261221.sh \
    --systemd-dir /tmp/bridge-dashverify-r2-01a29fcd/failfirst-systemd --db /tmp/bridge-dashverify-r2-01a29fcd/no-such.db)
(cd /tmp/bridge-dashverify-r2-01a29fcd/main-red && \
  python3 scripts/verify-collect-cron-freshness.py \
    --systemd-dir /tmp/bridge-dashverify-r2-01a29fcd/failfirst-systemd --db /tmp/bridge-dashverify-r2-01a29fcd/no-such.db)
```

Raw results:

```text
main_postdeploy_systemd_rc=64
unknown argument: --systemd-dir
main_freshness_systemd_rc=2
verify-collect-cron-freshness.py: error: unrecognized arguments: --systemd-dir
```

### 3. Status CLI malformed-date fail-open found on baseline, fixed in R2

Baseline `main@493e724` script:

```sh
DASH_DB_READ_NOW_DATE=not-a-date BRIDGE_DASH_DB_READ_ENABLE=1 \
  BRIDGE_DASH_DB_READ_DISABLED=0 \
  bash /tmp/bridge-dashverify-r2-01a29fcd/main-red/scripts/dash-db-read-cutover-status.sh
```

Raw result (rc=0, fail-open):

```text
state=enabled date=not-a-date enable=1 disabled=0
```

Branch script after R2 fix (strict format + calendar round-trip; invalid -> `date=invalid` and shadow window):

```text
bad_date=not-a-date rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=9999-99-99 rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=2026-02-30 rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=2026-12-28x rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
pre_review_rc=1 state=shadow_window_until_2026-12-28 date=2026-12-27 enable=1 disabled=0
rollback_rc=1 state=rollback_disabled date=2026-12-28 enable=1 disabled=1
```

## Real disposable smoke

All smoke used disposable temp fixture (`HOME`, state dir, SQLite DB, systemd dir under `/tmp/bridge-dashverify-r2-01a29fcd`), real `bridge` binary built from branch, and real HTTP `/api/state`/CLI calls. No production DB/config was touched.

### Module: dash applied cutover (`bridge dash` + status CLI + marker)

Exact command:

```sh
BRIDGE_BIN=/tmp/bridge-dashverify-r2-01a29fcd/bridge-r2 \
  bash scripts/verify-dash-cutover-applied.sh
```

Raw desensitized result (rc=0):

```text
fixture_collect_rc=0 db=/tmp/bridge-dashverify-r2-01a29fcd/dash-applied-verify-ZjihYo/fixture/bridge.db
dash_started pid=77419 port=54673
shadow_integrity=OK applied=True read_only=True status=match pools=3
shadow_integrity_rc=0
bad_date=not-a-date rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=9999-99-99 rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=2026-02-30 rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=2026-12-28x rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
pre_review_rc=1 state=shadow_window_until_2026-12-28 date=2026-12-27 enable=1 disabled=0
rollback_rc=1 state=rollback_disabled date=2026-12-28 enable=1 disabled=1
state=enabled date=2026-12-28 enable=1 disabled=0
status_rc=0
marker_integrity=OK applied=True reason=enabled
marker_integrity_rc=0
PASS applied=true and marker present
dash_started pid=77523 port=34397
PASS rollback applied=false reason=rollback_disabled
APPLIED_VERIFY_RC=0
```

### Module: collect-dash timer/compose solidification + verifier CLI

Exact command:

```sh
BRIDGE_BIN=/tmp/bridge-dashverify-r2-01a29fcd/bridge-r2 \
  bash scripts/verify-collect-dash-timer-solidify.sh
```

Raw desensitized result (rc=0):

```text
Ran 21 tests in 3.285s
OK
installer_test_rc=0
systemd_install_rc=0
bridge-collect-dash.service
bridge-collect-dash.timer
unit_integrity=OK timer_keys=6 service_ExecStart_single=1
unit_integrity_rc=0
installed: .../collect-timer-verify-saULaw/systemd/bridge-collect-dash.{service,timer}（与仓库源一致）
Failed to connect to bus: No medium found
timer 未 active：bridge-collect-dash.timer（先 --ensure 激活）
install_check_rc=1
PASS    systemd.bridge-collect-dash.service bridge-collect-dash.service matches repo source
PASS    systemd.bridge-collect-dash.timer bridge-collect-dash.timer matches repo source
UNKNOWN db.present                     .../no-such.db absent (not deployed/accessible here)
UNKNOWN dash.api                       --dash-url not given
SUMMARY pass=2 fail=0 unknown=2
postdeploy_timer_rc=2
RESULT: FAIL (freshness verifier with no-such.db: expected no_data in lease)
freshness_timer_rc=1
production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)
TIMER_VERIFY_RC=0
```

### Module: compose/container spec consistency

```sh
python3 deploy/generate_container_spec.py --check
```

Raw result (rc=0):

```text
container spec up to date: 13 services
```

## Tests / checks (rc=0 unless noted)

- `BRIDGE_BIN=/tmp/bridge-dashverify-r2-01a29fcd/bridge-r2 bash scripts/verify-dash-cutover-applied.sh` -> rc=0 (above)
- `BRIDGE_BIN=/tmp/bridge-dashverify-r2-01a29fcd/bridge-r2 bash scripts/verify-collect-dash-timer-solidify.sh` -> rc=0 (above)
- `python3 deploy/test_collect_dash_cron_install.py` -> `Ran 21 tests ... OK` rc=0
- `python3 deploy/test_deploy_agent.py` -> `Ran 22 tests ... OK` rc=0
- `python3 deploy/generate_container_spec.py --check` -> rc=0
- `python3 scripts/validate-lifecycle-registry.py` -> `GREEN registry=docs/lifecycle-registry.md rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=23 shadow=15 workaround=8` rc=0
- `GOMAXPROCS=4 go test -count=1 -timeout 90s ./internal/dash -run 'DBRead|DashDBRead|CollectorSnapshotExposesApplied'` -> ok rc=0 (includes new marker computed_at/mode cases and applied marker/ledger snapshot test)
- `GOMAXPROCS=4 go test -count=1 -timeout 90s ./cmd/bridge -run 'DashDeploy|DashTasks|ControlCompose'` -> ok rc=0
- `GOMAXPROCS=4 go test -count=1 -timeout 60s ./internal/fslock` -> ok rc=0
- `GOMAXPROCS=4 go vet ./internal/dash ./cmd/bridge` -> rc=0
- `bash -n scripts/dash-db-read-cutover-status.sh scripts/verify-dash-cutover-applied.sh` -> rc=0
- `gofmt -l internal/dash/db_read_cutover.go internal/dash/db_read_cutover_test.go` -> empty; `git diff --check` -> rc=0

Note: a broad `go test ./cmd/bridge` attempt hit the 90s timeout in unrelated `TestRunReverseOnlineThenOffboardCleansUp`; no pass is claimed for that full package run. Relevant dash/deploy tests above are green.

## Registration sidecar checklist

- **registry:** updated in inherited timer-solidify commit — `docs/lifecycle-registry.md` registers `BRIDGE_DASH_DB_READ_MARKER`, `BRIDGE_DASH_DB_READ_SHADOW_LEDGER`, `DASH_DB_READ_NOW_DATE`, `BRIDGE_DASH_COLLECT_INTERVAL`, `BRIDGE_DASH_COLLECT_TIMEOUT`, and updates `dash-db-read-shadow`, `collect-dash-per-minute-cron`, and `collect-dash-cron-disabled` rows. R2 adds no new registry surface; `scripts/validate-lifecycle-registry.py` GREEN rc=0.
- **env:** marker flow uses existing `BRIDGE_DASH_DB_READ_MARKER` / `-dash-db-read-marker` (default `~/.local/state/bridge/dash-db-read-applied.json`), optional `BRIDGE_DASH_DB_READ_SHADOW_LEDGER` / `-dash-db-read-shadow-ledger`, and existing `DASH_DB_READ_NOW_DATE` (R2 tightens malformed-value behavior only; no new env name). No compose env changes needed; no secret values logged.
- **dual-write:** marker writes atomically (temp + fsync + rename + chmod 0600) under flock; ledger appends JSONL under flock with monotonic `ts`, always `applied=false/read_only=true`; marker identity state is one sidecar file, no second DB writer and no SQLite dual-write. Shadow report remains observe-only except the explicit gated `applied` flag.
- **conflict surface:** branch descends `a9965c0` and carries the timer-solidify changes without divergent copies; R2 delta touches `internal/dash/db_read_cutover.go`, `internal/dash/db_read_cutover_test.go`, `scripts/dash-db-read-cutover-status.sh`, `scripts/verify-dash-cutover-applied.sh`, plus this report. Overlap with in-flight applied/diff branches is intentionally left for merge-lane reconciliation; no production host files modified.
- **schema:** none — no SQLite schema/migration/table change. New persistence is sidecar marker JSON (version 1) and optional JSONL ledger only; R2 adds `computed_at > 0` validation, schema shape unchanged.

## New issues

1. **Fixed in this slice — cutover status CLI malformed date fail-open.** Phenomenon: `DASH_DB_READ_NOW_DATE=not-a-date` (also `9999-99-99`, `2026-02-30`, `2026-12-28x`) printed `state=enabled` rc=0 while Go `DashDBReadNow` failed closed. Evidence: old main output above. Impact: precheck could falsely report the switch armed for a malformed date override while dash stayed closed. Advice/fix: strict `YYYY-MM-DD` + canonical calendar round-trip in `scripts/dash-db-read-cutover-status.sh`, plus negative assertions in `scripts/verify-dash-cutover-applied.sh`; milestone `lane_notify` sent.
2. **Out-of-slice observation (not changed):** `scripts/verify-dash-shadow-diff-convergence.sh` returned rc=1 once in 6 runs (first invocation snapshot `status=UNKNOWN`/all pools UNKNOWN), then 5 consecutive rc=0 match runs. Likely initial-state/refresh readiness race in the diff verifier, owned by the in-flight applied/diff lane; advice: add a readiness wait for the first shadow snapshot before asserting match. Not a production PASS/FAIL claim here.
3. No other new blocking issues. Production timer/cron activation, production freshness, and production applied/diff remain explicitly **UNKNOWN** because they are outside this lease/slice and were deliberately not checked.

DASH-CUTOVER-VERIFY-R2-DONE
