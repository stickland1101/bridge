# Pipeline precursor C: batch0 true state / pipeline tables / beta frozen deploy list

- Repo: `bridge`; lane branch: `fix/pipeline-precursor-c-20261222`
- Marker: `PIPELINE-PRECURSOR-C-DONE`
- Baseline / frozen beta: `176a35c2306f5471f85a649a5bd854db14a2e241`
- Main / rollback base: `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`
- Nature: **report only**. No production code/config change, no merge to `beta`/`main`, no deploy, no restart, no production DB write.
- Module smoke: **none** (report-only lane; no code/config changed). All evidence below is git object/schema/static inspection only, not a new runtime smoke.

## 1. Gate0 (positive checks)

| Check | Result | Evidence |
|---|---|---|
| Hostname is not control-plane `hcss-ecs-47d5` | PASS | `hostname` -> `f83bad122145` (not used alone as sandbox proof) |
| `/work` exists and target is git repo | PASS | `/work` exists; `/work/bridge` is git; isolated worktree `/work/lane-pipeline-precursor-c-20261222` created at beta `176a35c2` |
| Remote through broker `insteadOf` | PASS | global `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` rewrites `https://github.com/` and `git@github.com:`; `origin` resolves to `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| Disk enough | PASS | `df -h /work`: 108G total, ~103G available (5% used) |
| Shared checkout isolation | PASS | shared `/work/bridge` was dirty on another lane; did not touch it; worktree based directly on frozen beta commit |

Remote heads self-read: `main=2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`, `beta=176a35c2306f5471f85a649a5bd854db14a2e241`. `2fc3e39c` is a strict ancestor of `176a35c2`; `2fc3e39c...176a35c2` = `0` behind / `25` ahead.

## 2. Batch 0 true state (7693 + 7688)

Ancestry verified against frozen beta `176a35c2`:

- `a3d54c43` (7693 deploy-agent payload, merged by `9ac21124`) -> ancestor of beta: **yes**.
- `0776e34a` (7688 delete-merged endpoint, merged by `d7e90a7b`) -> ancestor of beta: **yes**.

Content present in beta tree:

- 7693: `deploy/deploy_agent.py` (A, 2395 lines), `deploy/docker/containers.spec.json` (A, 1045 lines), `deploy/generate_container_spec.py` (A, 168 lines), `deploy/test_deploy_agent.py` (A, 943 lines).
- 7688: `internal/credbroker/delete_merged.go` + `delete_merged_test.go` + `server.go` route wiring + `reports/pipeline-batch0-delete-merged-20261222.md`.
- No merge to main; both are in beta `176a35c2` only.

### Three batch-0 debts in beta tree

| Debt | In beta `176a35c2`? | Evidence / verdict |
|---|---|---|
| systemd unit `deploy/systemd/bridge-deploy-agent.service` | **ABSENT** | `deploy/deploy_agent.py:4-5` claims a unit template at that path, but `git ls-tree 176a35c2` has no such file; `deploy/systemd/` contains other units only. **Debt open; broken doc reference.** |
| `PIPELINE_ENABLED` production config | **ABSENT / not wired** | Whole-tree `git grep PIPELINE_ENABLED 176a35c2` only hits `deploy/deploy_agent.py` (reads env; unset means kill-switch inactive, auto-claim also requires `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM`) and `deploy/test_deploy_agent.py` (tests). No systemd unit, env example, or compose entry sets it in beta tree. **Debt open.** |
| Real Docker smoke | **ABSENT** | `deploy/test_deploy_agent.py:8-9` explicitly says “No real docker/network/production deployment is used”; tests use `FakeDocker`. No real-Docker smoke evidence/report for batch0 in beta tree. `docker` binary is not present in this lease (`command -v docker` empty). **Debt open.** |

Batch-0 delete-merged report already records the batch-1 debt (`changes`/`trains` wiring, promoter caller, etc.); those remain open and are not closed by this lane.

## 3. Pipeline tables `changes` / `trains` / `pipeline_events`

| Surface | Result | Evidence |
|---|---|---|
| Beta `176a35c2` code | **NONE of the three** | `git grep -E '\b(pipeline_events|pipeline_changes|pipeline_trains)\b' 176a35c2` -> 0 hits; no `CREATE TABLE ... changes/trains/pipeline_events`. `internal/bridgedb/schema.go` tables list has no pipeline tables. `internal/credbroker/delete_merged.go:48-50,77-78,264-271` explicitly says batch0 has no trains/changes tables and auto mode fails closed. |
| Production `bridge.db` | **UNKNOWN (not accessible in this lease)** | `/home/collin/.local/share/bridge/bridge.db` default path is absent; no `bridge.db` file exists under `/home`, `/root`, `/opt`, `/srv`, `/var`, or `/work` in this environment. Cannot verify production DB tables from this lease; **UNKNOWN is not PASS**. |

## 4. Frozen beta `176a35c2` deploy list (for main-session PR/deploy)

### 4.1 File-level diff summary `2fc3e39c..176a35c2`

- Totals: **51 files changed, +8840 / -155**; no deletions, no renames, no submodules, no binary changes.
- By top directory: `cmd` 14 files (+470/-86), `deploy` 14 (+5166/-24), `internal` 9 (+1626/-33), `reports` 5 (+1047), `scripts` 6 (+484/-2), `docs` 2 (+36/-10), root `Makefile` 1 (+11).
- Key additions: `deploy/deploy_agent.py`, `deploy/docker/containers.spec.json`, `deploy/generate_container_spec.py`, `deploy/test_deploy_agent.py`, `internal/credbroker/delete_merged.go`, `internal/lanelledger/materialize.go` + test, `scripts/queue-bindings-realrows-coldstart-smoke.sh`, pool-collapse acceptance script/testdata, disk-retention wiring/check reports.
- Key modifications: `cmd/acp-remote/migrate.go` + `noalt_suspend.go` (+tests), `cmd/bridge/reconciler_owner.go`, `internal/credbroker/server.go`, `internal/lanelledger/reconcile.go`, `internal/mailbox/bindings.go`, `internal/sched/colab_pool.go`, disk-retention deploy scripts/systemd/cron, `docs/lifecycle-registry.md`, `docs/disk-retention.md`.
- Included commits by theme: pool-collapse suspend-cap fix (`763f2126`), disk-retention wiring/apply gate (`47def9e9`), pipeline batch0 delete-merged (`d7e90a7b`/`0776e34a`), pipeline batch0 deploy-agent (`9ac21124`/`a3d54c43`), owner lane_queue/lane_bindings materialization (`176a35c2`/`8562fc3c` and fixtures).
- Schema: `internal/bridgedb/schema.go` blob hash is identical on `2fc3e39c` and `176a35c2` (`9c5e9210e31e9fe2451a3b8fcc109841dd9bf6d3`), so this delta adds no new DB schema migration. Still take a production DB snapshot before deploy per existing promote rules.

### 4.2 Rollback base

- Rollback target commit: **`2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`** (current remote `main`).
- Since schema blob is unchanged in this delta, binary rollback to `2fc3e39c` has no schema-version delta from `176a35c2`; if deploy touches any data/state beyond code, restore the pre-deploy DB snapshot as the safe rollback companion. No rollback has been executed here.

### 4.3 Canary five-item check method (deploy-manifest five pieces + canary gate)

Five deployed pieces checked by `deploy/deploy-manifest.py` / `deploy/deploy-atomic.py preflight`:

1. `bridge_image` (tag/image digest)
2. `acp_remote` (version + sha256)
3. `lease_bin` (file sha256 / version)
4. `local_bin` (file sha256 / version)
5. `colab_harness` (version + sha256)

Run on the deploy host after pinning the release:

```bash
deploy-manifest validate --manifest <release-manifest.json>
deploy-manifest precheck --manifest <release-manifest.json> --observe-dir <observe-dir>
python3 deploy/deploy-atomic.py preflight --manifest <release-manifest.json> --json
```

Expected `PRECHECK PASS; 五项 PASS` (or all five readbacks PASS in `preflight`); any missing artifact/mismatch is UNKNOWN/FAIL, never skip. After switch, invoke existing canary gate (do not reimplement probes):

```bash
python3 deploy/deploy_canary_gate.py --tag <release-tag> --sha256 <image-sha256> ...
# four real probes: spawn, capability_exact_repo, four_repo_read, insteadof
# writes deploy_canary_results row; FAIL -> one rollback + alarm; UNKNOWN -> stop no-advance no-rollback
```

Canary conclusion is PASS only when all four probes PASS and the `deploy_canary_results` record is present; UNKNOWN holds and is not PASS.

## 5. Full-flow section

### Touched resources

| Resource | Touched by | If absent / mitigation |
|---|---|---|
| Isolated worktree `/work/lane-pipeline-precursor-c-20261222` (branch `fix/pipeline-precursor-c-20261222`) | report file + marker commit only | If worktree/add fails, use fresh isolated full clone via broker; never modify shared `/work/bridge` |
| Git broker remote `code.stickland.top` | branch push only | Broker was transiently 522 once, retry succeeded; if unavailable, stay local/report and lane_notify blocked, no direct GitHub/anonymous credential use |
| Report/production `bridge.db` | **not touched** | Absent in this lease; production table check remains UNKNOWN, to be verified on control plane by main session/keeper |
| Batch0 systemd/PIPELINE_ENABLED/Docker smoke | **not changed** (report only) | Recorded as open debts; if absent, deployment cannot claim batch0 fully wired/tested; must be closed by owner before enabling auto pipeline |

### PLAN debts

1. **Batch0 systemd unit missing**: add/land `deploy/systemd/bridge-deploy-agent.service` (or correct the docstring and provide real install path) before deployment claims agent installability.
2. **`PIPELINE_ENABLED` production config/wiring**: define production env/default and document unset/0 behavior; currently only code/test references exist in beta tree.
3. **Real Docker smoke**: run a genuine Docker start/key-path/rollback smoke on a Docker-capable host and attach module + exact commands + rc; current tests are FakeDocker only.
4. **Pipeline `changes` / `trains` / `pipeline_events` tables**: absent in beta code (batch 1 debt); confirm absence/presence in production `bridge.db` on the control plane before any batch-1 auto mode work.
5. **Production DB verification**: check production `bridge.db` schema on control plane; this lease cannot read it (UNKNOWN).
6. **Promoter/deploy caller + batch1 wiring**: not present; must be wired in a later approved batch.

## 6. New problems

- `deploy/deploy_agent.py` docstring references `deploy/systemd/bridge-deploy-agent.service`, but that file does not exist in beta `176a35c2` (broken reference / missing unit debt).
- Production `bridge.db` is not mounted/visible in this lease, so production table presence cannot be verified here (UNKNOWN). Do not treat code absence or local fixture as production evidence.
- No Docker daemon/binary in this lease; real Docker smoke cannot be run here and is not claimed.
- Direct push from shallow `/work/bridge` is known to return HTTP 400; this lane uses an isolated full clone via broker for push (no `--unshallow`, no `--no-filter`, no `--find-object`).
