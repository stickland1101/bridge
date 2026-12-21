MERGE-BRIDGE-CI-DONE

# Bridge merge lane CI（合并 CH 结算支 -> beta）

- Lane：`fix/merge-bridge-batch-ci-20261220`；Trace：`7d918c84`
- Marker：`MERGE-BRIDGE-CI-DONE`
- 目标：核对号 `6739`；核对 CH 结算分支头/冒烟节，祖先/独有核后合入 `beta`，仅 push `beta` 一次；不推 `main`
- 隔离目录：`/work/bridge-ci-20261220-7d918c84`
- 会话临时目录：`/tmp/lane-merge-bridge-batch-ci-20261220-7d918c84`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）

## 1. Gate0

- `/work/bridge` 是 git 仓；`origin` 为 broker URL；`git config --get-regexp insteadOf` 显示 `github.com` / `git@github.com:` -> broker，`cnb.cool` -> broker。
- `df -h /work`：可用约 `105G`，>= 20G。
- 主机名 `868aaa08ad02` 为 12 位 hex，未单独作为沙箱证明；以租约环境、隔离目录与 broker 远端为准。
- 隔离 clone 使用唯一后缀，未使用共享 checkout 做合并/推送。

## 2. CH 结算支核对

| 项 | 值 |
|---|---|
| CH 远端头（ls-remote） | `31d9832864630172c7e795e04c9ce0fbd17e35d2` |
| 合前 `beta` 头 | `e24edb682c6896f0c0db1298a8a8a554f0b5f108` |
| `beta` 是否为 CH 祖先 | YES（`git merge-base --is-ancestor origin/beta origin/fix/merge-bridge-batch-ch-20261219` rc=0） |
| CH 独有提交数 | 1（`31d9832 docs(report): settle MERGE-BRIDGE-CH-DONE (batch CH -> beta)`） |
| CH 独有变更 | `A reports/merge-bridge-batch-ch-20261219.md` |
| CH 冒烟节 | 报告 §4 在目标头 `e24edb6` 真构建/关键包/真实 dash 启动，原文 `冒烟综合判定：**PASS**` |

无待合冲突内容；CH 支只比 `beta` 多 1 个报告提交。

## 3. 合并

```bash
git checkout -B beta origin/beta
git merge --no-ff --no-edit \
  -m "merge(beta): batch CI 6739 fix/merge-bridge-batch-ch-20261219 (MERGE-BRIDGE-CI)" \
  origin/fix/merge-bridge-batch-ch-20261219
```

- 结果：`Merge made by the 'ort' strategy.`，无冲突，`MERGE_RC=0`。
- 目标头：`bd1c8276bd2583c4184d2a60bbe299276e305305`（父：`e24edb6`、`31d9832`）。

## 4. 合后冒烟（目标头 `bd1c827`，真构建/关键包/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试（过滤命令） | `go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./cmd/bridge -run 'Priority\|Routing\|Order\|Tier\|Settings\|Overflow' -count=1` | 五个包均为 `[no tests to run]`，`TEST_RC=0`；未真跑测试，不计为冒烟证据 | 不计 |
| 关键包测试（全包） | `go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./cmd/bridge -count=1` | `ok .../internal/sched 3.291s`；`ok .../internal/router 7.613s`；`ok .../internal/preflight 22.358s`；`ok .../internal/dash 12.343s`；`ok .../cmd/bridge 45.682s`；`TEST_FULL_RC=0` | PASS |
| dash 真启动 | `go build -o $TMP/bin/bridge ./cmd/bridge` 后：`HOME=$TMP/smoke-dash/home $TMP/bin/bridge dash -listen 127.0.0.1:$PORT -interval 1 -history 5 -procs 0 -config $TMP/smoke-dash/backends.json -provider-status-dir $TMP/smoke-dash/provider-status -colab-lease $TMP/smoke-dash/colab-lease.json -kaggle-lease '' -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -sched '' -leases '' -colab-control '' -colab-health '' -queue-state '' -tasks '' -exec-queue '' -lane-queue '' -bridge-db '' -lane-ledger-db '' -relay-control '' -relay-status '' -executors '' -executor-dead '' -proxy-status '' -placement '' -events-file '' -logs-file '' -admin-file '' -state '' -device-state '' -enroll-store '' -executor-config '' -agents=false -bridge-db-socket '' -executor-telemetry-db '' -snapshot-state-dir $TMP/smoke-dash/home/state -snapshot-inbox $TMP/smoke-dash/home/inbox -snapshot-transcripts $TMP/smoke-dash/home/transcripts`；`curl -sS -o $TMP/smoke-dash/state.json -w '%{http_code}' 'http://127.0.0.1:$PORT/api/state?full=1'` | 启动日志：`bridge dash 已启动: http://127.0.0.1:48451/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；`SMOKE_DASH port=48451 http=200`；状态 JSON `rev=1 backends=[]`；`kill` 后 `dash_wait_rc=0`，`RESIDUAL=no` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、全包关键测试与真实 dash 启动/接口。

## 5. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
e24edb682c6896f0c0db1298a8a8a554f0b5f108  refs/heads/beta
$ git push origin beta:beta
   e24edb6..bd1c827  beta -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
bd1c8276bd2583c4184d2a60bbe299276e305305  refs/heads/beta
```

只推 `beta` 一次，未 force，未推 `main`。

## 6. 源支删除尝试

```text
$ git push origin --delete fix/merge-bridge-batch-ch-20261219
 - [deleted]         fix/merge-bridge-batch-ch-20261219
DELETE_RC=0
$ git ls-remote origin refs/heads/fix/merge-bridge-batch-ch-20261219 | wc -l
0
```

结果：删除成功（rc=0），不是 403；远端已无该支。清单：`fix/merge-bridge-batch-ch-20261219` -> deleted。

## 7. 新问题

无阻塞新问题。记录一处冒烟命令选择问题：沿用的 `-run` 过滤在该头五个包全部 `[no tests to run]`（rc=0 但未真跑测试），已改用全包测试并 PASS；建议后续不要用该过滤作为关键包冒烟证据。

## 8. 结论

- 目标头：`bd1c8276bd2583c4184d2a60bbe299276e305305`（`beta`，已 push 并 ls-remote 自核）
- CH 结算支：`31d9832` 已合入，源支已删除
- 本报告支：`fix/merge-bridge-batch-ci-20261220`

`MERGE-BRIDGE-CI-DONE`
