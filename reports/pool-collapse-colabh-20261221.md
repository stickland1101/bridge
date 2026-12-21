# POOL-COLLAPSE-COLABH-20261221

- Marker: `POOL-COLLAPSE-COLABH-DONE`
- repo: `bridge`
- 分支: `fix/pool-collapse-colabh-20261221`（仅推本分支，未推 `main`/`beta`）
- 基线: `53f7c50`（Merge pull request #51 from stickland1101/beta）
- 隔离 clone: `/tmp/lane-poolh-2133/repo`
- 性质: **只读调查 / 仅报告与先失败验收脚本分支；未改生产代码、未部署、无线上冒烟。**
  可执行验收脚本已真实运行并附原始 rc（见下）。

## 0. 结论边界与现场证据可得性

**本主机没有本次事故的线上证据**，以下事实为已核对：

- 事故 traces（`7581, 7598, 7601, 7602, 7604, 7606, 7607, 7609`）在
  `/work/bridge/reports`、`/work/colab-lab`、`/tmp/bridge-serve.log` 中均无匹配；
  `colab-h` / `colab5` / `kaggle3` 在 `/work/bridge/reports`、`/work/colab-lab` 中也没有
  本次事故的运行记录。
- 本机 `~/.local/state/bridge` 不存在：没有挂起登记目录 `suspend/`、没有 lane-inbox 状态，
  无法核对 8 条 trace 是否登记过 suspend、是否写过 `MIGRATE-INBOX-BLOCKED`。
- 本机存在的 `/work/.executor/{evidence.json,state.json,executor.snapshot.json}` 只是
  executor units 安装证据（codex 2.12.0 / pi 1.8.0，3 units），**不是事故日志或调度状态**。
- 因现场日志缺失，以下根因是**代码路径 + 可复现夹具**支撑的假设表；与线上事件对应的部分
  明确标 `UNKNOWN`，不把推断写成观察事实。

## 1. 假设表（回答问题 1/2/3）

| # | 问题 | 假设/机制 | 代码/探针证据 | 状态 |
|---|------|-----------|---------------|------|
| H1 | Q1 为什么绑定都落在 `colab-h` | `poolScoreAt` 乘 `leasePreference`：已有会话 ×1.05、租约年龄 ≥900s ×1.15，而新租约空闲（<900s 且 sessions=0）×0.8。等容量下老/忙租约对 fresh idle 有约 **1.51 倍** 优势；首次落地后“在用”加成持续，后续派发继续选 `colab-h`，形成富者愈富的池塌缩。 | `internal/sched/colab_pool.go:974-1030`；既有单测 `TestPoolScorePrefersStableAndBusyLeases` 明确断言此偏好；验收 F2P-2/F2P-3：equity 健康下连续两次 `Choose`（按契约 bind 后释放 inflight）都选 `colab-h`，fresh `colab5` 两次都没被选中。 | **高置信机制**（代码确定）；是否正是 8 条 trace 的主因需线上日志确认，标 `UNKNOWN` |
| H2 | Q1 为什么 `colab5`/`kaggle3` 没被纳入候选 | 池候选只来自：租约文件里 `status∈{active,starting}`、未过期、未 degraded、未 draining 的租约，并且 `executors/*.json` 有**同名**且**独占 listen 端口**的策略。共享端口或缺少同名策略时 `leasedPoolTarget` 直探为空 → 返回 `decided=false` 回退采样单租约；其他租约对选路不可见。另 `migrationLeaseDead`/`preflight` 会把 `ExecutorDead` 标记为死的租约直接剔除，即使租约文件仍写 active。 | `internal/preflight/preflight.go:1060-1185`（`portCount[port] > 1` 跳过直探；`ExecutorDead` 拒绝；无直探结果回退）；`internal/sched/colab_pool.go:514`（`LiveLeasesForPoolKind` 硬过滤）；`cmd/acp-remote/migrate.go:327`（`migrationLeaseDead` 拒绝 dead mark/expired/degraded/draining）。验收 PROBE-2 通过：共享端口夹具下只回退采样到 `colab-h`，`colab5` 不出现。 | **高置信机制**；`colab5`/`kaggle3` 是否实际缺租约/缺策略/共享端口/带 dead mark 为 `UNKNOWN` |
| H3 | Q3 tier 顺序是否使 `kaggle3` 永不接管 | 自动路由严格按 `resident > colab > kaggle` 排序（`preflight.Choose` 经 `sched.RuntimeTierRank`），所以只要 colab 池仍有**任一**准入通过者，就不会选 kaggle；但 colab 全被拒绝时会继续处理 kaggle 行。 | `internal/preflight/preflight.go:648,716,826-837`；验收 PROBE-1 通过：`colab-h` 饱和（10/10）时真实 `Choose` 正确跨 tier 选中 `kaggle3`。 | **排除“tier 顺序单独导致永不接管”**；若 colab 还有一台“假可用”的 `colab5`，确实会继续优先于 kaggle（设计行为，非 bug） |
| H4 | Q2 10m 预算耗尽却未挂起（主因候选 A） | `migrationConfigFromEnv` 先取 `total`（默认/配置 10m）再 `suspendCap = noAltSuspendTTL()`。当部署未显式配 `BRIDGE_SESSION_SUSPEND_TTL`、只配了旧 `BRIDGE_SESSION_MIGRATE_BUDGET=10m` 时，`noAltSuspendTTL()` 按旧兼容优先级回落到 **10m**，随后 `if suspendCap < total { suspendCap = total }` 仍是 10m。`migrateSessionRound` 里 `suspendDeadline = start + suspendCap` 与 `attemptDeadline = start + total` 相等，`if !suspendDeadline.After(attemptDeadline) { suspendDeadline = attemptDeadline }`，挂起放宽条件 `suspendDeadline.After(deadline)` 恒假 → 永不进入挂起/登记，10m 到点直接 exhausted。 | `cmd/acp-remote/migrate.go:138-180,921-928,1120,1405`；`cmd/acp-remote/noalt_suspend.go:53-94`；验收 F2P-1 失败原文：`suspendCap=10m0s collapsed to attempt budget total=10m0s; want default 2h0m0s suspend window`。 | **确定性代码缺陷**（夹具已复现）；线上事故机器是否缺 `SUSPEND_TTL` 环境变量为 `UNKNOWN`，但能完整解释“10m 到点未挂起即终止” |
| H5 | Q2 不挂起的另一条路径（候选 B） | `noAltCooldownUnwaitable(why)` 只匹配中文子串 `"冷却等不起"` / `"冷却没有随等待缩短"`。当选路原因命中它时直接 `break`（不进入挂起）；若有 `ledger.thaw` 则先 `MIGRATE-TERMINAL-BACKOFF` 睡眠到全池解冻点并重置一轮 10m 预算（`tryTerminalResume`，有次数上限），因此墙钟可能超过 10m 到 10–15m 后 exhausted。 | `cmd/acp-remote/migrate.go:1009-1037,1100-1120,1546-1557`；既有 `migrate_migcool0019_test.go`/`migrationPoolRunner` 锁定该冷却终局语义。 | **高置信补齐机制**；事故是否走了 terminal-backoff + rearm 需线上 `MIGRATE-TERMINAL-BACKOFF/MIGRATE-TERMINAL` 日志证实，`UNKNOWN` |
| H6 | Q2/Q3 并发失败风暴放大冷却 | 8（或 19:30 的 17）条 lane 共享 `colab-health.json`。迁移/恢复失败调用 `NoteRemoteFailureFor(name, instanceID, reason)`（`migrationTargetName` 取真实租约名），连续失败 ≥2 后按 `baseCooldownS=300s` 指数退避写入全局健康；并发 lane 同时失败使失败数叠加、冷却时间拉长；随后所有 lane 同时看到全池冷却/无替代，既不能绑 `colab-h`，也不会自动扩散到未被纳入候选的执行端。 | `cmd/acp-remote/migrate.go:941,926` 源失败记账、`:1482` 目标 load 失败记账；`internal/sched/colab.go:1404-1465,1624`；`internal/sched/overflow.go`；`docs/colab-scheduling.md` admission 表。 | **高置信机制**；与 19:30 “17 lanes 同形全死”吻合，但线上计数无日志，具体 failures/cooldown 值 `UNKNOWN` |
| H7 | 轨迹显示 `auth_required` 但代码应产出 `migration_exhausted` | 当前代码对 exhausted 走 `surfaceFatalExhausted` 带 `error_code` 和 `stop_reason=<code>_blocked`，不可恢复时写 `noteMigrationBlocked` lane inbox，不会产出 `auth_required`（`fatal.go` 注释明确这是为避免下游把耗尽归成 `auth_required`）。轨迹同时出现 `migration_exhausted` 与 `auth_required`，可能来自：①线上运行的是早于结构化 `stop_reason/blocked` 修复的二进制；②下游监督/控制面把可恢复或旧 stop_reason 归并成 `auth_required`；③代理/任务记录字段混用。 | `cmd/acp-remote/fatal.go:38-109`；`cmd/acp-remote/migrate.go:1488-1525`；`cmd/acp-remote/migrate_inbox.go:46-90`；既有测试 `migrate_fi_20261206_retry_test.go`、`migrate_noalt_recovery_test.go` 断言不得出现 `auth_required`。 | **`UNKNOWN`**：无线上二进制版本、完整 error frame/stop_reason 与 inbox 记录可核 |

### 对三个问题的合并回答（假设级）

1. **为什么迁移都绑 `colab-h`**：最可能是 H1 的池打分反馈（老租约/在用权重 ×1.05/×1.15 对新空闲 ×0.8，
   等容量差 1.51x）先让派发塌缩到 `colab-h`；同时 H2 让 `colab5`/`kaggle3` 在本机/配置层
   不可见（无活租约、缺同名 executor 策略、共享端口回退单租约、或 executor-dead 标记）。
   产线 logs 缺失，不能排除只是当时只有 `colab-h` 一条 `active` 租约这一更简单解释 (`UNKNOWN`)。
2. **为什么 10m 预算耗尽却不挂起**：H4 是确定性缺陷——旧 `BRIDGE_SESSION_MIGRATE_BUDGET=10m`
   经 `noAltSuspendTTL()` 回落后把 `suspendCap` 锁成 10m，`suspendDeadline == attemptDeadline`，
   挂起分支条件恒假；若全池在冷却，H5 又会命中 `noAltCooldownUnwaitable` 直接终局或等待解冻后
   重置预算（墙钟可到 10–15m）。H6 的共享冷却放大可解释 8 条 / 17 条同时耗尽。
3. **为什么 `colab5`/`kaggle3` 不接管**：H3 已由 PROBE-1 证明不是 tier 顺序单独造成——colab
   全部不可用时 `kaggle3` 会被选中。更可能是 H2：它们没有以“同类别活租约 + 同名 executor 策略 +
   独享端口 + 无 dead mark”的形态进入池候选，池路径回退单租约/旧采样行，永远看不到它们；
   具体属于哪一种因现场状态缺失为 `UNKNOWN`。

## 2. 先失败验收脚本（修复前真实运行）

路径：`scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh`
（`testdata/` 下 3 个测试经 `go test -overlay=` 注入目标包，不改工作树；`testdata` 不参与
`go build ./...`）。

- 用例：
  - `F2P-1` `cmd/acp-remote.TestAcceptanceLegacyBudgetDoesNotCollapseSuspendCap`
  - `F2P-2` `internal/sched.TestAcceptanceFreshIdleLeaseNotStarvedByStableBusyPreference`
  - `F2P-3` `internal/preflight.TestAcceptanceSequentialChooseCollapsesOntoColabH`
  - `PROBE-1` `internal/preflight.TestAcceptanceKaggleTakeoverWhenColabSaturated`（预期 pass）
  - `PROBE-2` `internal/preflight.TestAcceptanceSharedPortHidesFreshLeaseFromPool`（预期 pass）
- 修复前基线运行：

```
$ ./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh
OK   [F2P-1] TestAcceptanceLegacyBudgetDoesNotCollapseSuspendCap -> fail (期望 fail)
OK   [F2P-2] TestAcceptanceFreshIdleLeaseNotStarvedByStableBusyPreference -> fail (期望 fail)
OK   [F2P-3] TestAcceptanceSequentialChooseCollapsesOntoColabH -> fail (期望 fail)
OK   [PROBE-1] TestAcceptanceKaggleTakeoverWhenColabSaturated -> pass (期望 pass)
OK   [PROBE-2] TestAcceptanceSharedPortHidesFreshLeaseFromPool -> pass (期望 pass)
acceptance: 全部符合期望（mode=fail-first）
RC=0
```

- `--expect-pass`（验收修复目标）基线运行 **rc=1**，三条 F2P 失败原文：

```
BAD  [F2P-1] ... -> fail
    suspendCap=10m0s collapsed to attempt budget total=10m0s; want default 2h0m0s suspend window
BAD  [F2P-2] ... -> fail
    fresh idle colab5 (free=10) score 7.2727 <= older busy colab-h (free=9) score 9.8795;
    stability/busy bonus starves fresh lease and collapses the pool onto colab-h
BAD  [F2P-3] ... -> fail
    sequential Choose with released inflight collapsed onto "colab-h" twice
    (picks=[colab-h colab-h]); fresh idle colab5 never selected
OK   [PROBE-1] ... -> pass
OK   [PROBE-2] ... -> pass
acceptance: 有测试与期望不符（mode=expect-pass）
RC=1
```

本分支**没有生产修复代码**；先把 F2P 证据落盘并把报告作为独立调查交付，修复应另开修复 lane 并让
上述 `--expect-pass` 转 rc=0。

## 3. 新问题（本 lane 新发现/登记）

1. **挂起上限被旧预算压塌**：`BRIDGE_SESSION_MIGRATE_BUDGET=10m` 未配
   `BRIDGE_SESSION_SUSPEND_TTL` 时，`noAltSuspendTTL()` 返回 10m，`migrationConfigFromEnv` 令
   `suspendCap=total=10m`，`migrateSessionRound` 的 `suspendDeadline` 与 `attemptDeadline` 相等，
   2h 无替代挂起实际被关闭（F2P-1）。
2. **文档/常量不一致**：`cmd/acp-remote/noalt_suspend.go` 头注释与 `suspendMaxSessions()` 注释写
   “默认 16”，但 `defaultSuspendMaxSession = 0`（0/off 关闭阈值）。线上不设
   `BRIDGE_SUSPEND_MAX_SESSIONS` 时新派发排队闸门实际关闭，挂起会话数无上限。
3. **池打分“稳定/在用”权重可导致塌缩**：`leasePreference` 让老空闲租约 ×1.15、在用 ×1.05、
   新空闲 ×0.8；等容量下老租约 1.51x 胜 fresh idle，且既有单测把“busy 必须压过 idle”写成契约，
   与“分散负载/新租约入池接管”目标冲突（F2P-2/F2P-3）。
4. **共享端口/缺同名策略让池退化为单租约盲区**：`leasedPoolTarget` 对 `portCount>1` 或非同名
   executor 策略的租约跳过直探，全空时回退采样单租约；新增执行端即使租约 active 也可能对迁移
   选路完全不可见（PROBE-2）。
5. **`no_alt` 冷却终局与挂起语义割裂**：`noAltCooldownUnwaitable` 仅匹配两个中文子串，
   原因文案稍变就会落入 2h 挂起；反之命中后直接终局/terminal-backoff，是否挂起取决于中文措辞，
   不是结构化错误码。建议后续改为结构化 reason code + 精确分类。
6. **事故可观测性缺口**：本次事故的 trace、suspend 登记、lane inbox、`colab-health.json`、
   `colab-lease.json`、`executors/*.json` 未汇聚到调查主机；`/work/.executor/evidence.json`
   只含 unit 安装证据，无法用于调度事故取证。需要把事故窗口的这些状态归档到可审计位置。

## 4. Full-process（资源、缺失兜底、PLAN 债务）

- **触碰的资源**：
  - 只读检查 `/work/bridge`、`/work/colab-lab/reports`、`/work/.executor`、`/tmp/bridge-serve.log`；
    未修改它们。
  - 写入 `/tmp/lane-poolh-2133/repo` 隔离 clone（深度 50、blob:none）、
    `scripts/acceptance/pool-collapse-colabh-20261221/` 与 `reports/pool-collapse-colabh-20261221.md`。
  - 推送远端仅 `fix/pool-collapse-colabh-20261221`；未推 `main`/`beta`、未部署、未改控制面。
- **若资源不存在时的兜底**：
  - `/work/bridge` 不存在/不是 git：先检查 `insteadOf` 是否已重写到 `code.stickland.top` broker；
    缺失则手工补 GitHub→broker rewrite 后用隔离 clone 验证；仍失败则 `lane_notify(blocked)` 零写入停止
    （本 lane Gate0 已通过：hostname `37bf194d76df`，`/work` 存在，origin 为 broker，
    `df` 105G 可用，rewrite 已在位）。
  - 事故日志缺失（本 lane 实际发生）：不编造现场，报告显式标 `UNKNOWN`，用代码路径 + 真实接口夹具
    重建机制；修复 lane 需带线上快照复核。
  - `~/.local/state/bridge` 缺失（本 lane 实际发生）：无法核 suspend/inbox；已在 H7/H4 标 `UNKNOWN`，
    并在“新问题 6”登记。
- **PLAN 债务（需后续 lane）**：
  1. 修复 `suspendCap` 被 legacy budget 压塌，并让 `--expect-pass` 转 rc=0。
  2. 重新评估 `leasePreference` 的 busy/stable 权重与 pool 分散目标（含 fresh lease 准入保护），
     更新既有 `TestPoolScorePrefersStableAndBusyLeases` 契约需单独评审。
  3. 给共享端口/缺 executor 策略的新执行端做显式 blocked 原因（不再静默回退单租约盲区）。
  4. 统一 `noAltCooldownUnwaitable`/`no_alt` 为结构化原因码，逐步替换中文子串匹配。
  5. 修正 `defaultSuspendMaxSession` 注释与默认值不一致。
  6. 补齐事故窗口状态归档（trace 日志 + suspend + lane inbox + colab-health/lease/executor 快照）。
  7. 修复 `auth_required` 归并链路：核对线上二进制版本、`stop_reason` 传播与下游归类逻辑。

## 5. 模块冒烟 / 验收执行记录

- **性质说明**：纯调查分支，未部署、无线上模块冒烟。
- **本地真实接口验收脚本**（真实 `migrationConfigFromEnv`、真实 `poolScoreAt`、真实
  `preflight.Choose`/租约/executor/健康 HTTP 夹具，非伪造结论）：
  - 命令：`./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh`
  - 原始 rc=0（fail-first 模式，F2P 全部按预期 fail，PROBE 全部 pass）。
  - 命令：`./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass`
  - 原始 rc=1（基线无法满足修复后不变量；F2P-1/2/3 fail，PROBE-1/2 pass）。

POOL-COLLAPSE-COLABH-DONE
