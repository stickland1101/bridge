# dash 概览 live 会话计数修复（2026-12-16）

分支：`fix/dash-session-count-20261216`  
基线：`beta` @ `0037a68`（工作期间远端 beta 已前进到 `5743d032`，见“新问题”）  
代码提交：`4226765` `dash: count live sessions from registry/connection state`，随后追加
fallback 终态收紧（见 `sessionlog: keep fallback terminal in live registry`）  
标记：`DASH-SESSION-COUNT-0433-DONE`

> 状态声明：本分支只在隔离 note 环境完成代码与单测并推送分支，**尚未部署到线上控制面**，
> 因此不宣称线上面板已修复；部署后需按下方“上线后回测标准”验收。

## 现象

`executor-bridge-ui` 2026-12-16 04:24 反馈：relay agents 显示 8（这是租约/relay 连接数，
不是 ACP pi-remote 并发的 live session 数）；`sessions.jsonl` 近 20 分钟约 20 个 SID 中混有
被 `DISCONNECT`/`RETRY`/`MIGRATE` 淘汰的旧 SID 未过滤；`provider-status/colab.json` 缺失时
概览 Colab 池显示 0；`health.active` 是 exec 任务槽，不数 ACP 会话。真实并发会话约 5–6 条。

## 根因

1. **概览会话数没有独立的 live-session 归并口径**：此前按在线卡片累加
   `health.sessions`/`free_sessions` 兜底，卡片缺失或探活失败时只能显示 0；同时
   `sessions.jsonl` 的展示聚合没有把被 `DISCONNECT`/`RETRY`/`MIGRATE` 淘汰的旧连接过滤掉。
2. **同一远程会话存在两条 sessionlog 记录**：shim 以自身 ID 写 `START/ROUTE/END`，acp-remote
   以另一个 ID 写 `CONNECT/RETRY/MIGRATE/HEARTBEAT`，仅靠 event ID 聚合会重复计数或漏掉连接态；
   需要通过 `SID` 与 `trace`（shim 传 `BRIDGE_TRACE_ID` 给执行端）归并成一条逻辑会话。
3. **`provider-status/colab.json` 缺失时静默当成 0**：概览没有区分“已知 0 条会话”和
   “Colab 数据源文件不存在”，用户只看到一个不可信的 0。
4. **租约 busy 口径复用旧 BuildSessions**：`lease-params` 的 busy 计数同样会把被 RETRY/
   DISCONNECT/MIGRATE 淘汰但无 END 的旧 SID 当成仍在运行。

## 修复

- `internal/sessionlog/live.go`（新增）
  - `LiveSessionsAt` 按 `SID > trace > event ID` 归并逻辑会话：shim 的 START/ROUTE 通过
    trace→SID 与 acp-remote 的 CONNECT/HEARTBEAT 合并；同一会话两条日志只计一次。
  - `RETRY`/`DISCONNECT`/`MIGRATE` 将连接标为 `stale`；之后没有 `CONNECT`/`RESUME` 的
    心跳不会复活旧 SID；同一 SID 重连成功后恢复 `running`。
  - `END`/`FALLBACK`/失联进程不计 live；输入乱序时稳定按 TS 排序。
- `internal/sessionlog/sessionlog.go`
  - `BuildSessionsAt` 对 `RETRY`/`DISCONNECT`/`MIGRATE` 在无 END 时标 `stale`，`CONNECT`/
    `RESUME`/新 `START` 才恢复 `running`，页面会话列表也不再悬在“运行中”。
- `internal/dash/session_registry.go`（新增）
  - 从同一批 sessionlog 事件产出 `SessionRegistry`：`live`、`stale`、
    `live_by_pool`（colab/kaggle/local/device）、`live_by_backend`、`stale_sids`。
- `internal/dash/dash.go`、`overview.go`
  - `Refresh` 读取 `SessionEventsPath` 时同时生成 `SessionRegistry`；`Snapshot` 将其与
    provider statuses 传入 `aggregateOverviewWith`。
  - 事件源可读时，概览每池 `sessions` 取自 `SessionRegistry.LiveByPool`（live-session 语义），
    不再沿用卡片上报的旧会话数；事件源不可读时回退卡片 `sessions`/`max-free_sessions` 兜底。
  - `session_scope` 写明 live session registry 口径，`health.active/max_jobs` 单列不混算。
  - 缺失 `provider-status/colab.json` 且概览会话数本会显示 0 时，置
    `overview.data_source_missing=true`、Colab 池 `data_source_missing=true`、
    `incomplete=true`，并给出中英文可读原因
    `数据源缺失（data source missing）：provider-status/colab.json 不存在...`，绝不静默显示 0。
  - `stateSignature` 不把 `SessionRegistry`/`Overview` 纳入指纹，避免会话数波动触发全量推送。
- `internal/dash/leaseparams_writer.go`
  - 租约 busy 计数改用 `LiveSessionsAt`，排除被淘汰的 stale SID。
- `internal/dash/page.go`
  - 概览池 chip 与汇总对缺源池显示“数据源缺失”及提示，而不是 `会话 0`；
    会话列表补充 `stale: 连接已断开` 标签。
- 测试新增
  - `internal/dash/overview_session_registry_test.go`：
    - `TestOverviewSessionCountExcludesStaleSIDsFromSessionLog`：真实 Refresh + sessionlog，
      验证 DISCONNECT/RETRY/MIGRATE 旧 SID 被排除、同 SID 重连只计一次、shim/acp-remote
      同 trace 合并、colab/kaggle/local 分池正确，且卡片 provider 上报的 5 条不会盖过 live 的 2 条。
    - `TestOverviewPerPoolAggregationUsesLiveRegistry`：按池 live 聚合且总计=四池之和。
    - `TestOverviewMarksColabDataSourceMissing`：缺 `colab.json` 显式标缺源（含 JSON 字段与
      中英文 note），补文件后不再误标。
  - `internal/sessionlog/live_test.go`：
    - `TestLiveSessionsAtExcludesStaleSIDs`、`TestBuildSessionsMarksStaleUntilResume`。

## 验证（命令与结果）

```text
$ cd /work/lane0433-09/repo
$ PATH=/usr/local/go/bin:$PATH go test ./internal/sessionlog ./internal/dash -count=1 -timeout 90s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.433s
ok  github.com/stickland1101/bridge/internal/dash        10.818s

$ PATH=/usr/local/go/bin:$PATH go test ./internal/dash \
  -run 'TestOverviewSessionCount|TestOverviewPerPool|TestOverviewMarksColabData' -count=1 -v
--- PASS: TestOverviewSessionCountExcludesStaleSIDsFromSessionLog (0.07s)
--- PASS: TestOverviewPerPoolAggregationUsesLiveRegistry (0.00s)
--- PASS: TestOverviewMarksColabDataSourceMissing (0.10s)
PASS
```

首次推送与远端校验（仅推送 `fix/dash-session-count-20261216`，未推送 main/beta；下表是
代码/报告首次推送时的历史输出，最终分支 head 以本 lane 完成时的 `ls-remote` 为准）：

```text
$ HOME=/tmp GIT_TERMINAL_PROMPT=0 git push origin fix/dash-session-count-20261216
 * [new branch]  fix/dash-session-count-20261216 -> fix/dash-session-count-20261216

$ git rev-parse HEAD
4226765609f82ced1b1550fbc88b25c595b59620
$ HOME=/tmp GIT_TERMINAL_PROMPT=0 git ls-remote origin \
  refs/heads/fix/dash-session-count-20261216 refs/heads/main refs/heads/beta
5743d0325a6fce5bff6d6edd5fddf7b0538687bb  refs/heads/beta
4226765609f82ced1b1550fbc88b25c595b59620  refs/heads/fix/dash-session-count-20261216
6e3c366013fb35ae85cf3a8b534da1e691c54e2f  refs/heads/main
# 上述 fix head 为首次推送点；追加 fallback 终态收紧提交后，完成时再次
# ls-remote 校验到最终 head，main/beta 仍未被本 lane 推送。
```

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

1. **远端 `beta` 在本 lane 工作期间前进**：基线抓取时为 `0037a68`，推送 fix 分支时
   `ls-remote` 显示 `beta=5743d0325a6fce5bff6d6edd5fddf7b0538687bb`。本 lane 未推送
   main/beta，只推送 fix 分支；`fix/dash-session-count-20261216` 基于旧 `0037a68`，
   合并前需由集成方 rebase/merge 到最新 beta 并复跑相关测试。
2. **执行环境缺少 Go 工具链**：初始 `PATH` 无 `go`/`gofmt`；为完成单测在 `/usr/local/go`
   安装了官方 `go1.27.5`（`go.mod` 要求 1.27）。请镜像维护方预装 Go 1.27+，避免后续 lane
   重复下载。
3. **全仓 `go test ./...` 在本环境未能在 240s 内完成**（66 个包，且同机存在其他 lane 的
   go 构建进程）；本 lane 对变更相关的 `internal/sessionlog`、`internal/dash` 全量测试已
   稳定通过。建议集成流水线分片运行全仓测试。
