# 概览会话数对账与三源拆分 — 结算报告

- lane：`lane-dashsess1418`（branch suffix `lane-dashsess1418`）
- marker：`DASH-SESSION-COUNT-RECONCILE-1418-DONE`
- 分支：`fix/dash-session-count-reconcile-20261216`（只推此分支；不推 `main`/`beta`）
- 基线：`origin/beta` @ `b79f2d5b4b4ae3ee4d5171cd619d27da47e5d7c8`；收尾时 `origin/beta` 已前进到 `8d2e477`（含其他 lane 已合入的 mailbox 等），已合并进本分支，本分支相对 `origin/beta` 仅改本报告所述 8 个文件
- 隔离 worktree：`/work/bridge-lane-dashsess1418`
- 会话临时目录：`/tmp/lane-dashsess1418/`
- 范围：在既有 `internal/dash/data_envelope.go` 聚合信封与 dash 三态口径之上扩展；补磁盘转录增长口径、按池三拆、三源对账与红标；未重建聚合信封、未部署、未重启控制面、未改生产配置、未推 `beta`/`main`。

## 0. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `cc61fe157537`（12 位 hex，**不能单独证明沙箱**，仅记录） |
| 是否控制面 `hcss-ecs-47d5` | 否 ✅ |
| `/work/bridge` 正面核验 | 目录存在且为仓库 ✅ |
| 隔离 worktree | `/work/bridge-lane-dashsess1418` 于 `/work` 下创建 ✅ |
| `df -BG /work` | 可用 **107G**（≥20G）✅ |
| 凭据 | 经 capability broker（`origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，`credential.helper = !cred-git-helper`）；未匿名克隆、未记录凭据值 ✅ |
| 历史重建 | 上一回合会话迁移丢失旧 worktree/`/tmp`，已按当前 `origin/beta` 重建并完成开发/验证；本回合收尾前再复核 `/work/bridge` 与磁盘空间仍满足 Gate0 ✅ |

## 1. 问题与根因

原概览会话数存在三类失真：

1. **只认事件流/旧字段**：`sessions.jsonl` 缺失或事件流未覆盖正在跑的 `acp-remote` 会话时，概览会话数显示 0；而磁盘转录仍在增长。
2. **缺源伪装 0**：缺少 provider status（如 `colab.json`）或 codeg/transcripts 源不可用时，数字与普通 0 无状态区分，缺少 `No Data`/`Error` 三态。
3. **口径混算**：exec 槽位 `health.active`/`max_jobs` 与会话数混在一起；缺少按池 Colab/Kaggle/local 三拆及与 relay agents、codeg connections 的显式对账。

## 2. 实现（扩展现有聚合信封，不另起炉灶）

### 2.1 `internal/dash/session_reconcile.go`（新增）

- **磁盘转录增长口径 `SessionTranscripts`**：扫描 codeg `acp-transcripts`（递归，按会话 UUID 文件名小写去重）；
  - 只认 `.jsonl`，`.jsonl.gz`/`.gz` 计 `archive_skipped`，永不作为 live；
  - mtime 超过窗口（默认 `15m`，`Config.TranscriptStaleAfter` 可覆盖）不算增长；
  - 尾部解析兼容 `k`/`kind`/`type`/`sessionUpdate`/`update.sessionUpdate`/`params.update.sessionUpdate`/`p.sessionUpdate`；跳过尾随 `usage_update` 找最后有效事件：`turn_end` 判 settled，纯 `usage_update` 判 `usage_only`，两者均不算 live；
  - 目录缺失/未配置=`no_data`，读取失败=`error`，均不伪造 0；状态带 `updated_at`/`age_s`/`scope`/`detail`。
- **事件流 ∪ 转录增长 `mergeTranscriptsIntoRegistry`**：按实例 UUID 与事件流 `SID`/`Trace`/`Key` 归一化去重；记录 `event_live`/`transcript_live`/`transcript_added`/`transcript_overlap`；被 `DISCONNECT`/`RETRY`/`MIGRATE` 淘汰的 stale SID 不因同名转录复活；最终 `Live = EventLive + TranscriptAdded`，按池拆分。
- **Codeg 连接 `CodegConnections`**：复用 `sched.CodegConnectionAPI.ListConnections`（2s 超时）；按连接 UUID 小写去重，再用新鲜转录 UUID 兜底（`transcript_extra`/`transcript_overlap`）；API 未配置=`no_data`、调用失败=`error`，不按 0 连接。
- **三源对账 `SessionReconciliation`**：
  - 源：`session_registry`（事件+转录并集，带 `by_pool`）、`relay_agents`（`relay-status.json` `groups[].agents` 求和）、`codeg_connections`；
  - 检查：`registry_vs_codeg` 数值对账（`delta`），`registry_vs_relay` 与 `relay_vs_codeg` 仅存在性对账（口径不同，**绝不相加**）；
  - 任一源 `no_data`/`error`/过期 → `degraded`；已观测到的数值/存在性不一致 → `mismatch`；两者任一为真时 `ok=false` 且 summary 可读标出；`No Data` 源 `count` 为 `nil` 而非 0。

### 2.2 既有文件扩展

| 文件 | 改动 |
| --- | --- |
| `internal/dash/session_registry.go` | 增加 `live_ids`、`event_live`、`transcript_live`、`transcript_added`、`transcript_overlap`、`updated_at`/`age_s` 与去重内部字段；`cloneSessionRegistry` 深拷贝 |
| `internal/dash/dash.go` | `Config` 增加 `TranscriptsDir`/`TranscriptStaleAfter`/`CodegAPI`；`Snapshot` 增加 `session_transcripts`/`codeg_connections`/`session_reconcile`；`Refresh` 串起事件流→转录扫描（传入 stale SID 集合排除）→并集→codeg 连接→三源对账，并透传进概览 |
| `internal/dash/overview.go` | `OverviewSummary` 增加 `session_reconcile`；`overviewSources` 透传对账；会话总数与各池补齐 registry `age_s` 回退；口径文案更新为并集/按池/exec 单列 |
| `internal/dash/data_envelope.go` | 既有 `session_registry` 信封扩展 live 并集明细与 `updated_at`；新增 **3b `session_transcripts`**、**5b `codeg_connections`** 信封（三态/年龄/口径/错误保留），未新建聚合层 |
| `internal/dash/page.go` | 深灰阶响应式三源对账区 `#sessionRecon`：三源卡片 + 检查行；非 ok/过期/失配/degraded 红标（`.is-bad`，`Sess` 事实卡同步红标）；显示 `age_s` 与按池拆分；缺失显示 No Data/Error 而非 0；窄屏单列；无解释性填充文案 |
| `internal/dash/session_reconcile_test.go` | 新增回归测试（扫描规则/归档/过期/UUID 去重/按池、事件∪转录去重与 stale 不复活、codeg 去重与兜底、三源一致/失配/降级/No Data 非 0、端到端 Refresh + API/UI 回测） |

## 3. 验证（实测）

| 检查 | 结果 |
| --- | --- |
| `gofmt -w` 本次文件 | 通过（未改动的 `cmd/bridge/executorlink.go` 为仓库既有非本 lane 格式项） |
| `go vet ./internal/dash ./cmd/bridge` | PASS（exit 0） |
| `go test ./internal/dash ./internal/sessionlog ./internal/sched ./internal/relay ./internal/relayctl ./cmd/bridge` | PASS（全部 `ok`；`cmd/bridge` 25.630s，`internal/relay` 2.134s，`internal/dash` 已含全量测试） |
| `go test ./internal/dash -count=1` | PASS（`ok ... 9.411s`） |
| `go build -o /tmp/lane-dashsess1418/bridge ./cmd/bridge` | PASS |
| `git diff --check` | PASS（无空白/冲突标记） |
| 新增定向测试 | `TestScanTranscriptSessionsRulesDedupeAndPools`、`TestMergeTranscriptsWithRegistryDedupesAndKeepsStaleExcluded`、`TestCodegConnectionsDedupeByUUIDAndTranscriptFallback`、`TestSessionReconciliationThreeSources`、`TestRefreshReconcilesRegistryTranscriptsRelayAndCodeg` 全部 PASS |

### 3.1 API/UI 回测（无浏览器二进制，走 HTTP Handler 回测）

`TestRefreshReconcilesRegistryTranscriptsRelayAndCodeg` 使用真实 `Collector.Refresh` + `Collector.Handler`：

1. 写入事件流（2 条 active SID + 1 条 DISCONNECT stale SID）、磁盘转录（2 条重叠 + 1 条 local 新增 + 1 条 stale SID 同名转录）、provider status、`relay-status.json`（agents=3）与注入的 fake codeg 连接（含重复 UUID）。
2. 断言 `snap.SessionRegistry`: `EventLive=2`、`TranscriptAdded=1`、`TranscriptOverlap=2`、`Live=3`、池拆分 colab/kaggle/local 各 1；stale SID 不计入。
3. 断言三源一致 `SessionReconcile.OK=true`、三源三检固定输出、`/api/state?full=1` 响应存在 `session_reconcile`/`session_transcripts`/`codeg_connections`/`registry_vs_codeg`；GET `/` 页面含 `id="sessionRecon"` 锚点。
4. 再把 codeg 连接减少并清空转录目录，断言 `SessionReconcile.Mismatch=true` 且透传到 `Overview.SessionReconcile`（供 UI 红标）。
5. 单测覆盖缺失源：codeg 缺失 → `degraded`、源 `count=nil`、summary 含 `No Data`；codeg 调用失败 → `error` 保留原因且非 0 连接；transcript 目录缺失/未配置 → `no_data` 且无伪年龄；过期 relay → `degraded` 且 summary 标“过期”。

## 4. 上线后验收：UI 会话数 vs live-run 对账步骤

1. 将含本分支的 `bridge dash` 部署/重启到控制面；确认参数/环境：`-events-file` 指向 `sessions.jsonl`、`-snapshot-transcripts` 或 `CODEG_ACP_TRANSCRIPTS` 指向 `acp-transcripts` 目录、dash 进程能读到 `CODEG_TOKEN`/`CODEG_PORT`（或明确缺失）、`-relay-status` 指向当前 `relay-status.json`。
2. 打开面板概览，或抓取 `GET /api/state?full=1`，核对：
   - `overview.session_scope` 为 live 并集口径；`overview.sessions_age_s` 与每个池 `sessions_age_s` 有值（新鲜度为数字年龄，非伪 0）。
   - `overview.session_reconcile.sources` 含 `session_registry`（带 `by_pool`）、`relay_agents`、`codeg_connections`；`checks` 含 `registry_vs_codeg`（numeric）、`registry_vs_relay`/`relay_vs_codeg`（presence）。
   - 源不可用/文件缺失时，UI 三源卡片显示 `No Data`/`Error` 且 `count` 缺失（不是 `0`）；`overview.data_source_missing` / `data_sources[].status` 同步显式标出。
3. 核对 live-run 实际数字：在控制面执行 `bridge session list`（或 `bridge session ps`）与 `curl` codeg `/api/acp_list_connections`（带 token）；同时读取 `relay-status.json` `groups[].agents`，与本面板：
   - `SessionRegistry.live` / `overview.sessions` 及 `live_by_pool`（colab/kaggle/local）逐池对比事件流+磁盘增长口径；
   - `check registry_vs_codeg`: 期望 `left_count == right_count`，若不等 UI `recon-check` 与 `Sess` 事实卡应红标，按 delta 排查 codeg 漏报/连接残留；
   - `registry_vs_relay`/`relay_vs_codeg`: 只核对 `0↔非0` 存在性是否一致，不把 relay agents 与会话相加；不一致时 UI 红标。
4. 动态场景验收：
   - 启动一个真实会话：概览会话数应 +1（事件流或转录增长任一先出现均计数，UUID 重叠不重复加）；`age_s` 随后下降。
   - 正常结束回合：转录尾部变为 `turn_end` 后，若事件流无 running SID 则不再计 live；`usage_update` 单独尾部不算 live；`.jsonl.gz` 归档永不增加计数。
   - 制造一次 `DISCONNECT/RETRY/MIGRATE`：旧 SID 进入 `stale`/`stale_sids`，即使盘上残留同名转录也不得计回 live。
   - 临时移走 `relay-status.json` / 令 codeg 不可调用：对账显示 `No Data` 或 `Error` 并红标降级，会话数不得静默变 0；恢复后回到对账一致。

## 5. 新问题

1. **会话迁移再次丢失工作区**：本任务上一回合后宿主变为 `cc61fe157537`，旧隔离 worktree 与 `/tmp/lane-dashsess1418` 消失；已重新基于 `origin/beta` 重建并完成本轮全部实现与测试。建议迁移机制保留 lane worktree 或至少在迁移前推送分支，降低未提交工作丢失风险。
2. **本沙箱仍无 `lane_notify` MCP 工具面**：当前仅 bash/read/edit/write，无法发送 milestone/start/done 事件；已以分支提交 + marker 报告落盘供协调员核验收口（与既有 lane 报告一致）。生产代码无新增阻断问题。
3. **沙箱宿主无 codeg 凭据/转录目录**：真实 `collectCodegConnections` 发现失败时按设计输出 `no_data` + 明细（非 0），已由单测锁定；上线机器需按第 4 节确认 token/路径才能看到 `codeg_connections` 为 ok。
