# dash 会话计数与缺池 no_data 语义复核（DASH-SESSION-COUNT-VERIFY）

- 任务分支：`fix/dash-session-count-verify-20261219`
- 标记：`DASH-SESSION-COUNT-VERIFY-DONE`
- 基线：`beta` @ `97257ca92aefd5ba6f30f7d2eb6b2bc911c87c3f`（开工 `ls-remote`）。复核期间其他 lane 把 beta 前进到 `4ae72f727e115fff59851bcf926a9890d3ada18a`；已核实 `97257ca` 仍是新头祖先，且 `internal/dash`、`internal/sessionlog` 在两 head 间无 diff，故本报告结论同样适用于新头。
- 隔离仓库：`/work/bridge-dashcount-0648`
- 会话临时目录：`/tmp/dashcount-0648/`
- 性质：**纯报告/复核，未改生产代码**。本报告是唯一改动；冒烟使用真实编译出的 `bridge dash` 二进制与真实 `GET /api/state`。

## 0. Gate0（落点、仓库、凭据路径、磁盘）

| 检查 | 结果 |
| --- | --- |
| hostname | 执行端 `aa52c79dba52`（12 位 hex）。**未单独用主机名证明沙箱**；结合 MCP `workspace_info` 的 `remote_cwd=/work/bridge`、`remote_root=/work/bridge` 与本地 `/work` 命令落点判断。 |
| `/work` | 存在；`df -h /work` 显示 overlay 可用 **107G**（≥20G）。 |
| `/work/bridge` | 正面核验为 git 仓（`git rev-parse --is-inside-work-tree` = `true`）。 |
| origin | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（capability broker，非匿名直连 github.com）。 |
| insteadOf | `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`，以及 `git@github.com:` 同前缀；另有 cnb 两条。 |
| 克隆方式 | 隔离目录内 `git clone --branch beta --single-branch <broker origin>`，未读取/回显任何凭据。 |
| 共享 checkout | 未使用；所有读写在本 lane 的 `/work/bridge-dashcount-0648`，临时状态在 `/tmp/dashcount-0648/`。 |

## 1. beta 现头是否已含修复

### 1.1 编号与语义锚点

仓库内 `rg '5736|6345'`（排除 `reports/` 后也无命中）没有找到这两个编号的直接引用，因此不能把编号硬映射到某个 commit。本次按任务给出的语义锚点复核：

- 会话数按**实际 live 会话**计，而不是 provider 自报的 `sessions.active`；
- `provider-status/<pool>.json` 缺池时必须是 **no_data**，不能当作可信的 `0`。

### 1.2 关键提交是否为 beta 现头祖先

在 `beta@97257ca` 上执行 `git merge-base --is-ancestor <commit> HEAD`，全部为真：

| 提交 | 时间（UTC） | 主题 | 是否 beta 祖先 |
| --- | --- | --- | --- |
| `826fb12` | 2026-12-15T21:18:25Z | dash: count live sessions from registry/connection state | 是 |
| `8e4c6b5` | 2026-12-15T10:19:30Z | fix(dash): dedupe same-name history in overview and count sessions by registry | 是 |
| `9bdcb8b` | 2026-12-16T06:46:07Z | fix(dash): reconcile live session count across registry, transcripts, relay, codeg | 是 |
| `cbfc6b4` | 2026-12-18T19:54:14Z | fix(dash): report no_data when the session registry is unavailable | 是 |
| `7d1b015` | 2026-12-16T08:06:57Z | dash: mark kaggle provider-status missing/stale in overview | 是 |
| `79296ba` | 2026-12-16T03:13:48Z | dash: add per-source data envelopes and UUID dedupe | 是 |
| `56863ae` | 2026-12-16T14:03:47Z | Make dashboard observations passive and distinguish unknown from zero | 是 |

**结论：代码层已含。** 这只证明修复提交在 beta 历史中；**不能证明线上运行的就是 beta@97257ca/4ae72f7**（无生产 dash 凭据/进程清单，见 §4）。

## 2. 口径核对（代码 + 真启动）

### 2.1 live 会话口径

`internal/dash/overview.go`：

- registry 已知（`src.Registry.Known`）时，每池 `sessions` 直接取 `SessionRegistry.LiveByPool[pool]`，并写 `live_sessions`；
- registry 不可用时才回退卡片 `registryCardSessions`（`b.Sessions`，或 `max_sessions-free_sessions`）；
- `health.active`（exec 任务槽）单独累计到 `active/max_jobs`，不与会话数混算；
- `RETRY/DISCONNECT/MIGRATE` 淘汰且无后续重连的旧 SID 不计 live；`END` 不计 live。

### 2.2 缺池 no_data 口径

`internal/dash/overview.go` 与 `internal/dash/provider_status.go`：

- `provider-status/<pool>.json` 不存在且该池没有会话信号时：`data_source_missing=true`、`sessions_status=no_data`、`incomplete=true`，并带明确原因，**不合成可信 0**；
- provider status 存在但超过 300s：`stale`，保留最后已知值并标 `incomplete`；
- registry 不可用、provider-status 新鲜但该池无在线卡片且会话数为 0：仍是 `no_data`（`cbfc6b4`）；
- `data_sources` 信封对 `provider_status` 聚合与 `provider_status.colab/kaggle` 单体都输出 `expected=true`、`status=no_data`、`observed=false`，且不伪造 `age_s`。

## 3. 验证（模块 / 确切命令 / 结果原文，已脱敏）

### 3.1 单测

```text
$ cd /work/bridge-dashcount-0648
$ go test ./internal/dash ./internal/sessionlog \
  -run 'TestOverviewSessionCountExcludesStaleSIDsFromSessionLog|TestOverviewPerPoolAggregationUsesLiveRegistry|TestOverviewMarksColabDataSourceMissing|TestOverviewFreshProviderWithoutRegistryIsNoData|TestProviderStatusEnvelopeMissing|TestOverviewBothProviderSourcesMissing|TestOverviewKaggleProviderSourceMissingOnly|TestOverviewColabProviderSourceMissingOnly|TestLiveSessionsAtExcludesStaleSIDs|TestBuildSessionsMarksStaleUntilResume' \
  -count=1 -v -timeout 180s
--- PASS: TestOverviewBothProviderSourcesMissing (0.00s)
--- PASS: TestOverviewKaggleProviderSourceMissingOnly (0.00s)
--- PASS: TestOverviewColabProviderSourceMissingOnly (0.00s)
--- PASS: TestOverviewFreshProviderWithoutRegistryIsNoData (0.00s)
--- PASS: TestOverviewSessionCountExcludesStaleSIDsFromSessionLog (0.01s)
--- PASS: TestOverviewPerPoolAggregationUsesLiveRegistry (0.00s)
--- PASS: TestOverviewMarksColabDataSourceMissing (0.01s)
--- PASS: TestProviderStatusEnvelopeMissingColabPoolNotOK (0.00s)
--- PASS: TestProviderStatusEnvelopeMissingKagglePoolNoData (0.00s)
--- PASS: TestProviderStatusEnvelopeMissingBothPoolsNoData (0.00s)
--- PASS: TestLiveSessionsAtExcludesStaleSIDs (0.00s)
--- PASS: TestBuildSessionsMarksStaleUntilResume (0.00s)
PASS
ok  github.com/stickland1101/bridge/internal/dash  0.068s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.007s
```

全包回归：

```text
$ go test ./internal/dash ./internal/sessionlog -count=1 -timeout 300s
ok  github.com/stickland1101/bridge/internal/dash  14.856s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.111s
```

### 3.2 真启动 dash + 真实 GET /api/state

编译：

```text
$ cd /work/bridge-dashcount-0648
$ go build -o /tmp/dashcount-0648/bridge ./cmd/bridge
（rc=0）
```

#### 冒烟 A：provider 自报 active=9/7，但实际 live 只有 1+1

fixture：`sessions.jsonl` 12 条事件（colab live 1、colab 已 DISCONNECT 的旧 SID、kaggle 已 END、local live 1）；`provider-status/colab.json` 与 `kaggle.json` 各 1 份，`sessions.active` 分别为 9/7；backends 只有 local。

```text
$ ROOT=/tmp/dashcount-0648/smoke1
$ HOME=$ROOT/home /tmp/dashcount-0648/bridge dash -listen 127.0.0.1:18765 -interval 1 \
  -config $ROOT/backends.json -events-file $ROOT/sessions.jsonl -provider-status-dir $ROOT/provider-status \
  -state '' -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue '' \
  -bridge-db '' -executor-telemetry-db '' -relay-control '' -relay-status '' \
  -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file '' \
  -logs-file $ROOT/logsources.json -sched '' -leases '' -colab-lease '' -kaggle-lease '' \
  -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -lease-params '' \
  -colab-control '' -colab-health '' -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false
$ curl -sf 'http://127.0.0.1:18765/api/state?full=1'
```

结果原文（字段摘录，curl rc=0）：

```text
rev 3 overview_sessions 2 status ok missing None incomplete False
colab {'online': 1, 'sessions': 1, 'live_sessions': 1, 'sessions_status': 'ok', 'data_source_missing': None, 'incomplete': False}
kaggle {'online': 1, 'sessions': 0, 'live_sessions': 0, 'sessions_status': 'ok', 'data_source_missing': None, 'incomplete': False}
local {'online': 1, 'sessions': 1, 'live_sessions': 1, 'sessions_status': 'ok', 'data_source_missing': None, 'incomplete': False}
registry_known True live 2 live_by_pool {'colab': 1, 'device': 0, 'kaggle': 0, 'local': 1}
```

说明：概览 `sessions=2` 等于 registry live（colab 1 + local 1）；provider 的 9/7 未混加，已结束/已断开的会话未计。

#### 冒烟 B：缺 colab/kaggle provider-status 时必须是 no_data

fixture：provider-status 目录为空；不提供 `sessions.jsonl`（`-events-file ''`）。

```text
$ ROOT=/tmp/dashcount-0648/smoke2
$ HOME=$ROOT/home /tmp/dashcount-0648/bridge dash -listen 127.0.0.1:18766 -interval 1 \
  -config $ROOT/backends.json -events-file '' -provider-status-dir $ROOT/provider-status \
  -state '' -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue '' \
  -bridge-db '' -executor-telemetry-db '' -relay-control '' -relay-status '' \
  -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file '' \
  -logs-file $ROOT/logsources.json -sched '' -leases '' -colab-lease '' -kaggle-lease '' \
  -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -lease-params '' \
  -colab-control '' -colab-health '' -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false
$ curl -sf 'http://127.0.0.1:18766/api/state?full=1'
```

结果原文（字段摘录，curl rc=0）：

```text
rev 1 overview_sessions 0 status no_data missing True incomplete True
overview_error provider-status/colab.json 不存在，Colab 会话数未知
colab {'online': 0, 'sessions': 0, 'live_sessions': None, 'sessions_status': 'no_data', 'data_source_missing': True, 'incomplete': True, 'sessions_error': 'provider-status/colab.json 不存在，Colab 会话数未知'}
kaggle {'online': 0, 'sessions': 0, 'live_sessions': None, 'sessions_status': 'no_data', 'data_source_missing': True, 'incomplete': True, 'sessions_error': 'provider-status/kaggle.json 不存在，Kaggle 会话数未知'}
has_sessions_key True registry None
```

同一响应的 `data_sources` 摘录：

```text
{'source': 'provider_status', 'status': 'no_data', 'expected': True, 'observed': False, 'age_s': None,
 'detail': '未发现 provider-status/*.json（目录: /tmp/dashcount-0648/smoke2/provider-status） missing=colab,kaggle',
 'scope': 'provider-status/<provider>.json 冻结契约：backends 是当前态、events 是历史流；期望池 colab/kaggle 齐全才算 ok，任一缺失=No Data，不按 0'}
{'source': 'provider_status.colab', 'status': 'no_data', 'expected': True, 'observed': False, 'age_s': None,
 'detail': 'provider-status/colab.json 不存在（缺失=No Data，不按 0；目录: ...）'}
{'source': 'provider_status.kaggle', 'status': 'no_data', 'expected': True, 'observed': False, 'age_s': None,
 'detail': 'provider-status/kaggle.json 不存在（缺失=No Data，不按 0；目录: ...）'}
```

说明：JSON 里 `sessions` 仍是数值 `0`（兼容字段），但语义由 `sessions_status=no_data`、`data_source_missing=true`、`incomplete=true`、`sessions_error` 与 `data_sources` 信封共同表达；**缺失不等于可信 0**。前端 `page.go` 也按 `sessNoData` 显示 No Data。

#### 冒烟 C：增量心跳仍带 overview/sessions

```text
$ ROOT=/tmp/dashcount-0648/smoke3
$ HOME=$ROOT/home /tmp/dashcount-0648/bridge dash -listen 127.0.0.1:18767 -interval 1 \
  -config $ROOT/backends.json -events-file $ROOT/sessions.jsonl -provider-status-dir $ROOT/provider-status \
  -state '' -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue '' \
  -bridge-db '' -executor-telemetry-db '' -relay-control '' -relay-status '' \
  -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file '' \
  -logs-file $ROOT/logsources.json -sched '' -leases '' -colab-lease '' -kaggle-lease '' \
  -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -lease-params '' \
  -colab-control '' -colab-health '' -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false
$ curl -sf 'http://127.0.0.1:18767/api/state?full=1'
$ curl -sf 'http://127.0.0.1:18767/api/state?rev=3'
```

结果原文（字段摘录，curl rc=0）：

```text
full_rev 3 full_overview_sessions 1
hb_unchanged True hb_rev 3 hb_has_overview True hb_overview_sessions 1
hb_colab {'sessions': 1, 'live_sessions': 1, 'sessions_status': 'ok'}
```

未使用任何凭据；命令与输出中没有 token/口令。

## 4. 残余缺口清单

1. **`sessions` 数值字段在 no_data 时仍是 0**：语义靠 `sessions_status/data_source_missing/incomplete/sessions_error` 区分。前端已读状态，但外部消费者若只读 `sessions` 仍会把缺失误当 0。若契约要更硬，需要新增可空字段或 `sessions_known`，不是本次无授权可改的。
2. **registry 不可用时的 provider 回退是估计值**：`sessions` 可能来自 `sessions.active` 或 `max-free`，没有独立的 `sessions_source` 字段；目前只能看 `session_registry.known=false` 且 `live_sessions` 缺失来识别。
3. **多事件尾部窗口/双语义仍未统一**：dash 概览读 500 条，`collect-dash` 读 4096 条，dash 回读 DB 上限 5000 行；DB 的 `sessions` 是生命周期快照（含 ended，stale 映射 active），概览是 running live 并集。两者不能直接相等比较（与 `DASH-CALIBRATED-RECHECK-20261219.md` 结论一致）。
4. **缺 provider 文件 + registry 已知为 0 时仍标 no_data**：这是保守的“假未知”，不是假 0；本次未改，因为任务要求缺池保持 no_data，且没有明确的契约授权去放宽。
5. **device 池没有 provider-status 期望源**：registry 不可用时，device 的 `sessions=0/status=ok` 与真实 0 无法从状态字段区分，只能结合卡片与 registry 判断。
6. **线上数字与运行 sha 未验证**：本 lane 无生产 dash 凭据/日志访问；只能证明 beta 代码含修复并在本地真实二进制冒烟通过。部署后仍需按 `/api/state.overview.sessions ↔ session_registry.live`、provider active 单列、缺失池 no_data 的判据回测。

## 5. 改动与推送

- 改动：仅本报告文件；未改生产代码、部署配置，未重启任何服务。
- 只推本分支 `fix/dash-session-count-verify-20261219`；不推 `main`/`beta`，不删任何分支。
- 推送后以 `git ls-remote` 自核本分支头；结果见 `lane_notify` done 摘要。
- 同期 `beta` 从 `97257ca` 前进到 `4ae72f7` 是其他 lane 的推送，不是本 lane 所为；本 lane 未推送也未删除 beta。

## 新问题

无新增阻塞问题；§4 为残余/部署后复核项，不是新回归。

DASH-SESSION-COUNT-VERIFY-DONE
