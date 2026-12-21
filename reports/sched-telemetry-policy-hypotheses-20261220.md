# 假设表：动态调度期0（SCHED-TELEMETRY-POLICY）

任务：`fix/sched-telemetry-policy-20261220 SCHED-TELEMETRY-POLICY-DONE`  
口径：只做埋点 + policy 骨架，不改现网调度选路/准入行为。

| 假设 | 现网形态预期 | 先失败验收断言 | 实现后转绿条件 |
|---|---|---|---|
| H1 租约生死/删失埋点缺失 | `bridge.db` schema 最高 V9（V9 已供 supply watermark），只有 `leases`/`lease_transitions`，没有 collect 口径的租约生命周期与删失原因 | `collect-dash -once` 后执行 `bridge db sched-telemetry -db ... -json`；现网未知子命令 / 新表缺失 → FAIL | 新增 V10 表 `sched_lease_lifecycle`，记录 `life_state`（alive/dead）、`born_at_ms`、`died_at_ms`、`death_reason`、`censored`、`censor_reason`、`observed` 时间；一次真实 collect 后有行 |
| H2 端到端补台耗时埋点缺失 | collect 结果仅有 components/leases/sessions/events 四域，没有 drain→replacement ready 的耗时 | CLI 输出的 telemetry 中没有 `sched_replenish_observations` 行，或没有 `trigger_at_ms`/`ready_at_ms`/`duration_ms`/`censor_reason` | 新增 V10 表 `sched_replenish_observations`；drain/death 触发可关联 warm/active 替换租约，有完成耗时；无替换时有 censored/in_progress 与删失原因 |
| H3 policy 配置骨架缺失 | `sched.Policy` 无动态容量/实测熔断入口，`bridge sched` 无 policy 展示子命令 | `bridge sched policy -config ... -json` 现网失败；无 `dynamic.capacity`/`dynamic.breaker` 字段 | `sched.Policy` 增加向后兼容 `dynamic` 段：`capacity=0` 表示不限、`breaker` 按实测样本/失败比例/窗口/冷却配置；`bridge sched policy -json` 可读，旧配置缺省不报错 |
| H4 现网调度行为不应改变 | 期0不改选路/准入门槛 | 相关现有 `internal/sched`、`internal/dashcollect`、`internal/bridgedb` 测试通过 | policy 新字段默认不参与任何 Decide/Admission；只增加埋点与配置骨架 |

先失败记录：2026-12-20 在隔离目录 `/work/bridge-sched-telemetry-2248` 运行
`test/sched_telemetry_policy_acceptance.sh`，现网形态在 H1 新 CLI 处 FAIL（`PRE_RC=2`，stderr `未知 db 子命令 "sched-telemetry"`；见结算报告验收/冒烟节）。

实现前复核发现 beta 基线 schema 最高版本已是 V9（`pool_supply_watermark`），
因此期0埋点按迁移机制追加为 V10（不改 V1..V9 迁移 SQL/checksum）；V9 冻结测试
改为从 v8 夹具迁移到当前版本并逆序回滚 V10→V9→v8 后重放。
