# dash 概览数据源回测 harness — 结算报告

- lane：`lane-dashharness1503`
- marker：`DASH-OVERVIEW-BACKTEST-HARNESS-DONE`
- 分支：`fix/dash-overview-backtest-harness-20261216`（只推此分支；不推 `main`/`beta`）
- 基线：`origin/beta` @ `6e16ead457da40a27a541b982a3b862889f232da`（派发时记 `a7e1e60`，现场 `ls-remote` 复核已前进到 `6e16ead`，以现场为准）；`origin/main` @ `ad49480` 未动
- 隔离 worktree：`/tmp/lane-lane-dashharness1503/repo`（自 `/work/bridge` 本地对象建 worktree，未用共享 checkout 改文件）
- 会话临时目录：`/tmp/lane-lane-dashharness1503/`
- 范围：审计 beta 现有 dash 概览代码后只补缺口（kaggle 缺源标记 + kaggle 池年龄泛化），新增一个端到端回测 harness 测试文件；未重写概览/信封/对账逻辑，未改 `page.go`（前端本就按池泛化渲染缺源），未部署/重启/改配置，未碰 colab-lab 仓

## 1. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `880c0035d70a`（12 位 hex，不能单独证明沙箱，仅记录） |
| 是否控制面 `hcss-ecs-47d5` | 否 ✅ |
| `/work` 正面核验 | 存在且可写（探针文件创建/删除成功）✅ |
| `df -h /work` | overlay 108G，可用 105G（>20G）✅ |
| 凭据 | 沿用 `/work/bridge` 既有 broker origin，未匿名克隆私仓 ✅ |

## 2. 审计结论（beta `6e16ead` 现有代码）

已覆盖（不重复造）：

- colab.json 缺失显式标 `data_source_missing` + `sessions_status=no_data`（`overview.go` 原 colab 单点检查；既有 `TestOverviewMarksColabDataSourceMissing`/`TestRefreshDataSourceEnvelopesMissingNoDataNotZero`）。
- 会话实活口径：`sessions.jsonl` 按 SID/trace 归并、DISCONNECT/RETRY/MIGRATE 淘汰旧 SID 不计、`health.active`（exec 槽）与会话分列、registry 已知时逐池覆盖（`TestOverviewSessionCountExcludesStaleSIDsFromSessionLog` 等）。
- 三源对账 registry/relay/codeg（缺源 count=nil 不按 0）、转录增长、provider 去重（instance_id 优先）、数据源信封缺失=no_data（`session_reconcile_test.go`/`data_envelope_test.go` 等）。
- 前端 `page.go` 按池泛化渲染缺源（`data_source_missing_pools` → 服务端下发的 poolLabels 映射），无需改页。

缺口（本次补）：

1. **Kaggle 缺文件静默报 0**：原缺源检查仅 colab 一池。kaggle.json 缺失时 Kaggle 池 `Sessions=0, SessionsStatus=ok, DataSourceMissing=false`，与原 colab 故障同形（现象/证据：harness 在旧代码上复现，见 §4）。影响：运维无法区分“Kaggle 无会话”与“Kaggle 数据源没了”。建议已落地：两 leased 池同口径。
2. **Kaggle 池不算 provider 文件 age**：原 age 计算仅 colab 池，kaggle 陈旧文件年龄不可见（registry 年龄 0 时甚至显示假新鲜）。已泛化到 colab/kaggle 两池。
3. **local 池无 provider-status 发布契约**：local 会话源是 registry/本地卡，不存在“缺 local.json = 缺源”的成立条件。强行标缺源会对所有部署永久误报，故不纳入缺源检查；harness 以 registry 实活断言 local 对账。fixture 仍写 local.json 验证 resident provider 发现/信封/陈旧年龄链路。

## 3. 实现（缺口才补，不重写）

| 文件 | 改动 |
| --- | --- |
| `internal/dash/overview.go` | ① `overviewSources` 新增 `CheckKaggleProviderSource`；② 缺源检查由 colab 单点泛化为 colab+kaggle leased 两池循环（保留旧守卫：registry 实活 >0 时不标缺源，文件存在但 backends 空不算缺源）；③ 新增 `hasProviderStatusForPool(pool)` 通用判断，旧 `hasColabProviderStatus` 保留为 colab 包装；④ provider 文件 age 由仅 colab 泛化到两 leased 池；⑤ 缺源文案/总览 `SessionsError` 按实际缺源池生成（colab 文案与旧版逐字一致） |
| `internal/dash/dash.go` | `Snapshot()` 传入 `CheckKaggleProviderSource: true`（与 colab 同为 Snapshot 路径开启；纯卡片聚合 `aggregateOverview` 两者皆 false，行为不变） |
| `internal/dash/overview_backtest_harness_test.go` | 新增回测 harness（见 §4），含三池 fixture 构造器 |
| `reports/lane-dashharness1503-20261216.md` | 本报告 |

## 4. 回测 harness（新增测试）

fixture 构造器 `newOverviewBacktestCollector` 在临时目录落盘：provider-status 三池文件（可缺文件）、`sessions.jsonl` 事件流、relay 控制/状态文件（`relayctl` 真实写文件）、fake codeg 连接；并把转录目录/租约路径全部隔离到临时不存在路径，避免读到测试机真实数据污染实活口径。会话事件 fixture：colab live 2、kaggle live 1、local live 1、DISCONNECT 淘汰 stale 1。

| 测例 | 场景 | 核心断言 |
| --- | --- | --- |
| `TestOverviewBacktestHarnessThreePoolsMatchLiveRegistry` | 三池文件齐备但 sessions 上报错误值 99；事件流+relay(4)+codeg(4) | 逐池概览会话 == registry 实活（2/1/1/0）、总计相加成立、99 不污染、各池不标缺源、colab/kaggle age≈60s、三池信封 ok、三源对账 OK |
| `TestOverviewBacktestHarnessMissingColabFileMarkedMissingNotZero` | **缺 colab.json**（kaggle 空文件在、local 在），无事件源 | colab 显式 `DataSourceMissing+Incomplete+no_data` 且错误/说明指名 `colab.json`；JSON 带 `"data_source_missing_pools":["colab"]`；kaggle 空文件已观测不误标、local 实活 1 不误标；registry 源 count=nil（非 0）、relay agents=2 仍显式 |
| `TestOverviewBacktestHarnessMissingKaggleFileMarkedMissingNotZero` | **缺 kaggle.json**（colab 空文件在、local 在） | kaggle 同口径标 missing/no_data 并指名 `kaggle.json`（旧代码上此测 FAIL：`SessionsStatus:ok, DataSourceMissing:false` 静默 0），colab 不误标 |
| `TestOverviewBacktestHarnessMissingProviderFileButRegistryLive` | 缺 colab.json 但 registry colab 实活 2 | 会话按实活 2 计、不标缺源（锁定既有守卫：可信实活不降级） |
| `TestOverviewBacktestHarnessStaleProviderFilesAgeExposedRegistryWins` | 三池文件 `updated_at` 均 2 小时前、sessions=99 | 逐池取 registry 实活（99 不污染）、colab/kaggle 池 age 与三池信封 age 均 ≥7000s 显式暴露（旧代码 kaggle 池 age 为 registry 的 0，FAIL）、陈旧≠缺失不标 missing、三源对账仍 OK |

验收项对照：新增测试全过 ✅；缺 colab 文件场景断言 missing 标记 ✅（含 JSON 形态与对账 count=nil）。

## 5. 验证（实测，Go 1.27.5）

```text
$ go test ./internal/dash/ -run 'TestOverviewBacktestHarness' -count=1 -v
--- PASS: TestOverviewBacktestHarnessThreePoolsMatchLiveRegistry
--- PASS: TestOverviewBacktestHarnessMissingColabFileMarkedMissingNotZero
--- PASS: TestOverviewBacktestHarnessMissingKaggleFileMarkedMissingNotZero
--- PASS: TestOverviewBacktestHarnessMissingProviderFileButRegistryLive
--- PASS: TestOverviewBacktestHarnessStaleProviderFilesAgeExposedRegistryWins

# 回归证明：临时回退 overview.go/dash.go 到 beta 原版后重跑两测均 FAIL
# （kaggle 缺文件静默 ok/0；kaggle 陈旧 age 显示 0），恢复修复后全过。

$ go test ./internal/dash/ ./internal/providerstatus/ ./internal/sessionlog/ -count=1
ok  internal/dash          11.294s
ok  internal/providerstatus 0.509s
ok  internal/sessionlog     0.311s

$ go vet ./internal/dash/                     # 无输出（exit 0）
$ go build -o /tmp/lane-lane-dashharness1503/bridge-test ./cmd/bridge   # BUILD_OK
$ go test ./cmd/bridge/ -run 'TestDash|TestOverview' -count=1           # ok
$ gofmt -l <改动文件>                          # 无输出
```

既有 dash 全量测试在泛化后一次通过，未发现需要改动的旧断言（旧测例里 kaggle.json 存在或走纯卡片聚合，均不受 Snapshot 路径新增标记影响）。

## 6. 部署后回测（归 keeper/supervisor，本 lane 不做）

合入 beta 并部署 dashsess 修复版本后，按任务书回测：① 概览三池会话与 `session registry.live_by_pool`、relay agents、codeg 连接对账一致（本 harness 的 happy path 即线上判据）；② 在测试部署移走 `provider-status/kaggle.json`（类推 colab.json），确认 Kaggle 池显示数据源缺失/No Data 而非会话 0、恢复后标记消失；③ 确认面板宿主能读到 provider-status 目录的两个 leased 文件（目录在但文件缺失仍算缺源）。

## 7. 新问题

1. **provider-status 无陈旧阈值（现象/证据/影响/建议）**：beta 只有 relay（30s）、转录（15m）、executors 摘要（24h）各自的过期阈值，provider-status 文件无阈值——陈旧文件当前仅靠 age 显式暴露（本 harness 已锁定），registry 未知时陈旧文件里的 sessions 数会被当作当前值计入（仅 age 可见）。影响：发布器停摆数小时后概览仍显示“正常会话数”，只有年龄列能看出。建议 executor/supervisor 先与 colab-lab 发布器确认心跳周期（是否仅状态变化时写文件），有周期契约后再在 overview 给 leased 池加陈旧标记阈值（如 >2×心跳周期标 Incomplete 并注明陈旧），本 lane 不凭空发明阈值。
2. **数据源信封无“期望但缺失”的逐池条目**：`buildDataSources` 只为已观测 provider 生成 `provider_status.<pool>` 信封；kaggle.json 缺失时信封层没有 `provider_status.kaggle=no_data` 条目，缺源信号只在概览池字段上（前端不受影响）。建议后续在信封层对 leased 两池补期望条目，与“期望清单独立于观测”的既有注释对齐；本 lane 保持最小改动未做。
3. **relay members 会合成探活卡压制 provider 卡（观察）**：harness 首版把 relay member 名与池后端同名，Refresh 合成 server 卡探活失败后压掉了 provider-status 在线卡、令 Kaggle 池误报探活失败。属既有合成逻辑行为，harness 已规避（members 留空）；若线上出现“provider 文件健康但概览探活失败”，先查 relay members 是否误填池后端名。
4. **沙箱工具面**：开工时 `check_user_feedback` 工具返回 broker round-trip 失败（No such file or directory），`lane_notify` 正常（start/milestone 已落盘）。建议 executor 检查该沙箱 broker 连接；不影响本 lane 交付。
