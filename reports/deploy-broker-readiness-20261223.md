# deploy broker readiness racefix — settlement (2026-12-23)

- Task/lane: `fix/deploy-broker-readiness-20261223` → marker `DEPLOY-BROKER-READINESS-DONE`
- Repo / isolated workspace: `bridge` / `/work/bridge-deployrace-20261223-214336-22248` (session tmp `/tmp/bridge-deployrace-20261223-214336-22248`)
- Base: `3bd59039` (Merge pull request #66 from stickland1101/beta)
- Commits on branch: `19123792` (`fix(deploy): wait for broker admin socket readiness`), `00d7f918` (`docs(deploy): register ready-timeout escape hatch and regenerate spec`), plus this report commit
- Settlement: **已结算待合 (settled pending merge)** — only this fix branch was pushed; no direct push to `main`/`beta`, no branch deletion, not deployed
- Marker: `DEPLOY-BROKER-READINESS-DONE`; final branch head is verified after push with `git ls-remote origin refs/heads/fix/deploy-broker-readiness-20261223` (this report cannot embed its own post-commit SHA)

## 0. Gate0

| Check | Evidence | Result |
| --- | --- | --- |
| Host / repo | `hostname=11b55cf0efbd`; `/work/bridge` is a git worktree (`rev-parse --is-inside-work-tree` = `true`); isolated clone used for all writes | PASS |
| Remote | `/work/bridge` origin = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `insteadOf` maps `https://github.com/`, `git@github.com:`, `https://cnb.cool/`, `git@cnb.cool:` to the broker prefix | PASS |
| Disk | `df -h /work /tmp` → `overlay 108G ... 101G avail` (≥20G) | PASS |
| Isolation | unique `/work/bridge-deployrace-20261223-214336-22248` clone with session-only `/tmp/bridge-deployrace-20261223-214336-22248`; shared `/work/bridge` untouched | PASS |
| Remote fix head before this report | `git ls-remote origin refs/heads/fix/deploy-broker-readiness-20261223` = `00d7f9186290fe125f7ffa69db33f8a98068f22d` | PASS |

No anonymous direct access to GitHub was used; no credential value was printed, logged, or written to any repository file or report.

## 1. Problem and fail-first reproduction

`cred-lease` could start before `cred-broker` had bound and chmodded `cred-broker/admin.sock` (compose previously only checked the broker data-plane health). The client then immediately failed on the missing socket, causing the lease container startup race/restart loop, and the deployment/workaround path relied on a fixed wait after broker start instead of readiness.

Fail-first fixture: the new test `TestRunBootstrapWaitsForDelayedAdminSocket` (`cmd/cred-lease/main_test.go:184-241`) was replayed in a detached worktree at the pre-fix commit `3bd59039` (copying only the fixed-tree test file over that base so it compiles against the old implementation):

```text
$ git -C /work/bridge worktree add --detach <TMP>/failfirst 3bd59039
$ cp cmd/cred-lease/main_test.go <TMP>/failfirst/cmd/cred-lease/main_test.go
$ cd <TMP>/failfirst && TMPDIR=<TMP> go test ./cmd/cred-lease \
    -run '^TestRunBootstrapWaitsForDelayedAdminSocket$' -count=1 -v
FAILFIRST_RC=1
=== RUN   TestRunBootstrapWaitsForDelayedAdminSocket
    main_test.go:236: bootstrap exit = 1, want 0 after the socket became ready; stderr=cred-lease: cred-lease: admin socket: lstat /tmp/b-sock-613aa41663592f60/admin.sock: no such file or directory
--- FAIL: TestRunBootstrapWaitsForDelayedAdminSocket (0.18s)
FAIL
FAIL	github.com/stickland1101/bridge/cmd/cred-lease	0.231s
```

The test fails on the old behavior because the client gives up immediately while the admin socket is still absent; after the fix the same test passes.

## 2. Minimal fix, wiring, escape hatch and rollback

- **Client bounded wait / fail-fast** (`internal/credbroker/leasebootstrap_client.go`): `WaitLeaseClient` (`:89-129`) polls the admin socket only for the missing-socket startup window and the broker `bind → chmod 0600` window (`errLeaseSocketNotReady`, `:36-39,76`). Symlinks, regular files, invalid paths, and non-0600 sockets still fail fast; there is no unbounded wait and no weakening of permission/path checks.
- **Timeout knob** (`internal/credtools/lease.go`): `BRIDGE_CRED_LEASE_READY_TIMEOUT` (`:60`, parser `:67-87`, used at `:296-306`), default `30s`, Go duration or plain seconds. `0`/`off` is the escape hatch restoring the old immediate-failure behavior; negative/invalid values are configuration errors.
- **Compose readiness** (`deploy/docker/compose.control.yml`): broker healthcheck now requires both `/healthz` and the admin socket (`curl -fsS http://127.0.0.1:18996/healthz && test -S /home/bridge/.local/state/bridge/cred-broker/admin.sock`, `:460-464`); `cred-lease` depends on broker `condition: service_healthy` (`:489-491`) and receives `BRIDGE_CRED_LEASE_READY_TIMEOUT` default `30s` (`:505`). This replaces the fixed post-broker wait with real readiness.
- **Escape hatch / rollback**: set `BRIDGE_CRED_LEASE_READY_TIMEOUT=0` or `off` in `deploy/docker/control.env` and recreate `cred-lease` → missing socket fails immediately as before. Full rollback is reverting commits `19123792` + `00d7f918` and recreating broker/cred-lease; no branch deletion.
- **Tests added**: `internal/credbroker/leasebootstrap_test.go` (`TestLeaseClientSocketChecks`, `TestWaitLeaseClientWaitsForStartupOrder`, `TestWaitLeaseClientWaitsForChmod`, `TestWaitLeaseClientFailsFastOnNonSocket`, `TestWaitLeaseClientDeadline`, `TestWaitLeaseClientContextCancel`), `internal/credtools/lease_ready_test.go` (`TestLeaseReadyTimeout`, `TestLeaseReadyTimeoutErrorNamesEnv`), `cmd/cred-lease/main_test.go` (`TestRunBootstrapWaitsForDelayedAdminSocket`), and compose contract mutations in `deploy/test_dockerfile_control_cred_image.py` (`condition: service_healthy`, `BRIDGE_CRED_LEASE_READY_TIMEOUT:` required; secrets/legacy flags forbidden).

## 3. 登记面清单 (registry / env / deploy spec / docs)

| Surface | Location | Change / evidence |
| --- | --- | --- |
| Env registry row | `docs/lifecycle-registry.md:51` | `BRIDGE_CRED_LEASE_READY_TIMEOUT` unset (30s), Evidence `internal/credtools/lease.go:60, :67-87, deploy/docker/compose.control.yml:505, deploy/docker/control.env.example:17-19`, bounded wait/escape hatch description |
| Kill-switch registry row | `docs/lifecycle-registry.md:207` | `cred-lease-ready-timeout-off` (Owner `cred-lease`, Found `2026-12-23`, Expires `2026-12-28（每月演练；下次 2027-01-21）`, rollback/signal documented) |
| Env example | `deploy/docker/control.env.example:17-19` | commented `# BRIDGE_CRED_LEASE_READY_TIMEOUT=30s` plus explanation; secrets remain 0600 files under `~/.local/state/bridge`, never env values |
| Control image docs | `docs/cred-broker-control-image-20261214.md:413` | `cred-lease` env table row for bounded wait, `0`/`off` escape hatch, invalid-value rejection |
| Compose contract | `deploy/docker/compose.control.yml:460-464,489-491,505` | broker healthcheck checks admin socket; cred-lease `service_healthy` dependency; timeout env interpolation |
| Generated container spec | `deploy/docker/containers.spec.json` | regenerated via `python3 deploy/generate_container_spec.py` (not hand-edited); `--check` rc=0, `container spec up to date: 13 services`; cred-broker/cred-lease container hashes updated |
| Registry validator | `python3 scripts/validate-lifecycle-registry.py` | `GREEN registry=docs/lifecycle-registry.md rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=14 workaround=8`, `REGISTRY_RC=0`; `--self-test` rc=0 with expected RED negative fixtures and GREEN positive fixture |
| Container spec check | `python3 deploy/generate_container_spec.py --check` | `SPEC_CHECK_RC=0`; `git diff --check` → `DIFF_CHECK_RC=0` |
| Deploy contract tests | `python3 deploy/test_dockerfile_control_cred_image.py`, `python3 -m unittest deploy.test_deploy_agent.SpecAndHelpersTest`, `python3 deploy/test_owner_entrypoint_race_a.py` | 10 tests OK (`PY_CRED_IMAGE_RC=0`), 9 tests OK (`PY_SPEC_RC=0`), 8 tests OK (`PY_OWNER_RACE_RC=0`) |

## 4. 冒烟节 (real processes / real critical path, secrets redacted)

Module: `cred-broker` + `cred-lease` real binaries built from the branch, real start of broker admin unix socket and `cred-lease bootstrap/watch` issuance; real CLI execution covers delayed socket, escape hatch, fail-fast and bounded timeout. All logs were in the session tmp dir; secret-bearing env/files were never printed and output is redacted.

Exact command shape (script `/tmp/bridge-deployrace-20261223-205830-117367/smoke.sh`, 4897 B; that tmp dir was later removed by a session gateway restore, results below are the recorded run on the same commit code):

```text
$ cd /work/bridge-deployrace-20261223-205830-117367
$ go build ./...                                   # BUILD_RC=0
$ go vet ./internal/credbroker ./internal/credtools ./cmd/cred-lease
                                                   # VET_RC=0
$ go test ./internal/credbroker ./internal/credtools ./cmd/cred-lease -count=1
# credbroker 187.971s, credtools 5.457s, cmd/cred-lease 1.446s; FULL_MODULES_RC=0
$ bash /tmp/bridge-deployrace-20261223-205830-117367/smoke.sh
SMOKE_RC=0
```

Recorded scenario results (desensitized):

```text
A delayed broker + cred-lease watch:
  lease_alive_before_broker=YES
  socket mode=600
  bootstrap OK elapsed_ms=989
  env/token mode=0600
  SIGTERM x2 rc=0
B READY_TIMEOUT=off + missing socket:
  rc=1 elapsed_ms=11
  admin socket: lstat <tmp>/missing.sock: no such file or directory
C regular file at socket path:
  rc=1 elapsed_ms=12
  <tmp>/regular.sock is not a unix socket
D bounded timeout 500ms:
  rc=1 elapsed_ms=531
  admin socket not ready after 500ms: ...
```

Fresh follow-up A scenario on the current final tree (corrected smoke invocation, binaries from `cmd/cred-broker`/`cmd/cred-lease`) also confirmed real delayed startup:

```text
lease_alive_before_broker=YES socket_mode=600 env_mode=600 token_mode=600 \
  lane_match=YES lease_match=YES lease_stdout_token_leak=NO ready_elapsed_ms=1046
broker_healthz_rc=0 body={"ok":true}
sigterm_lease_rc=0 sigterm_broker_rc=0
```

Note on the fixed-wait wording: repository search found no literal `sleep 25`; `rg 'sleep.{0,8}25'` only matches 25ms/0.25s/`250ms` values and a comment about a 25s heartbeat at `cmd/acp-remote/cred_dispatch.go:784`. This fix removes the startup-order dependency by real readiness; it does not add or rely on a fixed sleep.

## 5. 新问题节

1. **`deploy/docker/containers.spec.json` was stale after the compose change** — discovered during settlement: `python3 deploy/generate_container_spec.py --check` failed with `container spec out of date: <abs>/deploy/docker/containers.spec.json` (rc=1). Impact: the runtime deploy agent consumes this generated spec and its per-container hashes to decide recreates (“never clones old containers”), so omitting it would prevent the fixed broker/cred-lease containers from rolling out. Disposition: regenerated with `python3 deploy/generate_container_spec.py`, verified `--check` rc=0 (13 services), and committed in `00d7f918` with the registry/doc edits. No outstanding manifest drift.
2. **No other new issues found in this lane.** No schema/migration change was needed; secrets remain files only, not env files. The transient loss of isolated work directories during session gateway migrations did not affect the pushed remote branch (`00d7f918` was re-fetched and verified); shared `/work/bridge` remained untouched.

## 6. Final state

- Branch pushed: `fix/deploy-broker-readiness-20261223`; final head verified by `git ls-remote` after merging this report commit (see handoff / lane notification).
- Report committed in `reports/deploy-broker-readiness-20261223.md`; marker `DEPLOY-BROKER-READINESS-DONE`.
- **已结算待合**: waiting for merge lane; not merged to `main`/`beta` and not deployed.

DEPLOY-BROKER-READINESS-DONE
