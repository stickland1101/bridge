# Bridge merge lane DN 结算（DM 报告 / telemetry rotation / collect-cron / cleanup31 -> beta）

- 任务：逐支核祖先/冒烟/冲突，干净者合入 `beta`；只 push beta 一次；合后测试 + 受影响模块真启动冒烟；源支删除尝试如实记录。
- 仓库：`bridge`；隔离目录 `/work/bridge-merge-dn-1548`（唯一后缀 `1548`）；会话临时目录 `/tmp/bridge-merge-dn-1548.xOdTXl`。
- 时间：2026-12-20T08:16:55Z（UTC）。

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`f712afba7f15`（12 位 hex 仅记录，不单独作沙箱判据） | PASS |
| 工作区映射 | `workspace_info`：control_host=`hcss-ecs-47d5`，local_root=`/home/collin/bridge`，remote_root=`/work/bridge`，path_map `/home/collin -> /work` | PASS |
| git 仓 | `/work/bridge` 为 git 仓；`origin`=`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 104G（>=20G） | PASS |
| insteadOf | `git config --get-regexp insteadOf`：github 的 https/ssh 与 cnb 的 https/ssh 均重写到 `code.stickland.top` broker | PASS |
| 凭据 | 克隆/推送全走 capability broker；未匿名直连 github.com 私仓，凭据未入日志/报告 | PASS |

Gate0 PASS，无 BLOCKED，无绕行；隔离目录为本次新建，未复用共享 checkout。

## 2. 合前核验（ls-remote 快照）

```text
b32dffb8667f4c91ca57694be95cccff93b26204  refs/heads/beta
2d0a935b8229170b29aac8b80c19cd8c6013ba12  refs/heads/fix/merge-bridge-batch-dm-20261220
7c129c26f7de9142d06bb1c18259f187e0fcc9fb  refs/heads/fix/executor-telemetry-rotation-20261220
5b087b4641298ef02c235a69cdcafb6a4a4c3804  refs/heads/fix/collect-cron-solidify-20261220
（refs/heads/fix/branch-cleanup31-20261220 无输出：远程已不存在）
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/main
```

| 源支 | 头 | 与 beta 关系 | 独有内容 | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-dm-20261220`（7019 报告） | `2d0a935` | beta 为祖先，领先 1 提交 | 1 文件 +79：仅 `reports/merge-bridge-batch-dm-20261220.md` | 纯报告，冒烟 N/A | 可快进 | **合入（ff）** |
| `fix/executor-telemetry-rotation-20261220`（6985） | `7c129c2` | **tip 已是 beta 祖先** | 无 | 既有已合入内容 | 无需合并 | **no-op** |
| `fix/collect-cron-solidify-20261220`（6994） | `5b087b4` | 分叉：beta 独有 64 / 源支独有 1 | 8 文件 +106/-1（dash 进程内采集 ticker、部署入口、测试） | 见第 4 节：PASS | `git merge-tree --write-tree` rc=0，结果树 `3581064` | **合入（merge commit）** |
| `fix/branch-cleanup31-20261220`（6979 报告） | 远程不存在 | beta 历史已含 `04eca8e merge: fix/branch-cleanup31-20261220 ...` 及 `a135b83` 结算 | 无 | 纯报告，冒烟 N/A | 无分支可合 | **no-op（已合入并删除）** |

无冲突、无因缺冒烟跳过、无强解。

## 3. 合并与目标头

```text
$ git checkout -B beta origin/beta                    # b32dffb
$ git merge --ff-only origin/fix/merge-bridge-batch-dm-20261220
Updating b32dffb..2d0a935
Fast-forward
$ git merge --no-edit origin/fix/executor-telemetry-rotation-20261220
Already up to date.
$ git merge --no-edit origin/fix/collect-cron-solidify-20261220
Merge made by the 'ort' strategy.
```

合前三源支 tip 均已验证为合后 beta 祖先（`merge-base --is-ancestor` = yes）：
`2d0a935`、`7c129c2`、`5b087b4`；`04eca8e`（cleanup31 历史 merge）亦为祖先。

合后 beta 头：`2d318752546ec63eb2d3b628e3cf2aba18bd3168`（merge commit）。

## 4. 冒烟

涉及模块：`internal/dashcollect`（采集循环/单轮超时）与 `cmd/bridge`（dash 启动接线、部署入口测试）。

```text
# 源支 tip 5b087b4
$ go test -count=1 -timeout 150s ./internal/dashcollect
ok  github.com/stickland1101/bridge/internal/dashcollect  2.966s
$ go test -count=1 -timeout 150s ./cmd/bridge -run 'Dash|Collect'
ok  github.com/stickland1101/bridge/cmd/bridge  0.406s

# 合后 beta 2d31875
$ go test -count=1 -timeout 200s ./internal/dashcollect ./cmd/bridge -run 'Dash|Collect'
ok  github.com/stickland1101/bridge/internal/dashcollect  4.001s
ok  github.com/stickland1101/bridge/cmd/bridge  0.863s
```

真启动冒烟（合后，真跑 dash 二进制并让进程内 collector 跑 1s 周期；临时 HOME/DB，不触真实状态）：

```text
$ go build -o /tmp/bridge-merge-dn-1548.post.bridge ./cmd/bridge
$ HOME=$S/home TMPDIR=$S timeout --preserve-status -s TERM 4 \
    /tmp/bridge-merge-dn-1548.post.bridge dash -listen 127.0.0.1:0 -interval 10 \
    -history 5 -procs 0 -state "" -queue-state= -config $S/backends.json \
    -events-file $S/sessions.jsonl -leases $S/leases.json -colab-lease $S/colab.json \
    -kaggle-lease $S/kaggle.json -modelscope-lease $S/ms.json -bridge-db $S/bridge.db \
    -executor-telemetry-db= -lane-ledger-db= -collect-interval 1s -collect-timeout 1s
```

结果原文（节选，rc=0）：

```text
bridge dash 已启动: http://127.0.0.1:34313/  采集 10s · 历史 5 点 · 认证 关闭（仅回环）
  内置采集: 每 1s · 单轮超时 1s
dash-collect ... collect-dash: target=.../bridge.db components=0 leases=0 sessions=0 events=0 ...
（4 轮，1s 间隔；SIGTERM 后退出 rc=0；bridge.db 724992 bytes）
```

判定：**PASS**（真实启动 + 真实周期调用 + DB 落盘；未以 unit/build 冒充）。合前同配方亦 PASS（6 轮）。

## 5. push 与源支删除

```text
$ git push origin beta
   b32dffb..2d31875  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
2d318752546ec63eb2d3b628e3cf2aba18bd3168  refs/heads/beta
```

beta 仅 push 一次；未推 main。

源支删除尝试（各一次，不重试）：

| 源支 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|
| `fix/merge-bridge-batch-dm-20261220` | 0 | `- [deleted]  fix/merge-bridge-batch-dm-20261220` | 无 |
| `fix/executor-telemetry-rotation-20261220` | 0 | `- [deleted]  fix/executor-telemetry-rotation-20261220` | 无 |
| `fix/collect-cron-solidify-20261220` | 0 | `- [deleted]  fix/collect-cron-solidify-20261220` | 无 |
| `fix/branch-cleanup31-20261220` | 1 | `error: unable to delete '...': remote ref does not exist` | 无（合前已不存在） |

无 403。保护支 main/beta 未删。

## 6. 新问题

无。

附观察（非本批引入，未定级、不阻塞）：`go test ./cmd/bridge` 全包在本环境运行到
`TestLaneqStatusHelpAndMissingData` 时挂起（45s 超时 panic）；本批相关用例
`-run 'Dash|Collect'` 全 PASS，dash 真启动冒烟 PASS。

`MERGE-BRIDGE-DN-DONE`
