# MERGE-BRIDGE-EP-DONE（7283/7290 报告支合 beta）

- 日期：2026-12-21
- 任务：merge 批。源支 7283 `fix/bridge-beta-promote-decision-20261221@3d9473a`、7290 `fix/spawn-rootfix-deploy-precheck-20261221@226ba83`（报告支，附带不占代码名额）
- lane：`fix/merge-bridge-batch-ep-20261221`

## 1. Gate0 与环境

- 主机名：`1da10b127e75`（12 位 hex；按规则不单独作为沙箱证明）。
- 正面核验：`/work` 存在；目标仓 checkout 为 `/work/bridge`（`main@d7847e4`，与 origin/main 同步）；隔离 worktree 为 `/work/bridge-merge-batch-ep-20261221-1a9c81e0`，分支 `fix/merge-bridge-batch-ep-20261221`，起点 `origin/beta@93a635c`。
- insteadOf：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`（另有 `git@github.com:`）；`credential.helper=!cred-git-helper`。
- 磁盘：`df -h /work` → overlay 108G，可用 105G（≥20G，通过）。
- 会话临时目录：`/tmp/lane-fix_merge-bridge-batch-ep-20261221/`。
- 结论：**Gate0 PASS**（落在有 `/work` 与目标仓 checkout 的控制面环境）。

## 2. 源支核验（逐支 ls-remote + 祖先/独有 + 冒烟节）

beta 头刷新：任务写 7290 时 beta 头为 `f0cc59a`；先 `git ls-remote origin refs/heads/beta` 刷新为 `93a635c`（`Merge branch fix/okx-spawn-rootfix-20261221 into beta`）。`f0cc59a` 经 `git merge-base --is-ancestor` 确认是 `93a635c` 的祖先，无异常。

| 源支 | ls-remote 头 | 相对 beta 祖先/独有 | 冒烟节 | 决定 |
|---|---|---|---|---|
| `fix/bridge-beta-promote-decision-20261221`（7283） | 存在 `3d9473a069ed7eb5385f0581d326fc22223495fd` | 非祖先；1 独有（`docs(report)`，仅 `reports/bridge-beta-promote-decision-20261221.md` +225） | 纯报告，无修改模块冒烟 | **合并** |
| `fix/spawn-rootfix-deploy-precheck-20261221`（7290） | 存在 `226ba83a5dfa1cddb96e376b943f11636f51287c` | 非祖先；1 独有（`docs(report)`，仅 `reports/spawn-rootfix-deploy-precheck-20261221.md` +156） | 纯报告，无修改模块冒烟 | **合并**（报告支，不占代码名额） |

两支均无代码改动；逐支祖先核结果为「非祖先、可合入」，无已在 beta 中的 no-op 支。

## 3. 合并

lane 从 `origin/beta@93a635c` 建 worktree，逐个 `--no-ff` 合入：

```text
9ade50a Merge branch 'fix/bridge-beta-promote-decision-20261221' into fix/merge-bridge-batch-ep-20261221
71cbdd3 Merge branch 'fix/spawn-rootfix-deploy-precheck-20261221' into fix/merge-bridge-batch-ep-20261221
```

- 无冲突，未跳过任何源支（冲突跳过报告：无）。
- 合后内容核对：`git diff 3d9473a HEAD -- reports/bridge-beta-promote-decision-20261221.md` 与 `git diff 226ba83 HEAD -- reports/spawn-rootfix-deploy-precheck-20261221.md` 均为空，源支内容已完整合入。

## 4. 冒烟（模块 + 确切命令 + 结果原文脱敏）

合后冒烟：

```bash
$ go build ./...
found packages server (attach_revive_test.go) and sessionclient (pump_no_progress_test.go) in .../scripts/acceptance/zombie-freeze-20261221
rc=1

$ go build ./cmd/... ./internal/...
rc=0
```

- `go build ./...` 的失败点为既有混包问题（`scripts/acceptance/zombie-freeze-20261221` 同时含 `package server` 与 `package sessionclient`），已在 7250 报告披露，非本次合并引入；本次两支均为纯报告，未改动任何 Go 包。关键包全量构建 `./cmd/... ./internal/...` rc=0。

dash 探活形态（真二进制 + 真 HTTP）：

```bash
$ /tmp/lane-fix_merge-bridge-batch-ep-20261221/bin/bridge dash -listen 127.0.0.1:18993 -interval 1 -history 5 -procs 0 \
  -config /tmp/lane-fix_merge-bridge-batch-ep-20261221/backends.json \
  -state '' -queue-state '' -admin-file '' -audit-file '' -logs-file '' -events-file '' -placement '' \
  -sched /tmp/lane-fix_merge-bridge-batch-ep-20261221/sched/sched.json \
  -leases /tmp/lane-fix_merge-bridge-batch-ep-20261221/sched/leases.json \
  -colab-lease '' -kaggle-lease '' -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' \
  -lease-params '' -colab-control '' -colab-health '' -tasks '' -exec-queue '' -lane-queue '' \
  -bridge-db '' -lane-ledger-db '' -relay-control '' -relay-status '' -executors '' -executor-dead '' \
  -proxy-status '' -provider-status-dir '' -agents=false
$ curl -fsS http://127.0.0.1:18993/api/state   # HTTP 200
$ curl -fsS http://127.0.0.1:18993/api/sched   # HTTP 200
$ curl -fsS http://127.0.0.1:18993/healthz     # HTTP 200
```

结果原文（脱敏、截断）：

- `/api/state`：`{"ts":1797801525,"rev":0,"version":"","backends":[],...,"me":{...,"settings_on":true,...},...}` → HTTP 200。
- `/api/sched`：`{"mode":"observe","policy_path":"/tmp/lane-fix_merge-bridge-batch-ep-20261221/sched/sched.json","leases_path":".../leases.json","working_mb":3025,"max_mb":11600,"headroom_mb":8575,"mem_avail_mb":9631,"local_cli":17,"local_adapters":17,...}` → HTTP 200。
- `/healthz`：HTTP 200。
- dash 日志：`bridge dash 已启动: http://127.0.0.1:18993/ 采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；收到 SIGTERM 后正常退出。

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 关键包构建 | `go build ./cmd/... ./internal/...` | `rc=0` | **PASS** |
| dash 探活 | 上述 `bridge dash ...` + `curl /api/state /api/sched /healthz` | `http=200` ×3；state `rev=0 backends=[]`；sched `mode=observe` | **PASS** |
| 源支 7283/7290 | 无（纯报告，未改代码） | 无 | 无修改模块冒烟（纯报告） |

## 5. 推送与 beta 头

- 自己的分支：`git push origin fix/merge-bridge-batch-ep-20261221` → rc=0，远端分支创建成功（合并提交 `71cbdd3` 已推）。
- beta：`93a635c` → 本报告提交（fast-forward，`git push origin HEAD:beta` 仅一次，无 force）。
- 未直接推 main。

## 6. 源支删除尝试

| 源支 | 尝试 | 结果 |
|---|---|---|
| `fix/bridge-beta-promote-decision-20261221` | `git push origin --delete ...`（重试 `git push origin :...`） | **失败，RC=1**：`error: RPC failed; HTTP 403`（broker 拒绝删除）；分支仍在 `3d9473a` |
| `fix/spawn-rootfix-deploy-precheck-20261221` | 同上 | **失败，RC=1**：`error: RPC failed; HTTP 403`；分支仍在 `226ba83` |

删除被远端（capability broker）以 403 拒绝，非本地网络问题；不影响已合入内容。

## 7. 新问题

- 无新增代码问题。
- 观察项（非阻塞）：源支删除被 broker 403 拒绝，两源支仍保留在远端，需有删除权限的通道清理。
- 既有问题（非本次引入）：`go build ./...` 在 `scripts/acceptance/zombie-freeze-20261221` 报混包，已由 7250 报告披露。

## 8. 结算

- MERGE-BRIDGE-EP-DONE
- 7283、7290 两支均已合入 lane 并随 beta 一次推送；无冲突、无跳过。
- 冒烟：关键包构建 PASS；dash 探活（state/sched/healthz）PASS；源支纯报告无模块冒烟。
- beta 头：`93a635c` → 本报告提交（fast-forward）。
