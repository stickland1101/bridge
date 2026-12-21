# dash 概览 live 会话计数冲突解决 v2（2026-12-16）

分支：`fix/dash-session-count-v2-20261216`  
标记：`DASH-SESSION-COUNT-V2-0618-DONE`  
lane：`lane-dashsess0618`  
基线：`beta` @ `8963576f9ca564e3ebb82fdd18b0cc0f58ec64c0`（`ls-remote` 复核，06:18 为 `8963576`）  
旧支：`fix/dash-session-count-20261216` @ `9b02b369080e17715cd220167c2439a721b24573`（只读参考，未更新）

> 状态声明：本 lane 只完成隔离分支移植、冲突解决、单测与分支推送，**尚未部署到线上控制面**；
> 部署后的 UI 会话数与实跑对账归 supervisor/后续回测，本报告不宣称线上面板已修复。

## Gate0 / 落点与磁盘预检

- 落点：执行端容器 `a2c4a65829bb`（overlay/containerd，`/tmp/bridge-serve.log` 显示
  `session start backend=colab-e trace=7588fdf7`，与 `BRIDGE_TRACE_ID=7588fdf7` 一致），
  **不是**控制面主机 `hcss-ecs-47d5`；`/work` 存在且 workspace path map 为
  `remote_root=/work/bridge`、`remote_cwd=/work/bridge`。并非仅凭 12 位 hex 主机名判断。
- 隔离目录：`/work/dashsess0618-7588fdf7`；会话专属临时目录：`/tmp/lane-dashsess0618/`。
- 磁盘：`df -BG /work` 可用约 `107G`（>= 20G）。
- 未推送 main/beta，只允许新建 `fix/dash-session-count-v2-20261216` ref。

## 冲突点与解决方式

以当前 `beta` @ `8963576` 为基线，移植旧支 `4226765` 与 `9b02b36` 的代码/测试修复。

1. **`internal/dash/dash.go` `Collector.Snapshot` 的 `Snapshot` 字面量（唯一冲突）**
   - 旧支 `4226765` 重排该字面量并新增
     `SessionRegistry: cloneSessionRegistry(c.snap.SessionRegistry)`，供 API/增量快照输出
     `session_registry`。
   - `beta` @ `8963576` 已合入 lanequeue MVP（`04164e0`），在同一字面量/邻域新增
     `LaneQueueOn`、`LaneQueueErr` 以及下方 `LaneQueue` 深拷贝块。
   - 解决：以 beta 新结构为准，保留 `LaneQueueOn`、`LaneQueueErr`、`LaneQueue` 深拷贝块及
     导入/配置路径；同时加入旧支 `SessionRegistry` 字段与深拷贝，按 gofmt 对齐字段。
     `Snapshot` 末尾继续用 `aggregateOverviewWith(out.Backends, overviewSources{Registry,
     Providers, CheckColabProviderSource:true})` 计算概览。
2. **`internal/dash/page.go`（自动合并后核对）**
   - beta 新增 lane 队列面板/调度事实；旧支新增缺源提示与 `stale: 连接已断开` 标签。
   - 解决：两方均保留；与旧支 `9b02b36` 对比仅多出 beta 的 47 行 laneq 变更，无回退。
3. **其余文件无冲突**：`overview.go`、`event_push.go`、`leaseparams_writer.go`、
   `session_registry.go`、`internal/sessionlog/live.go`、`sessionlog.go` 与新增测试均按
   beta 当前结构应用；`internal/sessionlog/live.go` 保留 `9b02b36` 的 fallback 终态收紧。
   - 与旧支 `9b02b36` 的代码差异只剩 beta 已合入的 laneq 相关改动（dash.go +27 / page.go +47）。

## 保留的会话数修复与验收口径

- `internal/sessionlog/live.go`：`LiveSessionsAt` 按 `SID > trace > event ID` 归并逻辑会话；
  `RETRY`/`DISCONNECT`/`MIGRATE` 标 `stale`，后续心跳不复活旧 SID；`CONNECT`/`RESUME`/
  `START` 恢复 `running`；`END`/`FALLBACK`/失联不计 live；输入按 TS 稳定排序。
- `internal/sessionlog/sessionlog.go`：`BuildSessionsAt` 对 `RETRY`/`DISCONNECT`/`MIGRATE`
  在无 END 时标 `stale`，`CONNECT`/`RESUME`/新 `START` 恢复 `running`。
- `internal/dash/session_registry.go`：产出 `live`、`stale`、`live_by_pool`
  （colab/kaggle/local/device）、`live_by_backend`、`stale_sids`。
- `internal/dash/overview.go` / `dash.go`：事件源可读时概览每池会话数取 live registry，
  不再沿用卡片/`health.sessions` 旧口径；不可读时回退卡片。缺失
  `provider-status/colab.json` 时显式标 `data_source_missing` / `incomplete` 并给出中英文
  原因，不静默显示 0；`health.active` exec 槽单列不混算；`stateSignature` 不纳入
  `SessionRegistry`/`Overview`，避免会话数波动触发全量推送。
- `internal/dash/leaseparams_writer.go`：租约 busy 改用 `LiveSessionsAt`，排除 stale SID。
- `internal/dash/page.go`：缺源池显示“数据源缺失”而非“会话 0”，会话列表标
  `stale: 连接已断开`。
- 原测试全部保留：`internal/dash/overview_session_registry_test.go`（3 个概览/归并/缺源
  测例）与 `internal/sessionlog/live_test.go`（stale 排除与恢复测例）。

## 验证（隔离 Go 1.27.5，命令与结果）

```text
$ cd /work/dashsess0618-7588fdf7
$ go test ./internal/sessionlog/... ./internal/dash/... -count=1 -timeout 180s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.402s
ok  github.com/stickland1101/bridge/internal/dash        9.350s

$ go test ./internal/dash \
  -run 'TestOverviewSessionCountExcludesStaleSIDsFromSessionLog|TestOverviewPerPoolAggregationUsesLiveRegistry|TestOverviewMarksColabDataSourceMissing' \
  -count=1 -v -timeout 90s
--- PASS: TestOverviewSessionCountExcludesStaleSIDsFromSessionLog (0.01s)
--- PASS: TestOverviewPerPoolAggregationUsesLiveRegistry (0.00s)
--- PASS: TestOverviewMarksColabDataSourceMissing (0.01s)
PASS
ok  github.com/stickland1101/bridge/internal/dash  0.053s

$ go test ./internal/sessionlog \
  -run 'TestLiveSessionsAtExcludesStaleSIDs|TestBuildSessionsMarksStaleUntilResume' \
  -count=1 -v -timeout 90s
--- PASS: TestLiveSessionsAtExcludesStaleSIDs (0.00s)
--- PASS: TestBuildSessionsMarksStaleUntilResume (0.00s)
PASS
ok  github.com/stickland1101/bridge/internal/sessionlog  0.005s

$ go test ./internal/lanequeue/... -count=1 -timeout 90s
ok  github.com/stickland1101/bridge/internal/lanequeue  0.340s
```

分支提交（基线以上）：

```text
b26e602 sessionlog: keep fallback terminal in live registry
826fb12 dash: count live sessions from registry/connection state
<report commit> docs: record dash session-count v2 conflict resolution
```

推送后以 `ls-remote` 核实 `refs/heads/fix/dash-session-count-v2-20261216` 头，且
`refs/heads/beta` 仍为 `8963576...`；本 lane 不推送 main/beta，不更新旧支。

## 上线后回测标准（必须部署后在线验证；当前未部署，不宣称已修复）

1. **UI 会话数与 live 事实对账**：部署后打开 `/dash/`（含 `/api/state` 全量与增量心跳），
   将概览四池会话数及总 `overview.sessions` 与 relay agents/codeg 当前 live 会话
   （按 SID/trace 去重后的实际并发 ACP pi-remote 会话）对账，必须一致（故障场景预期 5–6，
   不是 relay 连接数 8，也不是 `health.active` exec 槽数）。差异需为 0；采集间隔内允许短暂过渡。
2. **旧 SID 排除**：在线触发一次 RETRY/DISCONNECT/MIGRATE，确认旧 SID 进入
   `session_registry.stale_sids`、不计入 `overview.pools[pool].sessions`；新连接/重连的
   同一逻辑会话只计 1 条，shim 与 acp-remote 两条日志不双计。
3. **分池与总计**：确认 Colab/Kaggle/local（及 device）各池 `sessions` 与
   `overview.sessions` 相等且为四池之和；`overview.active/max_jobs` 随 exec 任务变化，
   但不得改变 `overview.sessions`；relay agent 连接数变化不得改变 `overview.sessions`。
4. **缺源显式提示**：在测试部署移走/改名 `provider-status/colab.json` 后刷新，
   `/api/state` 返回 `overview.data_source_missing=true` 且 Colab 池
   `data_source_missing=true`/`incomplete=true`，页面显示“数据源缺失”而非“会话 0”；
   恢复文件后标记消失。
5. **增量推送**：观察心跳响应持续带 `overview`，会话数变化不导致 `rev` 全量抖动。

## 新问题（本 lane 观察到）

1. **旧支与 beta 基线漂移**：旧支基于 `0037a68`，当前 beta 已前进到 `8963576`（lanequeue
   MVP 等）；本 lane 已在 v2 新支上解决 `Collector.Snapshot` 冲突，旧支仍保持 `9b02b36`
   未更新。后续合并应以 v2 新支为准，勿再直接合并旧支。
2. **局部克隆懒取 blob 经 credential broker 失败**：使用 `--filter=blob:none` 抓取后检出
   触发 promisor 懒取 blob，经 broker URL 返回 `HTTP 400` / `expected 'packfile'`。
   本 lane 在隔离目录重新初始化并采用未加过滤参数的正常 fetch 后恢复。建议 lane 默认
   避免依赖 promisor 懒取，或由 broker/服务端支持该能力。
3. **镜像初始 PATH 无 Go 工具链**：本 lane 将缓存的 Go 1.27.5 复制到会话专属
   `/tmp/lane-dashsess0618/go1.27.5` 并使用会话专属 GOMODCACHE/GOCACHE/GOPATH 完成测试。
   建议镜像预装 Go 1.27+，避免各 lane 重复准备工具链。
4. **未做部署后回测**：本 lane 仅到分支+单测；线上 UI 会话数对账、缺源提示与增量推送
   验证仍需部署后由 supervisor/后续 lane 按上节标准执行。
