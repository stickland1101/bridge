# Bridge beta/main divergence decision (BRIDGE-BETA-MAIN-DIVERGENCE-DONE)

- Repo: `bridge`
- Task branch: `fix/bridge-beta-main-divergence-20261221` (base `origin/main`)
- Date: 2026-12-21
- Scope: pure investigation. No merge, no code change, no push to `main`/`beta`.

## 0. Gate0 and environment

| Check | Result |
|---|---|
| Hostname | `bc0f764fe060` — not `hcss-ecs-47d5`; 12-hex name alone is not treated as sandbox proof |
| `/work` | present (`/work` is a real directory) |
| Free space | ~102 GiB available at start (`df -h`), above the 20 GiB refuse threshold |
| Isolated dir | session-only `/tmp/.pi/agent/sessions/tmp/beta-divergence-0d0030b4-012939/repo` |
| Broker rewrite | `url.https://code.stickland.top/.../github/.insteadOf https://github.com/` and `git@github.com:` present |
| Clone path | isolated `git clone` through the broker rewrite; no anonymous clone and no repeated unauthenticated direct GitHub access |

The shared `/work/bridge` checkout was only read; the isolated clone was used for all ref/fetch/diff work.

## 1. Verdict first

| Option | Decision | Evidence |
|---|---|---|
| Whole-promote | **GO (code)** | `origin/main` is an ancestor of `origin/beta`; promote is a fast-forward at this snapshot |
| Cherry-pick | **NO-GO** | beta is 155 commits ahead; cherry-picking duplicates history and drops merge topology, with no ancestry benefit |
| Abandon beta | **NO-GO** | would discard 155 commits, 47 production files, additive schema v9/v10, deploy-order, and 51 test/acceptance files |
| Deploy | **HOLD (not re-verified here)** | code GO is not deploy GO; prior report's N1/pi-acp/mcp-relay/schema-window/zombie gates are outside this lane |

## 2. Bridge ancestry at live heads

Live heads were read with `git ls-remote origin refs/heads/main refs/heads/beta`:

| Ref | Head |
|---|---|
| `origin/main` | `f3d96344f2c4161f9efa5454f066d4bbc948657c` (2026-12-21 07:46 +0800) |
| `origin/beta` | `ee7c870a2603b7982cbe7becee4bbaf21d4e52e8` (2026-12-21 01:11 UTC) |

Commands and results:

```text
$ git merge-base origin/main origin/beta
f3d96344f2c4161f9efa5454f066d4bbc948657c
$ git merge-base --is-ancestor origin/main origin/beta; echo rc=$?
rc=0
$ git merge-base --is-ancestor origin/beta origin/main; echo rc=$?
rc=1
$ git rev-list --left-right --count origin/main...origin/beta
0	155
```

Interpretation: at this snapshot the merge-base equals the `main` tip. `main` has **0 commits not in beta**; `beta` has **155 commits not in main**. This is a strict ancestor relationship, not a divergence. The lane7392 claim that bridge `main`/`beta` are divergent is **not reproducible at these live heads**; it is consistent with stale local refs or a different snapshot, not with current objects.

For context, the earlier decision report `reports/bridge-beta-promote-decision-20261221.md` pinned `main@d7847e4` and `beta@8bccf9f` and already found `main` strictly behind. Since then `main` advanced 6 commits and `beta` 75; `d7847e4` is still an ancestor of `main`, `8bccf9f` is still an ancestor of `beta`, and `main` remains an ancestor of `beta`.

## 3. Diff split (`merge-base..beta`)

```text
$ git diff --shortstat f3d9634 origin/beta
 179 files changed, 20148 insertions(+), 398 deletions(-)
```

| Category | Files | + | - |
|---|---:|---:|---:|
| Report/docs (`reports/`, `docs/`, `*.md`) | 71 | 9225 | 2 |
| Tests/acceptance (`*_test.go`, `test/`, `scripts/acceptance*`) | 51 | 5414 | 69 |
| Deploy/tooling (`deploy/`, `scripts/`, `Makefile`) | 10 | 746 | 41 |
| Production code (`internal/`, `cmd/`, non-test) | 47 | 4763 | 286 |
| **Total** | **179** | **20148** | **398** |

Non-report total: 108 files, +10923/-396. The change is therefore mostly additive: 9225 report lines, 5414 test/acceptance lines, and 4763 production lines.

## 4. Beta-only commit classification

`main..beta` = **155 commits**:

- 61 merge commits (batch/integration glue)
- 94 non-merge commits: 58 with no code diff (report/docs), 36 with code/test/deploy diff

Risk/value grouping (representative commits, not a full dump):

| Tier | Content and representative commits | Risk | Value | Action |
|---|---|---|---|---|
| R0 report-only | 58 non-merge report/docs commits; 71 files +9225/-2 | Low | Archival/settlement evidence | Whole-promote |
| R1 tests/acceptance | 51 files +5414/-69, e.g. schema v9 tests, supply-watermark acceptance, dash parity, okx-spawn failover acceptance, deploy-order tests, cron installer tests | Low runtime risk | High regression value | Whole-promote |
| R2 deploy/tooling | 10 files +746/-41: `deploy/collect-dash-cron/install.sh` (+138/-21), cron entry, docker run scripts, Makefile targets, freshness verifier | Medium-high operational | High for collect observability | Whole-promote code; deploy in a gated window |
| R3a DB/supply/telemetry/dash | `internal/bridgedb` 9 files +1964/-12; `dashcollect` 5 +1178/-58; `dash` 14 +950/-74; `supplyread` 2 +410; `keepersnap` 2 +331; `sched` 6 +206/-8; e.g. `9074cb08`, `6e6c4780`, `b75415ca`, `5eea4c41` | Medium-high (migration + data correctness) | High | Whole-promote with migration smoke |
| R3b deploy-order | 6 files +1302/-0 (`internal/deployorder/order.go` 479, `order_test.go` 415, manifest/mock, `cmd/deploy-order`); `55637e9b` plus red-test stub `76abd30f` | High blast radius if executed | High deploy safety | Whole-promote; dry-run before use |
| R3c runtime/critical paths | `credbroker` 9 +275/-24 (incl. `72ad7fa8` beta merge-grant cleanup), `cred-lease` +109/-6 (`17b0ebd1`), `relay` +294/-27 (`41cda969`), spawn/okx (`c5b626d6`, `ef6fd31d`), mcp wait bound (`6e311322`), dash owner socket (`11c7a2ed`) | Medium | Targeted bug fixes | Whole-promote with per-module smoke |
| R4 merge commits | 61 integration merges across batches DY–EZ | Medium review complexity | Required history glue | Keep whole; do not cherry-pick |

Additional evidence:

- No revert commits in `main..beta`. The only “rollback” match is the deploy-order feature itself (`55637e9b`, full rollback/UNKNOWN stop), not a revert.
- Schema changes are additive only: `supplyWatermarkSchemaVersion = 9` (`pool_watermark`, `supply_alerts`) and `schedTelemetrySchemaVersion = 10` (sched telemetry tables). The schema diff contains no `DROP`, `ALTER`, `DELETE FROM`, or `UPDATE` of existing tables.
- The deploy-order state machine is isolated behind a new command/package with 519 lines of tests; it is not a rewrite of an existing deploy path.
- The cron work adds `--check`/dry-run and read-only freshness verification, but `install.sh --enable` still mutates a live crontab and belongs to a deploy window.

## 5. Colab-lab

Only `ls-remote` + already-present local objects were allowed; no fetch/unshallow/lazy full compare was performed.

| Check | Result |
|---|---|
| Local cached refs | `origin/main d1fe1e0`, `origin/beta bbf7189` in `/work/colab-lab` |
| Shallow repository | `true` (`git rev-parse --is-shallow-repository`) |
| `git merge-base origin/main origin/beta` | rc=1 (no reliable merge-base in the shallow object set) |
| `git rev-list --left-right --count origin/main...origin/beta` | `1 1396` — **not trustworthy for ancestry** because history is shallow |
| `git ls-remote --heads origin` | HTTP **403** from the broker URL; live heads unavailable |

Conclusion: colab-lab is **UNKNOWN** under the allowed evidence. The cached `1/1396` counts cannot confirm or refute lane7392's divergence claim. A credential-capable lease and a fresh (non-shallow) compare are required before any colab promote decision; do not act on the shallow numbers.

## 6. Recommendation and gates

1. **Whole-promote bridge beta.** `main` is an ancestor of `beta`, so the promote is mechanically a fast-forward at the pinned heads. If protected-branch policy requires a merge commit, `--no-ff` is still clean; the merge lane executes it, not this lane. Do not cherry-pick and do not abandon.
2. **Pin and re-check the beta head immediately before promoting.** Beta is a moving target; all counts here are for `beta@ee7c870`.
3. **Pre-promote checks:** `go test ./...`; `make test-collect-cron`; deploy-order tests and a dry run; schema v9/v10 migration on a copied DB; dash/supply acceptance; re-check the deploy blockers recorded by the prior decision report.
4. **Deploy remains HOLD** until the prior N1/okx provisioning, pi-acp bundle, mcp-relay rebuild, schema migration window, and zombie-P0 items are re-verified. This report does not claim deployment readiness.
5. **Colab:** treat as UNKNOWN until the broker 403 is resolved and a non-shallow ancestry check is possible.

## 7. Smoke

Pure investigation: no code was modified, so smoke is exempt by the task. No unit/build result is claimed as smoke. The commands above are read-only evidence collection (`ls-remote`, `rev-parse`, `merge-base`, `rev-list`, `diff`, `grep`); key rc values are `merge-base --is-ancestor main beta = 0`, `beta main = 1`, and colab `ls-remote = 403`.

## 8. New problems

- The lane7392 bridge divergence claim does not reproduce at current live heads; stale refs or a different snapshot are the likely explanation.
- Colab-lab cannot be verified: broker `ls-remote` returns 403 and the only local clone is shallow.
- Beta is moving; any prior report's pinned head is stale until re-checked.

## 9. Settlement

- Branch: `fix/bridge-beta-main-divergence-20261221`
- Marker: `BRIDGE-BETA-MAIN-DIVERGENCE-DONE`
- Verified base/head: `origin/main@f3d96344f2c4161f9efa5454f066d4bbc948657c`; `origin/beta@ee7c870a2603b7982cbe7becee4bbaf21d4e52e8`
- Pushed branch head: recorded in the `lane_notify(kind=done)` event after push.
