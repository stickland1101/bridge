# dash/collect 接线核验（DASH-COLLECT-VERIFY-DONE）

- 任务分支：`fix/dash-collect-verify-20261221`（repo `bridge`）
- 标记：`DASH-COLLECT-VERIFY-DONE`
- 基线：`origin/beta@fc3d00a57b5a718309681c3d25dc4727112b8afa`（开工 `ls-remote`；核验中途 beta 前进到 `f821718a`，见 §5）
- 隔离仓库：`/work/bridge-dashcollect-1133`（唯一后缀 `1133`，未使用共享 checkout）
- 会话临时目录：`/tmp/lane-1133-dashcollect/`
- 结论：四个缺口的**代码/合成数据路径**已核；其中两处口径缺陷做了最小修。生产 `bridge.db`/relay/dash 在租约内不可达，11:33 的 relay 台数与常驻状态如实判 **UNKNOWN**，不猜 0。

## 0. Gate0

| 检查 | 实测 |
| --- | --- |
| `/work` / 目标仓 | `/work` 存在；`/work/bridge` 是 git checkout。本路隔离 clone 到 `/work/bridge-dashcollect-1133`，未在共享 checkout 写入。 |
| remote / insteadOf | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`url.*.insteadOf` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` → broker。未匿名直连 GitHub 私仓。 |
| 磁盘 | `df -h /work`：`overlay 108G 4.9G 103G 5%`（≥20G）。 |
| 支头 | 开工 `ls-remote --heads origin beta main`：`beta=fc3d00a5`、`main=f3d96344`；本路源支 `fix/dash-collect-verify-20261221` 原本不存在，由本路新建，未伪造远端分支。 |
| 凭据 | 只走 capability broker；本报告与冒烟不含任何真实 token。 |

## 1. 四个缺口的代码核对（file:line）

| 缺口 | 证据 | 租约内判定 |
| --- | --- | --- |
| collect cron 固化 | `deploy/cron/bridge-collect-dash.cron:35` 单条 `flock … docker exec bridge-dash … collect-dash -once`；`deploy/collect-dash-cron/install.sh` 幂等安装；`scripts/verify-collect-cron-freshness.py` 只读校验 cron 源匹配 + 各域新鲜度 | 代码/安装脚本 **PASS**（冒烟 §3）；生产是否已安装 **UNKNOWN** |
| dash 读侧切 DB 逐池对账 | `internal/dash/overview.go:400-437` 用 `supplyread` 读 schema v9 `pool_watermark`；`internal/supplyread/supplyread.go:235` `View` 对未观测零省略、过期标 stale；`overview.go:536-547` 把 `local` 映射 `resident`，`device` 无映射 | 代码/API 合成数据 **PASS**（verify2/3） |
| relay_agents 空 | 生产链：`internal/dashcollect/collect.go:298 publishRelayStatus` 先镜像 relay-status，再在 `internal/bridgedb/supply_watermark.go:395 loadRelayForWatermarkTx` 采样水位 | 代码路径 **PASS**；11:33 生产 relay 台数 **UNKNOWN**（无生产 bridge.db/relay-status 样本） |
| 常驻 UNKNOWN | `local→resident`；`supplyread.View` 只有 `relay_observed=1` 才给数值，未观测的 0 不冒充实测 0 | 无 relay 覆盖时 resident 保持 **UNKNOWN 是正确的**；若 relay 覆盖 local，则按池归属 |

11:33 的 `bridge.db colab active8 kaggle1` 是 **provider_active** 口径，不是 relay agents；本环境没有该生产库（`find /work /home -name bridge.db` 无结果），不能把它当 relay 台数或 PASS。

## 2. 发现的问题与最小修

### 2.1 dash `relay_agents.by_pool` 把“未知成员”折进已知池（口径）

`internal/dash/session_reconcile.go:678 relayPoolKey` 只认 colab/kaggle/modelscope，`local`/`resident` 返回空；`relayAgentsByPool`（:695）又只在 `len(pools)==1` 时归属，未知成员被忽略。于是含 `kaggle-a + local-a` 的组整组算进 kaggle，和 `pool_watermark` 的 kaggle 1 / resident 2 不一致，也违反函数注释“未知成员应 unattributed”。

修法：`relayPoolKey` 把 `local`/`resident` 归 `local`；任何未知成员使该组 `unattributed`，不猜拆。回归测试扩展 `TestSessionReconciliationRelayByPool`（未知成员组、local 组、`unattributed=5`）。

### 2.2 `pool_watermark.relay_observed` 是全局值，未覆盖的池被写成“实测 0”

`internal/bridgedb/supply_watermark.go` 之前把一次采集的全局 `relayObserved` 写进每个池行。合成复现（relay 只报 colab，另有 kaggle/resident 租约）：

```text
$ bridge db collect-dash -once -json -db $W/bridge.db -backends … -leases … -relay-status $W/relay-status.json
rc=0
修前 pool_watermark=[["colab",3,1],["kaggle",0,1],["modelscope",0,1],["resident",0,1]]
```

`kaggle/modelscope/resident` 的 `relay_observed=1, relay_agents=0` 会让 dash 显示可信的 0。修法：新增 `relayObservedPools`（:350），只对 relay 组实际覆盖的池写 `relay_observed`（:580 `poolRelayObserved`）。同一复现修后：

```text
$ … 同一命令（重建二进制后）
rc=0
修后 pool_watermark=[["colab",3,1],["kaggle",0,0],["modelscope",0,0],["resident",0,0]]
```

新增回归 `TestSupplyRelayObservedIsPerPool`（colab observed=1；kaggle/resident 行存在但 observed=0）。

### 2.3 beta 头两个验收脚本已过期（by_pool）

`scripts/acceptance-dash-bypool-verify-20261221.sh` 与 `…verify2…` 仍断言 relay 源“没有 by_pool”；7322 `cfc3dbfa` 合入后必然红。改为校验 `by_pool` 与总数对账（verify2 用 detail 的 `unattributed`），两脚本恢复 rc=0（§3）。

### 2.4 新增部署后验收脚本

`scripts/acceptance-dash-collect-postdeploy-20261221.sh`：只读检查 cron 是否与仓库源一致、五个域的 observation 新鲜度、colab/kaggle/resident 的逐池 relay 口径（未观测→UNKNOWN，不给 0）、relay_groups 合计、可选 dash `/api/state?full=1` 与 bridge.db 交叉核对、device 必须 no_data 且无 relay_agents。退出码：`0=全 PASS`，`1=有 FAIL`，`2=无 FAIL 但有 UNKNOWN`。它不会写 `bridge.db` 或 `/etc/cron.d`。

## 3. 冒烟（模块 / 确切命令 / rc / 结果原文，节选）

| 模块 | 命令 | rc | 结果原文（节选） |
| --- | --- | --- | --- |
| bridgedb/dash/dashcollect/supplyread | `go test ./internal/bridgedb ./internal/dash ./internal/dashcollect ./internal/supplyread -count=1` | 0 | `ok …/bridgedb 5.984s`、`ok …/dash 33.866s`、`ok …/dashcollect 8.236s`、`ok …/supplyread 0.067s` |
| dash 逐池 relay + 新鲜度 | `bash scripts/acceptance-dash-bypool-verify-20261221.sh` | 0 | `ALL PASS (per-pool relay agents + missing!=0 + freshness)` |
| dash 逐池对账（真实 import-relay/collect-dash/HTTP） | `bash scripts/acceptance-dash-bypool-verify2-20261221.sh` | 0 | `ALL PASS (three-pool relay/transcript parity + missing!=0)` |
| dash registry/transcript 逐池 | `bash scripts/acceptance-dash-bypool-verify3-20261221.sh` | 0 | `ALL PASS (by_pool parity + missing!=0)` |
| collect cron 固化 | `bash scripts/acceptance-collect-cron-solidify-20261220.sh` | 0 | `ALL PASS`（含 `PASS: --check matched repo cron, read dash DB via docker exec, and failed closed on drift`） |
| 部署后脚本 PASS 路径 | `bash scripts/acceptance-dash-collect-postdeploy-20261221.sh --db $W/bridge.db --cron-file $W/bridge-collect-dash --dash-url http://127.0.0.1:$port` | 0 | `SUMMARY pass=16 fail=0 unknown=0`（含 `pool.resident relay_agents=2`、`dash.local relay_agents=2 status=ok`、`dash.device no_data without relay_agents`） |
| 部署后脚本 UNKNOWN 路径 | `… --db /tmp/lane-1133-dashcollect/no-such.db --cron-file /tmp/lane-1133-dashcollect/no-such.cron` | 2 | `UNKNOWN cron.installed … absent`、`UNKNOWN db.present … absent`、`SUMMARY pass=0 fail=0 unknown=3` |
| 部署后脚本 FAIL 路径 | `… --db $W/bridge.db --cron-file $W/bridge-collect-dash.drift` | 1 | `FAIL cron.installed … drifted from repo source`、`SUMMARY pass=10 fail=1 unknown=1` |

全部冒烟使用临时目录/假数据，不触碰生产路径或凭据。

## 4. 生产侧：UNKNOWN（租约内不可验）

| 项 | 判定 | 原因 |
| --- | --- | --- |
| 11:33 relay agents / relay 口径台数 | **UNKNOWN** | 本环境无生产 `bridge.db`、`relay-status.json` 或 relay 监听；`colab active8 kaggle1` 是 provider active，不是 relay agents。 |
| 常驻（resident/local）状态 | **UNKNOWN** | 没有 relay 对该池的观测；0 只是列默认值，不能当实测。 |
| 生产 cron 是否已安装且未漂移 | **UNKNOWN** | `/etc/cron.d` 与 dash 容器不在本租约；部署后用 §2.4 脚本核。 |
| 已部署 dash 的 `/api/state` 逐池值 | **UNKNOWN** | 生产 dash 不可达；只能部署后核。 |
| 7420/7411/7413/7410 等 canary 部署状态 | **UNKNOWN** | 本路不做部署、不重启、不改生产配置。 |

部署后验收命令：

```text
bash scripts/acceptance-dash-collect-postdeploy-20261221.sh \
  --db /home/bridge/.local/state/bridge/bridge.db \
  --cron-file /etc/cron.d/bridge-collect-dash \
  --dash-url http://<dash>:<port>
```

## 5. 新问题

- `go build ./...` 仍红：`found packages server (attach_revive_test.go) and sessionclient (pump_no_progress_test.go) in scripts/acceptance/zombie-freeze-20261221`。这是别的 lane 的混包产物，本路未改；目标包 `go build ./cmd/bridge` rc=0，`go vet` 目标包 rc=0。
- 核验期间 `origin/beta` 从 `fc3d00a5` 前进到 `f821718a`（`Merge … dynamic-concurrency … shadow only`）。`git merge-tree --write-tree origin/beta HEAD` rc=0，无文本冲突；本路只推自己的分支。
- 本路无阻塞性新问题。

## 6. 交付

改动文件：

```text
internal/bridgedb/supply_watermark.go
internal/bridgedb/supply_watermark_test.go
internal/dash/session_reconcile.go
internal/dash/session_reconcile_test.go
scripts/acceptance-dash-bypool-verify-20261221.sh
scripts/acceptance-dash-bypool-verify2-20261221.sh
scripts/acceptance-dash-collect-postdeploy-20261221.sh
```

只推 `fix/dash-collect-verify-20261221`，不推 `main`/`beta`。

DASH-COLLECT-VERIFY-DONE
