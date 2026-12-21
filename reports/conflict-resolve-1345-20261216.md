# Conflict resolve 1345 — 3 merge-skipped branches re-resolved onto beta (CONFLICT-RESOLVE-1345-DONE)

- lane_id: `lane-conflictres1345`
- marker: `CONFLICT-RESOLVE-1345-DONE`
- 起始 fetch 基线: `origin/beta` @ `faf48f5eab15dfba517d26efcf10fd9574d11d06`
  （按任务书以起始 fetch 的 beta 为基；工作中远端 beta 后续前进到
  `0696a3e0490936acc4defc8d51906c29ef3a8cae`，未改用新 head）
- 隔离 worktree:
  - `/work/bridge-lane-conflictres1345-1-uniq`
  - `/work/bridge-lane-conflictres1345-2-uniq`
  - `/work/bridge-lane-conflictres1345-3-uniq`
- 会话临时目录: `/tmp/lane-conflictres1345/`
- 约束: 仅推送本任务 3 条目标分支；未推送 `main`/`beta`；未部署/重启/改配置；
  未编辑控制面；未匿名 clone；未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对

## Gate0

- 正面核验通过：`/work` 存在且可写（3 个隔离 worktree 创建成功）；
  `/work/bridge` 的 `origin` = capability broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （目标仓 `stickland1101/bridge`），`ls-remote` 可达；
  `df -BG /work` 可用 107G（>=20G）。
- 未以 12-hex hostname 单独作为沙箱证明。
- 凭据走 capability broker，未匿名 clone，未回显 token。
- `check_user_feedback` 报 `broker round-trip failed: No such file or directory`
  为环境既有现象，未阻断执行。

## 分支解析结果与各 head

| # | 目标分支 | 来源分支@sha | 冲突文件 | 解析后 head（代码提交，报告提交的父提交） |
|---|---|---|---|---|
| 1 | `fix/broker-entry-investigate-widen-v3-20261216` | `fix/broker-entry-investigate-widen-v2-20261216@f69df47` | `deploy/test_cred_ingress_config.py` | `d9e12ac6739b991c94f6adc11ead1ac77345fded` |
| 2 | `fix/backtest-env-separation-v4-20261216` | `fix/backtest-env-separation-v3-20261216@62741b8` | `cmd/bridge/laneq.go`, `internal/lanequeue/store.go` | `5e249881de61bf7dbf51b942838ace4cd6969f56` |
| 3 | `fix/backtest-check-gate-post-v2-20261216` | `fix/backtest-check-gate-post-20261216@b3b9a22` | `cmd/bridge/main.go` | `d93b971868eff3247eb59ec48a53e1b2b066e3d5` |

每条目标分支在上述代码 head 之上另有一个 docs-only 报告提交（本文件）。
最终推送后的远端 head 由逐子项 `lane_notify done` 与最终消息记录并 `ls-remote` 复核。

### 1. broker entry investigate widening v3

- 保留 beta 的 exact single-repo、beta/crawl/allow_integration、通配前缀校验，
  同时并入 v2 的 entry-ceiling widening 意图：允许并强制 grant `ref_allow`
  含 `refs/heads/fix/*`、`refs/heads/feat/*`、`refs/heads/investigate/*` lane 前缀。
- `deploy/cred-lease.spec.example.json` 两个 grant 补入 `refs/heads/investigate/*`，
  保留 beta 的 `refs/heads/beta`/`refs/heads/crawl/*` + `allow_integration: true`。
- 静态测试 mutation 的 out-of-subset 改为 `refs/heads/release/*`，并新增
  “missing investigate lane prefix” mutation 检查。
- `internal/credbroker/cnb_config_test.go` 的模板同步测试改为要求包含全部
  `DefaultGrants` lane 前缀且不得出现受保护 `main`/`master`，允许显式
  integration 声明。

### 2. backtest env separation v4

- `internal/lanequeue/store.go` 的 `Options` 合并双方字段：
  beta 的 `UnifiedPath`/`Logf` 与来源分支的 `MaxBacktestDepth`/`EnvPolicy`。
- `cmd/bridge/laneq.go` 合并 CLI 参数与函数签名/`lanequeue.Open` 调用：
  同时传递 `maxBacktestDepth`、`envTier`、`laneID`、`envsep.PolicyFromEnv()`
  与 beta 的 `unifiedDB`/`UnifiedPath`/`Logf`。

### 3. backtest check/gate/post v2

- `cmd/bridge/main.go` 同时保留 beta 的 `db` 子命令与来源分支的 `backtest`
  子命令及两条 usage 说明；其余 `cmd/bridge/laneq.go`、
  `internal/lanequeue/store.go` 自动合并保留双方改动。

## 测试结果（逐子项）

### Subitem 1 (`fix/broker-entry-investigate-widen-v3-20261216`)

```text
go build ./...                                                     -> rc=0
python3 deploy/test_cred_ingress_config.py                         -> Ran 6 tests, OK
go test ./internal/credbroker ./internal/dash -count=1
  ok github.com/stickland1101/bridge/internal/credbroker  192.351s
  ok github.com/stickland1101/bridge/internal/dash         10.832s
```

### Subitem 2 (`fix/backtest-env-separation-v4-20261216`)

```text
go build ./...                                                     -> rc=0
go test ./cmd/bridge ./internal/client ./internal/envsep ./internal/lanequeue ./internal/router -count=1
  ok github.com/stickland1101/bridge/cmd/bridge       29.435s
  ok github.com/stickland1101/bridge/internal/client   5.021s
  ok github.com/stickland1101/bridge/internal/envsep   0.039s
  ok github.com/stickland1101/bridge/internal/lanequeue 2.592s
  ok github.com/stickland1101/bridge/internal/router   8.124s
```

### Subitem 3 (`fix/backtest-check-gate-post-v2-20261216`)

```text
go build ./...                                                     -> rc=0
go test ./cmd/bridge ./internal/backtest ./internal/lanequeue -count=1
  ok github.com/stickland1101/bridge/cmd/bridge        30.015s
  ok github.com/stickland1101/bridge/internal/backtest  0.214s
  ok github.com/stickland1101/bridge/internal/lanequeue 2.270s
```

## 新问题

无。
