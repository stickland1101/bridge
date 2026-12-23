# Merge bridge batch 0348 → beta（MERGE-BRIDGE-BATCH-0348-DONE）

- lane / 分支：`fix/merge-bridge-batch-20261223-0348`
- marker：`MERGE-BRIDGE-BATCH-0348-DONE`
- repo：`bridge`
- 隔离目录：`/work/bridge-merge0348`（独立 clone；未共享既有 checkout）
- 会话临时目录：`/tmp/bridge-merge0348`（TMPDIR / 日志 / 二进制 / 冒烟夹具；会话迁移后重建）
- 初始 beta 头：`402746d5cc964b6b0f5e4724faf5b15972d8bc5a`
- 日期：2026-12-22（UTC）

## 0. Gate0

| 条件 | 实测 | 结论 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；当前 hostname `11b55cf0efbd`（12 位 hex 仅记录，不单独作为沙箱证明） | PASS |
| `/work/bridge` 是 git 仓 | `git -C /work/bridge rev-parse --is-inside-work-tree` → `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；global insteadOf 含 github/cnb 的 https 与 ssh → broker | PASS |
| 磁盘 | `df -h /work`：overlay 108G，Avail 106G（≥20G） | PASS |
| 凭据 | `credential.helper=!cred-git-helper`（broker 能力）；未匿名直连 GitHub，凭据未入日志/报告 | PASS |

会话期间发生两次租约/宿主迁移（约 20:18Z → `6e0505822068`、20:51Z → `11b55cf0efbd`），
`/work/bridge-merge0348` 与 `/tmp/bridge-merge0348` 丢失；每次均按 Gate0 正条件复核
`/work/bridge`、remote/insteadOf、磁盘 PASS。第一次迁移后从零重放相同 4 支合并 + 1 支跳过并重跑全部测试；
第二次迁移后直接从远端本 lane checkpoint `e2dc4fc9` 恢复合好树（4 个 merge commit 不变），
未重做已回答的合入工作。下列合入/冒烟/删支尝试均在第一次迁移后的宿主实跑并记录；第二迁移只丢失 `/tmp` 日志文件，不影响远端分支/源码树。
第二迁移后在新宿主从 `e2dc4fc9` 恢复，并补跑 `go build ./...`、`go vet ./...`、`go test ./... -count=1` 整树门与 dash 对照（§2）；
§3 冒烟结果引用第一次迁移后同一源码树上的实跑记录（命令与输出如节内所载）。

## 1. 逐支合前核验与合并结果

```text
初始 ls-remote（与最终复核源支头一致）：
402746d5cc964b6b0f5e4724faf5b15972d8bc5a  refs/heads/beta
a7c1d6a6ac5251ae0df0f7d7d34875e90900a003  refs/heads/fix/artifact-spawn-oa-20261223
f67929ad34bf1ee3a6ea8dfead8d11e09ddfc694  refs/heads/feat/task-tracking-state-machine-20261223
8db81ff3d82c38d7b1ceb14c843088340c503f28  refs/heads/fix/branch-delete-shadow-20261223
42a5ee71fd404d05b476c3f7b9bbd3d7f5784b36  refs/heads/fix/retention-apply-prod-20261223
5f934fe1535863f81d883e6414f4b2cf87814309  refs/heads/fix/lane-queue-enable-r2-20261223
e2dc4fc925dd20f4367f30d444352f0146cb2d56  refs/heads/fix/merge-bridge-batch-20261223-0348 (checkpoint)
```

| 候选 | ls-remote 头 | merge-base（均为 beta 祖先） | 独有提交 | 冒烟节查收 | 顺序合并结果 |
|---|---|---|---|---|---|
| `fix/artifact-spawn-oa-20261223`（P0 8049 优先） | `a7c1d6a6`（与任务@a7c1d6a 一致） | `62c645ad` | 1 | 报告含真二进制冒烟节（5 项）；合后重跑 PASS | 干净并入 `a82f3811` |
| `feat/task-tracking-state-machine-20261223` | `f67929ad`（与@f67929a 一致） | `65f01cae` | 3 | 报告含真 CLI/owner 冷启/验收冒烟；合后重跑 PASS | 干净并入 `156f8506` |
| `fix/branch-delete-shadow-20261223` | `8db81ff3` | `65f01cae` | 3 | 报告含真 CLI shadow off/on 冒烟节（已查收，因跳过未重跑） | **冲突跳过**：`docs/lifecycle-registry.md`、`internal/bridgedb/schema_v9_test.go` 与已合 task-tracking 冲突；`git merge --abort` 干净退出，未手解、未合入 |
| `fix/retention-apply-prod-20261223` | `42a5ee71` | `65f01cae` | 3 | 报告含 wrapper/CLI/Go 冒烟节；合后重跑 PASS | 干净并入 `c050802b` |
| `fix/lane-queue-enable-r2-20261223` | `5f934fe1`（与@5f934fe 一致） | `65f01cae` | 2 | 纯报告/规格/验收脚本；已按纯报告注明并真跑既有 CLI smoke/验收 | 干净并入 `14ceebd2` |

- 每支均确认 `unique_count > 0`、报告承诺提交在支头祖先链内、`git merge-tree --write-tree` 对
  初始 beta 均 rc=0；按任务顺序逐支合并时第 3 支因与第 2 支在共享 registry/schema 测试文件冲突而跳过。
- 检查点：`e2dc4fc9`（仅推本 lane fix 分支，未触 beta；第二次迁移后即从此远端点恢复）。

## 2. 合后整树门

| 命令 | 结果 |
|---|---|
| `go build ./...` | `BUILD_ALL_RC=0`（第二迁移后宿主 21:23Z 复跑） |
| `go vet ./...` | `VET_ALL_RC=0`（第二迁移后宿主复跑，82s） |
| `go test ./... -count=1` | `TEST_ALL_RC=0`（2026-12-22T21:24:53Z → 21:32:42Z，7m49s；全部包 `ok` 或 `[no test files]`，含 `ok internal/dash 24.539s`） |

整树全测最终为绿。整树首跑曾在宿主高负载（其它 lane 并发占满 2 CPU）时观察到
`internal/dash` 的 `TestTwoPassiveDashboardsLeaveStateUntouched` 30.82s 失败（relay_agents 过期）；
该测试跑 360 轮采集/GET，墙钟超过 `relayStaleAfter=30s` 即判 stale，对宿主负载极敏感。
对照证据：本批未改 `internal/dash`（`git diff --name-only 402746d..HEAD` 无该目录）；
同 commit beta baseline 单测 11.11s/12.87s PASS；合后树高负载隔离重跑 30.35s/30.58s 失败，
负载回落后 6.51s PASS，随后整树复测 `internal/dash` 24.539s 且 `TEST_ALL_RC=0`。
定性为环境负载敏感 flake（非本批 diff 逻辑回归），已记录于 §6.2，未改无关模块代码。

## 3. 受影响模块冒烟（模块 / 确切命令 / 结果原文脱敏 rc）

测试在迁移前宿主执行，`GOCACHE=/tmp/.cache/go-build`（共享预热），
`GOMODCACHE=/tmp/go/pkg/mod`，`TMPDIR=/tmp/bridge-merge0348/tmp`；第二次迁移丢失 `/tmp` 日志，命令与结果如下。

### 3.1 artifact（真实 `acp-remote` 二进制）

```text
$ go build -o /tmp/bridge-merge0348/acp-remote ./cmd/acp-remote
ACP_BUILD_RC=0
$ SMOKE_ACP_BIN=/tmp/bridge-merge0348/acp-remote \
  go test ./cmd/acp-remote -run 'TestSmokeRealBinary' -count=1 -v
ARTIFACT_SMOKE_RC=0
SMOKE-BINARY-OK artifact403_hits=1 switched=unicorn->fallback session=sid-smoke-binary cancelled=0 exit=0
SMOKE-BINARY-OK artifact-single 403_hits=5 backoff=on fatal=0 cancelled=0 exit_nonzero=1
SMOKE-BINARY-OK checkout-notready backoff=on fatal=0 cancelled=0 exit_nonzero=1
SMOKE-BINARY-F1-OK backend=lease-a->lease-b sid=sid-smoke-f1 exit=0
SMOKE-BINARY-F3-OK exit_nonzero=1
ok github.com/stickland1101/bridge/cmd/acp-remote 4.166s
```

相关测试：`go test ./internal/artifact -count=1` → rc=0（`ok ... 0.264s`）。

### 3.2 task-tracking（真实 `bridge` CLI + owner 冷启）

```text
$ go build -o /tmp/bridge-merge0348/bridge ./cmd/bridge
BRIDGE_BUILD_RC=0
$ go test ./internal/bridgedb ./internal/lanelledger ./cmd/bridge -count=1
TEST_TASKPKGS_RC=0
ok github.com/stickland1101/bridge/internal/bridgedb 19.285s
ok github.com/stickland1101/bridge/internal/lanelledger 5.602s
ok github.com/stickland1101/bridge/cmd/bridge 97.318s
$ TMPDIR=/tmp/bridge-merge0348/smoke/owner-coldstart BRIDGE_BIN=/tmp/bridge-merge0348/bridge \
  bash scripts/reconciler-owner-coldstart-smoke.sh
OWNER_COLDSTART_RC=0
healthcheck_rc=0
errors=0 mode=shadow
count tasks=1 / count task_events=1
row tasks=('lane-coldstart-smoke-20261221', 'lane-coldstart-smoke-20261221', 'running', 'authority')
$ bridge db migrate ...                    DB_MIGRATE_RC=0  (schema_version=19)
$ bridge tasks db create/claim/start/settle/merge/deploy/canary/done task-smoke-1
CREATE_RC=0 CLAIM_RC=0 START_RC=0 settled=0 merged=0 deployed=0 canary=0 done=0
$ bridge tasks db events task-smoke-1   -> EVENTS_RC=0
events_count=8 kinds=['created','claimed','started','settled','merged','deployed','canary','done']
$ bridge tasks db reconcile             -> RECONCILE_RC=0 (tasks=1, events=8, active_claims=0)
$ bridge tasks db plan                  -> PLAN_RC=0
$ bridge tasks db demote task-smoke-2 background -> DEMOTE_RC=0
```

部署/登记相关：

```text
python3 deploy/test_reconciler_owner_deploy.py   -> PY_OWNER_DEPLOY_RC=0 (Ran 19 tests OK)
python3 deploy/test_owner_entrypoint_race_a.py   -> PY_OWNER_RACE_RC=0 (Ran 8 tests OK)
python3 deploy/generate_container_spec.py --check -> PY_SPEC_RC=0 (container spec up to date: 13 services)
python3 scripts/validate-lifecycle-registry.py   -> PY_REGISTRY_RC=0
GREEN registry=docs/lifecycle-registry.md rows=111 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=15 workaround=8
```

### 3.3 retention（真 CLI wrapper + 真删/门禁测试）

```text
$ python3 deploy/retention-apply-prod.py ... --evidence .../evidence-dry.json
RETENTION_DRY_RC=0
{"apply_gate":"not-requested",...,"mode":"dry-run","reclaimed_bytes":0,"writes":0,...}
$ python3 deploy/retention-apply-prod.py ... --apply --evidence .../evidence-blocked.json
RETENTION_NOACK_RC=2
{"apply_gate":"blocked","apply_gate_reason":"missing-ack",...,"halted":true,"writes":0}
evidence_unexpected=no（未生成 evidence 文件，零写）
$ go test ./cmd/acp-remote -run 'Snapshot|PruneSnapshotHistory' -count=1
TEST_RETENTION_GO_RC=0 (ok ... 3.602s)
$ python3 deploy/test_retention_apply_prod.py   -> rc=0 (Ran 8 tests OK)
$ python3 deploy/test_disk_retention.py         -> rc=0 (Ran 19 tests OK)
```

### 3.4 lane-queue（纯报告/规格/验收脚本，无运行时源码改动）

说明：该支 diff 仅 `docs/lane-queue-enable-r2-wiring.md`、`reports/lane-queue-enable-r2-20261223.md`、
`scripts/lane-queue-enable-r2-acceptance.sh`，无 module 代码改动；按“纯报告”注明并真跑相关 CLI：

```text
$ BRIDGE_BIN=/tmp/bridge-merge0348/bridge TMPDIR=/tmp/bridge-merge0348/tmp \
  bash scripts/lane-queue-true-scheduling-smoke.sh
LANEQ_TRUE_RC=0
RESULT=PASS lane_queue_true_scheduling tickets=6 shadow_writes=0 chain=queued->granted->dispatched->completed
$ BRIDGE_BIN=/tmp/bridge-merge0348/bridge bash scripts/lane-queue-enable-r2-acceptance.sh
LANEQ_ACCEPT_RC=1（该 checkpoint 预期的先失败验收；缺 status schedule 字段、systemd BRIDGE_OWNER_SCHEDULE、registry owner-schedule-shadow）
RESULT=FAIL (expected before the wiring sub-lane lands)
```

### 3.5 跳过支

`fix/branch-delete-shadow-20261223` 因冲突未合入，未重跑其真 CLI 冒烟；其报告节记录
off → rc=4、on → rc=0 的真 CLI 冒烟已查收，源支保留未删。

## 4. 登记面清单

| 面 | 本次改动 / 结论 | 证据 |
|---|---|---|
| registry | `docs/lifecycle-registry.md`：task-tracking 新增 `BRIDGE_OWNER_TASKS` env 行、`owner-tasks-off` kill-switch 行，更新 `reconciler-owner-shadow-tick` 写入范围与逃生/证据；`validate-lifecycle-registry.py` rc=0 GREEN rows=111 | §3.2；`git diff 402746d..HEAD -- docs/lifecycle-registry.md` |
| env | 新增 `BRIDGE_OWNER_TASKS`（默认 on；0/false/no/off 仅停 tasks/task_events），同步 compose / containers.spec.json / control.env.example / systemd unit / entrypoint / healthcheck；retention 文档与脚本声明 `BRIDGE_RETENTION_APPLY_DISABLED`、`BRIDGE_DISK_RETENTION_APPLY_ACK`、`BRIDGE_DISK_RETENTION_DISABLED` 等门禁/逃生 env | `deploy/docker/*`、`deploy/systemd/bridge-reconciler-owner.service`、`deploy/retention-apply-prod.py`、`deploy/disk-retention-policy.json` |
| 双写面 | task-tracking：reconciler-owner 通过同一 DB writer 将观察投影为真实 `tasks/task_events`（append-only + claim fencing），无第二并行 writer；retention：`retention-apply-prod.py` 统一编排 disk/image 真删与证据，旧双写 cron 收敛脚本退役，无新增第二破坏写手；artifact/lane-queue 无 DB 双写变更 | 报告 §2.1/§2.4、`internal/lanelledger/tasks.go`、`deploy/retention-apply-prod.py` |
| 冲突面 | 4 支合并无文本冲突（`docs/lifecycle-registry.md` task-tracking 自动合并）；`fix/branch-delete-shadow-20261223` 与 task-tracking 在 `docs/lifecycle-registry.md`、`internal/bridgedb/schema_v9_test.go` 冲突，按指令跳过并保留源支；artifact 与 retention 同触 `cmd/acp-remote` 但文件不相交 | 本文 §1；merge abort 记录 |
| schema | 新增时间戳迁移 version 19 `internal/bridgedb/migration_20261222180129_task_tracking_state_machine.go`（tasks/task_events 表、索引/触发器、兼容版本 19），同步 `migration_ledger.go`、`schema_verify.go`、`schema_v9_test.go` 回滚夹具；`db migrate` 实测 schema_version=19；artifact/retention/lane-queue 零 DDL；跳过支的 migration `20261222182017` 未合入 | §3.2；`git diff --name-only 402746d..HEAD \| rg 'migration\|schema'` |

## 5. 源支删除尝试（一次，403 如实清单）

仅对本次实际合入的 4 支各尝试一次（在 beta 推送前，宿主 `6e0505822068`）；
跳过未合的 `fix/branch-delete-shadow-20261223` 不尝试删除、保留。

| 源支 | 命令 | 结果原文（脱敏） | 尝试后及最终远端头 |
|---|---|---|---|
| `fix/artifact-spawn-oa-20261223` | `git push origin --delete fix/artifact-spawn-oa-20261223` | `DELETE_RC=1`；`error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`；`send-pack: unexpected disconnect while reading sideband packet`；`fatal: the remote end hung up unexpectedly` | 仍为 `a7c1d6a6ac5251ae0df0f7d7d34875e90900a003` |
| `feat/task-tracking-state-machine-20261223` | `git push origin --delete feat/task-tracking-state-machine-20261223` | `DELETE_RC=1`；同上 HTTP 403 | 仍为 `f67929ad34bf1ee3a6ea8dfead8d11e09ddfc694` |
| `fix/retention-apply-prod-20261223` | `git push origin --delete fix/retention-apply-prod-20261223` | `DELETE_RC=1`；同上 HTTP 403 | 仍为 `42a5ee71fd404d05b476c3f7b9bbd3d7f5784b36` |
| `fix/lane-queue-enable-r2-20261223` | `git push origin --delete fix/lane-queue-enable-r2-20261223` | `DELETE_RC=1`；同上 HTTP 403 | 仍为 `5f934fe1535863f81d883e6414f4b2cf87814309` |

broker/push 凭据拒绝删除（403）；未重试、未扩权、未绕过。

## 6. 新问题

1. **`fix/branch-delete-shadow-20261223` 与 task-tracking 合并冲突（已 `lane_notify` milestone）**
   - 现象：顺序合入时 `docs/lifecycle-registry.md`、`internal/bridgedb/schema_v9_test.go` 内容冲突，自动合并失败。
   - 证据：`git merge` 输出 `CONFLICT (content)` 两文件，merge 已 `--abort`；两支均改 registry env/kill-switch 与 schema 回滚测试。
   - 影响：本批仅合入 4 支，branch-delete-shadow 功能未进入 beta，源支仍在。
   - 建议：下一批由该 lane 以当前 beta 为基线 rebase，按 task-tracking 的 registry 行和 v19 schema 回滚夹具合并后再合。
2. **`internal/dash` 时序敏感测试在高负载下抖动（已定性，非本批回归；整树复测已绿）**
   - 现象：整树首跑在高负载下 `TestTwoPassiveDashboardsLeaveStateUntouched` 30.82s 失败；
     合后树隔离重跑高负载时 30.35s/30.58s rc=1，负载回落后 6.51s rc=0；最终整树复测 `ok internal/dash 24.539s` 且 `TEST_ALL_RC=0`。
   - 证据：失败原文 `independent observed zeros should reconcile ... relay_agents ... Status:stale ... stale=true`；
     该测试 360 轮墙钟采集，超过 `relayStaleAfter=30s` 即判 stale；baseline 同测 5.47s/11.11s/12.87s PASS；
     `git diff --name-only 402746d..HEAD` 无 `internal/dash/*` 改动。
   - 影响：宿主有并发重负载时该测试有误红风险；不影响本次功能树，整树门最终 rc=0。
   - 建议：后续可放宽该测试 stale 阈值/固定时钟或减少轮数，避免依赖 30s 墙钟；本批不擅自改无关模块。
3. **会话多次租约迁移导致隔离目录/临时目录丢失（已恢复）**
   - 现象：20:18Z 与 20:51Z 两次迁移，`/work/bridge-merge0348` 与 `/tmp/bridge-merge0348` 消失。
   - 证据：迁移通知；每次按 Gate0 正条件复核通过后，第一次重建并重跑验收，第二次从远端 checkpoint `e2dc4fc9` 直接恢复并补交结算报告。
   - 影响：原日志丢失；合并树/远端提交不变，已恢复。
   - 建议：长任务定期推 checkpoint 并尽早提交报告（本 lane 已于 20:25Z 推 checkpoint）。
4. 既有非本批新增遗留：lane-queue 接线仍为其 checkpoint 报告中的预期红（status schedule 字段/systemd env/registry 未接）；本批按纯报告合入规格与验收脚本，未伪报绿。

## 7. 目标 beta 与自核

- 初始 beta：`402746d5cc964b6b0f5e4724faf5b15972d8bc5a`。
- 本报告提交后单次推送 `HEAD:refs/heads/beta`；推送后用
  `git ls-remote origin refs/heads/beta refs/heads/fix/merge-bridge-batch-20261223-0348` 自核最终头并写入
  `lane_notify(done)` 收据与最终回执。
- 未推送 `main`；仅推本 lane fix 分支 checkpoint/最终头与 beta 一次。
