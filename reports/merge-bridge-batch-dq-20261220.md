# Bridge merge lane DQ 结算（cleanup33 / DP 核查 -> beta）

- Lane：`fix/merge-bridge-batch-dq-20261220`；Marker：`MERGE-BRIDGE-DQ-DONE`
- 任务：合批 DQ。核 `fix/branch-cleanup33-20261220`（lane 7046）报告支到 `beta`；
  顺带核 `merge-bridge-DP`（lane 7044），已结算推支则合其报告，未结算不等待。
- 隔离目录：`/work/bridge-merge-dq-1703`（唯一后缀 `1703`）
- 会话临时目录：`/tmp/lane-dq-1703/`（`TMPDIR`/`HOME`/`GOCACHE` 落此；
  模块缓存复用 `/tmp/go/pkg/mod`，未共享 checkout）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落租约宿主 | `hostname`=`9eb9af12bf0f`（非控制面主机 `hcss-ecs-47d5`） | PASS |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` -> `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin` 为上述 broker URL；`git config --get-regexp insteadOf` 含 github/cnb 的 https 与 ssh 四条 rewrite | PASS |
| 隔离 | 独立 worktree `/work/bridge-merge-dq-1703`；未在 `/work/bridge` 上改文件 | PASS |
| 凭据 | clone/fetch/push 全走 capability broker，未匿名克隆私仓，未直连 github.com，凭据未入日志/报告 | PASS |

Gate0 PASS；无 BLOCKED，无绕行。

会话迁移说明：上一 turn 因网关错误迁移。迁移后旧 worktree 与会话临时目录不在此机，
已按同一路径重建 worktree 与 `/tmp/lane-dq-1703/`；迁移前的构建/测试结果不采用，
全部在最终目标头 `fa41069` 上重跑。`beta` 在迁移期间由 `680be1d` 前进到 `fa41069`
（并发合入 cleanup34 报告）。

## 2. 合前核验（ls-remote 为准，点时快照）

迁移前快照：

```text
680be1d2e56650e319c08f70ab76134fa4191468  refs/heads/beta
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/fix/branch-cleanup33-20261220
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/main
```

`git merge-base --is-ancestor 426434b origin/beta` -> rc=0（已祖先）。

迁移后复核：

```text
fa41069b79380cf59fc2ae9d87878e17da172d46  refs/heads/beta
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/main
# fix/branch-cleanup33-20261220: 0 行（已不存在）
# merge-bridge-DP / batch-dp: 0 行（未推支）
```

`git merge-base --is-ancestor 426434b origin/beta` -> rc=0（在新 beta 头上仍已祖先）。

| 源支 | 头 | 与 beta 关系 | 独有内容 | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/branch-cleanup33-20261220`（7046） | `426434b` | **已祖先**（`680be1d` 与 `fa41069` 两次核验 rc=0） | 无：头等于 `main` 头，无独有提交/报告文件 | 无独有报告可查（分支内容已在 main/beta） | 不适用（无合并） | **no-op 记录，不合入** |
| `merge-bridge-DP`（7044） | 不存在 | 未推支 | 无 | 无 | 不适用 | **未结算，不等待，跳过** |

无因缺冒烟而合入的分支；无冲突，无强解。`beta` 未由本 lane 改动，故无需 push beta。

## 3. 合并与目标头

无合并动作。源支 `cleanup33` 已祖先，DP 未推支；`beta` 目标头保持
`fa41069b79380cf59fc2ae9d87878e17da172d46`。未 direct push `main`。

## 4. 冒烟（目标头 `fa41069` 真跑）

`TMPDIR`/`HOME`/`GOCACHE` 均落 `/tmp/lane-dq-1703/`，`GOMODCACHE=/tmp/go/pkg/mod`。

| 模块 | 确切命令 | 结果原文（脱敏，含 rc） | 判定 |
|---|---|---|---|
| 全仓构建 | `go build ./...` | `BUILD_ALL_RC=0`（real 16m54.966s） | PASS |
| `internal/branchcleanup` | `go test ./internal/branchcleanup -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/branchcleanup 3.177s` | PASS |
| `internal/laneinbox` | `go test ./internal/laneinbox -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/laneinbox 0.109s` | PASS |
| `internal/lanequeue` | `go test ./internal/lanequeue -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/lanequeue 41.874s` | PASS |
| `internal/lanelledger` | `go test ./internal/lanelledger -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/lanelledger 2.853s` | PASS |
| 关键包合计 | 上述四条 test 命令同批 | `TEST_KEY_RC=0`（real 2m53.104s） | PASS |
| 主二进制构建 | `go build -o /tmp/lane-dq-1703/bridge ./cmd/bridge` | `BUILD_BIN_RC=0` | PASS |
| 真启动：版本 | `/tmp/lane-dq-1703/bridge --version` | `bridge dev`；`VERSION_RC=0` | PASS |
| 真启动：入口 | `/tmp/lane-dq-1703/bridge --help` | 输出用法头；`HELP_RC=0` | PASS |

三态：构建 **PASS**；关键包测试 **PASS**；真启动 **PASS**；**FAIL 无**；**UNKNOWN 无**
（最终结果）。受影响模块冒烟：本批为 no-op/纯报告，无受影响代码模块，未以 unit/build
冒充模块冒烟；上述真启动为实际二进制入口冒烟。

## 5. push 与源支删除

- 本 lane 分支：`fix/merge-bridge-batch-dq-20261220`，只推本分支；`beta` 未推（无改动）。
- 源支 `fix/branch-cleanup33-20261220`：删除尝试一次
  `git push origin --delete fix/branch-cleanup33-20261220`；命令发出后会话因网关错误中断，
  精确 stdout 丢失。事后 `git ls-remote` 为 0 行，分支已不存在；**不重试**。
  未观察到/未记录 403，403 清单为空。
- 源支 `merge-bridge-DP`：远端不存在，无可删。
- `main`/`beta` 未删除。

## 6. 新问题

无阻塞新问题。观察：会话迁移导致旧 worktree/临时目录丢失，已重建并全量重跑冒烟；
`beta` 迁移期间并发前进（cleanup34），已在新头上复核祖先关系与冒烟。

`MERGE-BRIDGE-DQ-DONE`
