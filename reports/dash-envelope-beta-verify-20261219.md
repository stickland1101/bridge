# dash 概览信封 beta 复核（DASH-ENVELOPE-BETA-VERIFY）

- 标记：`DASH-ENVELOPE-BETA-VERIFY-DONE`
- 分支：`fix/dash-envelope-beta-verify-20261219`
- 仓库/隔离目录：`bridge` / `/work/bridge-dash1018`
- 目标：beta `d5fdd31`（`merge(beta): batch BG batchbf`）
- 性质：**纯报告 + 验收脚本，未改生产代码，未部署**。新增文件只有本报告与 `scripts/acceptance-dash-envelope-beta-verify-20261219.sh`。
- 前端：未改前端；不涉及副标题/说明标签。

## 0. Gate0（落点、仓库、凭据路径、磁盘）

| 条件 | 实测 |
|---|---|
| 落租约宿主 | 宿主名 `d487938ae0ea`（12 位 hex）。**不单独用主机名证明沙箱**；以 `/work` 落点、`/work/bridge` git 仓与 MCP 工作区路径共同判断。 |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` → `true`。 |
| remote 经 insteadOf 指向 broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*\.insteadof'` 含 `https://github.com/`、`git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（另有 cnb 两条）。未匿名直连 github.com。 |
| `df >= 20G` | `/work` 所在 overlay 可用约 107G（`108G` 容量、`1.6G` 已用、`2%`），满足。 |

隔离：`/work/bridge-dash1018` 为独立 clone（唯一后缀 `1018`），非共享 checkout；本轮会话专属临时目录 `/tmp/dash-env-beta-verify-CapqfK`。凭据只经 capability broker 的 URL 注入，未读取、未记录 token/口令。

> 环境说明：会话恢复后 `/work` 被重建，beta 现头为 `eada121`。`d5fdd31` 仍是其祖先；本 lane 按任务指定核对 `d5fdd31`，隔离 checkout 与报告支均固定在 `d5fdd31`，未把新 beta 的文档/合并提交混入结论。

## 1. 三项代码在位

| 项 | 代码锚点 | 关键提交（均已是 `d5fdd31` 祖先） | 单测锚点 |
|---|---|---|---|
| 缺池 no_data 语义 | `internal/dash/overview.go`：`providerSourceChecked`、缺源/过期/registry 不可用分支（约 307-354 行）；`internal/dash/data_envelope.go`：`provider_status` 聚合与 `provider_status.<pool>` 规范条目（约 233-327 行） | `ef211d0`、`7d1b015`、`cbfc6b4`、`c35d293`、`8baacd9` | `TestOverviewBothProviderSourcesMissing`、`TestOverviewColabProviderSourceMissingOnly`、`TestOverviewKaggleProviderSourceMissingOnly`、`TestProviderStatusEnvelopeMissing*`、`TestRefreshDataSourceEnvelopesMissingNoDataNotZero` |
| 会话数 live 计数 | `internal/dash/session_registry.go`：`buildSessionRegistry` 按 SID/trace 归并，只计 running，排除 DISCONNECT/RETRY/MIGRATE 淘汰的 stale；`internal/dash/session_reconcile.go`：`scanTranscriptSessions`、`mergeTranscriptsIntoRegistry`（UUID 去重并集）；`internal/dash/dash.go` 约 1080-1171 行组装 | `826fb12`、`9bdcb8b`、`8e4c6b5`、`6f61e0b` | `TestOverviewSessionCountExcludesStaleSIDsFromSessionLog`、`TestOverviewPerPoolAggregationUsesLiveRegistry`、`TestMergeTranscriptsWithRegistryDedupesAndKeepsStaleExcluded`、`TestLiveSessionsAtExcludesStaleSIDs` |
| Colab 数据源 | `internal/dash/overview.go`：Colab 池 provider 缺失/过期与池归属；`internal/dash/provider_status.go`：`provider-status/colab.json` discovery；`hasColabProviderStatus` 以文件/条目存在为准，不以目录存在冒充 | `9b1be45`、`43d800b`、`8baacd9`、`7d1b015` | `TestOverviewMarksColabDataSourceMissing`、`TestOverviewIncludesColabSessionsEndToEnd`、`TestOverviewColabUsesProviderStatusWhenProbeFails`、`TestOverviewColabProviderStatusNullMaxNotZero`、`TestProviderStatusEnvelopeMissingColabPoolNotOK` |

## 2. 验证（模块 / 确切命令 / 结果原文）

### 2.1 目标单测

脚本内执行：

```text
$ cd /work/bridge-dash1018
$ go test ./internal/dash ./internal/sessionlog \
  -run 'TestOverview(BothProviderSourcesMissing|KaggleProviderSourceMissingOnly|ColabProviderSourceMissingOnly|MarksColabDataSourceMissing|SessionCountExcludesStaleSIDsFromSessionLog|PerPoolAggregationUsesLiveRegistry|IncludesColabSessionsEndToEnd|ColabUsesProviderStatusWhenProbeFails|ColabProviderStatusNullMaxNotZero)$|TestProviderStatusEnvelopeMissing(ColabPoolNotOK|KagglePoolNoData|BothPoolsNoData)$|TestRefreshDataSourceEnvelopesMissingNoDataNotZero$|TestMergeTranscriptsWithRegistryDedupesAndKeepsStaleExcluded$|TestLiveSessionsAtExcludesStaleSIDs$|TestBuildSessionsMarksStaleUntilResume$' \
  -count=1 -v -timeout 180s
```

结果摘录（全部 PASS）：

```text
--- PASS: TestRefreshDataSourceEnvelopesMissingNoDataNotZero (0.02s)
--- PASS: TestOverviewBothProviderSourcesMissing (0.00s)
--- PASS: TestOverviewKaggleProviderSourceMissingOnly (0.00s)
--- PASS: TestOverviewColabProviderSourceMissingOnly (0.00s)
--- PASS: TestOverviewSessionCountExcludesStaleSIDsFromSessionLog (0.02s)
--- PASS: TestOverviewPerPoolAggregationUsesLiveRegistry (0.00s)
--- PASS: TestOverviewMarksColabDataSourceMissing (0.03s)
--- PASS: TestOverviewIncludesColabSessionsEndToEnd (0.03s)
--- PASS: TestOverviewColabUsesProviderStatusWhenProbeFails (0.02s)
--- PASS: TestOverviewColabProviderStatusNullMaxNotZero (0.01s)
--- PASS: TestProviderStatusEnvelopeMissingColabPoolNotOK (0.02s)
--- PASS: TestProviderStatusEnvelopeMissingKagglePoolNoData (0.02s)
--- PASS: TestProviderStatusEnvelopeMissingBothPoolsNoData (0.03s)
--- PASS: TestMergeTranscriptsWithRegistryDedupesAndKeepsStaleExcluded (0.00s)
--- PASS: TestLiveSessionsAtExcludesStaleSIDs (0.00s)
--- PASS: TestBuildSessionsMarksStaleUntilResume (0.00s)
```

### 2.2 全包回归

```text
$ GOPROXY=off go test ./internal/dash ./internal/sessionlog -count=1 -timeout 300s
ok  github.com/stickland1101/bridge/internal/dash  32.246s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.922s
```

（`GOPROXY=off` 只为本机依赖已缓存时避免外网探测；不改变被测代码。）

### 2.3 真启动 dash + 真实 GET /api/state

模块：`cmd/bridge dash`（真实二进制）→ `GET /api/state?full=1`。

确切命令：

```text
$ cd /work/bridge-dash1018
$ GOPROXY=off ./scripts/acceptance-dash-envelope-beta-verify-20261219.sh
```

脚本内部：`go build -o <tmp>/bridge ./cmd/bridge`；两次 `bridge dash -listen 127.0.0.1:<free port> -interval 1 ...`；每次 `curl -sS -o <state.json> -w '%{http_code}' 'http://127.0.0.1:<port>/api/state?full=1'`。

结果原文（脱敏 rc/状态码）：

```text
go build ./cmd/bridge rc=0
GET /api/state name=missing curl_rc=0 http_status=200
smoke A assertions rc=0 (missing pools flagged no_data/data_source_missing)
GET /api/state name=live curl_rc=0 http_status=200
smoke B assertions rc=0 (live=3 colab=1 local=2; transcript +1 overlap=1; reconcile event-only=2)
ACCEPTANCE OK root=/tmp/.pi/agent/sessions/tmp/dash-envelope-beta-verify.4J4pkJ
```

启动行原文：

```text
bridge dash 已启动: http://127.0.0.1:39059/  采集 1s · 历史 90 点 · 认证 关闭（仅回环）
bridge dash 已启动: http://127.0.0.1:52753/  采集 1s · 历史 90 点 · 认证 关闭（仅回环）
```

#### 冒烟 A：缺池不报可信 0

fixture：provider-status 目录为空；不配置 sessions 事件文件。

`/api/state` 字段摘录：

```json
{"overview":{"sessions":0,"sessions_status":"no_data","data_source_missing":true,"incomplete":true,
 "pools":[{"pool":"colab","sessions":0,"sessions_status":"no_data","data_source_missing":true,"incomplete":true,"sessions_error":"provider-status/colab.json 不存在，Colab 会话数未知"},
          {"pool":"kaggle","sessions":0,"sessions_status":"no_data","data_source_missing":true,"incomplete":true,"sessions_error":"provider-status/kaggle.json 不存在，Kaggle 会话数未知"}]},
 "data_sources":[{"source":"provider_status","status":"no_data","observed":false},
                 {"source":"provider_status.colab","status":"no_data","observed":false},
                 {"source":"provider_status.kaggle","status":"no_data","observed":false}]}
```

说明：`sessions` 数值字段仍为兼容的 `0`，但语义由 `sessions_status=no_data`、`data_source_missing=true`、`incomplete=true`、`sessions_error` 与 `data_sources` 信封共同表达；**缺失不是可信 0**。前端按 no_data 显示 No Data。

#### 冒烟 B：live 计数 + 转录并集 + Colab 源在位

fixture：`sessions.jsonl` 含 Colab live 1、已 DISCONNECT 的旧 SID、local live 1；provider-status 的 `colab.json`/`kaggle.json` 各上报 `active=9/7`（max 12/8）；转录目录含 1 个与事件 SID 重叠的 UUID、1 个新 UUID、1 个 stale SID 同名转录、1 个 `turn_end` 已收敛转录。

`/api/state` 字段摘录：

```json
{"overview":{"sessions":3,
  "pools":[{"pool":"colab","sessions":1,"live_sessions":1,"sessions_status":"ok","data_source_missing":null},
           {"pool":"kaggle","sessions":0,"live_sessions":0,"sessions_status":"ok","data_source_missing":null},
           {"pool":"local","sessions":2,"live_sessions":2,"sessions_status":"ok","data_source_missing":null},
           {"pool":"device","sessions":0,"live_sessions":0,"sessions_status":"ok","data_source_missing":null}],
  "sessions_status":"ok"},
 "session_registry":{"known":true,"live":3,"event_live":2,"transcript_live":2,"transcript_added":1,"transcript_overlap":1,"live_by_pool":{"colab":1,"device":0,"kaggle":0,"local":2}},
 "session_transcripts":{"status":"ok","live":2,"fresh":2,"settled":1,"stale_session_skipped":1},
 "reconcile_registry":{"key":"session_registry","status":"ok","count":2,"detail":"event_live=2 stale_sids=1 source=.../sessions.jsonl"},
 "provider_status":[{"source":"provider_status","status":"ok","observed":true},
                    {"source":"provider_status.colab","status":"ok","observed":true},
                    {"source":"provider_status.kaggle","status":"ok","observed":true}]}
```

对账口径：概览 `sessions=3` = 事件 live 2（Colab 1 + local 1）+ 转录新增 1；provider 自报的 9/7 被 live registry 覆盖，未混加；已 DISCONNECT 的旧 SID 不计；与事件 SID 重叠的转录只算一次；`turn_end` 转录不计 live。`session_reconcile` 的 registry 源保持**独立事件口径** `count=2`，没有拿转录增强后的 3 冒充独立观测。

## 3. 新问题

**by_pool 在 `cloneSessionReconciliation` 中被清空（beta d5fdd31 已存在）。**

- 现象：`/api/state` 的 `session_reconcile.sources[0]` 有 `count=2`，但没有 `by_pool`。
- 证据：`internal/dash/session_reconcile.go` 约 172-176 行先把 `s.ByPool` 赋值为新 map，再 `range s.ByPool`，循环对象已是空 map。临时探针（未提交）原文：`in=map[colab:1 local:1] out=map[]`。
- 影响：对账 API/面板看不到按池拆分；总数与对账检查不受影响。
- 建议 executor：range 前保留旧引用（`old := s.ByPool; s.ByPool = make(...); for k, v := range old {...}`），或在赋值前完成复制。
- 已 `lane_notify` milestone（seq=1，`1-milestone-20261219T025947Z.json`）。本 lane 纯报告，未改生产代码。

## 4. 改动与推送

- 新增 `scripts/acceptance-dash-envelope-beta-verify-20261219.sh`（可重复执行的真启动/真调用验收）。
- 新增本报告。
- 只推 `fix/dash-envelope-beta-verify-20261219`；不推 main/beta，不删分支，不部署。

DASH-ENVELOPE-BETA-VERIFY-DONE
