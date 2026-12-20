# Bridge merge lane DO 结算（DJ / DN / cleanup32 -> beta）

- Lane：`fix/merge-bridge-batch-do-20261220`；Marker：`MERGE-BRIDGE-DO-DONE`
- 任务：逐支核 `fix/merge-bridge-batch-dj-20261220`（7005）、
  `fix/merge-bridge-batch-dn-20261220`（7024）、`fix/branch-cleanup32-20261220`（7029）
  的头/祖先/冒烟节，未推则跳过；干净者合入 `beta`，只 push beta 一次；
  合后 go 相关包测试 + 受影响模块真启动冒烟三态判定；源支删除结果如实记录。
- 隔离目录：`/work/bridge-merge-do-1603`（唯一后缀 `1603`，独立 broker clone）
- 会话临时目录：`/tmp/lane-merge-do-1603/`（`TMPDIR`/`HOME`/`GOCACHE` 均落此；
  模块缓存复用 `/tmp/go/pkg/mod`，未共享 checkout）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落租约宿主 | `hostname`=`f712afba7f15`（12 位 hex 仅记录，不单独证明沙箱） | PASS |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` -> `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin` 为上述 broker URL；`git config --get-regexp insteadOf` 含 github/cnb 的 https 与 ssh 四条 rewrite | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 100G（>=20G） | PASS |
| 凭据 | clone/push 全走 capability broker，未匿名直连 github.com，凭据未入日志/报告 | PASS |

Gate0 PASS；无 BLOCKED，无绕行。

会话迁移说明：本 lane 中途遇网关错误并发生会话迁移（trace `789b5aef`）。迁移快照
manifest 记录 `branch=beta`、`head=98b3368`、`dirty=false`、`diff_bytes=0`；隔离
clone 本体未被保留，已按磁盘现状在同一路径重建 clone 并重做后续步骤。preserve 目
录已移至 `/tmp/lane-merge-do-1603/preserve-789b5aef`，无内容丢失。

## 2. 合前核验（ls-remote 为准，点时快照）

分支并发变动，本 lane 多次复核后才合并：初始仅 DN 存在，随后 cleanup32、DJ 相继出现，
cleanup32 又推进一个自核提交。

```text
5f105cc4f441e1e16dc33a3e8783fd13437d3b4e  refs/heads/beta
1acca5d83c047abc1f8a0925fdbf9da2b9db989a  refs/heads/fix/merge-bridge-batch-dj-20261220
98b3368581b5a58a310268b70ad2261f2685b18e  refs/heads/fix/merge-bridge-batch-dn-20261220
ec41d071ecbf2ac9c6eb69475f1e7aa77fb47e40  refs/heads/fix/branch-cleanup32-20261220
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/main
```

| 源支 | 头 | 与 beta 关系 | 独有内容 | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-dj-20261220`（7005） | `1acca5d` | 非祖先；base `5f105cc`，领先 1 | 1 文件 +151：仅 `reports/merge-bridge-batch-dj-20261220.md` | 有：真构建 + CLI 入口/status/db migrate 真调用，综判 PASS | `merge-tree` rc=0 | **合入**（`89a3a80`） |
| `fix/merge-bridge-batch-dn-20261220`（7024） | `98b3368` | 非祖先；base 旧 beta `2d31875`，领先 1 | 1 文件 +129：仅 `reports/merge-bridge-batch-dn-20261220.md` | 有：dash 真启动 + 真采集周期 + DB 落盘，PASS | `merge-tree` rc=0 | **合入**（`a6801c3`） |
| `fix/branch-cleanup32-20261220`（7029） | `3fb3e24` -> `ec41d07` | 非祖先；base main `426434b`，领先 2 | 3 文件 +235：仅 `reports/branch-cleanup32-20261220.{md,tsv,postpush.txt}` | 有：真实 CLI `ls-remote`/`rev-parse`/119 支祖先扫描 rc=0；纯报告无功能冒烟并已注明 | `merge-tree` rc=0 | **合入**（`0aea639`，新 tip 补合 `680be1d`） |

无已祖先 no-op；无因缺冒烟跳过；无冲突、无强解。

## 3. 合并与目标头

```text
$ git checkout -B beta origin/beta          # 5f105cc
$ git merge --no-edit origin/fix/merge-bridge-batch-dn-20261220
Merge made by the 'ort' strategy.          # a6801c3
$ git merge --no-edit origin/fix/branch-cleanup32-20261220
Merge made by the 'ort' strategy.          # 0aea639
$ git merge --no-edit origin/fix/merge-bridge-batch-dj-20261220
Merge made by the 'ort' strategy.          # 89a3a80
$ git merge --no-edit origin/fix/branch-cleanup32-20261220   # 新 tip ec41d07
Merge made by the 'ort' strategy.          # 680be1d
MERGE_RC 均为 0
```

合后 beta 头：`680be1d2e56650e319c08f70ab76134fa4191468`。

## 4. 冒烟（合后树真跑）

三支合入内容全部位于 `reports/`，代码树相对已测 `0aea639` 无变化
（`git diff --name-only 0aea639..HEAD | grep -v '^reports/'` -> 空）。
因此功能启动冒烟判定为 **N/A（无受影响代码模块）**，未以 unit/build 冒充冒烟；
回归证据如下（`TMPDIR`/`HOME`/`GOCACHE` 均落会话临时目录）：

| 模块 | 确切命令 | 结果原文（含 rc） | 判定 |
|---|---|---|---|
| 全仓构建 | `go build ./...` | `BUILD_ALL_RC=0`（real 12m12s；补合后复跑 real 2m39s，`BUILD_ALL2_RC=0`） | PASS |
| `internal/branchcleanup` | `go test ./internal/branchcleanup -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/branchcleanup 6.300s` | PASS |
| `internal/dashcollect` | `go test ./internal/dashcollect -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/dashcollect 3.323s` | PASS |
| `internal/lanequeue` | `go test ./internal/lanequeue -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/lanequeue 29.276s` | PASS |
| `internal/laneinbox` | `go test ./internal/laneinbox -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/laneinbox 0.064s` | PASS |

`TEST_RC=0`。三态：回归测试 **PASS**；功能启动冒烟 **N/A**（纯报告合入）；
无 **FAIL**。一次 dash 启动尝试在链接主二进制阶段超过工具 300s 时限被中止，
未产出二进制，不计入冒烟结果。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
   5f105cc..680be1d  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote --heads origin beta
680be1d2e56650e319c08f70ab76134fa4191468  refs/heads/beta
```

源支删除（删除前逐一确认远端 tip 等于已合入 tip；各一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-dj-20261220` | `git push origin --delete ...` | 0 | `- [deleted] fix/merge-bridge-batch-dj-20261220` | 0 行 |
| `fix/merge-bridge-batch-dn-20261220` | `git push origin --delete ...` | 0 | `- [deleted] fix/merge-bridge-batch-dn-20261220` | 0 行 |
| `fix/branch-cleanup32-20261220` | `git push origin --delete ...` | 0 | `- [deleted] fix/branch-cleanup32-20261220` | 0 行 |

无 403，403 清单为空；`main`/`beta` 未删。本报告推本 lane 分支
`fix/merge-bridge-batch-do-20261220`（基于已推 beta `680be1d`）。

## 6. 新问题

无阻塞新问题。观察（非本批代码问题）：源支在核验期间并发出现/推进（DJ、cleanup32），
已通过 push 前复核并入最新 tip；会话迁移已按 manifest 恢复，无内容丢失。

`MERGE-BRIDGE-DO-DONE`
