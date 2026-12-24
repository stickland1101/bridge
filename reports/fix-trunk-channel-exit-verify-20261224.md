TRUNK-CHANNEL-EXIT-VERIFY-DONE

# Trunk / channel 退出核验与 admin-land 接线（2026-12-24）

- 分支：`fix/trunk-channel-exit-verify-20261224`
- 基线：`main=1802d1142b730596da76ff8fe59705e065b84f99`（keeper 核）；`beta` 会话中前进，以 main 为准
- 范围：只核两面真行；admin-land 缺口已做最小接线（credbroker admin socket），channel-health 代码已在 main

## Gate0

- hostname：`482fca083212`（非 `hcss-ecs-47d5`），`/work` 存在，按分支判。
- `/work/bridge` 可读；remote `origin` fetch=github.com，push=broker（未写死 broker 作 fetch 源）。
- `ls-remote origin beta` = `b3e188cdee023ddb464f1ec80e4521012031fd0c`（会话前进，非阻断）；`main` = `1802d1142b730596da76ff8fe59705e065b84f99`（与 keeper 核一致）。
- 隔离 worktree：`/work/bridge-wt-trunk-channel-exit-verify-20261224`，分支 `fix/trunk-channel-exit-verify-20261224` @ `1802d11`。
- 磁盘：`/` 可用 >=3G（清理 go build cache 后），未写大文件。

## ① admin-land 面

### 调用点（文件:行）

- `internal/credbroker/server.go:40` `Land *Land` 字段
- `internal/credbroker/server.go:69` `s.Land = newLand(audit, entries, s.Git)`
- `internal/credbroker/server.go:277` `mux.HandleFunc(landPath, s.Land.ServeHTTP)`（仅 `AdminHandler`，admin unix socket）
- `internal/credbroker/land.go:19` `landPath = "/v1/land"`
- `internal/credbroker/trainresolve.go` `DefaultTrainLookup` 读 `trains` + 可选 `gate_runs`/`metadata_json`

### 真实 trunk 合入事件/日志/DB 行

- 生产本地 DB `/home/collin/.local/state/bridge/bridge.db`（句柄脱敏）：
  - `gate_runs` 行数 = `0`
  - `trains` 行数 = `0`
  - `branch_refs` 行数 = `0`
- 结论：**无真实 trunk 合入事件/DB 行**（fixture smoke 除外）。
- fixture 证据：`internal/credbroker` Land 测试 10 项 PASS；`trunk gate` 组合门 land push 仍以 `-land-push` + `TRUNK_LAND_ENABLED=1` + `TRUNK_LAND_REAL=1` 为准，生产未开启。

### 修复

- 缺口：admin socket `/v1/land` 未接线（之前 BLOCKED-DEP）。
- 本次最小接线：移植 `feat/trunk-admin-land-20261223` 的 credbroker admin land 端点与 train/gate_runs 只读校验，合并到 main 现有 DirectMint 路径，不重复 bisect（main 已有）。
- 不触碰 8531 relay-zstd / 8535 merge 文件面。

## ② channel-health 面

### router 真消费（文件:行）

- `internal/router/router.go:417` `newChannelHealthGate` 加载 config/state（`:429` LoadConfig，`:439` LoadState）
- `internal/router/router.go:454` `allow` → `:512` `channelhealth.GateDetailed`
- `internal/router/router.go:760` denied 行标记 `ChannelHealthDenied`
- `internal/router/router.go:776` gate 在 transport probe 前执行
- `internal/router/router.go:857` `CandidatesFor` 使用过滤后候选
- `internal/channelhealth/shadow.go:204` `AppendShadowDecisionLog`（decision log）

### decision log 真行

- 生产 DB：`channel_probe_ticks` = `1`，`channel_probe_results` = `8`；最新 tick `probe-1798077783914406180`，`finished_at_ms=1798077783919`（2026-12-24T02:03:03Z），mode=shadow。
- 状态文件：`/home/collin/.local/state/bridge/channel-health.json` 存在，但 8 个 channel 全部 `no_data/unhealthy`（state_missing=false）。
- shadow decision log 文件：生产未发现持久化 `.jsonl`（consumer 侧 router 仍按 state 文件只读消费；DB 行为 keeper shadow 视图）。
- 代码面 PASS；生产定时 producer 已部分启用（1 tick），router 消费代码在 main。

## 冒烟

### 构建 / vet（整树）

```text
$ go build ./...
BUILD_RC=0
$ go vet ./...
VET_RC=0
```

### 改模块冒烟

```text
$ go test ./internal/credbroker/ -run 'Land' -count=1
ok   github.com/stickland1101/bridge/internal/credbroker  3.858s
LAND_RC=0

$ go test ./internal/channelhealth/ ./internal/router/ ./internal/keepersnap/ ./internal/bridgedb/ -count=1
ok ... all PASS
CH_RC=0

$ bash test/channel_health_router_smoke.sh /tmp/bridge-verify-bin
ROUTER_SMOKE_OK
ROUTER_SMOKE_RC=0

$ bash test/channel_health_shadow_smoke.sh /tmp/bridge-verify-bin
PASS channel_health_shadow_smoke ...
SHADOW_SMOKE_RC=0
```

## 登记面清单

| 面 | 是否触及 | 结算 |
|---|---|---|
| registry / env | 否（新增） | 复用 `TRUNK_LAND_ENABLED`/`TRUNK_LAND_REAL`；无新 env |
| 双写面 | 否 | land 仍单写 CAS push + 回读；gate_runs 单写 |
| shadow 出口 | 是 | admin land 默认 shadow（would-land），real 需双开关 + `-land-push` |
| schema / 表 | 否 | 无 DDL；只读 trains/gate_runs |
| API surface | 是 | admin unix socket `/v1/land`（admin-only，无 data plane 路由） |
| docs | 否 | 本报告 |

## 全流程节

1. admin-land：broker admin socket 接收 train_id → 校验 trains/gate_runs GREEN → CAS push main → 回读 → 可选删源分支 → audit。
2. channel-health：probe ticker 写 state + DB 行 → router 只读 state 过滤候选 → keeper 读 DB 行做 shadow。

## 新问题

1. 生产无真实 trunk 合入 DB 行（gate_runs=0）；需要操作员用 canary fixture/真实 train 跑一次 `-land-push` 才能转 PASS。负责人：keeper/ops；截止 2026-12-24 18:00，未完成升 P0。
2. 生产 channel-health state 全 no_data，shadow decision log 未持久化；需部署新二进制 + 配置 + 定时 producer 后复核。
3. 本次未部署、未改生产 flag。

