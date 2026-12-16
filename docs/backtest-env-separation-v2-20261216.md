# 回测环境与 lane 环境分层隔离（v2）

- 分支：`fix/backtest-env-separation-v2-20261216`
- lane：`lane-backtestenv1103`
- 基线：`beta` @ `2e4202e1fd154d302cb239b836c54aece5efdc81`
- 状态：Phase 1 可落地实现（文档 + 代码 + 测试）
- 关联：`docs/lane-queue-mvp-20261216.md`、`docs/disk-memory-governance.md`、`docs/lane-notify-inbox.md`

## 1. 背景与上次未推送的诊断

上一轮 `fix/backtest-env-separation-20261216`（session 5471）已结算，但远端始终没有该分支。本轮在写代码前先做了只读诊断：

1. 在所有 `/work` 工作树中执行 `git ls-remote origin 'refs/heads/fix/backtest-env-separation*' 'refs/heads/beta'`：远端只有 `beta`，没有 `fix/backtest-env-separation-20261216`。
2. 在所有工作树中检索本地分支、worktree、reflog、stash、`*.md/json/log`：没有该分支的残留提交或报告。
3. 原会话记录无法读取：codeg MCP broker 返回 `broker round-trip failed: No such file or directory (os error 2)`，因此无法确认当时是漏推、推送失败还是分支被清理。

**结论**：可确认“远端没有该分支、本地也没有可恢复残留”，但无法还原当时未推送的直接原因。本轮不尝试恢复旧分支，而是在最新 `beta` 上重做，并在结算前用 `ls-remote` 验证推送结果。

另外，任务提到的 `oss-backtest-env-separation-survey` 在当前仓库中不存在：

```
find /work -iname '*backtest*survey*' -o -iname '*survey*'
# 无结果
grep -ri 'backtest-env-separation-survey' /work 2>/dev/null
# 无结果
```

因此本文的分层设计以仓库现有 `lanequeue`、`router`、`sched`、磁盘/内存治理文档为依据，未引用不存在的外部调研结论。

## 2. 环境分级定义

| 分级 | 用途 | 队列额度 | 执行端 | 工作区 | 临时目录 | 资源上限 |
| --- | --- | --- | --- | --- | --- | --- |
| `prod` | 生产 lane（默认） | `max_depth`（默认 26） | `env_tier` 为空或 `prod` | 原 lane 工作区，禁止位于回测根目录 | 沿用现状 | 无 Phase 1 新增上限 |
| `staging` | 预发布验证 | 与 prod 共用 lane 额度 | `env_tier=staging` | 独立 staging 工作区，禁止位于回测根目录 | 沿用现状 | 无 Phase 1 新增上限 |
| `backtest` | 回测、基准、一次性验证 | 独立 `max_backtest_depth`（默认 4，硬上限 64） | 必须显式 `env_tier=backtest` | 必须在 `/work/backtest/<lane_id>/...` | `/tmp/lane-<lane_id>/` | 内存 1024MB、CPU 50%、磁盘 8192MB、运行 7200s（可按请求下调，不可上调） |

核心规则：

1. **额度隔离**：backtest 排队数只计入 backtest 额度，不消耗 prod/staging 的 `Slot`/队列深度；反之 prod 排队也不会挤占 backtest 额度。
2. **执行端隔离**：`router.CandidatesFor` 只返回与请求 `env_tier` 相同的后端。普通 lane 不会选中回测后端，回测也不会占用普通 lane 的会话槽位。
3. **工作区隔离**：回测工作区必须位于专用根目录，且首层路径必须等于 `lane_id`；prod/staging 禁止使用回测根目录。路径穿越与符号链接逃逸都会被拒绝。
4. **临时目录隔离**：回测 ticket 固定带 `session_tmp=/tmp/lane-<lane_id>`，避免多个 lane 共享 `/tmp` 下的同名产物。
5. **资源配额 fail-closed**：回测请求的 `est_mb` 超过内存上限直接拒绝；未声明的维度按上限封顶；不允许通过请求把上限调高。
6. **队头不阻塞**：某个分级没有可用后端时，调度器跳过该分级继续处理其他分级，而不是让高优先级回测把 prod 堵死。

## 3. Phase 1 实现

### 3.1 新增 `internal/envsep`

- `Tier`：`prod` / `staging` / `backtest`，空值兼容为 `prod`。
- `Policy`：回测根目录、临时目录根、四类资源上限；支持 `BRIDGE_BACKTEST_*` 环境变量覆盖，非法值回退默认值。
- `ValidateLaneID`：只允许 `[A-Za-z0-9][A-Za-z0-9._-]{0,127}`，拒绝 `..` 与路径分隔符。
- `ValidateWorkspace`：绝对路径、根目录、lane 段、符号链接逃逸检查。
- `BacktestWorkspace` / `SessionTmpDir`：生成规范工作区与 `/tmp/lane-<lane_id>`。
- `LimitsFor`：回测限额解析与超限拒绝；prod/staging 原样返回。

### 3.2 `internal/lanequeue`

- 数据库 schema 升级到 v2，新增列：
  `env_tier`、`lane_id`、`session_tmp`、`max_mem_mb`、`max_cpu_pct`、`max_disk_mb`、`max_runtime_s`。
- `Open` 自动迁移 v1 数据库（`ALTER TABLE ... ADD COLUMN`），旧 ticket 默认 `env_tier=prod`。
- `EnqueueRequest` 新增 `EnvTier`、`LaneID`；`Ticket`/`Request`/HTTP payload 透传分层与资源字段。
- 入队时完成分级解析、工作区校验、`est_mb` 上限校验、临时目录与限额计算。
- `QueueFullError` 带 `Tier`，错误信息区分 `prod`/`backtest` 额度。
- `Stats` 新增 `backtest_queued`、`backtest_depth`、`max_backtest_depth`；原 `depth` 只统计非回测排队。
- `PeekNextExcluding` + Engine 的 `blockedTiers`：无容量分级被跳过，不阻塞其他分级。
- Engine 认领后再次比对 `EnvTier`/`LaneID`，防止 Peek 与 Claim 之间 ticket 被替换。

### 3.3 `internal/router` 与 `internal/client`

- `client.Backend` 新增 `env_tier`（空=prod）。
- `router.Request` 新增 `EnvTier`；`CandidatesFor` 在健康/容量过滤前先做分级过滤。
- `RouterCapacity` 把 ticket 的 `EnvTier` 传入路由请求，回测只查询回测后端容量。

### 3.4 CLI

`bridge laneq` 新增：

```
-env-tier prod|staging|backtest   # 默认 $BRIDGE_ENV_TIER 或 prod
-lane-id ID                       # backtest 必填；默认 $BRIDGE_LANE_ID
-max-backtest-depth 4             # 回测独立队列深度
```

`serve` 同样接受 `-max-backtest-depth`，并以 `envsep.PolicyFromEnv()` 构造策略。

## 4. 配额与治理对齐

| 维度 | Phase 1 值 | 说明 |
| --- | --- | --- |
| 回测队列深度 | 默认 4，硬上限 64 | 与 prod `max_depth=26` 完全分开；`max-backtest-depth` 超过硬上限时 Open 会拒绝 |
| 内存 | 1024MB/回测任务 | 低于常见 lane 的构建峰值，避免与 `sched` 的 `mem_profile` 争抢；`est_mb` 超限拒绝 |
| CPU | 50% | 给同机 lane 留出余量 |
| 磁盘 | 8192MB/回测任务 | 高于 `disk-memory-governance` 的 8GiB critical 阈值，但要求回测前预检可用空间 ≥20G；清理仍走既有低风险策略 |
| 运行时长 | 7200s | 超时由执行端/调度侧终止，防止回测长期占用 |
| 临时目录 | `/tmp/lane-<lane_id>` | 与 Gate 隔离约定一致，便于按 lane 清理 |

> 说明：Phase 1 只做“声明 + 校验 + 透传 + 队列/路由隔离”，不新增 cgroup/namespace 强制。执行端需要按 payload 中的 `max_*` 字段落实硬限制；未落实前，这些字段仍是调度侧的准入契约。

## 5. 测试与验证

```bash
go vet ./...
```

覆盖点：

- 分级解析、非法 lane id、工作区根目录/lane 段/路径穿越/符号链接逃逸。
- `/tmp/lane-<lane_id>` 生成；prod 不改变临时目录。
- 回测限额默认值、下调、超限拒绝；prod 不受限。
- v1 → v2 数据库迁移保留旧 ticket。
- 回测队列额度与 prod 额度互不占用。
- 回测无后端时跳过该分级，prod 继续派发。
- 回测字段（tier/lane/tmp/limits）进入 dispatch Request 与 HTTP payload。
- router 按 `env_tier` 精确匹配，prod/staging/backtest 互不串用。

## 6. 兼容性与回滚

- `env_tier` 为空一律按 `prod` 处理；旧 `backends.json`、旧 ticket、旧调用方行为不变。
- 数据库迁移只加列、不删列；回滚到旧二进制时旧代码会忽略新列（但旧代码不会写这些列）。
- 回滚分支：直接回退本分支提交；已入队的回测 ticket 可 `laneq cancel`，无需改库。
- 不修改部署、控制面配置、`main` 分支，不重启服务。

## 7. 未纳入 Phase 1 / 后续

1. 执行端 cgroup/namespace 强制与磁盘配额（Phase 2，需要执行端配合）。
2. 回测结果归档与自动清理策略（当前依赖 `/tmp/lane-*` 与既有磁盘治理）。
3. 按 backend 维度的回测并发上限（当前复用 `MaxConcurrent`/`Slot.Free`）。
4. `oss-backtest-env-separation-survey` 若后续进入仓库，应补充其结论与本设计的差异对照。

## 8. 新问题

1. codeg MCP broker 不可用：`get_session_info(5471)` 与 `check_user_feedback` 均返回 `broker round-trip failed: No such file or directory (os error 2)`，导致无法读取上一轮会话，未推送原因只能部分诊断。
2. 上一轮分支 `fix/backtest-env-separation-20261216` 远端不存在，且所有本地工作树无分支/reflog/stash/报告残留；无法确认漏推的直接原因。
3. 任务引用的 `oss-backtest-env-separation-survey` 在仓库中不存在，本设计未引用该调研。
