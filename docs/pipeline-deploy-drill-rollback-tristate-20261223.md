# 坏镜像演练规格：夹具先失败 + 回滚判定三态

- 日期：2026-12-23
- 分支：`fix/pipeline-deploy-drill-r2-20261223`
- 基线：`fix/pipeline-deploy-drill-prep-20261223` @ `e142b103`（prep 已结算；其 `origin/main` 基线 `12e81210`）
- 关联：`scripts/pipeline-deploy-drill-rollback-tristate-20261223.py`、`scripts/pipeline-deploy-drill-failfirst-20261223.py`、`scripts/autodeploy-drill-r2-20261222.py`、`docs/autodeploy-drill-r2-20261222.md`
- 边界：**shadow 演练**。不启用自动认领，不部署真实容器，不连接生产 DB，不移动 `main`/`beta`，不打开 `BRIDGE_CRED_PROMOTE`。真实生产两班换班仍为 UNKNOWN。

## 0. 为什么需要这一层

prep 的 fail-first 只证明了“正常坏镜像”这一条路径：gate1=PASS、gate2=FAIL、回滚成功。
它不能证明：

1. 当夹具本身无效（形状门就失败，或坏标记缺失导致深层门也通过）时，演练会**中止而不是继续**；
2. 当回滚**失败**或**无法判定**时，演练不会把结果误报成 PASS。

`deploy-atomic.py` 在“回滚成功”和“回滚失败”两种情况下都返回 rc=1，因此**只看退出码无法区分**。
回滚判定必须读状态文档（`status`/`phase`/`rollback`），并保持三态。

## 1. 回滚判定三态（契约）

`rollback_decision(state, deploy_rc=None)`：

| 判定 | 输入证据 | 含义 | 演练动作 |
|---|---|---|---|
| `PASS` | `status=FAIL` 且 `phase=rolled_back` 且 `rollback.attempted=true` 且 `rollback.ok=true` | 坏镜像被拒绝，回滚恰好一次且成功 | 才允许继续断言 pointer 退回 A、live 恢复 A |
| `FAIL` | `status=FAIL` 且（`phase=rollback_failed` 或 `rollback.attempted=true` 且 `rollback.ok!=true`） | 回滚尝试过但失败，pointer 未退回 | 立即停止并上报；不得重试前进、不得手工把 pointer 推回 B |
| `UNKNOWN` | `status=UNKNOWN` 或 `phase=stopped_unknown` 或 `deploy_rc∈{2,3}`，或状态缺字段/无法判定 | 无法判定回滚结果 | 停止，不前进、不回滚、不重试；保留 `$DRILL_ROOT` |

硬规则：

- `UNKNOWN` 和 `FAIL` **永远不等于 PASS**；缺字段一律落到 `UNKNOWN`，不落到 `PASS`。
- `rc=0` 但没有回滚记录：`UNKNOWN`（不能因为 rc=0 就当作成功）。
- `phase=rollback_failed` 即使 `rollback.ok=true`：`FAIL`（phase 优先，状态自相矛盾时取更坏的一态）。

## 2. 夹具先失败（fail-first 顺序）

在信任任何“成功回滚”之前，先跑应当被拒绝的夹具：

| # | 夹具 | canary 结果 | 判定 | 期望 |
|---|---|---|---|---|
| F1 | 形状无效（缺一个组件，无坏标记） | gate1=FAIL | `FIXTURE_INVALID` | 中止；pointer 不动 |
| F2 | 坏标记缺失（形状完整） | gate1=PASS、gate2=PASS | `CANARY_INEFFECTIVE` | 中止；pointer 不动，绝不前进 |
| F3 | 真实坏镜像 | gate1=PASS、gate2=FAIL | `FAIL_FIRST_OK` | 才允许进入回滚断言 |

另外对判定函数做变异夹具（不依赖部署）：`rc=1` 但 `ok=false`、`rollback_failed` 但 `ok=true`、
`UNKNOWN` 无回滚、`PASS` 但无回滚记录、`rc=1` 缺回滚字段、`rc=3`。
每一个都必须被判定为 `FAIL`/`UNKNOWN`，**没有一个可以是 `PASS`**。

## 3. 真实三态场景

每个场景独立子目录，先跑班次 A 建立 pointer/live，再注入坏镜像：

| 场景 | 注入 | 期望状态文档 | 期望判定 | 额外断言 |
|---|---|---|---|---|
| pass | 无 | `FAIL` / `rolled_back` / rollback ok | `PASS` | pointer=B→A，live=A |
| fail | `DRILL_ROLLBACK_FAULT=fail` | `FAIL` / `rollback_failed` / rollback ok=false | `FAIL` | pointer 未退回，恰好一次尝试 |
| unknown | `DRILL_CANARY_FAULT=unknown` | `UNKNOWN` / `stopped_unknown` | `UNKNOWN` | 没有执行回滚；证据保留 |

三个场景前后都读取 `main`/`beta` 本地与远端 refs，必须完全一致。
故障注入只存在于演练 hook 内（`--internal-hook`），正常部署路径不读取这些变量。

## 4. 验收判据

全部满足才算 PASS：

1. Gate0 五项正向证据齐全（宿主、`/work`、git 仓、broker 远端、磁盘 ≥20 GiB）。
2. 调用环境没有 truthy 的 `PIPELINE_ENABLED` / `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM`。
3. 六个判定变异夹具全部被拒绝，没有一个是 `PASS`。
4. F1/F2 中止、F3 通过；三个夹具前后 pointer 不变。
5. 真实三场景判定恰好是 `{pass: PASS, fail: FAIL, unknown: UNKNOWN}`。
6. `fail` 场景 pointer 未退回且回滚 ok=false；`unknown` 场景没有回滚。
7. 每场景前后 `main`/`beta` 不变；没有生产路径写入；没有凭据值落盘。
8. `auto_claim=False` 贯穿两班；UNKNOWN 不算 PASS。

## 5. 登记面

| 面 | 本次改动 | 理由 |
|---|---|---|
| registry | 无 | 不新增开关；真实演练未做，registry 保持 UNKNOWN |
| env | 无新增生产变量 | 仅演练 hook 读取 `DRILL_CANARY_FAULT`/`DRILL_ROLLBACK_FAULT`；子进程仍显式 `PIPELINE_ENABLED=0`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0` |
| schema | 无迁移 | 复用隔离 SQLite fixture；不连接生产库 |
| 双写面 | 无生产 writer | 只写 `$DRILL_ROOT` 与仓库内文件 |
| 冲突面 | 只动本任务分支 | 不 push 其它分支，不合并 `main`/`beta` |

## 6. 已知限制

- UNKNOWN 场景按契约不执行回滚，因此 apply hook 已写入的候选 pointer 会停在 B；
  该文件只是演练候选，不是被接受的 known-good，判定仍必须是 `UNKNOWN`。
- shadow 演练不能替代真实生产换班；生产演练仍是 UNKNOWN。
