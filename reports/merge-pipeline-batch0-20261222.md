# MERGE-PIPELINE-BATCH0 (final)

- Task: `fix/merge-pipeline-batch0-20261222`
- Lane branch: `fix/merge-pipeline-batch0-20261222`
- Repo: `bridge` (`stickland1101/bridge.git`)
- Target: `beta` only; `main` and deploy untouched
- Status: PASS
- Marker: `MERGE-PIPELINE-BATCH0-DONE`

## Gate0

- hostname `0a0596986cbd` (not control-plane `hcss-ecs-47d5`; 12-hex hostname alone is not sandbox proof)
- `/work` exists; `/work/bridge` is a git repo
- broker `insteadOf` rewrites present for `https://github.com/`, `git@github.com:`, `cnb.cool`; `credential.helper !cred-git-helper`
- df `/work`: 107G available
- isolated full clone: `/work/lane-merge-pipeline-batch0-20261221T182435Z-9040/repo` (non-shallow; no `--unshallow`/`--filter`/`--find-object` operations)
- credentials accessed only through broker helper; no secret values copied into logs/reports/commits

## Remote verification (pre-merge)

- remote `beta` baseline: `47def9e9c0c848ca440365cfcbebc3263e521db4`
- remote `main`: `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21` (untouched)
- 7688 `fix/pipeline-batch0-delete-merged-20261222@0776e34a198a60bd0e9b02c61b5c0695236ac164`:
  - head matches; 2 unique commits; 4 files
  - report marker `PIPELINE-BATCH0-DELETE-MERGED-DONE` present
  - denies four stacked layers, source-branch report includes real broker smoke
  - merge-tree dry-run clean
- 7693 `fix/pipeline-batch0-deploy-agent-b-20261222@a3d54c43046cd3246e880f780a24b98818918ca0`:
  - head matches; unique commits atop `79c3e1b3` = 1 fix commit + WIP ancestor + main-tree merge ancestor
  - 4 files under `deploy/`; 19 test methods; merge-tree dry-run clean
  - no in-branch report/marker file embedded (recorded as debt/observation)
- 7693 precursor `fix/pipeline-batch0-deploy-agent-20261222@79c3e1b3` is an ancestor of `a3d54c43`.

## Merge result (beta, push once)

Merged in order into `origin/beta` in the isolated clone, using `--no-ff --no-edit`; no conflicts, no source skipped:

1. 7688 → `d7e90a7b3becdf5c9cb0b620986a34974d06d0ca`
   `merge(beta): pipeline batch0 delete-merged endpoint (7688)`
2. 7693 → `9ac2112455ae60b1da8d15db8310f7d35cc045ec`
   `merge(beta): pipeline batch0 deploy-agent escape hatch (7693)`

- pushed once: `git -c http.postBuffer=268435456 push origin 9ac2112455ae60b1da8d15db8310f7d35cc045ec:refs/heads/beta` (rc 0; `47def9e9..9ac21124`)
- **new beta head: `9ac2112455ae60b1da8d15db8310f7d35cc045ec`** (keeper pending-deploy freeze target)
- diff vs old beta is the 8 source files + report only; tree 2373 files; `main` and deploy untouched

## Post-merge gates

### Whole-tree build/vet

- command: `MERGE_GATE_TIMEOUT=30m bash scripts/merge-gate.sh -C .` (cwd merged clone `repo/`)
- rc 0: `MERGE_GATE_BUILD_RC=0 class=PASS`, `MERGE_GATE_VET_RC=0 class=PASS`, `MERGE_GATE_RED_PACKETS: (none)`, `MERGE_GATE=PASS`
- scope note: `scripts/merge-gate.sh` only runs `go build ./...` + `go vet ./...`; no gofmt/lint/full `go test` (debt).

### deploy_agent tests

- command: `python3 deploy/test_deploy_agent.py`
- rc 0; all 19 tests passed (cold-start PASS + receipt, layer1 PASS/FAIL/UNKNOWN, canary single rollback + barred SHA, UNKNOWN hold/no rollback, escape hatch + audit, min-agent-version/rolled-back refusal, PIPELINE_ENABLED auto-claim switch, gates disk/mem/cred/drain, lock single-writer/epoch, spec/hash/redaction/docker-run-args).
- caveat: tests use FakeDocker (not real Docker daemon).

### Real deploy_agent CLI smoke (exact commands + raw rc)

Module: `deploy/deploy_agent.py` (agent version 0.1.0). Harness: `smoke/run_smoke.py`; throwaway DB under `smoke/run/bridge.db` with required tables + `schema_migrations`; fresh empty state dir `smoke/run/state`; fake codeg ACP cache target under `smoke/run/acp-cache`. Docker operations were serviced by a minimal CLI shim `smoke/shim-docker` implementing pull/image inspect/inspect/run/create/cp/rm/tag/start/stop/rename (no real Docker daemon available in lane — recorded as debt). The CLI, sqlite DB, state dir, ACP sync subprocess, and layer-1 checks ran for real.

Commands (full paths under `/work/lane-merge-pipeline-batch0-20261221T182435Z-9040/`):

1. `python3 repo/deploy/deploy_agent.py version` → rc **0** (`agent_version 0.1.0`)
2. `python3 repo/deploy/deploy_agent.py drain --ttl 600 --reason smoke-escape --db smoke/run/bridge.db --state-dir smoke/run/state` → rc **0** (`DRAINED`)
3. `python3 repo/deploy/deploy_agent.py trigger --sha 9ac2112455ae60b1da8d15db8310f7d35cc045ec --services a2a-server --db smoke/run/bridge.db --state-dir smoke/run/state --spec repo/deploy/docker/containers.spec.json --repo-root repo --docker smoke/shim-docker --control-env smoke/run/missing-control.env --acp-cache-root smoke/run/acp-cache --acp-backup-root smoke/run/acp-backups --grace-seconds 0 --pull-retries 1 --pull-interval 0` → rc **1**, status `REFUSED` with both real gate reasons: `cred window UNKNOWN (BRIDGE_CRED_EXPIRES/BRIDGE_CRED_MAX_EXPIRES missing)` and `drain active until ... (smoke-escape)`.
4. same trigger command + `--escape-hatch` → rc **0**, status `PASS`:
   - `escape_hatch.used=true`, bypassed the two gate reasons above and recorded in meta
   - cold start `planned_diff.create=["a2a-server"]` from empty state/containers
   - `layer1.status=PASS`: `container:bridge-a2a-server`, `db_open_migration` (1 migration), `acpbin_sha` (targets=1), `per_container_digests` PASS; unmanaged port probes SKIP
   - one accepted receipt written; state phase `deployed`
5. `python3 repo/deploy/deploy_agent.py undrain --db smoke/run/bridge.db --state-dir smoke/run/state` → rc **0**
6. `python3 repo/deploy/deploy_agent.py request --sha d7e90a7b3becdf5c9cb0b620986a34974d06d0ca --services a2a-server --db smoke/run/bridge.db --state-dir smoke/run/state` → rc **0**, state `DEPLOY_READY`
7. `PIPELINE_ENABLED=0 python3 repo/deploy/deploy_agent.py serve --once --db smoke/run/bridge.db --state-dir smoke/run/state --spec repo/deploy/docker/containers.spec.json --repo-root repo --docker smoke/shim-docker --control-env smoke/run/missing-control.env --acp-cache-root smoke/run/acp-cache --acp-backup-root smoke/run/acp-backups --grace-seconds 0 --pull-retries 1 --pull-interval 0` → rc **0**:
   - output `pipeline_enabled=false`, `auto_claim=false`, `claimed=null`, `pending_request.state=DEPLOY_READY`
   - docker state unchanged; receipts still 1; current SHA still `9ac21124...` → hold verified for real

Smoke verdict: **PASS** for cold-start empty-dir deploy + escape hatch + `PIPELINE_ENABLED=0` hold. Caveat: Docker daemon operations were shimmed; real Docker smoke remains a debt below.

## Source-branch deletion

Attempted (no `--force`), all rc 0, verified absent via `git ls-remote`:

- `fix/pipeline-batch0-delete-merged-20261222` → deleted
- `fix/pipeline-batch0-deploy-agent-b-20261222` → deleted
- `fix/pipeline-batch0-deploy-agent-20261222` (subsumed precursor) → deleted

`beta` remains at `9ac2112455ae60b1da8d15db8310f7d35cc045ec`.

## Full-flow resources touched / absent / debts into PLAN

- Touched: `origin/beta` fast-forward ref (new head `9ac21124...`); lane branch `fix/merge-pipeline-batch0-20261222` (report/checkpoint); three source branch refs deleted; isolated clone + report + smoke artifacts under `/work/lane-merge-pipeline-batch0-20261221T182435Z-9040/`; throwaway DB/state/ACP-cache/shim state under `smoke/run/`.
- Absent / not provisioned: no real Docker daemon used (shim instead); no `deploy/systemd/bridge-deploy-agent.service` in merged tree (verified `ls deploy/systemd` and `rg` — absent); prod `PIPELINE_ENABLED` config not provisioned/verified (only env-level test); no in-branch report/marker for 7693 source; 7688 optional probe endpoint cut; no 7495 promoter payload / no `changes`/`trains` schema exists in repo; whole-tree merge gate lacks gofmt/lint/full test.
- If absent/runtime: smoke harness recreates DB/state/cache; credentials require broker helper env; real deploy requires provisioning systemd unit + `PIPELINE_ENABLED` config + Docker daemon before canary.
- New broker issue: git's 4-byte `0000` auth/license probe POST to `git-receive-pack` is rejected by broker with `HTTP/2 400` (`gitrelay.go` `CodeBadRequest` for empty receive-pack command list). Workaround used: `-c http.postBuffer=268435456` forces one self-contained push POST; small pushes work. Should be fixed broker-side (handle/ignore empty command-list POST).

## New issues / debts

1. systemd unit `deploy/systemd/bridge-deploy-agent.service` missing (agent docstring references it) — must be added/wired before deploy.
2. `PIPELINE_ENABLED` production config not provisioned/verified on host — default/unset behavior and `PIPELINE_ENABLED=0` hold tested only locally.
3. No real Docker daemon smoke: tests use FakeDocker; CLI smoke used `smoke/shim-docker`; real image pull/extract/run/network/port/receipt smoke still to do at keeper canary.
4. 7693 source branch had no in-branch report/marker file; only final merge report records it.
5. 7688 optional probe endpoint was cut (PLAN debt); no 7495 promoter payload / `changes`/`trains` schema exists in repo.
6. Broker rejects empty (4-byte `0000`) git receive-pack probe POST with HTTP 400; workaround `http.postBuffer=268435456`.
7. Whole-tree gate is build+vet only (no gofmt/lint/full `go test`).
8. Lane remote history contains earlier disposable probe commits (`31412494`, `1999c676`, `4d1137c9`) before corrected checkpoint `921002be`; not merged into beta.

MERGE-PIPELINE-BATCH0-DONE
