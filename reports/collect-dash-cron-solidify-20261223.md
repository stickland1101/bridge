# collect-dash cron solidify (2026-12-23)

- Branch: `fix/collect-dash-cron-solidify-20261223`
- Base: `origin/main` @ `fd61be5696e6f4f74dec5a1c40e883033b999888` (merge PR #65 from beta)
- Marker: `COLLECT-DASH-CRON-SOLIDIFY-DONE`
- Isolated checkout: `/work/bridge-collectcron-eac60538` (local clone of `/work/bridge`; session tmp `/tmp/collectcron-eac60538`)

## Gate0

- `/work/bridge` is a git repo; origin `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` via capability broker `insteadOf` rewrites.
- `/work` free space: ~107G of 108G (>=20G). Hostname `b3e98b3fccd5` (not treated as sole proof; path mapping/workspace checks used).
- Shallow checkout; no forbidden git flags used (`--no-filter`/`--unshallow`/`--find-object` not run).
- Only own fix branch is pushed; no direct main/beta pushes, no branch deletions.

## Production form assessment

- Repo prefers systemd user timer (`bridge-collect-dash.timer`) with `/etc/cron.d/bridge-collect-dash` fallback, installed by `deploy/collect-dash-cron/deploy-ensure.sh`.
- Read-only workspace evidence: control-host `/home/collin/.config/systemd/user` was absent in the workspace view, consistent with cron-file fallback; production `collect-dash.cron.log` shows per-minute successful passes (`components=19 leases=20 sessions=5x events=4096 telemetry=73x`).
- Defect fixed: deployment entrypoints also passed `-collect-interval 60s -collect-timeout 50s` (and env vars), enabling a second in-process collector alongside the external per-minute scheduler. On rebuild this could double-collect or lose the manually installed cron line.
- Chosen form: **single external collector**. `deploy-ensure.sh` is the only scheduler entrypoint; dash `-collect-interval` defaults to 0 and remains a manual diagnostic opt-in only. Deployment artifacts no longer set it.
- Sandbox limits: no docker/crontab/user systemd bus, so live host scheduler state is UNKNOWN from the executor. Rebuild behavior is proven with the real installer/command against stand-in paths in acceptance section 7.

## Failing fixtures written first (red)

Before the fix, new fixtures failed:

- `python3 deploy/test_collect_dash_cron_install.py`
  - `test_deploy_ensure_cron_rebuild_and_escape_through_sudo` failed (`AssertionError: True is not false` at line 581: cron target remained after escape through wrapper+sudo env_reset).
  - `test_deploy_ensure_cron_check_does_not_require_sudo` failed (`99 != 0 : sudo must not be called for --check` at line 612).
  - rc=1.
- `go test ./cmd/bridge -run TestDashDeployUsesSingleExternalCollectScheduler -count=1`
  - failed reporting deployment entrypoints still contained `-collect-interval`/`-collect-timeout`/`BRIDGE_DASH_COLLECT_*`; rc=1.

## Changes

- `deploy/docker/compose.control.yml`, `deploy/docker/run-control-docker.sh`, `deploy/systemd/bridge-dash.service`, `deploy/dash-keepalive.sh`: removed `-collect-interval`/`-collect-timeout` wiring from dash deploy entrypoints (single external collector).
- `deploy/docker/containers.spec.json`: regenerated via `python3 deploy/generate_container_spec.py`; `--check` up to date (13 services).
- `deploy/collect-dash-cron/deploy-ensure.sh`:
  - forwards `BRIDGE_COLLECT_DASH_CRON_DISABLED` explicitly through sudo (`sudo env ...`) so sudo `env_reset` cannot drop the escape switch;
  - `--check` runs unprivileged and never invokes sudo (read-only inspection of the invoking user's crontab/systemd state).
- `cmd/bridge/dash.go`: flag help/comment now documents in-process collect as manual opt-in only (default 0) and forbids deployment wiring alongside the external scheduler.
- `cmd/bridge/dash_deploy_test.go`: replaced old in-process wiring assertion with `TestDashDeployUsesSingleExternalCollectScheduler` (forbids collect flags/env in compose, run-control scripts, dash systemd unit, keepalive, container spec; requires deploy-ensure wiring in control scripts).
- `deploy/test_collect_dash_cron_install.py`: added rebuild+escape-through-sudo and check-without-sudo tests.
- `scripts/acceptance-collect-cron-solidify-20261220.sh`: added section 7 rebuilt-host fixture (no scheduler -> deploy-ensure creates exactly one cron fallback; installed command executes and collects 6 unique leases; repeat idempotent; escape through fake sudo env_reset removes scheduler; unset restores; deploy entrypoints guarded against in-process collector).
- `docs/collect-dash-cron.md`: documented single-collector rule, sudo escape forwarding, read-only `--check`, and manual-only env vars.
- `docs/lifecycle-registry.md`: registered `BRIDGE_DASH_COLLECT_INTERVAL` / `BRIDGE_DASH_COLLECT_TIMEOUT` (manual-only); updated `BRIDGE_COLLECT_DASH_CRON_DISABLED`, `collect-dash-per-minute-cron`, and `collect-dash-cron-disabled` rows with new refs/evidence.

## Verification / smoke

Smoke module: collect-dash external scheduler rebuild + real collect + dash read-side DB per-pool reconciliation.

Exact command:

```sh
bash scripts/acceptance-collect-cron-solidify-20261220.sh
```

Result: `acceptance_rc=0`, `ALL PASS` (sanitized key lines):

- `cron_files=1 sha_after_2=8f5e1d3f... sha_after_3=8f5e1d3f...` (idempotent installer; dry-run write-free)
- `PASS: installer is idempotent, dry-run is write-free, and --disable/--uninstall removes only the managed target`
- `PASS: collect-dash leases=5 including CN and AI ModelScope`
- `PASS: lease_reconcile ok; colab=2/2 kaggle=1/1 modelscope=2/2`
- `PASS: mismatch detected per pool (colab legacy=3 db=2), kaggle stays ok`
- `pass1_leases=5 pass2_leases=6`; `db_counts={'backends': 0, 'leases': 6, 'sessions': 0, 'events': 0}`; `distinct_lease_ids=6`; `observations={'components': 0, 'leases': 6, 'sessions': 0, 'events': 0}`
- `PASS: cron installed from repo; four domains observed and fresh; read-only sha256 unchanged` (stale/missing/drift all fail closed with rc=1)
- `PASS: --check matched repo cron, read dash DB via docker exec, and failed closed on drift`
- `rebuild_cron_files=1 schedule_lines=1`
- `rebuild_db leases=6 distinct=6 leases_observation=6`
- `PASS: rebuilt-host installed schedule command collected new rows`
- `PASS: rebuilt host gets exactly one external scheduler; escape works through sudo; single collector guarded`

Additional checks (all rc=0):

- `go build ./...`
- `go vet ./...`
- `go test ./internal/dashcollect ./internal/dash ./cmd/bridge -count=1` (ok)
- `python3 deploy/test_collect_dash_cron_install.py` (21 tests OK)
- `python3 deploy/test_deploy_agent.py` (22 tests OK)
- `python3 deploy/test_reconciler_owner_deploy.py` (17 tests OK)
- `python3 deploy/test_mcp_relay_override_persist.py` (43 tests OK)
- `python3 deploy/test_disk_retention_apply_gate.py` (5 tests OK)
- `python3 deploy/test_container_memory_limits.py` (9 tests OK)
- `python3 deploy/test_disk_retention_cron_install.py` (12 tests OK)
- `python3 deploy/generate_container_spec.py --check` (up to date)
- `python3 scripts/validate-lifecycle-registry.py` (`GREEN ... rows=107`)

## New issues

None new requiring `lane_notify`. Observation only: older mid-file prod log window contained `bridge db collect-dash: collect-dash/publish: bridgedb: invalid input: JSON payload exceeds 16384 bytes`, already covered by prior `reports/dash-collect-enable-r3-20261222.md`; live host scheduler state could not be inspected from the sandbox (no docker/crontab/user systemd bus).
