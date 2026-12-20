# Bridge merge lane DX 结算（DS 语义核 -> beta）

- Lane：`fix/merge-bridge-batch-dx-20261220`；Marker：`MERGE-BRIDGE-DX-DONE`
- 目标：核对并按祖先/独有/冒烟节合入 `fix/dash-db-read3-20261220`（7099 DS）与 `fix/spawn-verdict-20261220`（7085）；合入 `beta` 且只 push `beta` 一次；合后关键包测试 + 真实 dash `/api/state` 冒烟；源支删除尝试与 403 清单。
- 隔离目录：`/work/bridge-merge-dx-2048`（唯一后缀）；会话临时目录：`/tmp/merge-dx-2048`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；凭据由 `cred-git-helper` 提供，凭据值未入日志/报告）

## 1. Gate0

- `/work` 存在；`/work/bridge` 是 git 仓（`rev-parse --is-inside-work-tree` = `true`）。
- 本地 `origin` 为 `https://github.com/stickland1101/bridge.git`，`git config --get-regexp insteadOf` 已确认 `github.com` / `git@github.com:` / `cnb.cool` 均 rewrite 到 broker；`git remote -v` 有效 URL 为 broker，未匿名直连 GitHub 私仓。
- 主机名 `62e348fb4cb0` 为 12 位 hex，未单独作为沙箱证明；结合隔离 clone 与独立临时目录作业。
- `df -h /work`：overlay 可用约 `107G`（>= 20G）。
- 隔离 clone 使用唯一后缀 `/work/bridge-merge-dx-2048`，未在共享 checkout 修改；未触碰 7111 `lane-notify-mcp` / 7100 `long-tmpdir` 在飞工作。

## 2. 源支核对（合并前）

| 目标 | ls-remote / 祖先核对 | 独有内容 | 冒烟节 | 处置 |
|---|---|---|---|---|
| `fix/dash-db-read3-20261220`（7099 DS） | 头 `f004c2c1241d259eaff7f2d35dac203698709d37`；`merge-base` = `426434b`；`beta` 非其祖先（rc=1），该支非 `beta` 祖先 | 独有 2 提交：`6e6c478 fix(dash): reconcile overview supply watermark per pool and expose in keeper snapshot`、`f004c2c docs(report): settle DASH-DB-READ3-DONE`；diff 9 文件（+1292/-1）：dash/supplyread/keepersnap/snapshot + 测试 + 报告 | 有：`reports/dash-db-read3-20261220.md` §Smoke 记录真实 dash/snapshot 启动与调用 PASS | **合入** |
| `fix/spawn-verdict-20261220`（7085） | `git ls-remote origin refs/heads/fix/spawn-verdict-20261220` count=0（远端不存在） | — | — | **跳过并记录**（不合并）。旁注：远端存在不同名 `fix/spawn-verdict-table-20261220@604b305`，不在本批范围，未触碰 |
| `merge/bridge-DW-20261220`（7114 附带报告支） | `git ls-remote origin refs/heads/merge/bridge-DW-20261220` count=0（远端不存在） | — | — | **跳过并记录**（不等待、未创建/未触碰） |

### 语义核（DS）

- **缺失 `no_data` 不显 0**：`internal/supplyread` 对 DB 缺失/空文件/旧 schema/无行返回空 `Summary`（`Available=false`），dash 映射池输出 `supply_status=no_data` 且 `relay_agents=nil`（JSON `omitempty` 省略，不合成 0）；`device` 无水位映射亦为 `no_data`。缺失 DB 全部映射池 `no_data`/无 `relay_agents`。
- **`relay_agents` 省略**：`OverviewPool.RelayAgents` / `PoolView.RelayAgents` 为 `*int64`，缺失池与 `device` 池无该 JSON 键；仅消费 `pool_watermark.relay_agents`（relay 已接受注册口径），`provider_active`/`active_minus_agents` 仅诊断分列，不驱动水位。
- **stale 判定与 7073 口径一致**：`internal/supplyread/supplyread.go` 的 `fresh` 为 `age := nowMS - atMS; return age <= maxAgeMS && age >= -60*1000`，默认 `DefaultRelayMaxAgeMS = 5*60*1000`；仅 `relay_observed && fresh` 为 `ok`，否则保留最后已知值标 `stale`。仅 fetch 核对（未合并）`fix/lease-supply-watermark-20261220@c4e8ec1` 的 `internal/bridgedb/supply_watermark.go`：`supplyFresh` 公式逐字一致，`RelayMaxAgeMS` 默认 `5*60*1000`，写入时 `relay_observed` 同口径。
- 对应断言（合后测试已跑）：`TestOverviewSupplyWatermarkPerPoolReconciliation`、`TestOverviewSupplyMissingPoolIsNoDataNotZero`、`TestOverviewSupplyStaleAndMissingDB`、`TestOverviewSupplyStaleRelayObservationIsStaleNotFresh`、`TestCollectSupplyPerPoolAndMissingNotZero`、`TestCollectSupplyStaleAndMissingDB`、`TestCollectSupplyOldSchemaIsNoData`。

## 3. 合并

合前 `beta` 头：`0897ee2e2b1573783decb6f596a897f48c72d016`。

```bash
git checkout -B beta origin/beta
git merge --no-ff --no-edit -m "merge(beta): batch DX 7099 fix/dash-db-read3-20261220 (MERGE-BRIDGE-DX)" origin/fix/dash-db-read3-20261220
```

结果原文（脱敏）：`Auto-merging internal/dash/dash.go`、`Auto-merging internal/dash/overview.go`、`Merge made by the 'ort' strategy.`，`MERGE_RC=0`，无冲突、未跳过任何源支。合后目标头：`25b119ae9a6d43730492929e2a746216f261787d`。

## 4. 合后冒烟（目标头 `25b119a`，真实执行）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| dash / supplyread / keepersnap / cmd/bridge 测试 | `go test ./internal/dash ./internal/supplyread ./internal/keepersnap ./cmd/bridge` | `ok  	github.com/stickland1101/bridge/internal/dash	20.991s`；`ok  	github.com/stickland1101/bridge/internal/supplyread	0.060s`；`ok  	github.com/stickland1101/bridge/internal/keepersnap	0.238s`；`ok  	github.com/stickland1101/bridge/cmd/bridge	48.094s`；`GO_TEST_RC=0` | PASS |
| 构建 | `go build -o /tmp/merge-dx-2048/smoke-dash/bridge ./cmd/bridge` | 无错误输出，`BUILD_RC=0` | PASS |
| dash 真启动 + `/api/state` | schema v9 fixture（colab=3、resident=2、modelscope=4、kaggle 无行、1 条 open 告警，当前 `observed_at_ms`）；`HOME=$D/home $D/bridge dash -listen 127.0.0.1:$PORT -interval 1 -history 5 -procs 0 -agents=false -config $D/backends.json -bridge-db $D/bridge.db -auth-file $D/auth -state $D/state.json ...`；`curl -sS -u "$AUTH" "http://127.0.0.1:$PORT/api/state?full=1"` | 启动日志：`bridge dash 已启动: http://127.0.0.1:52977/  采集 1s · 历史 5 点 · 认证 Basic admin`；`SMOKE_DASH port=52977 http=200`；响应：`rev=1 backends=0`；`overview.supply_status=no_data alerts=[('pool_agents_low', 'kaggle')]`；`pool colab supply_status=ok relay_agents=3 relay_observed=True age_s=25`；`pool kaggle supply_status=no_data relay_agents=<omitted> relay_observed=None age_s=None`；`pool local supply_status=ok relay_agents=2 relay_observed=True age_s=25`；`pool device supply_status=no_data relay_agents=<omitted> relay_observed=None age_s=None`；`DASH_SMOKE_OK`；`DASH_KILL_RC=0`、`RESIDUAL=no` | PASS |
| keeper snapshot 真调用 | `$D/bridge snapshot -json -disk-path / -meminfo /proc/meminfo -state-dir $D/state-dir -transcripts $D/no-tr -inbox $D/no-inbox -bridge-db $D/bridge.db` | `SNAPSHOT_RC=0`；`snapshot supply.status=no_data`；`snapshot pool colab status=ok relay_agents=3`；`snapshot pool kaggle status=no_data relay_agents=<omitted>`；`snapshot pool modelscope status=ok relay_agents=4`；`snapshot pool resident status=ok relay_agents=2`；`SNAPSHOT_SMOKE_OK` | PASS |

冒烟综合判定：**PASS**（真实启动 dash、真实 HTTP 调用 `/api/state` 与真实 snapshot CLI，非仅 unit/build）。

## 5. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta        # push 前
0897ee2e2b1573783decb6f596a897f48c72d016  refs/heads/beta
$ git push origin beta:beta
   0897ee2..25b119a  beta -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta        # push 后
25b119ae9a6d43730492929e2a746216f261787d  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 6. 源支删除尝试与 403 清单

```text
$ git push origin --delete fix/dash-db-read3-20261220
 - [deleted]         fix/dash-db-read3-20261220
DELETE_RC=0 ; ls-remote verify_count=0
```

- `fix/dash-db-read3-20261220`：已删除（`DELETE_RC=0`，事后 ls-remote 计数 0）。
- `fix/spawn-verdict-20261220`：远端本不存在，无可删，未发起请求。
- `merge/bridge-DW-20261220`：远端本不存在，无可删，未发起请求。
- 403 清单：无。

## 7. 新问题

无阻塞新问题。核对发现的两个缺失项（`fix/spawn-verdict-20261220`、`merge/bridge-DW-20261220` 远端不存在）已按跳过记录处理，不影响本批合并与验收。

## 8. 结论

- `beta` 目标头：`25b119ae9a6d43730492929e2a746216f261787d`（已 push 并 `ls-remote` 自核）
- `fix/dash-db-read3-20261220` 已合入并删除；`fix/spawn-verdict-20261220` 与 `merge/bridge-DW-20261220` 远端不存在，跳过记录
- 本报告支：`fix/merge-bridge-batch-dx-20261220`

`MERGE-BRIDGE-DX-DONE`
