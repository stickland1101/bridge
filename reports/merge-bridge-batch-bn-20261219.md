# Merge bridge batch BN → beta（MERGE-BRIDGE-BATCH-BN-DONE）

- 结算 marker：`MERGE-BRIDGE-BATCH-BN-DONE`
- 日期：2026-12-19（UTC）
- 仓库：`stickland1101/bridge`
- 隔离目录：`/work/bridge-merge-bn-20261219T044205Z-6c64e3`
- 会话临时目录：`/tmp/merge-bn-20261219T044205Z-6c64e3`
- 报告分支：`fix/merge-bridge-batch-bn-20261219`

## 0. Gate0 / 前置检查

- 落点：执行主机 `7dc80b524015`，非控制面主机 `hcss-ecs-47d5`；`/work` 存在，且已有目标仓 checkout `/work/bridge`。
- 远端重写：`git config --get-regexp url` 有 `https://code.stickland.top/...insteadOf https://github.com/`（同时有 `git@github.com:`、cnb 两条）；credential helper 已配置。凭据值未打印。
- 磁盘：`df -h /work` → 总量 108G、可用 105G（≥20G，满足开工口径）。
- 基线以 `git ls-remote` 复核为准（任务文本之外再次自核）：

```text
348f7e557f2931a72166959622d8254ad35eb319  refs/heads/beta
9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06  refs/heads/main
f00aee2fa4277dea2581c7a2a1034608a7460df6  refs/heads/fix/relay-detach-semantic-20261219
500dc494ec2b8052d49414975e9959dbe53dd7f0  refs/heads/fix/spawn-cancelled-recurrence-20261219
667d032b1f6f00204d60ff3ad2c9e0f4724dbf08  refs/heads/fix/dash-collect-owner-lock-20261219
3ba91432fe6b5469f352c45a13847d27d715ef1a  refs/heads/fix/deploy-manifest-fivepiece-20261219
603970f64e8b381ae184f0d8695d22f89f0225b6  refs/heads/fix/branch-cleanup-batch5-20261219
```

`fix/merge-bridge-batch-bn-20261219` 初始在远端不存在（本次新建）。

## 1. 逐支核验与合入

合并顺序：先合优先支 `fix/spawn-cancelled-recurrence-20261219`，其余按编号 1、3、4、5。每支合并前均做：`git merge-base --is-ancestor <src> beta`、`git rev-list --count beta..<src>`、`git merge-tree --write-tree beta <src>`（冲突预判）。

| # | 源支 | 源支头 | 是否 beta 祖先 | 独有提交 | 冲突预判（merge-tree） | 合入 merge commit |
|---|---|---|---|---|---|---|
| 1 | fix/relay-detach-semantic-20261219 | f00aee2 | 否 | 1 | rc=0 无冲突 | adea86ba96ba12462c5823596e7dd0ca811b78b6 |
| 2 | fix/spawn-cancelled-recurrence-20261219（优先） | 500dc49 | 否 | 1 | rc=0 无冲突 | fcf5a745e459c4c103c94555db1606e6eeb83520 |
| 3 | fix/dash-collect-owner-lock-20261219 | 667d032 | 否 | 2 | rc=0 无冲突 | 59d43f7a69b3b1a528ba9c505e4942d3c76d912b |
| 4 | fix/deploy-manifest-fivepiece-20261219 | 3ba9143 | 否 | 2 | rc=0 无冲突 | 91f518c3d775a4b8f502785d1d5149efe483a2f7 |
| 5 | fix/branch-cleanup-batch5-20261219 | 603970f | 否 | 1 | rc=0 无冲突 | 0bafc646be15c2d71c5f30d0c3506b64da45344a |

- 无 no-op 支；无冲突支；没有强解冲突。
- 合后 beta 头：`0bafc646be15c2d71c5f30d0c3506b64da45344a`（合前 `348f7e5`）。

### 1.1 分支 3 自报核对（3e53148 / 是否仅报告增量）

```text
git log --oneline -1 3e53148        -> 3e53148 Add dash collect owner lock settlement report
git merge-base --is-ancestor 3e53148 beta  -> rc=0（已是 beta 祖先）
git diff --name-status beta...fix/dash-collect-owner-lock-20261219
  M internal/dashcollect/collect_test.go
  M internal/stateowner/owner_test.go
  A reports/dash-collect-owner-lock-recheck-20261219.md
  M scripts/acceptance-dash-collect-owner-lock-20261219.sh
```

结论：`3e53148` 确已 beta 祖先；但本支头不是“仅报告增量”，还带测试与验收脚本增量（2 个独有提交：`576d9b8` test、`667d032` docs）。合后已跑对应包测试。

### 1.2 分支 2 备注（spawn 秒 cancelled）

`99614b0 fix(dispatch): retry transient repo probe failures on another lease (DISPATCH-PROBE-FAILED-RETRY-DONE)` 经核验已是合前 beta（348f7e5）祖先；本支相对 beta 只新增报告、验收脚本与 overlay fixture，无 `reports/`、`scripts/` 之外的运行时改动。合入的是验收/证据增量。

## 2. 冒烟（修改模块 + 确切命令 + 结果原文）

在合后目标头 `0bafc64` 上执行；`GOCACHE=/tmp/merge-bn-20261219T044205Z-6c64e3/gocache`。

### 2.1 Go build

```text
$ go build ./...
BUILD_RC=0
```

### 2.2 受影响 Go 包测试

受影响包：`internal/deploymanifest`（分支 4）、`internal/dashcollect`、`internal/stateowner`（分支 3）。

```text
$ go test ./internal/deploymanifest ./internal/dashcollect ./internal/stateowner
ok  github.com/stickland1101/bridge/internal/deploymanifest  0.374s
ok  github.com/stickland1101/bridge/internal/dashcollect     1.346s
ok  github.com/stickland1101/bridge/internal/stateowner      1.099s
TEST_RC=0
```

### 2.3 Deploy Python 测试（分支 4 修改 deploy/*.py）

```text
$ python3 deploy/test_deploy_manifest.py
Ran 15 tests in 4.176s
OK
PY_MANIFEST_RC=0

$ python3 deploy/test_deploy_atomic.py
Ran 14 tests in 26.345s
OK (skipped=1)
PY_ATOMIC_RC=0
```

### 2.4 dash 真启动探活

```text
$ HOME=<session>/home ./bridge dash -listen 127.0.0.1:18765 \
    -config <session>/backends.json -state <session>/dashstate/history.jsonl \
    -queue-state <session>/dashstate/no-queue.json
HEALTHZ_HTTP=200   body: {"ok":true}
ROOT_HTTP=200
日志关键行: bridge dash 已启动: http://127.0.0.1:18765/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
```

### 2.5 纯报告支说明

分支 1（relay-detach）与分支 5（branch-cleanup）相对 beta 仅 `reports/` 增量，无可执行模块改动，故不跑包级冒烟；其核验为上面的祖先/独有提交/merge-tree 预判与合入结果。分支 2 亦无运行时改动（见 1.2）。

## 3. beta 推送

- 只 push beta 一次：`git push origin beta` → `348f7e5..0bafc64  beta -> beta`，`PUSH_RC=0`。
- 推送后 `git ls-remote origin refs/heads/beta` 自核：`0bafc646be15c2d71c5f30d0c3506b64da45344a`。
- 未直推 `main`；本 lane 从未 push `main`。开工时 `ls-remote` 为 `main=9351369`；最终自核时远端 `main=ea5115e09b2ee8792a777b5d189e8d25200c766b`（`Merge pull request #41 from stickland1101/fix/bridge-promote-integrate3-20261219`，外部 lane 于 2026-12-19 04:49 UTC 推进）。这是外部变化，不是本 lane 所为；记录以免与开工基线混淆。

## 4. 源支删除尝试与结果

在 beta 推送并自核后逐支尝试（不重试）：

| 源支 | 命令 | 结果 |
|---|---|---|
| fix/relay-detach-semantic-20261219 | `git push origin --delete` | rc=0，`- [deleted]` |
| fix/spawn-cancelled-recurrence-20261219 | `git push origin --delete` | rc=0，`- [deleted]` |
| fix/dash-collect-owner-lock-20261219 | `git push origin --delete` | rc=0，`- [deleted]` |
| fix/deploy-manifest-fivepiece-20261219 | `git push origin --delete` | rc=0，`- [deleted]` |
| fix/branch-cleanup-batch5-20261219 | `git push origin --delete` | rc=0，`- [deleted]` |

无 403，无待清理遗留。保护支未动：`main`、`beta`、报告支 `fix/merge-bridge-batch-bn-20261219`（以及任何供 PR/在飞支均未触碰）。

## 5. 判定

- 合并：**PASS**（5/5 合入，无冲突、无 no-op）。
- 冒烟：**PASS**（build/受影响包测试/Python 测试/dash 探活全部 rc=0）。
- beta 推送与自核：**PASS**。
- 源支清理：**PASS**（5/5 删除成功）。

总体：**PASS**。

## 6. 新问题

无。
