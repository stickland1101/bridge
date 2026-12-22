# Bridge beta 发车核对（2026-12-23）

- 任务：分支 `fix/bridge-beta-train-check-20261223`，marker `BRIDGE-BETA-TRAIN-CHECK-DONE`，repo=bridge。
- 性质：只读核对 + 报告。未合 beta、未推 main、未删分支；只推本 lane 的 fix 分支。
- 隔离目录：`/work/bridge-traincheck-20261223-65c39ba1`（唯一后缀取自 hostname 前 8 位）。
- 会话临时目录：`/tmp/bridge-traincheck-20261223-65c39ba1`。
- 核对时间：2026-12-22T22:00Z 左右（远端头在 22:00Z 复读未变）。

## 0. Gate0

| 正条件 | 证据 | 结论 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `65c39ba10189` | PASS |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` = `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`url.<broker>.insteadOf` 覆盖 `https://github.com/`、`git@github.com:`、cnb.cool；credential.helper=`!cred-git-helper` | PASS |
| 磁盘 >= 20G | `df -h /work`：108G 总，104G 可用（核对时） | PASS |

说明：12 位 hex hostname 只作记录，不单独作为沙箱证明。凭据只走 capability broker；本报告不含 token。

`/work/bridge` 是共享 checkout，且为 shallow/grafted、工作区脏（有未提交修改与未跟踪文件），只用于 Gate0/remote 检查，未用于历史比对。全部比对在隔离 clone 内完成。

## 1. 远端头与任务数字的对账

22:00Z 左右 `git ls-remote`：

```
418f5b65e99593b75a05e752d165463eb88a9ed7  refs/heads/beta
493e724629e2f02c3265e2dbcece36e639317e60  refs/heads/main
```

| 项 | 任务给定 | 实测 | 判定 |
|---|---|---|---|
| main | `493e724` | `493e724629e2f02c3265e2dbcece36e639317e60` | 一致 |
| beta | `402746d` | `418f5b65e99593b75a05e752d165463eb88a9ed7` | **不一致；给定值是旧点/merge-base，不是 beta 头** |

- `402746d5cc964b6b0f5e4724faf5b15972d8bc5a` 是 batch 0348 的初始 beta 头（batch 报告 §1 也记为该值），当前是 beta 的祖先：`git rev-list --left-right --count origin/beta...402746d` = `13 0`。
- main 与 beta 是 criss-cross：`git merge-base --all origin/main origin/beta` 给出两个 merge-base：
  - `402746d`（2026-12-22 19:10Z，Merge origin/beta into fix/merge-bridge-batch-20261223-0218）
  - `3bd59039`（2026-12-23 01:54:50 +0800，Merge PR #66 from beta）
- 因此不能用单个 `git merge-base` 结果代表 beta 头；本报告用 `git rev-list --left-right --count origin/main...origin/beta` = **2 12**。

## 2. beta 领先 main 的提交、最老未提、P1

- `git rev-list --count origin/main..origin/beta` = **12**。
- 反向：`origin/beta..origin/main` = **2**（`12e81210` Merge PR #67、`493e724` Merge PR #68）。所以不是 fast-forward，main 自身有 2 个未在 beta 的合并提交。
- 12 个中：非 merge **8**，merge **4**。
- 最老未提（按提交时间正序第一个）：`2a4dd8f2dfe155ae484c78f5b7c2d563c17c0d57`，2026-12-22 18:24:15Z，`checkpoint(retention-apply-prod): gate0 + baseline status`；22:00Z 时年龄 **3h35m**。
- 最新：`418f5b65`，2026-12-22 21:39:21Z，`docs(reports): settle merge bridge batch 0348`。

12 个提交（正序）：

```
2a4dd8f2 checkpoint(retention-apply-prod): gate0 + baseline status
f2bfb82d feat(tasks): add DB task state machine with claim fencing and owner projection
42a5ee71 fix(retention): cap session-git history bytes and add prod apply wrapper
f67929ad docs(reports): settle task-tracking-state-machine (TASK-TRACKING-STATE-MACHINE-DONE)
5f934fe1 lane-queue enable r2 checkpoint: inventory, minimal wiring spec, failing-first acceptance
a7c1d6a6 fix(artifact): classify spawn failures and backoff requeue instead of fatal
a82f3811 merge(beta): batch 0348 fix/artifact-spawn-oa-20261223 (MERGE-BRIDGE-BATCH-0348)
156f8506 merge(beta): batch 0348 feat/task-tracking-state-machine-20261223 (MERGE-BRIDGE-BATCH-0348)
c050802b merge(beta): batch 0348 fix/retention-apply-prod-20261223 (MERGE-BRIDGE-BATCH-0348)
14ceebd2 merge(beta): batch 0348 fix/lane-queue-enable-r2-20261223 (MERGE-BRIDGE-BATCH-0348)
e2dc4fc9 wip(checkpoint): merge batch 0348 checkpoint at 2026-12-22T20:24:12Z
418f5b65 docs(reports): settle merge bridge batch 0348 (MERGE-BRIDGE-BATCH-0348-DONE)
```

**含 P1？**

- 仓内证据：12 个提交的主题与 beta-only diff 的新增行中都没有 `P1` 标注（`rg '^\+.*\bP1\b'` 无输出）。
- 唯一显式优先级是 `8049` 的 **P0**（batch 0348 报告写“P0 8049 优先”）。
- 结论：**“恰好 P1”无证据（UNKNOWN）；“P1 或更高”为是（含 P0 8049）**。若外部 PLAN 把 8108 标成 P1，该标签在 repo 内不可见，不能据此确认。

## 3. 8108 载荷清单

**8108 在 repo 内未定位。** 已查 refs、reports、docs、源码与本地日志文本；任务号是 UI/DB 数字 ID，repo 只按 trace/external_id/backend 关联，故 8108 的权威映射为 **UNKNOWN**。

可解析的相邻事实：

- `8049` = `fix/artifact-spawn-oa-20261223`，P0，merge `a82f3811`（batch 0348）。
- `8064` = lane-queue 相关（该支报告提到 8064 静默、7.78MB 远端支缺失）。
- `PLAN:72` = task-tracking state machine。

因此下表给出**可证的最接近载荷**：batch 0348 的 4 支合并清单。若 8108 是别的批次，需控制面给出映射后重核，不能把这表当成 8108 的权威清单。

| change | 源支 | 源支头 | 合入 merge | 文件 | 行数 |
|---|---|---|---|---|---|
| 8049（P0） | `fix/artifact-spawn-oa-20261223` | `a7c1d6a6ac5251ae0df0f7d7d34875e90900a003` | `a82f3811` | 7 | +1057/−54 |
| PLAN:72 | `feat/task-tracking-state-machine-20261223` | `f67929ad34bf1ee3a6ea8dfead8d11e09ddfc694` | `156f8506` | 25 | +2771/−56 |
| retention（ID 未证） | `fix/retention-apply-prod-20261223` | `42a5ee71fd404d05b476c3f7b9bbd3d7f5784b36` | `c050802b` | 9 | +1365/−13 |
| 8064 | `fix/lane-queue-enable-r2-20261223` | `5f934fe1535863f81d883e6414f4b2cf87814309` | `14ceebd2` | 3 | +359/−0 |
| batch 报告 | `418f5b65` settle | — | `418f5b65` | 1 | 报告文件 |

被跳过、未进 beta：`fix/branch-delete-shadow-20261223` @ `8db81ff3d82c38d7b1ceb14c843088340c503f28`。原因见 §4/§7：与 task-tracking 在 registry/schema 测试文件冲突。

相对 main 的净载荷：**45 文件，+5770/−123**（44 个来自 4 支 merge，另 1 个是 batch 报告）。主要面：

- artifact：`cmd/acp-remote/artifact_breaker.go`、`artifact_failure.go`、`artifact_spawn_oa_test.go`、`main.go`、`internal/artifact/artifact.go`。
- task tracking：`internal/bridgedb/migration_20261222180129_task_tracking_state_machine.go`、`task_tracking*.go`、`internal/lanelledger/tasks.go`、`cmd/bridge/tasks*.go`、`reconciler_owner.go` 及测试。
- retention：`cmd/acp-remote/session_git_snapshot*.go`、`deploy/disk-retention*`、`deploy/retention-apply-prod.py`、`deploy/test_retention_apply_prod.py`、`docs/disk-retention.md`。
- lane queue：`docs/lane-queue-enable-r2-wiring.md`、`scripts/lane-queue-enable-r2-acceptance.sh`、`scripts/reconciler-owner-coldstart-smoke.sh`。
- 部署/登记面：`deploy/docker/compose.control.yml`、`containers.spec.json`、`control.env.example`、entrypoint/healthcheck、`deploy/systemd/bridge-reconciler-owner.service`、`docs/lifecycle-registry.md`、`Makefile`。
- 报告：5 个 `reports/*-20261223.md`。

## 4. 冲突预判

实测（隔离 clone，只读/可回滚，不推送）：

1. `git merge-tree --write-tree origin/main origin/beta` → **rc=0**，树 `03c261aeb4dd8c8eae52bf24c92abdef34017f6e`。
2. 真实 merge 演练：从 `origin/main` 建临时分支，`git merge --no-commit --no-ff origin/beta` → **rc=0**，“Automatic merge went well”，45 文件 +5770/−123，冲突文件 0；随后 `git merge --abort`，工作区恢复干净。
3. 逐支对 main：4 支的 `git merge-tree --write-tree origin/main origin/<branch>` 全部 **rc=0**。
4. `git diff --name-only 402746d..origin/main` = **0 文件**：main 树与 batch 初始 beta 点相同。main 与 beta 在 merge-base 之后没有同文件双改，文件级交集为空，所以文本冲突预判为**干净**。

语义面风险（不是文本冲突）：

- schema：载荷新增 v19 `tasks/task_events` 迁移；main 自 merge-base 后无 schema 改动，迁移可顺序应用，但需 `db migrate` + schema_verify 实测。
- registry/env/部署：`docs/lifecycle-registry.md`、compose、containers.spec、control.env.example、systemd、entrypoint/healthcheck 均有改动；task-tracking 与已跳过的 branch-delete-shadow 正是在 registry + `schema_v9_test.go` 冲突。
- retention：新增 prod apply 门禁/逃生 env，误配会影响真删；发车前应保持默认关闭并核 env。
- `internal/dash` 时序敏感测试在高负载下会抖动（batch 0348 已定性，非本批回归）；发车整树门应留足超时并复测。

## 5. 发车触发三数

实现：`bridge trunk form`（`cmd/bridge/trunk.go` + `internal/trunk/train.go` 的 `FormTrain`/`FormOptions`）。三个数是：

| 参数 | 默认/下限 | 本次观测 |
|---|---|---|
| Batch（B） | 默认 3；配置小于 3 也被抬到 3 | 4 个已合 change（或 12 个提交）≥ 3，**batch 触发** |
| OldestAge | 默认 15m | 最老未提 3h35m > 15m，**oldest-age 也满足** |
| TrainCap | 0 = 不限 | 0，不截断 |

结论：按当前载荷，发车条件已满足，reason=`batch`（oldest-age 同样满足，batch 优先判定）。TrainCap 不约束。

注意 P0：`FormTrain` 对 `P0=true` 的 change 会立即形成**单 change** train（reason=`p0`），但 `bridge trunk form` CLI 的 `-change ID=BRANCH[:STATE]` 没有 P0 输入，`P0` 只能由测试构造。若 8049 在真实队列里是 P0，CLI 不会复现“P0 先发单支”的行为。这是本次发现的新问题（§9）。

## 6. 冻结 SHA 建议与回滚点

| 用途 | SHA | 说明 |
|---|---|---|
| 冻结候选（发车载荷） | `418f5b65e99593b75a05e752d165463eb88a9ed7` | 本次实测 beta 头；冻结后不得静默移动 |
| 提升目标/当前 main | `493e724629e2f02c3265e2dbcece36e639317e60` | 任务称已部署 sha，与实测 main 一致 |
| 比对基线 | `402746d5cc964b6b0f5e4724faf5b15972d8bc5a` | 旧 beta 点/merge-base 之一，不是发车头 |
| 回滚点 | `493e724` | 提升前 main 即已部署版本；失败时回退到此 |

部署 manifest/上一 known-good 版本在 repo 内不可见（UNKNOWN）。`493e724` 作为回滚点是基于“任务给定已部署 sha + 实测 main 一致”，部署事实本身在 repo 内不可独立证明。若部署系统按 manifest 回滚，发车前需由 ops 记录当时的 manifest/release id；仅凭 git 只能回到 `493e724`。最新 tag `v0.1.28` 指向 `dd8335e`，**不能**假定它就是当前线上版本。

## 7. 登记面清单

本 lane 只读 + 只写报告，不改产品代码：

| 面 | 本 lane | 依据/理由 |
|---|---|---|
| registry | 无 | 未改 `docs/lifecycle-registry.md`；只读核对 |
| env | 无 | 未新增/修改环境变量；未读凭据值 |
| 双写面 | 无 | 无 DB writer/双写路径改动；只跑只读 `trunk form` |
| 冲突面 | 只做预判，无写入 | merge-tree/真实 merge 演练均 rc=0 后 abort；未解冲突、未合 beta |
| schema | 无本 lane 改动 | 未跑迁移、未写 DB；载荷的 v19 迁移仅作为风险列出 |

载荷（8108/0348 可证部分）的登记面，引用 batch 0348 报告 §4 并复核文件清单：

- registry：`docs/lifecycle-registry.md` 增 `BRIDGE_OWNER_TASKS` env 行与 `owner-tasks-off` kill-switch，更新 reconciler-owner 写入范围；报告记 `validate-lifecycle-registry.py` GREEN rows=111。
- env：`BRIDGE_OWNER_TASKS`（默认 on；0/false/no/off 停 tasks/task_events），同步 compose/containers.spec/control.env.example/systemd/entrypoint/healthcheck；retention 声明 `BRIDGE_RETENTION_APPLY_DISABLED`、`BRIDGE_DISK_RETENTION_APPLY_ACK`、`BRIDGE_DISK_RETENTION_DISABLED` 等门禁。
- 双写面：task-tracking 用同一 DB writer 投影 `tasks/task_events`（append-only + claim fencing），无第二 writer；retention 由 `retention-apply-prod.py` 统一编排，旧双写 cron 收敛；artifact/lane-queue 无 DB 双写变更。
- 冲突面：4 支合并无文本冲突；branch-delete-shadow 与 task-tracking 在 registry/schema_v9_test 冲突后跳过，源支保留。
- schema：v19 时间戳迁移 `20261222180129`（tasks/task_events、索引/触发器），batch 报告记 `db migrate` 后 schema_version=19；跳过支的 `20261222182017` 未合入。

## 8. 测试与冒烟

模块：`internal/trunk`（发车逻辑）；命令在隔离 clone 内、`GOCACHE` 指向会话临时目录：

```
$ go test ./internal/trunk -count=1 -v
...
--- PASS: TestFormTrainP0IsSingleChangeImmediately (0.00s)
--- PASS: TestFormTrainOldestAgeTriggersBelowBatch (0.00s)
--- PASS: TestFormTrainCapZeroUnlimitedAndBatchFloor (0.00s)
--- PASS: TestFormTrainIgnoresNonQueued (0.00s)
PASS
ok  github.com/stickland1101/bridge/internal/trunk  1.664s
rc=0
```

真跑只读 CLI（先 `go build -o <tmp>/bin/bridge ./cmd/bridge`，rc=0；`trunk form` 不写 DB、不推分支）：

```
$ bridge trunk form -change 8049=fix/artifact-spawn-oa-20261223 \
    -change task-tracking=feat/task-tracking-state-machine-20261223 \
    -change retention=fix/retention-apply-prod-20261223 \
    -change lane-queue-8064=fix/lane-queue-enable-r2-20261223 \
    -batch 3 -oldest 15m -cap 0
TRUNK_TRAIN=train:bridge:8049:4
TRUNK_TRAIN_REASON=batch
TRUNK_TRAIN_CHANGES=8049,lane-queue-8064,retention,task-tracking
rc=0
```

```
$ bridge trunk form -change a=...artifact... -change b=...task-tracking... -batch 3 -oldest 15m
TRUNK_TRAIN=train:bridge:a:2
TRUNK_TRAIN_REASON=oldest-age
TRUNK_TRAIN_CHANGES=a,b
rc=0

$ bridge trunk form <同上 4 change> -batch 3 -oldest 15m -cap 2
TRUNK_TRAIN=train:bridge:8049:2
TRUNK_TRAIN_REASON=batch
TRUNK_TRAIN_CHANGES=8049,lane-queue-8064
rc=0
```

（change ID 除 8049/8064 外是冒烟标签，不代表已证的任务号映射。）

## 9. 新问题

1. **8108 无法在 repo 内解析（已 `lane_notify` milestone）**
   - 现象：refs/reports/docs/源码中没有 8108；8049 可映射到 P0 artifact 支。
   - 影响：无法权威列出“8108 载荷”，本报告只能按 batch 0348 给最接近清单。
   - 建议：控制面提供 PLAN/task 数字 ID → trace/external_id/分支 的映射后重核；不要猜。
2. **`bridge trunk form` CLI 不能表达 P0**
   - 现象：`FormTrain` 有 P0 单支优先逻辑，且 `TestFormTrainP0IsSingleChangeImmediately` PASS；但 CLI `-change` 只接受 ID=BRANCH[:STATE]，没有 p0 字段/flag，解析后 `Change.P0` 恒为 false。
   - 影响：真实 P0（如 8049）若经 CLI 排队不会先发单支；P0 行为只在测试/其他写入方设置时才可达。
   - 建议：给 CLI 增加 `-p0 ID` 或 `ID=BRANCH:STATE:P0` 语法，并补 CLI 级测试。
3. **branch-delete-shadow 仍未合入（继承自 batch 0348）**
   - 现象：与 task-tracking 在 `docs/lifecycle-registry.md`、`internal/bridgedb/schema_v9_test.go` 冲突，0348 按指令跳过，源支 `8db81ff3` 保留。
   - 影响：该功能不在 beta；后续入队会再次撞 registry/schema 回滚夹具。
   - 建议：以当前 beta 为基线 rebase 后合，或先解 registry 行与 v19 夹具。
4. **P1 标签不可证**
   - 现象：仓内无 P1 标注；只有 P0 8049。
   - 影响：无法回答“8108 是否含 P1”，只能回答“含 P0；恰好 P1 无证据”。
   - 建议：若计划层有优先级，随任务映射一并落到 repo 可见的 report/commit 中。

## 10. 自核

- 本 lane 只在隔离 clone 内操作；未合 beta、未推 main、未删分支。
- 报告提交只推 `fix/bridge-beta-train-check-20261223`；推送后用 `git ls-remote` 自核分支头，再发 `lane_notify(done)`。
- marker：`BRIDGE-BETA-TRAIN-CHECK-DONE`
