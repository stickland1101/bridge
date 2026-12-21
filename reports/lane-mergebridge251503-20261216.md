# MERGE-BRIDGE-BETA-251503-DONE — beta 合入批25

Marker: MERGE-BRIDGE-BETA-251503-DONE
Lane: lane-mergebridge251503

## Gate0
- hostname: 880c0035d70a（非 hcss-ecs-47d5；12位hex 不单独作证明，正面核 /work 可写 + df 105G avail >20G，overlay 108G）
- 隔离 worktree: /tmp/lane-lane-mergebridge251503/repo（分支 merge-lane-mergebridge251503-beta，未用共享 /work/bridge checkout 写）
- main 不动: ad49480697706b20f1150f2c763bb04e6232259e

## ls-remote 复核（派发时，与任务书一致）
- beta: a7e1e60186f9b8915c1125a85a37b7f00ee4c672
- main: ad49480697706b20f1150f2c763bb04e6232259e
- 1 fix/attempt-epoch-fencing-v2-20261216: 18789a71631a46b402f479e8420ba8b1ac6a29f4
- 2 fix/broker-ancestry-update-delete-v2-20261216: a598ac0541d284fbc22a547b344649e14d26b9ea
- 3 fix/bridge-lane-queue-mvp-v2-20261216: 96f93fc8292ca0b0f02ff321b5ad2bce4ece9e1a
- 4 fix/relay-streamdrop-hotreload-backtest-20261216: fd6ce34da53d333958094c35f98e3f5bc7551539

## 逐个合入结果
1. fix/attempt-epoch-fencing-v2-20261216 @18789a7 — 合入成功
   - merge-base = a7e1e60（beta，源支已合 origin/beta）
   - merge commit: 26d1896 Merge fix/attempt-epoch-fencing-v2-20261216 into beta (MERGE-BRIDGE-BETA-251503)
   - 13 files, +830/-56（bridgedb/lanequeue fencing）
2. fix/broker-ancestry-update-delete-v2-20261216 @a598ac0 — 合入成功，无冲突
   - merge-base f90ea98
   - merge commit: b07822c Merge fix/broker-ancestry-update-delete-v2-20261216 into beta (MERGE-BRIDGE-BETA-251503)
   - 5 files, credbroker bundle/gitrelay + ancestry_update_delete_test
3. fix/bridge-lane-queue-mvp-v2-20261216 @96f93fc — 跳过（已是 beta 祖先）
   - a7e1e60 parents: ea22ca9 + 96f93fc，`merge-base --is-ancestor 96f93fc a7e1e60` true；合入后复核仍为 HEAD 祖先
4. fix/relay-streamdrop-hotreload-backtest-20261216 @fd6ce34 — 合入成功，无冲突（relay.go auto-merge）
   - merge-base f90ea98
   - merge commit: 5b872d6 Merge fix/relay-streamdrop-hotreload-backtest-20261216 into beta (MERGE-BRIDGE-BETA-251503)
   - internal/relay/relay.go + relay_backtest1433_test.go

无冲突支，未强解任何冲突。

## 验证（合入后、push 前，隔离 worktree）
- `go build ./...` — PASS (exit 0, go1.27.5)
- `go test ./internal/bridgedb/ ./internal/lanequeue/ ./internal/credbroker/ ./internal/relay/` — PASS
  - bridgedb ok 1.120s
  - lanequeue ok 1.200s
  - credbroker ok 34.698s
  - relay ok 1.544s

## Push
- 单次 push beta: `git push origin HEAD:beta`（含本报告提交于 5b872d6 之上）
- push 后 ls-remote 核实 beta 新头（见结算回复，报告内以 push 后核实为准）
- 合入成功的源分支尝试删除（403 则 pending，见结算回复）；分支3已在 beta 祖先亦在成功合入集合内尝试删除。main/beta 不删。

## 新问题
无

## 后续
合入 beta/部署后回测归 keeper/supervisor，本 lane 不部署不重启不改配置。
