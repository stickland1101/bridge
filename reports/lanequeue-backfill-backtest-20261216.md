# lane 队列补位验收 harness（LANEQUEUE-BACKFILL-BACKTEST-1833）

- lane_id：`lane-laneqbt1833`
- 分支：`fix/lanequeue-backfill-backtest-20261216`
- 基线：`fix/lanequeue-depends-gate-v3-20261216` @ `17d785274fafc8675477e73a5e96f8630e8d09d7`
- 隔离目录：`/tmp/lane-laneqbt1833/`（会话专属 `/tmp`）
- Marker：`LANEQUEUE-BACKFILL-BACKTEST-1833-DONE`

## Gate0

- `hostname` = `4e3879ba3489`（12 位 hex 本身不能证明沙箱，结合下条判断）；
  `/work` 存在，非 `hcss-ecs-47d5`。
- `df -h`：overlay 108G，可用 106G（≥20G），磁盘预检通过。
- `/work/bridge` 无 `.git`：按规则走 `cred-git-helper`（`credential.helper=!cred-git-helper`）
  凭据回退，克隆基分支 `fix/lanequeue-depends-gate-v3-20261216`，未匿名克隆。
- 远端基分支经 `git ls-remote` 复核为 `17d7852`；未直推 `main`/`beta`。

## 交付

新增 `internal/lanequeue/acceptance_harness_test.go`，用注入假时钟把一期验收变成
可重跑测试（`TestLaneQueueBackfillAcceptanceHarness`）：

| 子测试 | 验收点 |
| --- | --- |
| `done-refill-latency-under-60s-and-30s-rate` | done 事件触发补位，逻辑时延 <60s；第二次 done 在 30s 窗口内保持 pending 且零派发，恰在 +30s 合并触发 |
| `idempotency-key-never-double-dispatches` | 8 并发同幂等键 enqueue 只落 1 张票；完成后重放该键仍 dedup，派发次数保持 1（双派零发生） |
| `pause-zero-dispatch-then-resume-recovers` | pause 后（含窗口已过、done 已挂起）零派发且票不被改动；resume 后挂起的 done 触发补位 |
| `depends-on-join-and-cycle` | 前向引用允许但 join 未满足不派；单依赖完成仍不派；全部 completed 后派；环在入队时被 `ErrDependencyCycle` 拒绝且不落票 |
| `slot-guardrail-target-13-hard-max-18` | 默认 target 13；desired 拉高被钳到硬顶 18；18 活跃后不再新增，始终不超 18 |

## 测试清单与结果

在 `/tmp/lane-laneqbt1833/repo`（基线 `17d7852` + 本 harness）执行：

```text
go build ./...                                   PASS
go test ./internal/lanequeue/...                  PASS (ok ... 3.209s)
go test -race ./internal/lanequeue/...            PASS (ok ... 9.962s)
go test ./internal/lanequeue/ -run TestLaneQueueBackfillAcceptanceHarness -count=10
                                                 PASS (ok ... 4.074s)
```

## 新问题

无。

部署回测按任务边界归 supervisor，本 lane 只做代码级可重跑 harness，不部署。
