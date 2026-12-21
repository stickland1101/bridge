# Lease watermark VERIFY2：09:18 补台持续性复核（2026-12-21）

- 分支：`fix/lease-watermark-verify2-20261221`
- marker：`LEASE-WATERMARK-VERIFY2-DONE`
- 基线：`origin/beta@db76d113`（本路克隆后 beta 头；隔离目录 `/work/bridge-wm2-0933`）
- 会话临时目录：`/tmp/lane-0933-wm2/`
- 结论：**生产 09:18 的三池台数与 30 分钟持续性在本环境查不到，判 UNKNOWN，不猜。** 代码/真实 relay 冒烟能确认的是：供给口径必须用 `relay_agents`（relay 实际接受的注册），`provider_active` 只是诊断差值；`starting` 租约会被 relay 接受并计入 `relay_agents`，但 `provider_status` 里仍是 `starting`，**不计入 `provider_active`**，因此 `active_minus_agents` 可以为负。`active=4` 单独不能证明 `relay>=4`（本路真实冒烟复现了 `active=4 relay=1 gap=3`，以及 4/1/1 后变薄到 3/1/1 而 active 仍为 4）。

## 0. Gate0 / 环境

- `/work` 存在，`/work/bridge` 是 git 仓；隔离 checkout 为 `/work/bridge-wm2-0933`（唯一后缀 0933），不是共享 checkout。
- `/work/bridge` remote：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*insteadof'` 含 `https://github.com/` → broker 与 `git@github.com:` → broker。未匿名直连 github.com 私仓。
- `df -h /work`：`108G ... 103G avail ... 6%`，>=20G 门槛。
- `workspace_info`：`control_host=hcss-ecs-47d5`，`path_map` 含 `/home/collin -> /work`；hostname 为 12-hex 但未把它单独当沙箱证明。
- 凭据：只走 capability broker；本报告不记录任何 token。冒烟里的 token 是本地假 token。

## 1. 生产三池台数 / 09:18 样本：UNKNOWN

本环境没有生产 relay 监听或生产状态文件：

- `ss -ltnp` 无 18880/18881/18882 等 relay group 端口；本机只有执行端 `bridge serve ... -name colab-b` 连生产 relay，不是 relay 本体。
- `find /work /tmp ...` 无可读的 `relay-status.json`；本地 `/tmp/.local/state/bridge/bridge.db` 只有 cred 表，没有 `pool_watermark`/`relay_agents`。
- `curl -sS https://colab.uglycat.cc/v1/agents` → HTTP 401：`{"error": "未登录", "error_code": "unauthenticated", ...}`。
- `curl -sS https://bridge-dash.uglycat.cc/healthz` → HTTP 401 `401 unauthorized`。
- `curl -sS https://code.stickland.top/v1/agents` → HTTP 404（nginx）。

因此 **09:18 当时的 relay agents 三池台数、provider-status 差值和之后 30 分钟的样本序列都不可读，判 UNKNOWN**。没有用面板/历史报告里的数字冒充当次生产样本。

已记录的 09:18（仓库内 replay 的来源）与“relay 4/1/1 首次达标”不是同一组数：`TestSupplyWatermarkReplay` 的 09:18 段是 `provider_status active=1`、`relay=0`，差值 1，`active_agents_gap:colab` 在 09:28（持续 10 分钟）才打开。若派发里的 09:18 是另一次事件，则只能 UNKNOWN。

## 2. 口径与 starting 注册落点（代码 + 测试）

| 环节 | 位置 | 行为 |
|---|---|---|
| relay 接受注册 | `internal/relay/relay.go:992` `leaseActive` | `status` 归一化为 `""/active/running/starting` 且未过期即接受；`draining/lost/stopped` 和过期拒绝 |
| relay 台数 | `internal/bridgedb/supply_watermark.go:315` `relayAgentsByPool` | 按 group 的 `members` / `agents` 归属三池；这是供给主口径 |
| provider 状态 | `internal/providerstatus/providerstatus.go:312` `UnifiedState` | `starting/planned/provisioning/requested` → `starting`，不是 `active` |
| provider 差值 | `internal/bridgedb/supply_watermark.go:383` | 只有 `state == "active"` 计入 `provider_active`；`active_minus_agents = provider_active - relay_agents` |
| 池 live 租约 | `internal/sched/colab.go:744` `LeaseLive` | `active/starting`、未过期、非 draining/degraded 都算 live 池成员 |

落点结论：**starting 注册落在 relay agents（可注册/可派发视图），不落在 provider_active**。所以 `starting` 多时会出现 `relay_agents > provider_active`、差值为负；反过来 provider 行 `active` 多于 relay 时差值为正。验收若写“colab active>=4”必须区分是 `provider_status active` 还是“lease live（含 starting）”，否则会把两种不同的 4 混为一谈。

## 3. 30 分钟“持续”判定：没有对应实现，无法从代码单独判定

全仓检索没有 `colab active>=4 且 relay>=4 持续 30min` 的判定器。现有 supply 规则都是**低水位告警**，不是高位持续验收：

- `total_relay_agents_low:total`：总数 `<=1` 持续 15 分钟；
- `pool_agents_low:<pool>`：任一池 `<2` 立即，或 `<3` 持续 10 分钟；
- `active_agents_gap:<pool>`：`provider_active - relay_agents >= 1` 持续 10 分钟。

因此**“持续/变薄”的生产判定只能靠 09:18 之后逐分钟 `pool_watermark` 样本**；本环境没有这些样本，判 **UNKNOWN**。代码层面能确定的只有：任何一分钟 `relay_agents(colab) < 4` 或总数 `< 4` 都会打断“持续 30 分钟”；`provider_active` 不能替代 `relay_agents`。

## 4. 冒烟（真实进程 / 真实 CLI，非仅 unit）

`$W=/tmp/lane-0933-wm2/smoke`，`$BIN=$W/bin/bridge`，全部在会话专属目录；relay 三组 28880/28881/28882，executor 三台（agent/colab-a/kaggle-a），token 为本地假 token。

| 模块 | 命令（节选） | 结果原文 / rc |
|---|---|---|
| 构建 | `go build -o $BIN ./cmd/bridge` | `build_rc=0`；`$BIN --version` → `bridge dev` |
| relay 真启动 | `$BIN executor relay -all -dir $W/executors -control ... -status ... -policy-refresh 1s` | 三组 `group 就绪 ... enabled=true` |
| 真实 agents | `curl -s http://127.0.0.1:28880/v1/agents`（28881/28882 同） | `28880 count=1 names=['agent']`；`28881 count=1 names=['colab-a']`；`28882 count=1 names=['kaggle-a']` |
| starting 注册 | `$BIN serve ... -name colab-a -lease-id colab-starting-1`（租约 `status=starting`） | relay 日志 `REGISTER OK name=colab-a ...`；/v1/agents 出现 `colab-a` |
| DB 导入 | `$BIN db import-provider-status -db $W/db/verify2.db -provider-status-dir $W/ps -json` | rc=0；`{"backends":3,...,"imported_backends":3,"ok":true}` |
| 采样 | `$BIN db collect-dash -db ... -relay-status $W/state/relay-status.json -once -json` | rc=0；`"ok": true` |
| 水位 | `$BIN db supply -db ... -json` | rc=0 |

第一轮（colab-a 为 `starting`，kaggle-a/agent 为 `active`）：

```
colab    relay_agents=1 provider_active=0 active_minus_agents=-1
kaggle   relay_agents=1 provider_active=1 active_minus_agents=0
resident relay_agents=1 provider_active=1 active_minus_agents=0
```

第二轮（把 colab-b..e 写成 provider `active`，relay 仍只有 colab-a；冒烟轮压缩窗口 `BRIDGE_SUPPLY_ACTIVE_GAP=1 BRIDGE_SUPPLY_ACTIVE_FOR_MS=1000`，连跑两轮 collect）：

```
colab    relay_agents=1 provider_active=4 active_minus_agents=3
open: active_agents_gap:colab  "colab provider_active=4 relay_agents=1 gap=3 for 1s"
```

即**真实链路复现了“provider active=4 但 relay=1”**：`active>=4` 不能推出 `relay>=4`。

第三轮（4/1/1 与变薄）：同一真实 relay group 28881 再挂 colab-b/c/d 三台执行端（租约均 active），真实 `/v1/agents` 为 `count=4 names=['colab-a','colab-b','colab-c','colab-d']`；provider-status 写 colab-a..d 全 active，新库采样：

```
AT 4/1/1: colab=(relay=4, active=4, diff=0) kaggle=(1,1,0) resident=(1,1,0)
open: pool_agents_low:kaggle, pool_agents_low:resident
```

随后只杀掉 colab-d 执行端（provider-status 行故意保留为 active，模拟陈旧行），真实 relay 变为 `count=3`，再采样两轮（压缩 active 窗口 1s）：

```
AFTER THIN: colab=(relay=3, active=4, diff=1) kaggle=(1,1,0) resident=(1,1,0)
open: active_agents_gap:colab  "colab provider_active=4 relay_agents=3 gap=1 for 1s"
```

这直接说明：**4/1/1 可以被真实 relay/真实 DB 链路复现；但变薄到 3/1/1 时 provider_active 仍是 4**。所以“active>=4”在变薄后仍为真，不能拿来判持续；必须看 `relay_agents` 的逐轮样本。

相关测试：

```
go test ./internal/dashcollect -run 'TestSupplyWatermarkReplay|TestSupplyThinningFromRelayStatusFile' -count=1 -v
--- PASS: TestSupplyThinningFromRelayStatusFile (0.14s)
--- PASS: TestSupplyWatermarkReplay (0.79s)
PASS

go test ./internal/bridgedb -run 'TestSupply' -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb

go test ./internal/relay -run 'TestLeaseActiveStatusMatrix' -count=1 -v
--- PASS: TestLeaseActiveStatusMatrix (0.00s)
PASS
```

## 5. 持续 / 变薄判定汇总

| 项目 | 判定 | 依据 |
|---|---|---|
| 09:18 三池 relay agents 实际值 | **UNKNOWN** | 生产 relay/dash 不可达，无 relay-status 样本 |
| 09:18 provider-status 差值 | **UNKNOWN** | 同上；没有当次 provider_status 行 |
| starting 注册落点 | **已确认**：relay agents 计入，provider_active 不计入 | 真实 relay 接受 starting 注册 + `UnifiedState(starting)=starting` + `providerActiveByPool` 只数 active |
| `active>=4` 是否等于 `relay>=4` | **否** | 真实冒烟 `active=4 relay=1 gap=3`；starting 时反向可为负 |
| 4/1/1 样本 | **可复现**（真实 relay + 真实 DB） | 第三轮 `colab relay=4 active=4`；`/v1/agents count=4` |
| 30 分钟持续 | **UNKNOWN** | 无生产样本；代码也没有该高位持续判定器 |
| 变薄 | **UNKNOWN**（生产）；**冒烟可检** | 真实 relay 4→3 时 `provider_active` 仍 4，`active_agents_gap` 打开；生产样本缺失 |

## 6. 新问题 / 限制

- 无新增阻塞问题。
- 既有限制（非本路引入）：supply 的 `provider_status` 读侧没有新鲜度过滤（`loadProviderRowsTx` 取全表），陈旧 `active` 行仍可能参与 `active_agents_gap`；relay 侧有 5 分钟新鲜度保护。
- 既有限制：`active>=4 且 relay>=4 持续 30min` 没有代码实现，只能人工按样本序列判定。
- 本路是纯验证/报告，没有改生产代码。

## 7. 交付

- 报告：本文件。
- 只推 `fix/lease-watermark-verify2-20261221`，不推 `main`/`beta`；合并后才算完成，本结算只是已结算待合。

LEASE-WATERMARK-VERIFY2-DONE
