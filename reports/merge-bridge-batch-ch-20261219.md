MERGE-BRIDGE-CH-DONE

# Bridge merge lane CH（合并 CG 结算支 -> beta）

- Lane：`fix/merge-bridge-batch-ch-20261219`；Trace：`e3cca0c2`
- Marker：`MERGE-BRIDGE-CH-DONE`
- 目标：核对 CG 结算分支头/冒烟节，祖先核后合入 `beta`，仅 push `beta` 一次；不推 `main`
- 隔离目录：`/work/bridge-ch-20261219-155527-48978`
- 会话临时目录：`/tmp/lane-merge-bridge-batch-ch-20261219-155527-48978`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub）

## 1. Gate0 与命名核对

- `/work/bridge` 是 git 仓；`git config --get-regexp insteadOf` 显示 `github.com` / `git@github.com:` -> broker，`cnb.cool` -> broker。
- `df -h /work`：可用 `102G`，>= 20G。
- 任务标题支名 `fix/merge-bridge-batch-ch-20261219` 在远端原本不存在（本 lane 的报告支）；任务正文明确“merge-CG 结算分支头/冒烟节”，实际待合结算支为 `fix/merge-bridge-batch-cg-20261219`，按 CG 执行。主机名 `bad7336b840d` 为 12 位 hex，未单独作为沙箱证明。

## 2. CG 结算支核对

| 项 | 值 |
|---|---|
| CG 远端头（ls-remote） | `60723730b72ccdce3bf3a43072d3bcbb773a1fe1` |
| 合前 `beta` 头 | `febb07a3468fa3a2e53acca676675f110266f853` |
| CG 头父提交 | `febb07a`（即合前 `beta` 头） |
| `beta` 是否为 CG 祖先 | YES（`git merge-base --is-ancestor origin/beta HEAD` rc=0） |
| CG 结算报告 | `reports/merge-bridge-batch-cg-20261219.md`，头提交 `6072373 docs(report): settle MERGE-BRIDGE-CG-DONE` |
| CG 冒烟节核对 | 报告 §3 在最终头 `febb07a` 真构建/关键包/真实 dash 启动，原文判定 `冒烟综合判定：PASS`；验收草稿按设计预期失败并记录 rc |

无待合冲突内容；CG 支只比 `beta` 多 1 个报告提交。

## 3. 合并

```bash
git checkout -B beta origin/beta
git merge --no-ff --no-edit \
  -m "merge(beta): batch CH 6735 fix/merge-bridge-batch-cg-20261219 (MERGE-BRIDGE-CH)" \
  fix/merge-bridge-batch-cg-20261219
```

- 结果：`Merge made by the 'ort' strategy.`，无冲突。
- 合并提交：`e24edb682c6896f0c0db1298a8a8a554f0b5f108`（双亲：`febb07a`、`6072373`）。
- `febb07a..e24edb6` 差异仅 `reports/merge-bridge-batch-cg-20261219.md`（+92 行，create mode 100644），未改 Go 代码模块。

## 4. 合后冒烟（目标头 `e24edb6`，真构建/关键包/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./cmd/bridge -run 'Priority\|Routing\|Order\|Tier\|Settings\|Overflow' -count=1` | `ok .../internal/sched 0.387s`；`ok .../internal/router 0.086s`；`ok .../internal/preflight 0.320s`；`ok .../internal/dash 0.965s`；`ok .../cmd/bridge 0.134s`；`TEST_RC=0` | PASS |
| dash 真启动 | `go build -o $TMP/bin/bridge ./cmd/bridge` 后：`HOME=$TMP/smoke-dash/home $TMP/bin/bridge dash -listen 127.0.0.1:$PORT -interval 1 -history 5 -procs 0 -config $TMP/smoke-dash/backends.json -provider-status-dir $TMP/smoke-dash/provider-status -colab-lease $TMP/smoke-dash/colab-lease.json -kaggle-lease '' -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -sched '' -leases '' -colab-control '' -colab-health '' -queue-state '' -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -lane-ledger-db '' -relay-control '' -relay-status '' -executors '' -executor-dead '' -proxy-status '' -placement '' -events-file '' -logs-file '' -admin-file '' -state '' -device-state '' -enroll-store '' -executor-config '' -agents=false -bridge-db-socket '' -executor-telemetry-db '' -snapshot-state-dir $TMP/smoke-dash/home/state -snapshot-inbox $TMP/smoke-dash/home/inbox -snapshot-transcripts $TMP/smoke-dash/home/transcripts`；`curl -sS -o $TMP/smoke-dash/state.json -w '%{http_code}' 'http://127.0.0.1:$PORT/api/state?full=1'` | 启动日志：`bridge dash 已启动: http://127.0.0.1:48829/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；`SMOKE_DASH port=48829 http=200`；状态 JSON `rev=1 backends=[]`；`kill` 后 `dash_wait_rc=0`，无残留 | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、关键包与真实 dash 启动/接口。

## 5. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
febb07a3468fa3a2e53acca676675f110266f853  refs/heads/beta
$ git push origin beta:beta
   febb07a..e24edb6  beta -> beta
$ git ls-remote origin refs/heads/beta   # push 后
e24edb682c6896f0c0db1298a8a8a554f0b5f108  refs/heads/beta
```

`PUSH_RC=0`；只推 `beta` 一次，未 force，未推 `main`。

## 6. 源支删除尝试

```text
$ git push origin --delete fix/merge-bridge-batch-cg-20261219
 - [deleted]         fix/merge-bridge-batch-cg-20261219
DELETE_RC=0
$ git ls-remote origin refs/heads/fix/merge-bridge-batch-cg-20261219 | wc -l
0
```

结果：删除成功（rc=0），不是 403；远端已无该支。清单：`fix/merge-bridge-batch-cg-20261219` -> deleted。

## 7. 新问题

无阻塞新问题。记录一处命名差异：任务标题为 `ch`，远端实际结算支为 `cg`；任务正文明确 merge-CG，本 lane 报告支按标题创建为 `ch`。

## 8. 结论

- 目标头：`e24edb682c6896f0c0db1298a8a8a554f0b5f108`（`beta`，已 push 并 ls-remote 自核）
- CG 结算支：`6072373` 已合入，源支已删除
- 本报告支：`fix/merge-bridge-batch-ch-20261219`

`MERGE-BRIDGE-CH-DONE`
