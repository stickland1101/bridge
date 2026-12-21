# dash 概览 Kaggle 数据源缺失/过期显式标记（2026-12-16）

分支：`fix/dash-kaggle-missing-20261216`（自 `origin/beta` `6e16ead` 建支，只推本支）
标记：`DASH-KAGGLE-MISSING-DONE`

## 现象（dashharness1503 审计）

- kaggle provider-status 缺失时概览静默记 0（colab 缺失已显式标记，kaggle 没有）；
- kaggle 池 age 未计算（age 逻辑 colab-only），概览数字无法与实活分池对账。

## 修复

- `internal/dash/overview.go`
  - provider-status 缺失/过期/age 检查泛化为 colab 与 kaggle 对称（新增
    `CheckKaggleProviderSource`、`providerSourceChecked`、
    `poolProviderStatusUpdatedAt`/`providerStatusMatchesPool`，以 provider 名、
    源文件名 `<pool>.json` 或任一 backend 归池三者任一命中判源，多文件取最新
    `updated_at`）；`hasColabProviderStatus` 保留为 colab 封装，口径不变。
  - 缺失：受检池文件/条目不存在且 `Sessions==0` 时标
    `DataSourceMissing`+`sessions_status=no_data`（文案指明
    `provider-status/<pool>.json`），前端显示 No Data 而非可信 0。
  - 过期：文件在但 `updated_at` 超过新鲜窗口（`providerStatusStaleAfter=5m`；
    发布器 cadence 30-60s，5 分钟=5-10 个周期未更新才判过期；`updated_at==0`
    年龄未知不判 stale）时标 `DataSourceStale`+`sessions_status=stale`，
    `Incomplete=true`，数值保留为最后已知值供对账。新增状态常量
    `DataSourceStatusStale="stale"`（`data_envelope.go`）。
  - age：colab/kaggle 同口径由该池文件 `updated_at` 计算 `sessions_age_s`；
    总览状态按 `error > no_data > stale > ok` 取最严重池状态（文案取首个命中池）。
  - 分池对账字段：每池新增 `live_sessions`（registry Known 时的本池实活数，
    与 `sessions` 对照即可对账），总览新增
    `data_source_stale` / `data_source_stale_pools`（与既有 missing 对称）。
- `internal/dash/dash.go`：Snapshot 概览装配同时传
  `CheckColabProviderSource` 与 `CheckKaggleProviderSource`。
- `internal/dash/page.go`：池芯片与标题新增 Stale 渲染（`数据源过期/Stale`、
  `Stale过期` 标签，title 带过期文案与 age；过期时数字仍显示最后已知值）；
  missing/No Data 路径不变，前端按池通用渲染本就覆盖 kaggle。

## 验证

- 新增 8 个测试（`internal/dash/overview_provider_missing_test.go`）全绿：
  - `TestOverviewBothProviderSourcesMissing`：双缺失（两池 missing/no_data、
    总览 `data_source_missing_pools=["colab","kaggle"]`、不伪造 age）；
  - `TestOverviewKaggleProviderSourceMissingOnly` /
    `TestOverviewColabProviderSourceMissingOnly`：单缺失两方向，另一池 age 正常；
  - `TestOverviewKaggleProviderStatusStale` /
    `TestOverviewColabProviderStatusStale`：过期两池对称（标 stale、保留最后
    已知会话数、真实 age、中英原因、总览 `sessions_status=stale`）；
  - `TestOverviewKaggleAgeAndLiveReconcile`：kaggle age=120 精确计算，
    registry 实活 `live_sessions` 与概览 `sessions` 对账一致（卡片口径 9 被实活 3 取代）；
  - `TestRefreshBothProviderSourcesMissing` /
    `TestRefreshKaggleProviderStatusStale`：真实 Refresh 端到端双缺失/ kaggle 过期。
- `go test ./internal/dash/ -count=1` 全绿；`go vet ./internal/dash/` 无输出；
  `go build ./...` 成功。
- 既有契约回归：`TestOverviewMarksColabDataSourceMissing`（kaggle.json 在时不误标）、
  `TestRefreshDataSourceEnvelopesMissingNoDataNotZero`、
  `TestRefreshDataSourceAgeFromProviderStatus`（120s 年龄样例在 5m 窗口内仍为 ok）均通过。
- 线上复验：未部署/未重启（任务禁止）；代码路径与线上 dash 同源（Snapshot 装配），
  上线后可用 `/dash` 概览池芯片与 overview JSON 的
  `data_source_missing`/`data_source_stale`/`sessions_age_s`/`live_sessions` 字段核对。

## 新问题

1. **会话迁移导致隔离目录丢失（已重建，无数据损失）**
   - 现象：网关错误（会话迁移、旧租约传输中断）后续接时发现原隔离目录
     `/tmp/lane-lane-dashkaggle1526/` 不存在、主机名由 `73d9e5b0cafc` 变为
     `b3b6c388fb94`（已重新核验 Gate0：非 `hcss-ecs-47d5`、`/work` 可写、可用 108G>20G）。
   - 影响：首轮未提交的改动随 `/tmp` 清空丢失；凭据面未受影响（broker 远端仍可用，
     beta 仍为 `6e16ead`，目标分支不存在）。
   - 处置/建议：在新隔离目录从 broker 远端重新克隆 beta 并按原方案重落改动后
     全部验证通过。建议迁移流程把 lane 隔离目录纳入保留清单或先在提交后做迁移。
2. **lane_notify 工具在续接会话不可用**
   - 现象：续接会话仅暴露文件/bash 工具，`check_user_feedback` 的 MCP 通道
     （`/tmp/codeg-delegation-8.sock`）不存在，`bridge` 无 lane 子命令；
     迁移前的 `start` 通知（seq 1）已在上一会话发出。
   - 影响：本 lane 的 milestone/done lane_notify 无法在续接会话发出；
     本报告与最终答复中的 `DASH-KAGGLE-MISSING-DONE` 标记、分支推送与
     `ls-remote` 核实结果作为结算依据。
   - 建议：恢复续接会话的 MCP/lane_notify 注入，或为 lane 提供文件投递兜底通道。
