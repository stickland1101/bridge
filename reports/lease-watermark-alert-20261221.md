# Lease supply watermark 告警接线（2026-12-21）

- 分支：`fix/lease-watermark-alert-20261221`
- 基线：`origin/beta@4e8dfaa1`
- marker：`LEASE-WATERMARK-ALERT-DONE`
- 结论：7073/7294 的采样与 freshness 已收口；本轮补上最后一段断线——`collect-dash` 之前从不读取 `relay-status.json`，生产 relay 进程也未带统一 DB 镜像，因此 `relay_groups` 为空、三池台数恒为 0/未观测，“池变薄”告警永远不会触发。现在采样轮会先把 relay 状态镜像进统一 DB，再做水位判定。

## 0. Gate0 / 环境

- `hostname` 为 12-hex（`27695ebde1f6`）；单凭它不能证明沙箱，另做正向核验：
  - `workspace_info`：`control_host=hcss-ecs-47d5`，`remote_root=/work/bridge`；
  - `/work` 真实存在，`/work/bridge` 是干净 checkout；
  - `df` 显示 `/work` 约 107G 可用，远大于 20G 门槛。
- 隔离 worktree：`/work/bridge-lease-watermark-alert-20261221`；会话临时目录：`/tmp/lane-lease-watermark-alert-20261221`。
- 凭据：`credential.helper=!cred-git-helper`，`github.com`/`git@github.com` 的 `insteadOf` 已指向 broker；未匿名克隆私仓，未打印 token。
- 开工前检查了 `git config --get-regexp insteadOf` 与 `git ls-remote origin`。

## 1. 失败验收（先失败）

新增 replay 验收 `TestSupplyThinningFromRelayStatusFile`：写真实的 relay-status 结构（三组 agents 3/3/3 → 1/3/3），只跑一轮采样，期望 colab 的 relay agents 变成 1 并打开 `pool_agents_low:colab`。

修复前：

```
=== RUN   TestSupplyThinningFromRelayStatusFile
    supply_watermark_acceptance_test.go:220: colab relay_agents=0, want 1 from relay-status groups[].agents
--- FAIL: TestSupplyThinningFromRelayStatusFile (0.10s)
```

原因不是阈值或变薄判定：`collect-dash` 根本没有把 relay-status 写进统一 DB，`RecordSupplyWatermark` 只能看到“未观测”，按约定不告警。

## 2. 修复

- `internal/dashcollect.Options` 增加 `RelayStatusPath`；`CollectOnce` 在采样前调用 `publishRelayStatus`：
  - 用 `relayctl.ObserveStatus` 只接受原子发布的完整状态；
  - 观测时间取 relay 文件自己的 `updated`，不拿“采集时刻”冒充新鲜；
  - 有 owner socket 时走 `stateowner.Client.PublishRelay`，否则直接 `bridgedb.Store.PublishRelaySnapshot`；
  - relay 读取/镜像失败只记入 `Result.Skipped`，dash 域照常提交，水位仍以 `relay_observed=0` 落库，不伪造 0 台。
- `bridge db collect-dash` 复用已有 `-relay-status` flag（默认 `relayctl.DefaultStatusPath()`），部署 cron 无需改参数。
- 修复后同一验收：

```
=== RUN   TestSupplyThinningFromRelayStatusFile
--- PASS: TestSupplyThinningFromRelayStatusFile (0.13s)
PASS
ok  	github.com/stickland1101/bridge/internal/dashcollect	0.140s
```

## 3. 冒烟（真跑一轮采样，输出三池台数）

模块/命令：`cmd/bridge db collect-dash` → `internal/dashcollect.CollectOnce` → `internal/bridgedb.RecordSupplyWatermark`。

测试夹具：真实编译的 `bridge` 二进制、临时统一 DB、`backends.json`（colab-a / kaggle-a / local-a）、relay-status 三组（18881 colab、18882 kaggle、18883 常驻）。没有调用测试内部函数，命令是：

```
bridge db collect-dash -db /tmp/lane-lease-watermark-alert-20261221/smoke/bridge.db \
  -backends .../backends.json -leases .../leases.json \
  -colab-lease .../colab-lease.json -kaggle-lease .../kaggle-lease.json \
  -sessions .../sessions.jsonl -once -relay-status .../relay-status.json
bridge db supply -db /tmp/lane-lease-watermark-alert-20261221/smoke/bridge.db
```

脱敏原始输出：

```
--- baseline: relay 3/3/3 ---
target=/tmp/lane-lease-watermark-alert-20261221/smoke/bridge.db components=3 leases=0 sessions=0 events=0 telemetry=0 skipped=modelscope-leases:/tmp/.config/bridge/modelscope-lease.json
supply ts=2026-12-20T22:30:15Z colab=3 kaggle=3 resident=3 open=0
--- thinning: relay colab 3 -> 1 ---
target=/tmp/lane-lease-watermark-alert-20261221/smoke/bridge.db components=3 leases=0 sessions=0 events=0 telemetry=0 skipped=modelscope-leases:/tmp/.config/bridge/modelscope-lease.json
supply ts=2026-12-20T22:30:16Z colab=1 kaggle=3 resident=3 open=1 [pool_agents_low:colab]
```

对照：同一份变薄样本在**新库**上关闭 relay ingest（`-relay-status ""`）时：

```
supply ts=2026-12-20T22:30:24Z colab=0 kaggle=0 resident=0 open=0
```

即旧行为完全看不见这份 relay 样本；打开 ingest 后一轮就采样到三池台数并开出告警。

## 4. 回归测试

```
go test ./internal/dashcollect ./internal/bridgedb ./internal/supplyread ./internal/keepersnap ./internal/stateowner ./internal/relayctl -count=1
ok  	github.com/stickland1101/bridge/internal/dashcollect
ok  	github.com/stickland1101/bridge/internal/bridgedb
ok  	github.com/stickland1101/bridge/internal/supplyread
ok  	github.com/stickland1101/bridge/internal/keepersnap
ok  	github.com/stickland1101/bridge/internal/stateowner
ok  	github.com/stickland1101/bridge/internal/relayctl
```

`go test ./cmd/bridge -count=1` 也通过（44.6s）。`go build ./cmd/... ./internal/...` 通过。

## 5. 新问题

- 无新增阻塞。
- 既存、与本分支无关：`go build ./...` 会在 `scripts/acceptance/zombie-freeze-20261221` 报 `found packages server ... and sessionclient ...`（测试文件包名不一致）。本分支未改该目录。
