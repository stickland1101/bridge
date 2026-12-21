# Bridge beta 合批 N

- Lane：`fix/merge-bridge-batch-n-20261218`
- Marker：`MERGE-BRIDGE-BATCH-N-20261218-DONE`
- 目标：基于 `beta=873370f` 逐个语义合入四支 20261218 已结算分支；只对 `beta` 做一次普通 push，不 force、不推 `main`、不删他人分支。

## Gate0 与隔离克隆

- `hostname=541721add21a`（12 位 hex 不单独作为沙箱证明）；已正面核实 `/work/bridge` 存在且为 git checkout，`/work` 存在；`df -h /work /tmp` 可用 `107G`（>=20G）：Gate0 PASS。
- 全局 `url.*.insteadOf` 已注入 GitHub -> `code.stickland.top` broker rewrite；用 rewrite 隔离克隆到 `/work/batchn2-iso-5f0b84fa`（未用共享 checkout），会话临时目录 `/tmp/lane-batchn2/`。未打印或回显凭据值。
- 合前 `git ls-remote`：`beta=873370f6432e4a82419e0d09d75707dc02d92a1e`；四支源头与任务给定一致：`b9fa5a6`、`7d61e07`、`c67b2d2`、`6fe230f`。

## 逐支合入结果

全部使用 `git merge --no-ff` 顺序合入；冲突均按语义解开，无跳过支。

| 源支 | 源 SHA | 合入结果（merge commit） | 冲突与语义处理 |
|---|---|---|---|
| `fix/observability-acp-stderr-20261218` | `b9fa5a63fc19325d9048eb3a7e6bef831b9a1c6a` | `d261001` | `internal/tasklog/tasklog.go` 冲突为 beta 新被动读路径已去掉 `bufio` 导入，源支上下文仍保留旧导入；保留 beta 的被动增量读实现，去掉旧 `bufio` 导入，完整保留源支 `RedactSecrets`/`ClassifyStderr`/`RedactingWriter` 等可观测性改动 |
| `fix/dash-calibrated-logspam-20261218` | `7d61e07ced048dd3ebbf5c9fe23ae5a1ecf3741b` | `4a6cb77` | `internal/sched/plateau.go` 与 `plateau_test.go` 冲突；核实 beta 已包含同语义的校准日志抑制且为超集（含 shim 统计字段），保留 beta 现行实现与测试，同时合入源支报告文件 |
| `fix/lane-queue-db-missing-20261218` | `c67b2d2c4b9c63d39810e381b71981e79b0e1901` | `64ef9ae` | `internal/lanequeue/unified_test.go` 冲突因双方在文件尾同时追加不同测试；保留双方测试（混合权限回退测试 + 缺失数据源规范空态测试） |
| `fix/cred-renew-retry-after-20261218` | `6fe230f97bf88ab2dc91b1fd1f1ddb48134e3bd0` | `6fa8d1d` | `internal/credbroker/leasebootstrap_client.go` 冲突在 `KeepAlive` 合并点；语义合并 beta 的 `KeepAliveWithRenew`（token 轮转/持久化回写退避）与源支 broker watcher claim/epoch/`IsLeaseWatcherSuperseded`（不误撤销新 owner 租约） |

合入后、报告提交前代码头：`6fa8d1d8c7c797bfeec6dcb9d2046b94ec1ac972`。

- 推送前发现远端 `beta` 已被并行 lane 推进到 `695ce5e2a5642a5d8f35a6301ce96937ecb083f2`（新增 disk-memory 审计与报告，未改本次 Go 代码）；已将其无冲突 merge 进本地 `beta`（`Merge remote-tracking branch 'origin/beta' into beta`），并在合并后重跑上述 8 个包测试，全部 PASS（cached）。未 force、未覆盖他人提交。

## 相关测试

合入后在隔离克隆实跑（全部 PASS，`rc=0`）：

```
$ go test ./internal/tasklog ./internal/sessionclient ./internal/a2aacp ./cmd/acp-remote ./internal/sched ./internal/lanequeue ./internal/dash ./internal/credbroker
ok  	github.com/stickland1101/bridge/internal/tasklog	(cached)
ok  	github.com/stickland1101/bridge/internal/sessionclient	10.487s
ok  	github.com/stickland1101/bridge/internal/a2aacp	(cached)
ok  	github.com/stickland1101/bridge/cmd/acp-remote	81.336s
ok  	github.com/stickland1101/bridge/internal/sched	(cached)
ok  	github.com/stickland1101/bridge/internal/lanequeue	(cached)
ok  	github.com/stickland1101/bridge/internal/dash	13.581s
ok  	github.com/stickland1101/bridge/internal/credbroker	(cached)
```

各支合入过程中亦分别跑过对应相关包（tasklog/sessionclient/a2aacp/acp-remote、sched、lanequeue/dash、credbroker），均 PASS。

## 冒烟

按用户令对修改模块 `cmd/bridge` + `internal/dash` 做真启动与真实 HTTP 接口调用（构建产物、HOME、状态与缺失 DB 路径均在 `/tmp/lane-batchn2/smoke` 隔离目录，未触碰共享状态）：

- 构建：`go build -o /tmp/lane-batchn2/bridge ./cmd/bridge`；结果 `build_rc=0`。
- 启动命令（最小 `backends.json={"backends":[]}`，loopback 随机端口，`interval=1`，`-lane-queue` 指向不存在的隔离路径）：
  `HOME=/tmp/lane-batchn2/smoke/home BRIDGE_STATE_DIR=/tmp/lane-batchn2/smoke/state /tmp/lane-batchn2/bridge dash -listen 127.0.0.1:<port> -interval 1 -history 10 -state '' -config /tmp/lane-batchn2/smoke/backends.json -lane-queue /tmp/lane-batchn2/smoke/missing/lane-queue.db -bridge-db /tmp/lane-batchn2/smoke/missing/bridge.db -agents=false ...`
- 启动日志原文：`bridge dash 已启动: http://127.0.0.1:46801/  采集 1s · 历史 10 点 · 认证 关闭（仅回环）`
- 真实接口调用结果原文（脱敏；端口为 loopback 随机端口，无凭据）：
  - `GET / http=200 rc=0`
  - `GET /api/state http=200 rc=0`
  - `lane_queue_on= True lane_queue_err= None`
  - `lane_queue path= /tmp/lane-batchn2/smoke/missing/lane-queue.db missing= True tickets_len= 0 stats= {'total': 0, 'queued': 0, 'granted': 0, 'dispatched': 0, 'completed': 0, 'cancelled': 0, 'expired': 0, 'failed': 0, 'unknown': 0, 'depth': 0, 'max_depth': 26, 'backtest_queued': 0, 'backtest_depth': 0, 'max_backtest_depth': 0}`
  - `data_source lane_queue: {'source': 'lane_queue', 'status': 'no_data', 'expected': True, 'detail': 'lane 队列尚未初始化（文件不存在）: /tmp/lane-batchn2/smoke/missing/lane-queue.db', 'observed_at_ms': None, 'updated_at_ms': None}`
- 停止后 `dash_exit_rc=0`，无残留进程。

## 新问题

- `fix/dash-calibrated-logspam-20261218` 源支是 beta 已有实现的过期重复版本：现象为 `internal/sched/plateau.go` 两侧实现同语义日志抑制但字段命名不同（`lastCalLogKey` vs beta `lastCalKey`），且源支 `calibrateLogKey`/汇总日志未包含 beta 已加的 `Shims`/`ShimMB` 统计字段；证据为合前 `git diff beta...7d61e07` 与冲突块；影响为若直接取源支会回退 shim 统计字段并造成重复测试名，处置为保留 beta 超集实现并合入其报告，建议源支后续不再重复提交。其余无。
