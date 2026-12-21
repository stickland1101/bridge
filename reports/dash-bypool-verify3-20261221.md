# dash 逐池对账复验 3（DASH-BYPOOL-VERIFY3-DONE）

- 任务分支：`fix/dash-bypool-verify3-20261221`（repo `bridge`）
- 标记：`DASH-BYPOOL-VERIFY3-DONE`
- 复验对象：已部署 `f71f9ec`（`origin/main`，`Merge pull request #49 ... spawn-rootfix-main-cherrypick-20261221`）
- 前序：`7296` = verify2 结算 `e1314872`（`DASH-BYPOOL-VERIFY2-DONE`，报告 `reports/dash-bypool-verify2-20261221.md`）
- 隔离仓库：`/work/lane-dash-bypool-verify3-20261220214307-11244/repo`
- 会话临时目录：`/tmp/lane-dash-bypool-verify3-20261220214307-11244/`
- 检查时间：`2026-12-20T21:43Z`–`21:52Z`

## 0. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `30e3c7086b9f`（12 位 hex，≠ 禁用主机名 `hcss-ecs-47d5`）；另正面核验 `/work` 存在可写，故不判 BLOCKED。 |
| 磁盘 | `df -h /work /tmp`：overlay 108G，可用 **107G**（≥20G）。 |
| origin | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker 前缀）。 |
| insteadOf / 凭据 | 全局 gitconfig 已含 GitHub https/ssh、cnb https/ssh 四条 rewrite 与 `credential.helper=!cred-git-helper`；隔离仓直接 `git clone <broker URL>`，未匿名克隆私仓、未直连 GitHub。 |
| 目标仓 | `/work/bridge` 是 git checkout（HEAD `f71f9ec`）；本 lane 的写入只发生在隔离仓与 `/tmp` 会话目录。 |

## 1. `f71f9ec` 是否包含 verify2（7296）的结算

| 检查 | 结果 |
| --- | --- |
| `git merge-base HEAD e1314872` | `d7847e40`（PR #48 的 beta 合并点），不是 verify2 之后的头 |
| `git merge-base --is-ancestor e1314872 f71f9ec` | 否（exit 1） |
| `git merge-base --is-ancestor c6b614dc f71f9ec`（SID 修复） | 否（exit 1） |
| `git merge-base --is-ancestor e0a5d610 f71f9ec`（7267 缺失不合成 0） | 否（exit 1） |
| 时间关系 | verify2 头 `e1314872` = `2026-12-20T21:21:40Z`；`f71f9ec` 提交时间 = `2026-12-20T21:23:37Z`（+08:00 05:23:37）。相差 2 分钟，**并未合入 main**。 |
| 代码事实 | `f71f9ec` 的 `sessionEventFromRow` 仍对 sessionlog payload 无条件用行 `SessionID` 回填 `SID`；`scanTranscriptSessions` 仍在 `no_data/error` 时发布 `live_by_pool` 全 0。两处 verify2 修复均不在部署头。 |
| 供给水位 | `git cat-file -e f71f9ec:internal/bridgedb/supply_watermark.go` 失败（exit 128）：`pool_watermark`/供给水位功能不在 `f71f9ec`，relay 逐池供给数在该部署头无法测量。 |

结论：**部署头 `f71f9ec` 不包含 7296 verify2 的结算**；verify2 的修复只存在于其分支/beta 线。

## 2. 数字（真实 dash HTTP API，本地 fixture）

fixture：4 条逻辑会话（shim `START` 只有 trace + ACP `CONNECT` 带 sid + heartbeat），
4 个新鲜转录（colab 2、kaggle 1、local 1），3 个 relay group 共 6 agents。
真实链路：`go build ./cmd/bridge` → `bridge db collect-dash -once` → 启动真实 dash →
真实 `GET /api/state?full=1`。

| 项 | `f71f9ec`（修复前） | 本分支（修复后） |
| --- | --- | --- |
| `session_transcripts.live` / `live_by_pool` | 4 / `{colab:2, kaggle:1, local:1, device:0}` | 同左（4 / `{2,1,1,0}`） |
| `session_registry.live` / `live_by_pool` | **8** / `{colab:2, kaggle:1, local:5, device:0}` | **4** / `{colab:2, kaggle:1, local:1, device:0}` |
| `session_reconcile.sources[session_registry].count` / `by_pool` | **8** / `local:5` | **4** / `local:1` |
| 缺失转录目录时 `session_transcripts` | `status=no_data`，但 `live_by_pool={colab:0,kaggle:0,local:0,device:0}` | `status=no_data`，`live_by_pool=null`（省略） |
| 统一 DB `sessions_rows` / `events_rows` | 8 / 12 | 8 / 12（采集侧生命周期快照，读侧修复不改变它） |
| relay 逐池供给 | 不可测：`f71f9ec` 无 `pool_watermark`/供给水位 | 同左（本 lane 未引入该功能） |

修复前 `8 = 2+1+5` 与转录 `4 = 2+1+1` 的差正是同一逻辑会话被 shim `START` 与 ACP
`CONNECT` 拆成两条（local 多出 4）。修复后 registry 与转录逐池完全一致（4 = 4）。
`verify2` 报告中的 relay 三池数（`colab 3, kaggle 1, local 2`，合计 6）是 beta 上
`pool_watermark` 口径；`f71f9ec` 没有该功能，不能把那些数当成部署头的现网数。

## 3. 新鲜度（freshness）

| 数据 | 时间/年龄 | 说明 |
| --- | --- | --- |
| 本地 fixture 转录 | `age_s=2`–`3`（冒烟运行时刻） | mtime 新鲜，非归档 |
| relay-status fixture | `updated=now` | 仅供本地对账 |
| 本次检查 | `2026-12-20T21:50:31Z`–`21:52Z` | 见 `date -u` |
| verify2 基线 | `e1314872` @ `2026-12-20T21:21:40Z` | 约 30 分钟前 |
| `f71f9ec` 提交 | `2026-12-20T21:23:37Z`（+08:00 `05:23:37`） | 提交时间 ≠ 部署时间，部署时刻未知 |
| 现网 dash 数据 | **UNKNOWN** | 无凭据；`2026-12-20T21:50:34Z` 响应全部 401，无法取得 `/api/state` 数值 |

## 4. 口径（calibre / 分母不同，不可直接相等）

| 口径 | 来源 | 含义 |
| --- | --- | --- |
| `overview.sessions` | registry 已知时 | live 并集（事件 live ∪ 新鲜转录新增，按 UUID 去重） |
| `session_registry.live` | `buildSessionRegistry` | 事件按 trace/sid 归并后的 live 并集 |
| `session_transcripts.live` | 磁盘转录扫描 | `.jsonl`、mtime 新鲜、尾部非 `turn_end`/仅 `usage_update`、去重；是增长启发式，不是进程存活证明 |
| `session_reconcile.sources[].count` | 对账源 | 每源自己的计数，`relay_agents` 只做存在性/总数对账，不与会话数相加 |
| 统一 DB `sessions` 行 | `collect-dash` | `BuildSessionsAt` 生命周期快照（含 ended/lost/stale→active），**不是 live** |
| `relay_agents` / `pool_watermark` | relay 状态 + 供给水位 | 仅 `f71f9ec` 之后的 beta 线存在；本部署头没有 |

因此 `collect sessions_rows=8` 与 `registry live=8` 看似相同只是巧合；修复后
`registry live=4`、DB 仍 8，两者本来就不是同一分母，不能据此判“丢会话”。

## 5. 冒烟（模块 + 确切命令 + 结果）

模块：`internal/dash`（`session_reconcile.go`、`unified_sources.go`）+ 真实
`cmd/bridge` dash HTTP；真实 `db collect-dash` 生产链，无生产凭据/部署。

修复后（本分支 `1376e242`）：

```text
$ cd /work/lane-dash-bypool-verify3-20261220214307-11244/repo
$ TMPDIR=/tmp/lane-dash-bypool-verify3-20261220214307-11244 \
    bash scripts/acceptance-dash-bypool-verify3-20261221.sh
build_rc=0
collect_ok=true sessions_rows=8 events_rows=12
transcripts={"age_s": 3, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "status": "ok"}
session_registry={"event_live": 4, "live": 4, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}}
reconcile_registry={"age_s": 3, "by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, "count": 4, "status": "ok"}
missing_transcripts={"known": false, "live": 0, "live_by_pool": null, "status": "no_data"}
PASS: session_registry matches transcripts per pool (4 = 4; colab 2, kaggle 1, local 1)
PASS: missing transcript dir is no_data with live_by_pool omitted
ALL PASS (by_pool parity + missing!=0)
```

同一脚本在 `f71f9ec` 工作树（`git worktree`，未改共享 checkout）：

```text
session_registry={"event_live": 8, "live": 8, "live_by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 5}}
reconcile_registry={"by_pool": {"colab": 2, "device": 0, "kaggle": 1, "local": 5}, "count": 8, "status": "ok"}
AssertionError: (8, 4)
```

缺失目录单项在 `f71f9ec`：

```text
missing_transcripts={"known": false, "live": 0, "live_by_pool": {"colab": 0, "device": 0, "kaggle": 0, "local": 0}, "status": "no_data"}
AssertionError: missing transcripts must omit live_by_pool, got {'colab': 0, 'device': 0, 'kaggle': 0, 'local': 0}
```

现网端点真实只读调用（无凭据，仅证明可达与鉴权边界）：

```text
$ for ep in / /healthz /api/version '/api/state?full=1' /api/dash/health-ledger; do
    curl -sS -m 8 -o /dev/null -w "$ep -> %{http_code}\n" "https://bridge-dash.uglycat.cc$ep"; done
/ -> 401
/healthz -> 401
/api/version -> 401
/api/state?full=1 -> 401
/api/dash/health-ledger -> 401
# 响应头：www-authenticate: Basic realm="bridge dash" (HTTP/2 401, 2026-12-20T21:50:34Z)
```

现网冒烟说明：lane 内无 dash Basic Auth 凭据（也未在 argv/磁盘找到 0600 auth 文件），
故现网 `/api/state` 数值标 **UNKNOWN**，不猜测；本地真实 dash HTTP 冒烟已覆盖同一 API。

## 6. 改动与验证

| 提交 | 内容 |
| --- | --- |
| `431af654` | cherry-pick `c6b614dc`：sessionlog payload 不再用行 `SessionID` 回填 `SID`（+ 回归测试 `TestSessionEventFromRowKeepsPayloadSIDForTraceMerge`） |
| `1376e242` | `scanTranscriptSessions` 只在扫描成功时发布 `live_by_pool`；新增 `scripts/acceptance-dash-bypool-verify3-20261221.sh` |

验证：

```text
$ go test ./internal/dash -run 'TestSessionEventFromRowKeepsPayloadSIDForTraceMerge|TestScanTranscriptSessionsRulesDedupeAndPools' -count=1
ok  github.com/stickland1101/bridge/internal/dash
$ go test ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/dash  12.517s
```

## 7. 三态结论

| 检查项 | 结论 | 证据 |
| --- | --- | --- |
| `f71f9ec` 含 7296 verify2 结算 | **FAIL** | `e1314872`/`c6b614dc`/`e0a5d610` 均非其祖先；merge-base `d7847e40` |
| `f71f9ec` 上 registry 与转录逐池一致 | **FAIL** | registry 8（local 5）vs 转录 4（local 1） |
| 本分支修复后逐池一致 | **PASS** | 4 = 4，`{colab:2,kaggle:1,local:1}` |
| 缺失转录不报假 0 | **FAIL @ `f71f9ec` / PASS @ 本分支** | 全 0 + `no_data` → `live_by_pool=null` |
| 现网 dash 数值 | **UNKNOWN** | 401，无凭据；不猜测 |
| `f71f9ec` relay 逐池供给 | **不可测/功能不存在** | 无 `supply_watermark.go`/`pool_watermark` |

## 8. 新问题

1. **部署头落后于已结算修复**：`f71f9ec`（main）不含 7296 verify2 的 `e1314872`，也不含
   7255 `c6b614dc`、7267 `e0a5d610`；main 需要合并这些结算，否则逐池数字会持续多算。
2. **现网复核仍缺凭据**：`https://bridge-dash.uglycat.cc` 全部端点 401，lane 内无
   dash auth 文件/口令；现网数字只能由持凭据者按 `/api/state?full=1` 复核。
3. **`f71f9ec` 没有供给水位功能**：`pool_watermark`、`internal/bridgedb/supply_watermark.go`
   在部署头不存在，relay 逐池供给数无法在该头测量；verify2 的 relay 数字不能外推到它。
4. **DB 快照与 live 口径仍易混**：`collect-dash` 写 8 行生命周期快照，而 live registry
   修复后是 4；两者不应直接比较，建议 UI/报告继续显式标注口径。
5. **verify2 分支包含大量无关合并**：直接整支合并会带入大范围改动；本次只 cherry-pick
   两个最小修复提交。

## 9. 改动文件

```text
internal/dash/session_reconcile.go
internal/dash/session_reconcile_test.go
internal/dash/unified_sources.go
internal/dash/unified_sources_test.go
scripts/acceptance-dash-bypool-verify3-20261221.sh
```

DASH-BYPOOL-VERIFY3-DONE
