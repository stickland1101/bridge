# P3-H2 广义成本派发（影子模式）报告

- 分支：`feat/generalized-cost-dispatch-20261203`（分支-only，未合 main、未部署、未本地打包）
- 基线：`origin/main` = `74fbe58`（含 leased-runtime `514724f`、sync 修复 `9612f4c` 为祖先）
- 内容提交：`f8e32b9`（实现）、`db26f34`（单测）、本报告提交
- 冲突定案（按提示词）：报告文件名以本派 `reports/generalized-cost-dispatch-h2-20261203.md` 为准；
  原任务要求的 `reports/generalized-cost-dispatch-20261203.md` 作为同内容指针另存，避免遗漏。
  marker 定案用本派提示词的 `H2-COST-DISPATCH-DONE`（原任务 marker 见文末备注）。

## 1. 目标与口径

目标指标是**会话有效运行**（有效分钟吞吐、完成率、有效启动延迟、中断损失），不是租约存活本身。
现行池打分 `free_sessions/(1+load_per_cpu)` 只按「空闲槽位 / 负载」排序，看不见租约存活危害、
迁移/冷启动代价与档位/供给权重。本派把它泛化为以「期望有效分钟」为口径的广义成本。

## 2. 成本公式

```
期望有效分钟 ≈ 剩余期望存活（危害率倒数封顶）× 可用会话槽位
成本 = τ + 排队 + 危害惩罚 + 冷启动惩罚 − 打包奖励 − 存活增益
score = max(0, 存活增益 − (τ + 排队 + 危害惩罚 + 冷启动惩罚 − 打包奖励))
        × tier_weight × provider_weight
```

分项定义（`internal/sched/costdispatch.go`）：

| 分项 | 公式/取值 | 说明 |
|---|---|---|
| 存活增益 `SurvivalGain` | `min(1/λ, 租约剩余分钟) × slots` | 期望有效分钟，等于 `ExpectedEffectiveMin` |
| `τ` `TauCost` | colab 1.0min、modelscope 168s、kaggle 占位同 colab | 启动/往返基准 |
| 排队 `QueueCost` | `load1/cpu` | 沿用现行分母语义 |
| 危害惩罚 `HazardPenalty` | 1.2min | 一次期望中断的未检查点损失中位 |
| 冷启动 `ColdStartPenalty` | `Sessions==0` 时 0.5min | 会话冷才付 |
| 打包奖励 `PackReward` | `0.2 × Sessions` | 已承载会话越多越省冷启动 |
| 槽位 `slots` | `MaxSessions-Sessions-inflight` 或 `FreeSessions-inflight` | 与现行 free 口径一致 |

危害率 λ（`leaseHazard`，判定顺序即 H1 复验 V5 硬约束#1）：

1. `busy && age ≥ 45min` → `λ=0.0015/min`，`Guardrailed=true`（受护栏保护，绝不按空闲危害降权）；
2. `age ≥ 15min` → `λ=0.0015/min`（长寿段）；
3. `busy`（未过 15min）→ `λ=1/226.7`；
4. 其余（空闲短命）→ `λ=1/6.1`（最重降权）。

## 3. 常数出处（命名常数 + 注释，不跨仓 import）

镜像 colab-lab H1 租约存活复验 `lease_params` 常数（两仓独立演进，漂移由本报告对账）：

| 常数 | 值 | 出处 |
|---|---|---|
| `hazardIdleMedianMin` | 6.1 min | H1：空闲租约 KM 存活中位 |
| `hazardBusyMedianMin` | 226.7 min | H1：忙碌租约 KM 存活中位 |
| `hazardSurvivorPerMin` | 0.0015 /min | H1：活过 15min 后危害率点估计 |
| `survivorAgeMin` | 15 min | H1 长寿段阈值 |
| `uncheckpointedLossMin` | 1.2 min | H1：未检查点中断损失中位 |
| `busyGuardrailMin` | 45 min | H1 复验 V5 硬约束#1 忙碌护栏 |
| `tauModelScopeMin` | 168s | H1 τ 字段（modelscope） |

档位/供给权重：`tierWeight` T1=1.0 / T2=0.85 / T3=0.6 / T4=0.3，缺失/未知=1.0；
`providerWeightShadow` 影子模式统一取 1.0（colab 基线）；`providerWeightTable` 保留
kaggle=0.9 / modelscope=0.8 预留常数（仅对照，不生效），因此不会把 Kaggle/魔搭权重带进 Colab floor。

## 4. 硬约束#1 落点

`leaseHazard()` 的 1 号分支：`busy && age ≥ busyGuardrailMin(45min)` 直接返回长寿段危害率并置
`Guardrailed=true`。单测 `TestCostGuardrailBusyLongNotDemoted` 断言：忙碌长活 `guardrailed=true`、
`hazard==0.0015`、空闲短命危害更高、且空闲短命 `score` 低于忙碌长活。
`TestCostLowerHazardWinsSameLoad` 断言同负载下危害低者优先。

## 5. 影子开关与准入门控不变

- 开关：`poolDecide` 仅在 `Floor.IncludeLeasedPools()`（`floor.include_leased_pools=true`）时
  计算 `costScore` 并以其 `Score` 排序；默认关时仍走 `poolScore`，`cost` 分项不填充。
- 准入门控、拒绝字符串、启用门语义**一字未改**：`colabAdmission` / `poolDecide` 的准入与
  `poolBestReason` 文案均未改动；`ServiceableCount` 未改动（Kaggle/魔搭仍不计入 Colab floor）。
- 默认路径打分不变的单测：`TestCostShadowDisabledScoreEqualsOld`（`Score==OldScore` 且
  `OldScore==poolScore`）、`TestPoolDecideShadowOffOrderUnchanged`（逐台 `score==poolScore`、
  `cost` 未填充、排序与现行一致）。

## 6. 接线点

| 文件 | 改动 |
|---|---|
| `internal/sched/costdispatch.go` | 新增：常数、`CostBreakdown`、`costScore`、`leaseHazard`、`tierWeight`、`providerWeightShadow`、`CostBreakdownFor` |
| `internal/sched/decide.go` | `Candidate` 增 `Tier`、`LeaseStartedAt`（additive） |
| `internal/sched/colab_pool.go` | `poolDecide` 开关分支；`poolScored.cost` |
| `internal/executor/policy.go` | `Policy.Tier`（可选、向后兼容，缺失不报错） |
| `cmd/bridge/schedwire.go` | `buildSchedCandidates` 读 `executors/*.json` 的 `tier`；`LeaseStartedAt` |
| `internal/preflight/preflight.go` | 池候选 `leaseCandidate` 读 `tier`/`started` |
| `cmd/bridge/sched.go` | `sched why` 输出 `cost[shadow|shadow-off]` 新旧分数与成本分项 |

## 7. 影子对照日志（sched why 样例）

```
backend colab-a   ok=true sessions=3/10 ... kind=colab
        colab runtime=colab id=lease-a lease=active expires=... remaining=178m admit=true ...
        cost[shadow-off]: old_score=7.5000 new_score=1078.2000 hazard=0.00150/min eff_min=1080.00 tau=1.00 queue=0.200 hazard_pen=1.20 cold=0.00 pack=0.60 tier_w=1.00(T1) provider_w=1.00 guardrail=true age=60.0m slots=6
```

（`shadow-off` 仅预览，不影响决策；`floor.include_leased_pools=true` 时为 `shadow` 并参与排序。）

## 8. 测试数字（双侧对比）

| 口径 | 命令 | 结果 |
|---|---|---|
| 基线 `74fbe58` | `go build ./...` | 绿 |
| 基线 `74fbe58` | `go test ./... -count=1` | **47 ok / 0 FAIL**，rc=0 |
| 分支 `db26f34` | `go build ./...` | 绿 |
| 分支 `db26f34` | `go test ./... -count=1`（run1） | 46 ok / 1 FAIL（见下 flaky） |
| 分支 `db26f34` | `go test ./... -count=1`（run2） | **47 ok / 0 FAIL**，rc=0 |

新增单测 11 个（`internal/sched/costdispatch_test.go`）全过：
`TestCostTierWeightFallback`、`TestCostProviderWeightShadowReserved`、`TestCostTauByProvider`、
`TestCostScoreBreakdown`、`TestCostColdStartAndPack`、`TestCostGuardrailBusyLongNotDemoted`、
`TestCostLowerHazardWinsSameLoad`、`TestCostShadowDisabledScoreEqualsOld`、
`TestPoolDecideShadowOffOrderUnchanged`、`TestPoolDecideShadowOnUsesCostOrder`、`TestCostBreakdownForPure`。

**Flaky 定性**：run1 的唯一失败 `internal/sessionclient/TestPumpSurvivesRepeatedDisconnects`
（60ms 周期断连 + 12000 行的时序敏感用例，本派未改动该包）。单独 `-run` 重跑 3 次全绿，
全量 run2 47/0 绿 → 判定为并行负载下的偶发 flaky，非本派引入的回归。失败集与基线差异 = 0（稳定口径）。

## 9. 未做/边界

- 未改 `sched.json` 生产值、未部署、未本地打包；只推分支。
- `provider_weight` 的 kaggle/modelscope 常数仅预留，影子模式不生效（不进入 Colab floor）。
- 未做跨仓 import，常数在 bridge 侧以命名常数复刻。

---

H2-COST-DISPATCH-DONE
