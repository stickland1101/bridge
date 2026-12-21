# Pipeline batch-0 wiring closure (deploy-agent unit + PIPELINE_ENABLED + real Docker smoke)

- Lane: `fix/pipeline-batch0-wiring-20261222`
- Marker: `PIPELINE-BATCH0-WIRING-DONE`
- Repo: `bridge`
- Baseline (frozen beta): `176a35c2306f5471f85a649a5bd854db14a2e241`
- Precursor-C report reference: `b55f923b` (7693 deploy-agent + 7688 delete-merged already in beta)
- Code checkpoint commit: `ad53e3ac` (pushed before report/marker commit)
- Host used for gates/smoke: `eed517d485b1` (not control-plane `hcss-ecs-47d5`)

## Gate0

| Check | Result | Evidence |
|---|---|---|
| Hostname is not control plane `hcss-ecs-47d5` | PASS | `hostname` -> `eed517d485b1` |
| `/work` exists and target is a git repo | PASS | `/work` present; `/work/bridge` `rev-parse --is-inside-work-tree` -> `true` |
| Remote routed through broker via insteadOf | PASS | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; global `url.https://code.stickland.top/...insteadof` for `https://github.com/`, `git@github.com:`; no anonymous direct github.com |
| `df` sufficient | PASS | `df -h /work`: `overlay 108G 2.6G 106G 3% /` |

No credentials were read, copied, logged, or committed. The isolated lane clone `/work/bridge-pipeline-batch0-wiring-20261222` was created from the broker remote (full history, no `--unshallow` / `--no-filter` / `--find-object` / bulk blob comparison).

## Gaps closed (relative to beta `176a35c2`)

1. **`deploy/systemd/bridge-deploy-agent.service` missing (dangling docstring reference)**
   - Added real user systemd unit with production-form `ExecStart=/usr/bin/python3 %h/bridge/deploy/deploy_agent.py serve`, `Restart=always`, `MemoryAccounting=yes`, `NoNewPrivileges=yes`, `UMask=0077`, `WantedBy=default.target`.
   - Added optional override file `EnvironmentFile=-%h/.config/bridge/deploy-agent.env` and documented placeholder example `deploy/systemd/deploy-agent.env.example` (0600 placeholder; no real tokens).
   - Updated `deploy/deploy_agent.py` module docstring to point at the real unit file and state production default-off.

2. **`PIPELINE_ENABLED` production config not wired (logic + test references only)**
   - Unit hard-defaults `Environment=PIPELINE_ENABLED=0` and `Environment=BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`, so automatic pipeline claim/deploy is OFF by default; manual trigger remains available; override env file can flip it after review.
   - `deploy/systemd/deploy-agent.env.example` mirrors the off defaults and documents `BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH=0`.
   - Consumer-load verification: `deploy/test_deploy_agent_wiring.py` parses the real unit's `ExecStart` and `Environment=` values, maps `%h`, runs the actual `deploy_agent.py serve --once` CLI against a temp SQLite DB with a pending `DEPLOY_READY` request, and asserts:
     - output `pipeline_enabled=false`, `auto_claim=false`, `claimed=null`, pending request preserved;
     - DB `deploy_agent/meta` row records `pipeline_enabled=false`, `auto_claim=false`;
     - pending request remains `DEPLOY_READY` (no auto claim).

3. **Real-Docker smoke missing (unit tests use in-memory FakeDocker only)**
   - Added `deploy/docker/smoke-test-deploy-agent.sh` which directly invokes real Docker (`docker image inspect/run/inspect_container/stop/rm`) via `deploy_agent.Docker` and the real `deploy_agent.py serve --once` CLI against a real temporary container + temp SQLite fixture; it does not use `FakeDocker` or mocks.
   - It verifies real container creation/labels, `stable_reconcile` checks one real container with `drift=false`, kill-switch blocks auto claim even with `AUTO_CLAIM=1`, then stops/removes the container and confirms absence.
   - Fail-closed honesty: missing docker binary / unavailable daemon / unobtainable image prints `DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN ...` to stderr and exits `2`; never fabricates `PASS`.

## Files changed/added

- `deploy/systemd/bridge-deploy-agent.service` (new)
- `deploy/systemd/deploy-agent.env.example` (new)
- `deploy/docker/smoke-test-deploy-agent.sh` (new, executable)
- `deploy/test_deploy_agent_wiring.py` (new, executable)
- `deploy/deploy_agent.py` (docstring wiring/default-off wording only)
- `Makefile` (added `.PHONY` + `test-deploy-agent`, `test-deploy-agent-wiring`, `docker-smoke-deploy-agent`)
- `reports/pipeline-batch0-wiring-20261222.md` (this report)

## Verification and module smoke (exact commands + rc)

All Python/deploy checks run inside `/work/bridge-pipeline-batch0-wiring-20261222`.

### Syntax / unit static gate

```text
$ bash -n deploy/docker/smoke-test-deploy-agent.sh
rc=0

$ python3 -m py_compile deploy/deploy_agent.py deploy/test_deploy_agent_wiring.py
rc=0

$ systemd-analyze verify deploy/systemd/bridge-deploy-agent.service
rc=0
```

Also verified smoke script embedded Python parses (`SMOKE_INNER_PY_COMPILE=PASS`).

### Related tests / real consumer cold-start wiring

```text
$ python3 deploy/test_deploy_agent_wiring.py -v
test_real_consumer_loads_unit_pipeline_enabled_default_off ... ok
test_service_execstart_is_real_agent_serve_and_unit_defaults_off ... ok
test_smoke_script_is_real_docker_and_reports_unknown_without_docker ... ok
Ran 3 tests ... OK
rc=0

$ python3 deploy/test_deploy_agent.py
Ran 19 tests ... OK
rc=0

$ make test-deploy-agent-wiring
Ran 3 tests ... OK
rc=0
```

Module smoke evidence: the wiring test executes the unit's real `ExecStart` script (`/usr/bin/python3 <repo>/deploy/deploy_agent.py serve --once`) with the unit's real `Environment=` values and a real SQLite DB write/read path. This is a real CLI startup + key path + interface call (not unit/build-only).

### Real Docker smoke (honest UNKNOWN on this host)

`which docker` on this host returns absent (`docker: command not found`), so the real-Docker path cannot execute here. Verbatim invocation and result:

```text
$ bash deploy/docker/smoke-test-deploy-agent.sh
DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN reason=docker-binary-absent docker_bin=docker
rc=2
```

This is **UNKNOWN, not PASS**. The script also has a deterministic UNKNOWN assertion test via `DOCKER_BIN=<missing>` in `deploy/test_deploy_agent_wiring.py` (rc=2, no `=PASS`, no `=OK`). Real-Docker PASS must be collected on a Docker-capable host/lease (see debts).

### Whole-tree build/vet

```text
$ go build ./...
rc=0

$ go vet ./...
rc=0
```

## Full-flow (resources touched / if absent / debts into PLAN)

### Resources touched

- Files only in the lane clone: unit file, env example, smoke script, wiring test, docstring wording in `deploy_agent.py`, Makefile targets, this report.
- Runtime state: tests/smoke create only temp directories and temp SQLite fixtures; no production DB, no production state dir, no credentials, no Docker daemon/container (docker absent here), no network deploy, no beta merge, no deployment.
- Remote: pushed only `fix/pipeline-batch0-wiring-20261222` to the broker-routed origin.

### What if absent / failure behavior

- **Unit file absent**: docstring reference dangles and no production launch form exists; now unit is real and `systemd-analyze verify` passes. If the unit is not installed/enabled on a host, systemd will not start the resident agent; operator can still run the real CLI manually.
- **Env override file absent**: `EnvironmentFile=-...` is optional (`-`), unit defaults still keep `PIPELINE_ENABLED=0` and `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`; manual trigger remains usable. If env file is created with `PIPELINE_ENABLED=1`/auto-claim=1, keeper review gates enabling.
- **Docker binary/daemon absent**: real-Docker smoke fails closed with `DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN` and rc=2; it must not be recorded as PASS. Production deploy paths depending on Docker surface UNKNOWN/error rather than fake success.
- **Wiring test absent**: unit/consumer mismatch could regress silently; test now runs the real CLI and fails if unit env no longer loads or auto-claim re-enables.
- **Marker/commit absent**: `done` is not claimed; branch/marker pushed with `ls-remote` self-check.

### Debts into PLAN

1. **Real-Docker smoke execution debt (UNKNOWN -> needs PASS evidence)**: schedule `bash deploy/docker/smoke-test-deploy-agent.sh` on a host/lease with downloadable/available `docker` binary + daemon and image (default `busybox:1.36` or `DEPLOY_AGENT_SMOKE_IMAGE`); capture full PASS output and rc. Do not mark this lane's real-Docker runtime validation complete until then.
2. **Deployment wiring debt (intentionally not done here)**: after beta unfreeze/deploy review, install `deploy/systemd/bridge-deploy-agent.service` and create `~/.config/bridge/deploy-agent.env` (0600 from example), keep defaults off until keeper approval, then verify `systemctl --user daemon-reload`, enable/start, and real production DB/state paths. This lane only pushes the branch; it does not merge to beta or deploy.
3. **Operational migration note**: session lease migrations twice removed the old isolated worktree in this environment; final source of truth is the pushed branch. Code was rebuilt and re-verified against the same baseline; no production resources were touched.

## New problems

- **No Docker binary/daemon on the execution host**: `which docker` absent, so the new real-Docker smoke honestly returns `DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN reason=docker-binary-absent` rc=2. This is recorded as the real-Docker execution debt above; no PASS was fabricated.
- No other code/product regressions found in the scoped checks; whole-tree `go build`/`go vet` and related Python suites pass.

PIPELINE-BATCH0-WIRING-DONE
