# Executor heartbeat telemetry (phase 1, shadow)

- Branch: `feat/executor-heartbeat-telemetry-20261221`
- Marker: `EXECUTOR-HEARTBEAT-TELEMETRY-DONE`
- Base: `f3d9634` (main), repo `bridge`
- Date: 2026-12-21

期 1 只记录：执行端经已有 relay 隧道主动推遥测帧，控制面收帧、跑带滞回的状态机并写
`bridge.db`。**不切换 routing 读侧、不停止生产派发**；旧执行端没有帧就是 `UNKNOWN`，
不判死、不影响现网。

## 1. 先失败（生产基线没有遥测帧/状态表）

在 base `f3d9634` 的独立 worktree 上构建并执行：

```console
$ /tmp/lane-0958-base/bridge db -db /tmp/lane-0958-fail/bridge.db migrate
migrated: /tmp/lane-0958-fail/bridge.db
schema: 8 (binary 8)
status: ok
migrate rc=0

$ /tmp/lane-0958-base/bridge db -db /tmp/lane-0958-fail/bridge.db executor-heartbeat-list
未知 db 子命令 "executor-heartbeat-list"
用法: bridge db <serve|health|migrate|import-laneq|...|deploy-canary-list> [flags]
...
list rc=2

$ python3 -c "import sqlite3;c=sqlite3.connect('/tmp/lane-0958-fail/bridge.db'); ..."
schema_version= 8
heartbeat_tables= []

$ git -C /tmp/lane-0958-base grep -n 'executor/telemetry'
(no output, rc=1)
```

即：基线既没有 `/v1/executor/telemetry`，也没有 `executor_heartbeat_state` 表。

## 2. 共享执行端模型（与在飞 7411 对齐）

7411 分支 `fix/dynamic-executor-routing-20261221` 起初 `ls-remote` 为空；收尾前复查已推送
`b82014b9d95b690b8520e28318a8015f419f5d8a`，因此按其模型对齐字段：

- 共享模型：`internal/execmodel`（`Descriptor`，`internal/execmodel/model.go:92`）。
- 7411 的模型：`sched.DynamicInput`，`internal/sched/dynamic.go:82-119`
  （来源常量 `:23-30`，`DynamicSource` `:54-69`，`IsLeasedDynamicSource` `:71-78`，
  在 `internal/preflight/preflight.go:579-582` 处由 `t.Health` 投影）。
- 来源词汇一致：`resident/local/colab/kaggle/modelscope/unknown`
  （本支 `internal/execmodel/model.go:23-72` ↔ 7411 `dynamic.go:23-30,54-78`）。
- 字段名一致：`Name`、`Source`、`CPUCores`、`MemTotalMB`、`MemAvailMB`、`Load1`、
  `Sessions`（`model.go:92+` ↔ `dynamic.go:84-101`）、`UptimeS`、`OS`。
- 租约剩余时间不存“剩余值”，只存绝对到期时刻，提供 `Lease.RemainingS(nowMS)`
  （`model.go:151`），语义对齐 `dynamic.go:108` 的 `<0=未知, >=0=剩余秒`。

给 7411 的对齐建议（后续小改）：`DynamicSource` 改为调用
`execmodel.SourceFromRuntime`；`DynamicInput` 从 `execmodel.Descriptor` 投影。
下列 7411 字段本期遥测没有采集，投影时必须标 UNKNOWN，不能填 0：
`MemBudgetMB`（cgroup 余量）、`MaxSessions/FreeSessions/EstMB`（容量估算器）、
`LeaseStartedAt`、`Draining`、`Failures`、`CooldownUntil`、`SpawnSuccess`、
`Priority/OrderIndex/Wanted`、`EnvTier`、`AdapterFits`、`Local`。
指针字段（`*int/*int64/*float64`）nil 表示未知；7411 的零值语义是 unknown，
投影要显式判 nil，绝不能把 nil 变成 0。

## 3. 实现

| 模块 | 内容 |
|---|---|
| `internal/execmodel` | 共享 Descriptor/Frame/Config；`Evaluate` 滞回状态机（`state.go:65`）：丢帧>2x→SUSPECT，>3x→UNKNOWN，隧道断→DEAD，DEAD 保持，恢复需连续健康帧且跨度≥2x，单帧不复活；旧执行端无遥测史永远 UNKNOWN（`no_telemetry`），`SuggestsStopNewDispatch` 只是建议（`state.go:159`）。 |
| `internal/server` | 新 WS 端点 `/v1/executor/telemetry`（`executor_telemetry.go`，HMAC 保护，与 `/v1/health` 同一份采集数据：核/内存/负载/会话/OS/版本/uptime/来源/租约/能力）。首帧立即发，之后 interval±jitter；控制面可随时重发 Config 调整。 |
| `internal/execbeat` | 控制面消费者：签名拨号、下发 Config、收帧、推进状态机、断流先记 DEAD 再重连（`consumer.go`）。 |
| `internal/bridgedb` | `schemaV9` 新表 `executor_heartbeat_state`（迁移自动，`schema.go`）；单行 upsert/get/list（`heartbeat.go`）；缺 DB 由调用方按空态处理。 |
| `cmd/bridge` | `bridge db executor-heartbeat`（单写者 flock、1..N 执行端、指数退避重连、`-hb-frames/-hb-duration`）与 `bridge db executor-heartbeat-list`（DB 不存在=空态 rc 0）。 |

## 4. 冒烟（真实组件，非 mock）

真实 `bridge relay` 进程 + 真实 `bridge serve` 进程（经真实隧道注册）+ CLI 消费者 +
真实 `bridge.db`。常驻夹具在 `b48775e` 上跑，租约夹具在 HEAD 上跑（词汇重命名后）。

常驻（`kill -STOP` 冻结执行端 → 丢帧，`kill -9` → 隧道断）：

```console
=== resident: t+4s frames flowing ===
exec-a  HEALTHY  recovered      src=resident  cores=2 mem=11258/12975 load=1.81 sessions=0 last_frame_age=0s
list rc=0
=== +3s after freeze (expect SUSPECT) ===
exec-a  UNKNOWN  stale          ... last_frame_age=3s
=== +5s after freeze ===
exec-a  UNKNOWN  stale          ... last_frame_age=5s
=== after kill -9 / tunnel close ===
exec-a  DEAD     tunnel_down    ... last_frame_age=7s
resident consumer exited rc=0
```

说明：冻结后的第一次观测已经跨过 3s stale 窗口，所以直接显示 UNKNOWN；
`SUSPECT` 由状态机单测与 `TestConsumerStaleSuspectAndTunnelDown` 真实推进覆盖
（HEALTHY→SUSPECT→UNKNOWN→DEAD）。

租约夹具（HEAD，`src=colab`）：

```console
$ BRIDGE_TOKEN=... BRIDGE_RUNTIME_KIND=colab BRIDGE_RUNTIME_ID=lease-42 \
  BRIDGE_LEASE_STATUS=active BRIDGE_LEASE_EXPIRES_AT=$EXP BRIDGE_ACCELERATOR=T4 \
  bridge serve -connect ws://127.0.0.1:$RP/v1/tunnel/register -name exec-a ...
lease fixture backend health http=200 ports=33291/53241
$ bridge db -db ... executor-heartbeat -executors http://127.0.0.1:53241 -hb-interval 1s -hb-frames 4
lease consumer rc=0
=== lease fixture row ===
exec-a  HEALTHY  recovered  src=colab  lease=colab/lease-42(expires 2026-12-21T04:18:51Z) cores=2 mem=10407/12975 load=10.63 sessions=0 last_frame_age=0s
list rc=0
=== raw sqlite row ===
[('exec-a','HEALTHY','recovered','colab','colab','lease-42','active',1797826731000,'T4',2,12975,10407,10.63,0,4,4)]
schema_version= 9
```

缺 DB=空态：

```console
$ bridge db -db /tmp/lane-0958-missing-0958/bridge.db executor-heartbeat-list
no executor heartbeat rows (db missing: /tmp/lane-0958-missing-0958/bridge.db)
missing-db list rc=0
$ bridge db -db /tmp/lane-0958-missing-0958/bridge.db -json executor-heartbeat-list
[]
missing-db json rc=0
```

真实隧道端到端（`TestConsumerThroughRealRelayTunnel`）：relay + tunnel mux +
执行端 server + 消费者 + DB，结果 HEALTHY，描述符含真实内存字段。

## 5. 相关 go test

```console
$ go test ./internal/execmodel/ ./internal/execbeat/ ./internal/bridgedb/ ./internal/server/ -count=1
ok  github.com/stickland1101/bridge/internal/execmodel
ok  github.com/stickland1101/bridge/internal/execbeat
ok  github.com/stickland1101/bridge/internal/bridgedb
ok  github.com/stickland1101/bridge/internal/server

$ go vet ./cmd/bridge/ && go test ./cmd/bridge/ -count=1
ok  github.com/stickland1101/bridge/cmd/bridge
```

回归证据：`TestConsumerAcceptsProducerSeqRestart` 在去掉修复时 FAIL（描述符停在 v1、
状态 stale），修复后 PASS。

## 6. 新问题

- 预先存在、与本支无关：`cmd/acp-remote` 的 `TestEnvPairsForSessionTmpFallback`
  在 base `f3d9634` 上也 FAIL（本沙箱设置了 `BRIDGE_SESSION_TMP`，期望 `TMPDIR=/tmp`）。
- 预先存在的不稳定：`internal/relay` 的 `TestStreamDropTunnelClosedPerStream`
  全量跑时偶发超时，单独重跑通过，与本支改动无关。
- 本次发现并已修复：生产者重连后 `seq` 从 1 重启，消费者从 DB 恢复的 `LastSeq`
  会把新流前几帧当迟到帧丢掉；现在每条新流重置 `LastSeq`（保留滞回历史），并有回归测试。

## 7. 安全性（shadow 边界）

- 没有修改 routing/dash 的读路径，没有停止派发；状态表只有 `bridge db executor-heartbeat` 写。
- 旧执行端无遥测帧：`UNKNOWN/no_telemetry`，不判死、不断隧道。
- 缺 DB：消费者继续收帧但不持久化，读取命令输出空态 rc 0。
