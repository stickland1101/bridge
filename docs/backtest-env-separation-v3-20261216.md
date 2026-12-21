# 回测环境与 lane 环境分级隔离（v3）

- 分支：`fix/backtest-env-separation-v3-20261216`
- lane：`lane-backtestenv1248`
- 结算标记：`BACKTEST-ENV-SEPARATION-V3-1248-DONE`
- 基线：最新 `beta` @ `6a4fd551673d55f4dae6d4b76a55704fb2ac9407`
- 状态：Phase 1 可落地实现（文档 + 代码 + 测试）；不部署、不重启、不改控制面配置、不直推 `main`
- 关联：`docs/lane-queue-mvp-20261216.md`、`docs/disk-memory-governance.md`、`docs/lane-notify-inbox.md`、
  参照分支 `fix/backtest-check-gate-post-20261216` @ `b3b9a229f05b45bd54595d661244f834201da75f`

## 1. 背景、诊断与新问题

### 1.1 上一次 v2 与分支现状

任务背景称：5471 的 `fix/backtest-env-separation-20261216` 未推送；v2 `lane-backtestenv1103`
于 12:52 被 rejected（WorkBuddy cancelled/expired）且分支未推送。本轮在最新 `beta` 上重做 v3
前先做了只读核查：

1. `git ls-remote origin` 当前可见：
   - `refs/heads/beta` = `6a4fd551673d55f4dae6d4b76a55704fb2ac9407`
   - `refs/heads/fix/backtest-check-gate-post-20261216` = `b3b9a229f05b45bd54595d661244f834201da75f`
   - `refs/heads/fix/backtest-env-separation-v2-20261216` = `3a79ee61ed3c51d0e12b0d4e29dc8a5896dc92ac`
   - 旧 `fix/backtest-env-separation-20261216` 不存在
2. 因此 **v2 分支实际已出现在远端**（`3a79ee6`），与背景“v2 分支仍未推”不一致；本轮未修改
   或删除 v2/v1 远端分支，只在本 lane 新分支上基于最新 `beta` 重做并吸收 v2 的 Phase 1 设计。
3. 任务提到的 `oss-backtest-env-separation-survey` 在仓库与 `/work` 下均未找到（`find` / `rg`
   无结果），因此本设计以仓库现有 `lanequeue`、`router`、`client`、磁盘/内存治理文档及
   `b3b9a22` 的 check/gate/post 契约为依据，不引用不存在的调研结论。

### 1.2 本 lane 执行 Gate0 记录（操作约束，非代码行为）

- `hostname` = `4e400f66033b`（12 位 hex 不单独作为沙箱判据）。
- 正面核验：`/work` 存在；`/work/bridge` 存在且 `origin` 指向
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（`stickland1101/bridge`）。
- `df -BG /work` 可用 106G（≥20G）。
- 隔离工作目录：`/work/bridge-backtestenv1248-uniq`（git worktree）；
  会话临时目录：`/tmp/lane-backtestenv1248`。
- 远端访问走已配置凭据的 `origin`；仅用 `tree:0` + 单分支 fetch，未使用匿名克隆、
  `--no-filter`、`--unshallow` 或批量 blob 拉取。

## 2. 环境分级定义

| 分级 | 用途 | 队列额度 | 执行端 | 工作区 | 临时目录 | 资源上限 |
| --- | --- | --- | --- | --- | --- | --- |
| `prod` | 生产 lane（默认） | `max_depth`（默认 0=不限，硬上限 512） | `env_tier` 为空或 `prod` | 原 lane 工作区，禁止位于回测根目录 | 沿用现状 | 无 Phase 1 新增上限 |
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

### 3.1 `internal/envsep`

- `Tier`：`prod` / `staging` / `backtest`，空值兼容为 `prod`。
- `Policy`：回测根目录、临时目录根、四类资源上限；支持 `BRIDGE_BACKTEST_*` 环境变量覆盖，非法值回退默认值。
- `ValidateLaneID`：只允许 `[A-Za-z0-9][A-Za-z0-9._-]{0,127}`，拒绝 `..` 与路径分隔符。
- `ValidateWorkspace`：绝对路径、根目录、lane 段、符号链接逃逸检查。
- `BacktestWorkspace` / `SessionTmpDir`：生成规范工作区与 `/tmp/lane-<lane_id>`。
- `LimitsFor`：回测限额解析与超限拒绝；prod/staging 原样返回。
- **与 check/gate/post 对齐（不重复）**：`TierForTaskClass` / `ResolveTier` 仅把
  `b3b9a22` 已定义的 `backtest.check` / `backtest.gate` / `backtest.post` 三个 task class
  映射到 `env_tier=backtest`；`env_tier` 留空时自动落到 backtest，显式写 prod/staging
  则 fail-closed。本包**不**定义阶段、`blocks_merge`、`requires_merged_tree`、候选树、
  digest、`depends_on` 或租约关系模型，这些仍由 `internal/backtest` / 后续 5475 拥有。

### 3.2 `internal/lanequeue`

- 数据库 schema 升级到 **v3**，新增列：
  `env_tier`、`lane_id`、`session_tmp`、`max_mem_mb`、`max_cpu_pct`、`max_disk_mb`、`max_runtime_s`。
- `Open` 自动迁移旧库（`ALTER TABLE ... ADD COLUMN`），旧 ticket 默认 `env_tier=prod`。
- 与参照分支 `b3b9a22` 的 v2 迁移（`task_class` / `depends_on`）**共存**：
  - 本分支不重复声明/接管这两个字段；
  - 迁移只加自己的列；若库已是参照分支 v2 schema，已有 `task_class` 值与票据保留；
  - `schema_version` 仅在当前值 <3 时升到 3，不降级；两分支迁移都为增量式，合入顺序不影响功能。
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
-max-backtest-depth 0             # 回测独立队列深度（0=不限；显式正数生效）
```

`serve` 同样接受 `-max-backtest-depth`，并以 `envsep.PolicyFromEnv()` 构造策略。

## 4. 配额与治理对齐

| 维度 | Phase 1 值 | 说明 |
| --- | --- | --- |
| 回测队列深度 | 默认 0=不限，显式正数才有界（硬上限 64） | 与 prod `max_depth=0`（硬上限 512）完全分开；只有显式超硬上限时 Open 才拒绝 |
| 内存 | 默认 0=不限；显式正数（如 1024MB）才校验 | 不预设估算帽；需要回测预算时由调用方显式声明 |
| CPU | 默认 0=不限；显式正数（如 50%）才校验 | 不预留给同机 lane 的固定比例 |
| 磁盘 | 默认 0=不限；显式正数（如 8192MB）才校验 | Gate0 可用空间仍按外部真限（20G）检查 |
| 运行时长 | 默认 0=不限；显式正数（如 7200s）才设超时 | 不预设固定运行时长帽；超时由显式策略/执行端失败信号处理 |
| 临时目录 | `/tmp/lane-<lane_id>` | 与 Gate 隔离约定一致，便于按 lane 清理 |

> 说明：Phase 1 只做“声明 + 校验 + 透传 + 队列/路由隔离”，不新增 cgroup/namespace 强制。执行端需要按 payload 中的 `max_*` 字段落实硬限制；未落实前，这些字段仍是调度侧的准入契约。

## 5. 测试与验证结果

执行环境：`go version go1.27.5 linux/amd64`，`TMPDIR=/tmp/lane-backtestenv1248`。

```text
$ go test -timeout 120s ./internal/envsep ./internal/lanequeue ./internal/router ./internal/client
ok   github.com/stickland1101/bridge/internal/envsep   0.046s
ok   github.com/stickland1101/bridge/internal/lanequeue 2.090s
ok   github.com/stickland1101/bridge/internal/router    8.293s
ok   github.com/stickland1101/bridge/internal/client    8.588s

$ go test -timeout 120s ./cmd/bridge
ok   github.com/stickland1101/bridge/cmd/bridge 26.900s

$ go build -o /tmp/lane-backtestenv1248/bridge ./cmd/bridge
exit 0（生成 25,605,778 字节二进制）
```

覆盖点：

- 分级解析、非法 lane id、工作区根目录/lane 段/路径穿越/符号链接逃逸。
- `/tmp/lane-<lane_id>` 生成；prod 不改变临时目录。
- 回测限额默认值、下调、超限拒绝；prod 不受限。
- v1 → v3 数据库迁移保留旧 ticket；v2（参照分支 task_class/depends_on）库升级后旧票据与 `task_class` 保留、版本升到 3。
- 回测队列额度与 prod 额度互不占用。
- 回测无后端时跳过该分级，prod 继续派发。
- 回测字段（tier/lane/tmp/limits）进入 dispatch Request 与 HTTP payload。
- router 按 `env_tier` 精确匹配，prod/staging/backtest 互不串用。
- `backtest.check/gate/post` 的 tier 对齐、冲突 fail-closed、非 backtest task class 不受影响。

> 备注：首次使用全新空 `GOCACHE` 时 `modernc.org/sqlite/lib` 冷编译超过 120s 超时；改用环境预热的
> 默认 `GOCACHE`（仍隔离 `TMPDIR`）后上述测试/构建均通过。这是编译缓存问题，非代码缺陷。

## 6. 兼容性与回滚

- `env_tier` 为空一律按 `prod` 处理；旧 `backends.json`、旧 ticket、旧调用方行为不变。
- 数据库迁移只加列、不删列；不覆盖参照分支 v2 的列与值。
- 回滚分支：直接回退本分支提交；已入队的回测 ticket 可 `laneq cancel`，无需改库。
- 不修改部署、控制面配置、`main` 分支，不重启服务。

## 7. 未纳入 Phase 1 / 后续

1. 执行端 cgroup/namespace 强制与磁盘配额（Phase 2，需要执行端配合）。
2. 回测结果归档与自动清理策略（当前依赖 `/tmp/lane-*` 与既有磁盘治理）。
3. 按 backend 维度的回测并发上限（当前复用 `MaxConcurrent`/`Slot.Free`）。
4. 与 `b3b9a22` 合并后的队列字段联通：由 `internal/backtest` 产出的 `EnqueueRequest` 应调用
   `envsep.ResolveTier(envTier, task_class)` 决定 tier；本分支已提供该适配入口，未复制其候选树/语义实现。
5. `oss-backtest-env-separation-survey` 若后续进入仓库，应补充其结论与本设计的差异对照。

## 8. 新问题（结算）

1. **v2 远端分支实际存在**：`refs/heads/fix/backtest-env-separation-v2-20261216` @
   `3a79ee61ed3c51d0e12b0d4e29dc8a5896dc92ac`，与背景“v2 分支仍未推”不一致；未删除/改写，
   仅记录并按最新 `beta` 重做 v3。
2. **旧分支仍未出现**：`fix/backtest-env-separation-20261216` 在远端不存在；无法从现有仓库确认
   当时漏推原因。
3. **调研文档缺失**：`oss-backtest-env-separation-survey` 在仓库与 `/work` 下均不存在。
4. **schema 版本协调**：参照分支占用 v2（`task_class`/`depends_on`），本分支以 v3 增量加列并
   保留参照分支列/值；后续合并时建议保持两套增量迁移与 `schema_version` 取最大值（已加共存测试）。
