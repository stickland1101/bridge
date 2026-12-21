# Colab 补台/供给闭环审计（P0）

- 任务：`COLAB-SUPPLY-AUDIT-DONE` / lane `d8a8465c`
- 仓库：`bridge`（审计报告）；被审实现：`colab-lab` `harness/rotation*.py` 等
- 分支：`fix/colab-supply-audit-20261220`
- 基线：bridge `main@426434b`；colab-lab `main@3442365`
- 合并目标：`beta`（本报告分支不合并）
- 性质：只读调查，未改任何生产代码；无冒烟（不涉及可执行端/服务）
- 凭据：本报告只写配置键名与代码行号，不记录任何凭据值

## 0. 结论摘要

| 维度 | 结论 |
| --- | --- |
| 是否存在“台数低于 target 就自动补到 target”的闭环 | **部分存在，但不是水位闭环**：补台目标是 `min_serving`，由**启用账号数 N 推导**，不是独立水位；补位是 best-effort，会被限流、退避、fresh STARTING、并行上限、pool STARTING 挡住 |
| 现网 target 台数 | **UNKNOWN**（本次会话没有生产 `rotation.json` / 状态文件；只有代码口径） |
| 现网账号池数量 | **UNKNOWN**（无生产 `state.json`；只有读取路径与配置键名） |
| creates 速率与退避 | 代码常量已实测：全局 8/hr、warm 错峰 1800s、bring-up grace 120s、并行 2、短命退避 120/600/1800/7200s、死亡 120s、账号冷却 60→3600s |
| 503 冷却 | **没有专门的 503 冷却计时器**：503 被归为“不可达”，权重 0 且不计入 serviceable；账号冷却是通用连续失败退避，不区分 503 |
| successor 并行触发 | **有界并行**：grace 120s 后最多 2 条 STARTING（含本轮 CreateLease）；pool 补位/扩容仍每 tick 最多 1 台 |
| 先失败验收草稿 | 4 条断言在现行代码上 **4/4 FAIL**（符合“先失败”预期） |

整体 live 状态判定：**UNKNOWN**（不能把代码默认值当成现网值）。代码行为判定：**PARTIAL**（能补，但不是有保证的水位闭环）。

## 1. Gate0 与环境

| 检查 | 结果 |
| --- | --- |
| `/work` 存在 | 是（`/work/bridge`、`/work/colab-lab`） |
| 机器名不是 `hcss-ecs-47d5` | 是：`3b8378512014` |
| lease | `lease-cred-prod-20261214`，`BRIDGE_CRED_EXPIRES=2026-12-20T11:53:50Z`，未过期（检查时 `2026-12-20T11:09Z`） |
| 磁盘 >20G | 是：`/work` 可用约 97G |
| 隔离目录 | `/work/bridge-supply-audit-d8a8465c`；session tmp `/tmp/lane-d8a8465c` |
| 克隆方式 | broker `insteadOf` 重写到 `code.stickland.top`，非匿名克隆 |

## 2. 证据边界（逐项 UNKNOWN，不整体标 PASS）

本次运行环境**没有生产控制面配置/状态**：`~/.config/bridge`、`~/.config/colab-lab` 不存在；只有 `/tmp/.local/state/colab-lab` 下的 Kaggle 状态。因此以下每一项都是独立 UNKNOWN：

| 序号 | 未知项 | 为什么未知 | 现网应读哪里（键名） |
| --- | --- | --- | --- |
| U1 | 现网可服务机器数 `serviceable` | 无生产状态文件 | `~/.local/state/colab-lab/rotation.json` → `last_plan.pool_state.serviceable` / `capacity.serviceable` |
| U2 | 现网 target `min_serving` | 无生产配置/状态 | `~/.config/colab-lab/rotation.json` → `pool.min_serving`；状态 `capacity.min_serving` |
| U3 | 现网服务上限 `max_serving` | 同上 | 状态 `capacity.max_serving`（= N-1） |
| U4 | 现网启用账号数 N | 无生产 `state.json` | `~/.config/colab-lab/state.json` → `accounts`；映射 `~/.local/state/colab-lab/account-backends.json` |
| U5 | 现网 `stagger_s` | 无生产配置 | `rotation.json` → `stagger_s` |
| U6 | 现网 `max_creates_per_hour` | 无生产配置 | `rotation.json` → 顶层/控制器默认 `max_creates_per_hour` |
| U7 | 现网 `max_parallel_bringups` / `bringup_grace_s` | 无生产配置 | `rotation.json` → 对应键 |
| U8 | 现网近 1h 创建数 `creates_last_hour` | 无生产状态 | 状态 `capacity.creates_last_hour`；由租约存储 `created` 统计（`rotation_controller.py:3459`、`:4492`） |
| U9 | 现网 503/不可达 backend 列表与冷却截止 | 无生产状态、无健康快照 | 状态 `capacity.unreachable`；健康文件 `colab-health.json`（bridge 侧） |
| U10 | 现网 pool 成员数、STARTING 数 | 无生产状态 | 状态 `last_plan` / 租约列表 |

> 结论：**U1–U10 全部 UNKNOWN**。下文的 N=…、target=… 都是**代码口径**或**合成输入 probe**，不是现网观测值。

## 3. 现网测量口径（代码推导，不是现网值）

### 3.1 target 台数

代码：

- `harness/rotation.py:621` `derive_min_serving(N)`
- `harness/rotation.py:640` `max_serving(N) = max(1, N-1)`
- `harness/rotation.py:649` `effective_min_serving(cfg, N)`：显式 `pool.min_serving>0` 时取 `min(explicit, N-1)`；否则自动推导
- `harness/rotation_controller.py:796` 解析 `pool.min_serving`
- `harness/rotation_controller.py:3409` 用**启用账号数** N 和 `pool.min_serving` 计算 floor
- 文档：`docs/LEASE-ROTATION.md:252-259`、`:355-363`

实测 probe（`probe_supply.py`，纯函数）：

```
N= 0 derive_min_serving=0 max_serving=0 effective_min_serving=0
N= 1 derive_min_serving=1 max_serving=1 effective_min_serving=1
N= 2 derive_min_serving=1 max_serving=1 effective_min_serving=1
N= 3 derive_min_serving=2 max_serving=2 effective_min_serving=2
N= 4 derive_min_serving=2 max_serving=3 effective_min_serving=2
N= 5 derive_min_serving=3 max_serving=4 effective_min_serving=3
N= 6 derive_min_serving=3 max_serving=5 effective_min_serving=3
N= 7 derive_min_serving=4 max_serving=6 effective_min_serving=4
N= 8 derive_min_serving=4 max_serving=7 effective_min_serving=4
N= 9 derive_min_serving=5 max_serving=8 effective_min_serving=5
N=10 derive_min_serving=5 max_serving=9 effective_min_serving=5
显式 min_serving=3：N=2 -> 1；N=6 -> 3
```

要点：target 随 N **下降而下降**（N=6→3，N=2→1），且永远不会超过 N-1。**没有独立于账号数的固定水位。**

### 3.2 账号池

- 账号元数据：`harness/scheduler.py:30` `DEFAULT_STATE = config.config_dir()/state.json`；`:238` `StateStore.accounts()`
- 账号 → backend 映射：`harness/rotation_controller.py:355`（`account-backends.json`）
- 凭据位置（只写键名）：`docs/LEASE-ROTATION.md:46` “`state.json` 的 `accounts`、vault 的 `colab/account/<slug>`”
- 人工预备目标（不是运行时水位）：`harness/account_prep.py:91-92` `TARGET_EFFECTIVE_MIN=8`、`TARGET_EFFECTIVE_MAX=9`

现网 N：**UNKNOWN（U4）**。

### 3.3 creates 速率与退避

| 机制 | 常量/配置键 | 证据 |
| --- | --- | --- |
| 全局创建速率 | `DEFAULT_MAX_CREATES_PER_HOUR=8`，`max_creates_per_hour`；只限 warm/pool，active 接班豁免 | `harness/rotation.py:218`、`:520-524`、`:1760` |
| warm 创建错峰 | `DEFAULT_CREATE_STAGGER_S=1800`，`stagger_s`；serviceable=0 时不等待 | `harness/rotation.py:223`、`docs/LEASE-ROTATION.md:374-385` |
| bring-up grace | `DEFAULT_BRINGUP_GRACE_S=120` | `harness/rotation.py:304` |
| 并行 bring-up | `DEFAULT_MAX_PARALLEL_BRINGUPS=2`（含本轮 pending CreateLease） | `harness/rotation.py:308`、`:2034-2039` |
| 死亡退避 | `DEATH_BACKOFF_S=120` | `harness/rotation.py:127` |
| 短命认领退避 | `120,600,1800,7200`；连续 3 次休整 >=7200 | `harness/rotation.py:135-144` |
| 短认领被拒退避 | `DEFAULT_SHORT_CLAIM_BACKOFF_S=900` | `harness/rotation.py:93` |
| 控制器 bring-up 退避 | `BACKOFF_SCHEDULE_S=(60,120,240,480,900)` | `harness/rotation_controller.py:231` |
| 账号失败冷却 | `60*2^(n-1)`，上限 3600s | `harness/scheduler.py:48`、`:146-152` |

现网覆盖值：**UNKNOWN（U5–U8）**。

### 3.4 503 冷却

- `harness/rotation_controller.py:462`：`/v1/health` 的 **503/空响应/拒连都返回 None**，统一叫“不可达”。
- `harness/rotation.py:888` `serviceable_leases`：不可达 backend 被排除，`min_serving` 继续补位。
- `harness/rotation_controller.py:3893`：不可达时代理权重 **0.0**，从 `_active` 摘出。
- `harness/rotation_controller.py:4238`、`:5180`：交接顺序门，防止旧租约先死、新租约被 503 拦住。
- **没有**“503 冷却 N 秒”的独立计时器。账号冷却来自 `scheduler.on_failure` 的通用连续失败退避（不按 HTTP 状态分类）。
- bridge 侧准入冷却：`internal/sched/colab.go:1398-1399` 默认 base 300s，`:1436-1440` 指数增长上限 1h；配置键 `failure_threshold` / `failure_cooldown_s`（`internal/sched/policy.go:125-126`，示例 `docs/colab-scheduling.md:80-81`）。这是 bridge 的会话准入冷却，不是补台冷却。

现网 503 冷却状态：**UNKNOWN（U9）**。

### 3.5 successor 并行触发

| 场景 | 行为 | 证据 |
| --- | --- | --- |
| active fresh STARTING | 整个容量补位 return []，即使 serviceable=0；120s 后才允许并行 | `harness/rotation.py:2065-2071` |
| 并行额度 | `starting + pending_creates < 2`；两条 STARTING 时不再建 | `harness/rotation.py:2034-2039` |
| 卡住的 warm | 超过 grace 仍 STARTING，可在另一账号并行再拉 | `harness/rotation.py:2335-2347` |
| pool 成员失联 | 每 tick 最多补 1 台；只要有任一 pool STARTING 就不补 | `harness/rotation.py:2473-2515` |
| pool 扩容 | 每 tick 最多 1 台；由负载触发，不是 floor 触发；任一 pool STARTING 不扩 | `harness/rotation.py:2655-2735` |
| active 接班 | `role=active` 的 CreateLease 不受 8/hr 限制 | `harness/rotation.py:1760-1778` |

现网并行度覆盖：**UNKNOWN（U7/U10）**。

## 4. 代码地图（供给闭环）

```
账号源 state.json.accounts
  └─ AccountView (enabled/cooldown/backoff/budget/tier/region)
       └─ pick_account (holding=STARTING/ACTIVE/STOPPING 占号)
            └─ rotation.plan
                 ├─ _plan_impl 轮转：bootstrap/failover/promote/drain/stop
                 ├─ _capacity_actions：min_serving 补 warm（每 tick 至多 1）
                 ├─ _apply_pool：pool drain / scale-in / replace-dead / scale-out
                 └─ _apply_create_rate_limit：8/hr，削 warm/pool
                      └─ rotation_controller 执行 + 写 control/状态
```

关键行：`harness/rotation.py:1821`（plan）、`:1981`（容量补位）、`:2735`（pool）、`harness/rotation_controller.py:4466`（capacity 发布）、`:5689`（状态落盘）。

## 5. 假设表

| # | 假设 | 期望 | 实测证据 | 结论 |
| --- | --- | --- | --- | --- |
| H1 | 存在独立于账号数的固定 target 水位 | 水位不随 N 变 | probe P1/P8：N=6→3，N=2→1；`max_serving=N-1` | **FAIL（代码）** |
| H2 | 只要 `serviceable < target`，每个 tick 都会推进补台 | 不被非致命条件挡住 | probe P3/P5/P6@8/P9/P10；验收 A/C/D 均 FAIL | **FAIL（代码）**；现网实际频率 UNKNOWN（U1/U8） |
| H3 | 全灭（serviceable=0）能快速补回 target | 优先、并行、不受限流 | P2 只建 1 条 active；P3 等 120s；P5 上限 2；P6@8 削 warm | **PARTIAL**；实际恢复时长 UNKNOWN |
| H4 | 503 有专门的冷却/重试计时器 | 503 单独分因、单独退避 | `rotation_controller.py:462` 统一归“不可达”；无 503 专用字段；验收 D 死锁 | **FAIL（代码）**；503 是否计入账号失败 UNKNOWN（U9） |
| H5 | successor 可跨账号并行 | 有界并行 | `max_parallel_bringups=2`、grace 120s；pool 仍串行 | **PASS（有界，代码）**；现网覆盖 UNKNOWN（U7） |
| H6 | 8/hr 限制补位但放行 failover | active 豁免 | `_apply_create_rate_limit` 只削非 active | **PASS（代码）**，但正是 H2 的饿死来源 |
| H7 | 短命/死亡/失败有指数退避，避免打爆上游 | 退避递增有上限 | 120→7200、60→900、60→3600 | **PASS（代码）** |
| H8 | 只有一套供给闭环实现 | 单入口 | `supply_policy.py` 另有一套 `replenish_plan`/`BudgetGate`/`S(H)<0.8`，但无任何 harness 生产模块 import；默认 `enabled=False` 影子模式（`harness/supply_policy.py:747`、`reports/supply-dual-source-h3-20261203.md:155`） | **PARTIAL**：实现重复、未接线，存在口径漂移风险 |
| H9 | 机器数是唯一被实证的全灭保护变量 | 由代码/数据证实 | 代码只证明 target 随 N 增长；无法从代码证明“唯一” | **UNKNOWN**（实证结论不在本次证据内） |

> 逐项标注：H1 FAIL、H2 FAIL（现网频率 UNKNOWN）、H3 PARTIAL（恢复时长 UNKNOWN）、H4 FAIL（503 归因 UNKNOWN）、H5 PASS（现网值 UNKNOWN）、H6 PASS、H7 PASS、H8 PARTIAL、H9 UNKNOWN。没有把任何 UNKNOWN 整体写成 PASS。

## 6. Probe 证据（真实执行）

命令：

```
PYTHONPATH=/work/colab-lab/harness python3 /tmp/lane-d8a8465c/probe_supply.py
```

完整输出：

```
== constants ==
DEFAULT_MAX_CREATES_PER_HOUR = 8
DEFAULT_CREATE_STAGGER_S = 1800.0
DEFAULT_MAX_PARALLEL_BRINGUPS = 2
DEFAULT_BRINGUP_GRACE_S = 120.0
SHORT_LIVED_BACKOFF_S = (120.0, 600.0, 1800.0, 7200.0)
SHORT_LIVED_TRIP_COUNT = 3 SHORT_LIVED_REST_MIN_S = 7200.0
DEATH_BACKOFF_S = 120.0 DEFAULT_SHORT_CLAIM_BACKOFF_S = 900.0

== P1 target derivation (pool.min_serving=0 => auto) ==
N= 0 derive_min_serving=0 max_serving=0 effective_min_serving=0
N= 1 derive_min_serving=1 max_serving=1 effective_min_serving=1
N= 2 derive_min_serving=1 max_serving=1 effective_min_serving=1
N= 3 derive_min_serving=2 max_serving=2 effective_min_serving=2
N= 4 derive_min_serving=2 max_serving=3 effective_min_serving=2
N= 5 derive_min_serving=3 max_serving=4 effective_min_serving=3
N= 6 derive_min_serving=3 max_serving=5 effective_min_serving=3
N= 7 derive_min_serving=4 max_serving=6 effective_min_serving=4
N= 8 derive_min_serving=4 max_serving=7 effective_min_serving=4
N= 9 derive_min_serving=5 max_serving=8 effective_min_serving=5
N=10 derive_min_serving=5 max_serving=9 effective_min_serving=5
explicit min_serving=3: N=2 -> 1 N=6 -> 3

== P2 total wipe: N=6, no leases ==
actions: ['CreateLease:active'] | reason: bootstrap first lease

== P3 total wipe + active STARTING fresh (created now-10s) ==
actions: [] | reason: active starting + min_serving unmet 0/3（缺口 3）, 未补位原因: 其他（active 仍在 bootstrap（bring-up 进行中））

== P4 active STARTING aged 121s (> bringup_grace 120s) ==
actions: ['CreateLease:warm'] | reason: active starting + min_serving unmet 0/3（缺口 3）, warm 创建中

== P5 two STARTING leases (parallel cap 2) ==
actions: [] | reason: active starting + min_serving unmet 0/3（缺口 3）, 未补位原因: 其他（active 仍在 bootstrap（bring-up 进行中）） | parallel_ok at 2 starting = False

== P6 healthy active, no warm: creates_last_hour 0 vs 8 ==
creates_last_hour=0 -> ['CreateLease:warm'] | reason: healthy, remaining=21600s + min_serving unmet 1/3（缺口 2）, warm 创建中
creates_last_hour=8 -> ['Alert:create_rate_limited'] | reason: healthy, remaining=21600s + min_serving unmet 1/3（缺口 2）, 未补位原因: rate limited（近 1h 已创建 8/8）

== P7 503/unreachable active: status ACTIVE but backend unreachable ==
serviceable(active, unreachable) = 0
actions: ['CreateLease:warm'] | reason: healthy, remaining=21600s + min_serving unmet 0/3（缺口 3）, warm 创建中

== P8 account loss shrinks target: N=6 -> N=2 ==
floor N=6: 3 floor N=2: 1

== P9 all enabled accounts in cooldown: target unchanged? ==
actions: ['Alert:min_serving_unmet'] | reason: healthy, remaining=21600s + min_serving unmet 1/3（缺口 2）, 未补位原因: backoff（近期失败/冷却中）
pool_state: {'serviceable': 1, 'min_serving': 3, 'gap': 2, 'top_up_blocked': 'backoff', 'top_up_blocked_detail': '近期失败/冷却中'}

== P10 pool lost replacement: one per tick, blocked by STARTING ==
no STARTING -> ['UnassignLease', 'CreateLease:pool'] | reason: pool replace lost
one STARTING -> ['UnassignLease'] | reason: warm ready, active healthy
```

解读（只陈述 probe 事实）：

- P3/P5：0 台可服务时，fresh STARTING 和并行上限仍会让补台停住；不是“水位低就一定补”。
- P6：8/hr 用满时，缺口 2 也只发 `Alert:create_rate_limited`，没有 floor 紧急预留。
- P7：503 的 active 会被算作不可服务，但计划只补 warm，不替换 active；active 仍占着账号。
- P10：一个 pool 成员 STARTING 会阻止另一个**已死** pool 成员的补位。

## 7. 先失败验收脚本草稿

设计口径：验收“台数低于 target 时自动补到 target”的最小不变量，而不是现有实现的行为。脚本位于 `/tmp/lane-d8a8465c/acceptance_supply_closed_loop.py`，全文见附录 B。

真实执行结果（现行代码，预期失败）：

```
FAIL A_rate_cap_does_not_starve_floor: serving=1 target=3 creates=0 blocked=rate_limited actions=['Alert']
FAIL B_configured_target_shrink_surfaced: configured=3 effective=1 pool_state_keys=['gap', 'max_serving', 'min_serving', 'serviceable', 'top_up', 'top_up_blocked', 'top_up_blocked_detail', 'warm_present', 'warm_valid']
FAIL C_dead_pool_member_replaced_despite_other_starting: pool_creates=[] actions=['UnassignLease'] reason=warm ready, active healthy
FAIL D_unreachable_active_does_not_deadlock_supply: serving=0 target=3 actions=['Alert'] blocked=backoff

4 failed: ['A_rate_cap_does_not_starve_floor', 'B_configured_target_shrink_surfaced', 'C_dead_pool_member_replaced_despite_other_starting', 'D_unreachable_active_does_not_deadlock_supply']
exit=1
```

每条断言的意图：

- **A**：缺口存在时，8/hr 不应把 floor 补位削成 0（或必须显式保留紧急额度）。
- **B**：配置 target=3 被 N-1 截成 1 时，必须在 `pool_state`/告警里显式暴露“target 被截断”，不能静默降水位。
- **C**：一个 pool 成员 STARTING 不应阻止另一个已死 pool 成员的补位。
- **D**：active 不可达但仍占号、其他账号都在冷却时，不能只剩一条告警；必须允许复用/替换该槽位。

## 8. 测试实跑

| 套件 | 命令 | 结果 |
| --- | --- | --- |
| colab-lab rotation | `python3 tests/test_rotation.py` | 110 tests, OK |
| colab-lab supply | `python3 tests/test_supply_policy.py` | 43 tests, OK |
| colab-lab parallel pool | `python3 tests/test_parallel_pool.py` | 10 tests, OK |
| colab-lab reachability | `python3 tests/test_rotation_reachability.py` | 11 tests, OK |
| colab-lab controller | `python3 tests/test_rotation_controller.py` | 150 tests, OK（19.67s） |
| colab-lab scheduler | `python3 tests/test_scheduler.py` | 21 tests, OK |
| bridge sched | `go test ./internal/sched/...` | `ok github.com/stickland1101/bridge/internal/sched 8.718s` |

合计 colab-lab 345 个测试通过；bridge `internal/sched` 全部通过。测试通过**不代表**闭环成立：上述缺口没有被现有测试覆盖（验收草稿 4/4 失败）。

## 9. 新问题（本次调查发现）

1. **target 是相对水位，会随账号数下降而静默下降**：`effective_min_serving` 由 N 推导并截到 N-1（`rotation.py:649`），没有“配置 3、实际只剩 1 台”的显式发布。验收 B 失败。
2. **8/hr 限流可以饿死 floor 补位**：`_apply_create_rate_limit` 只豁免 active（`rotation.py:1760-1778`），缺口存在时 warm/pool 仍被删。验收 A 失败。
3. **不可达 active 继续占号，可能让供给死锁**：`HOLDING_STATUSES` 含 ACTIVE（`rotation.py:43`、`:610-611`），`pick_account` 排除占号账号（`:1538`）；其他账号冷却时没有任何 successor。验收 D 失败。
4. **pool 死成员补位被无关的 STARTING 串行化**：`_pool_replace_dead` 只要有任一 pool STARTING 就直接返回（`rotation.py:2473-2515`）。验收 C 失败。
5. **全灭时补台仍受 120s grace + 并行 2 限制**：P2/P3/P5；这是有意的防重复设计，但在“全灭”场景会拉长恢复时间（实际时长 UNKNOWN）。
6. **存在第二套未接线的供给策略**：`harness/supply_policy.py` 的 `replenish_plan` / `BudgetGate` / successor 概率阈值与 `rotation.py` 口径重复，却没有任何 harness 生产模块 import；默认影子模式（`supply_policy.py:747`，`reports/supply-dual-source-h3-20261203.md:155`）。两套 8/hr、两套 floor 口径有漂移风险。

## 10. 结算

- **生产代码改动**：无。只新增本报告 `reports/colab-supply-audit-20261220.md`。
- **测试**：见 §8，colab-lab 345 passed；bridge `go test ./internal/sched/...` ok。
- **冒烟**：无（纯调查，不涉及可执行端/服务）。
- **先失败验收**：4/4 FAIL，退出码 1（这是预期证据，不是回归）。
- **分支/合并**：`fix/colab-supply-audit-20261220`，已推送；合并目标 `beta`，本报告分支不合并；未 push `main`。
- **新问题**：见 §9；已通过 lane_notify 的 milestone 事件登记。
- **凭据**：未记录任何凭据值；只出现配置键名、文件路径与账号 slug 的占位/合成值。
- **live 值**：U1–U10 全部 UNKNOWN，未用代码默认值冒充现网值。

## 附录 A：probe 脚本

```python
#!/usr/bin/env python3
"""Read-only probes of colab-lab supply/rotation decision code.

No network, no credentials, synthetic accounts/leases only.
Run: PYTHONPATH=/work/colab-lab/harness python3 probe_supply.py
"""
from __future__ import annotations

import rotation as rot

NOW = 1_000_000.0
HOUR = 3600.0


def budget(**kw):
    kw.setdefault("max_hours_24h", 8.0)
    kw.setdefault("max_hours_7d", 40.0)
    kw.setdefault("max_starts_24h", 20)
    return rot.Budget(**kw)


def acc(slug, backend, **kw):
    kw.setdefault("budget", budget())
    return rot.AccountView(slug=slug, backend=backend, **kw)


def lease(lid, account, name, *, status=rot.ACTIVE, role=rot.ROLE_ACTIVE, **kw):
    kw.setdefault("created", NOW - 10)
    kw.setdefault("started", NOW - 10)
    return rot.LeaseView(id=lid, account=account, name=name, status=status, role=role, **kw)


def cfg(**kw):
    kw.setdefault("enabled", True)
    kw.setdefault("proactive_reclaim", True)
    kw.setdefault("stagger_s", 0.0)
    return rot.RotationConfig(**kw)


def acts(p):
    return [type(a).__name__ + (":" + getattr(a, "role", "") if hasattr(a, "role") else "") + (
        ":" + getattr(a, "kind", "") if hasattr(a, "kind") else "") for a in p.actions]


print("== constants ==")
print("DEFAULT_MAX_CREATES_PER_HOUR =", rot.DEFAULT_MAX_CREATES_PER_HOUR)
print("DEFAULT_CREATE_STAGGER_S =", rot.DEFAULT_CREATE_STAGGER_S)
print("DEFAULT_MAX_PARALLEL_BRINGUPS =", rot.DEFAULT_MAX_PARALLEL_BRINGUPS)
print("DEFAULT_BRINGUP_GRACE_S =", rot.DEFAULT_BRINGUP_GRACE_S)
print("SHORT_LIVED_BACKOFF_S =", rot.SHORT_LIVED_BACKOFF_S)
print("SHORT_LIVED_TRIP_COUNT =", rot.SHORT_LIVED_TRIP_COUNT, "SHORT_LIVED_REST_MIN_S =", rot.SHORT_LIVED_REST_MIN_S)
print("DEATH_BACKOFF_S =", rot.DEATH_BACKOFF_S, "DEFAULT_SHORT_CLAIM_BACKOFF_S =", rot.DEFAULT_SHORT_CLAIM_BACKOFF_S)

print("\n== P1 target derivation (pool.min_serving=0 => auto) ==")
for n in range(0, 11):
    print(f"N={n:2d} derive_min_serving={rot.derive_min_serving(n)} max_serving={rot.max_serving(n)} "
          f"effective_min_serving={rot.effective_min_serving(cfg(), n)}")
print("explicit min_serving=3: N=2 ->", rot.effective_min_serving(cfg(pool=rot.PoolConfig(min_serving=3)), 2),
      "N=6 ->", rot.effective_min_serving(cfg(pool=rot.PoolConfig(min_serving=3)), 6))

accounts6 = [acc(c, f"colab-{c}") for c in "abcdef"]

print("\n== P2 total wipe: N=6, no leases ==")
p = rot.plan(NOW, cfg(), accounts6, [])
print("actions:", acts(p), "| reason:", p.reason)

print("\n== P3 total wipe + active STARTING fresh (created now-10s) ==")
a = lease("L1", "a", "colab-a", status=rot.STARTING, role=rot.ROLE_ACTIVE)
p = rot.plan(NOW, cfg(), accounts6, [a])
print("actions:", acts(p), "| reason:", p.reason)

print("\n== P4 active STARTING aged 121s (> bringup_grace 120s) ==")
a = lease("L1", "a", "colab-a", status=rot.STARTING, role=rot.ROLE_ACTIVE, created=NOW - 200, started=NOW - 121)
p = rot.plan(NOW, cfg(), accounts6, [a])
print("actions:", acts(p), "| reason:", p.reason)

print("\n== P5 two STARTING leases (parallel cap 2) ==")
a = lease("L1", "a", "colab-a", status=rot.STARTING, role=rot.ROLE_ACTIVE, created=NOW - 200, started=NOW - 121)
b = lease("L2", "b", "colab-b", status=rot.STARTING, role=rot.ROLE_WARM, created=NOW - 200, started=NOW - 121)
p = rot.plan(NOW, cfg(), accounts6, [a, b])
print("actions:", acts(p), "| reason:", p.reason, "| parallel_ok at 2 starting =", 2 < rot.DEFAULT_MAX_PARALLEL_BRINGUPS)

print("\n== P6 healthy active, no warm: creates_last_hour 0 vs 8 ==")
a = lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR)
p0 = rot.plan(NOW, cfg(), accounts6, [a], creates_last_hour=0)
p8 = rot.plan(NOW, cfg(), accounts6, [a], creates_last_hour=8)
print("creates_last_hour=0 ->", acts(p0), "| reason:", p0.reason)
print("creates_last_hour=8 ->", acts(p8), "| reason:", p8.reason)

print("\n== P7 503/unreachable active: status ACTIVE but backend unreachable ==")
a = lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR)
p = rot.plan(NOW, cfg(), accounts6, [a], unreachable_backends={"colab-a"})
print("serviceable(active, unreachable) =", len(rot.serviceable_leases([a], {"colab-a"})))
print("actions:", acts(p), "| reason:", p.reason)

print("\n== P8 account loss shrinks target: N=6 -> N=2 ==")
print("floor N=6:", rot.effective_min_serving(cfg(), 6), "floor N=2:", rot.effective_min_serving(cfg(), 2))

print("\n== P9 all enabled accounts in cooldown: target unchanged? ==")
cool = [acc(c, f"colab-{c}", cooldown_until=NOW + 600, consecutive_failures=3) for c in "abcdef"]
a = lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR)
p = rot.plan(NOW, cfg(), cool, [a])
print("actions:", acts(p), "| reason:", p.reason)
print("pool_state:", {k: p.pool_state.get(k) for k in ("serviceable", "min_serving", "gap", "top_up_blocked", "top_up_blocked_detail")})

print("\n== P10 pool lost replacement: one per tick, blocked by STARTING ==")
base = [
    lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR),
    lease("L2", "b", "colab-b", role=rot.ROLE_WARM, expires_at=NOW + 6 * HOUR),
    lease("L3", "c", "colab-c", role=rot.ROLE_POOL, expires_at=NOW + 6 * HOUR),
    lease("L4", "d", "colab-d", role=rot.ROLE_POOL, expires_at=NOW + 6 * HOUR),
    lease("L5", "e", "colab-e", role=rot.ROLE_POOL, status=rot.LOST, expires_at=None),
]
p = rot.plan(NOW, cfg(pool=rot.PoolConfig(enabled=True)), accounts6, base)
print("no STARTING ->", acts(p), "| reason:", p.reason)
base2 = base + [lease("L6", "f", "colab-f", role=rot.ROLE_POOL, status=rot.STARTING, created=NOW - 10, started=NOW - 10)]
p = rot.plan(NOW, cfg(pool=rot.PoolConfig(enabled=True)), accounts6, base2)
print("one STARTING ->", acts(p), "| reason:", p.reason)
```

## 附录 B：先失败验收脚本草稿

```python
#!/usr/bin/env python3
"""FAIL-FIRST acceptance draft: Colab supply closed loop ("top up to target").

Desired invariant (draft, not yet agreed production behavior):
  when serviceable < target, the planner must keep making progress toward the
  target and must never silently drop the top-up because of a bookkeeping
  limit, a shrunken derived target, or a slot held by an unreachable lease.

This runs against the current colab-lab decision code with synthetic inputs.
On the current code it is EXPECTED TO FAIL (that is the point of fail-first).
No network, no credentials, no production files.
"""
from __future__ import annotations

import sys

import rotation as rot

NOW = 1_000_000.0
HOUR = 3600.0
FAILS: list[str] = []


def budget(**kw):
    kw.setdefault("max_hours_24h", 8.0)
    kw.setdefault("max_hours_7d", 40.0)
    kw.setdefault("max_starts_24h", 20)
    return rot.Budget(**kw)


def acc(slug, backend, **kw):
    kw.setdefault("budget", budget())
    return rot.AccountView(slug=slug, backend=backend, **kw)


def lease(lid, account, name, *, status=rot.ACTIVE, role=rot.ROLE_ACTIVE, **kw):
    kw.setdefault("created", NOW - 10)
    kw.setdefault("started", NOW - 10)
    return rot.LeaseView(id=lid, account=account, name=name, status=status, role=role, **kw)


def cfg(**kw):
    kw.setdefault("enabled", True)
    kw.setdefault("proactive_reclaim", True)
    kw.setdefault("stagger_s", 0.0)
    return rot.RotationConfig(**kw)


def check(name: str, ok: bool, detail: str) -> None:
    print(f"{'PASS' if ok else 'FAIL'} {name}: {detail}")
    if not ok:
        FAILS.append(name)


def creates(plan):
    return [a for a in plan.actions if isinstance(a, rot.CreateLease)]


accounts6 = [acc(c, f"colab-{c}") for c in "abcdef"]

# A. global create rate cap must not starve the floor top-up.
p = rot.plan(
    NOW, cfg(), accounts6,
    [lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR)],
    creates_last_hour=rot.DEFAULT_MAX_CREATES_PER_HOUR,
)
check(
    "A_rate_cap_does_not_starve_floor",
    len(creates(p)) >= 1,
    f"serving={p.pool_state.get('serviceable')} target={p.pool_state.get('min_serving')} "
    f"creates={len(creates(p))} blocked={p.pool_state.get('top_up_blocked')} actions={[type(a).__name__ for a in p.actions]}",
)

# B. a configured target silently capped by account count must be surfaced.
p = rot.plan(
    NOW, cfg(pool=rot.PoolConfig(min_serving=3)),
    [acc("a", "colab-a"), acc("b", "colab-b")],
    [lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR)],
)
surfaced = (
    p.pool_state.get("min_serving") == 3
    or "min_serving_configured" in p.pool_state
    or any(getattr(a, "kind", "") == "target_capped" for a in p.actions)
)
check(
    "B_configured_target_shrink_surfaced",
    surfaced,
    f"configured=3 effective={p.pool_state.get('min_serving')} pool_state_keys={sorted(p.pool_state)}",
)

# C. a dead pool member must be replaceable even while another pool member is STARTING.
base = [
    lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR),
    lease("L2", "b", "colab-b", role=rot.ROLE_WARM, expires_at=NOW + 6 * HOUR),
    lease("L3", "c", "colab-c", role=rot.ROLE_POOL, expires_at=NOW + 6 * HOUR),
    lease("L4", "d", "colab-d", role=rot.ROLE_POOL, expires_at=NOW + 6 * HOUR),
    lease("L5", "e", "colab-e", role=rot.ROLE_POOL, status=rot.LOST, expires_at=None),
    lease("L6", "f", "colab-f", role=rot.ROLE_POOL, status=rot.STARTING, created=NOW - 10, started=NOW - 10),
]
p = rot.plan(NOW, cfg(pool=rot.PoolConfig(enabled=True)), accounts6, base)
check(
    "C_dead_pool_member_replaced_despite_other_starting",
    any(c.role == rot.ROLE_POOL for c in creates(p)),
    f"pool_creates={[c.role for c in creates(p)]} actions={[type(a).__name__ for a in p.actions]} reason={p.reason}",
)

# D. an unreachable active holds its account; with every other account cooling
#    there is no successor at all. A closed loop must reuse/replace that slot.
cool = [acc("a", "colab-a")] + [
    acc(c, f"colab-{c}", cooldown_until=NOW + 600, consecutive_failures=3) for c in "bcdef"
]
p = rot.plan(
    NOW, cfg(), cool,
    [lease("L1", "a", "colab-a", expires_at=NOW + 6 * HOUR)],
    unreachable_backends={"colab-a"},
)
progress = (
    len(creates(p)) >= 1
    or any(isinstance(a, (rot.MarkDraining, rot.StopLease)) for a in p.actions)
)
check(
    "D_unreachable_active_does_not_deadlock_supply",
    progress,
    f"serving={p.pool_state.get('serviceable')} target={p.pool_state.get('min_serving')} "
    f"actions={[type(a).__name__ for a in p.actions]} blocked={p.pool_state.get('top_up_blocked')}",
)

print(f"\n{len(FAILS)} failed: {FAILS}")
sys.exit(1 if FAILS else 0)
```
