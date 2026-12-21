# Bridge beta 批23合入结算报告（MERGE-BRIDGE-BETA-231448-DONE）

- lane_id: `lane-mergebridge231448`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA-231448-DONE`
- 合并前基线 beta: `f90ea98ed15c70d6e429592dd79eea6bd8b04186`（任务基线 + 本 lane `ls-remote`/`fetch` 实测一致）
- main 基线（仅核实，未触碰）: `ad49480697706b20f1150f2c763bb04e6232259e`
- 合并后 HEAD（本报告提交前）: `4300f1d924f97181cb8f0e12bef30832aacaf78a`
- 隔离 worktree: `/work/bridge-lane-mergebridge231448`（本地分支 `merge-lane-mergebridge231448`，附唯一后缀 `lane-mergebridge231448`，基于 `origin/beta`）
- 会话临时目录: `/tmp/lane-lane-mergebridge231448/`
- 约束: 只合入/推送 `beta` 一次，非 force，不直推 `main`，不部署/重启/改配置；禁匿名 clone 私仓、凭据走 capability broker、未读真实密钥

## Gate0

- hostname: `880c0035d70a`（12 位 hex，未单独作为沙箱证明；非控制面 `hcss-ecs-47d5`）
- 正面核验: `/work` 与 `/work/bridge` 存在且可写（touch 测试通过）；落在租约工作区内才继续
- 磁盘预检: `df` 可用约 107G（>= 20G），未拒绝
- 凭据: `origin` 为 capability broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，`ls-remote` 可达；未匿名 clone，未读取/打印密钥值

## 分支核查与合并

`fetch origin` 后以显式 refspec 更新 `origin/beta`、`origin/main` 及 5 支源分支的 remote-tracking refs；以 `ls-remote` 核实远端头均与任务指定短 sha 一致，并以 `git merge-base --is-ancestor <src> origin/beta` 逐支判定：5 支均为 `NOT_ANCESTOR`（无一已是 beta 祖先，无跳过项）。按任务顺序逐支 `git merge --no-edit --no-ff` 到 beta 基线：

| # | 源分支 | 远端头（ls-remote 实测） | 合并前 beta 祖先判定 | 处置 | merge commit |
|---|---|---|---|---|---|
| 1 | `fix/bridge-unified-db-impl2-20261216` | `4c500b2bfdedeab10da20fbe2764d3baa227e4c2` | NOT_ANCESTOR | **IN** 无冲突合入 | `101b43440eb2ba8b8bec6ed3ff79e7784e29818a` |
| 2 | `fix/windows-release-command-20261216` | `5a6ffdf095d4fbe66e3627780e81dee2bd02ff37` | NOT_ANCESTOR | **IN** 无冲突合入 | `b085365c6bd3504f1a319df1f3f062f328ed1ba1` |
| 3 | `fix/dash-session-count-reconcile-20261216` | `a0e88e84207da834e4f9445fe7bc2fb834aa41aa` | NOT_ANCESTOR | **IN** 无冲突合入 | `b180e315acacbaabd8cb4ac214ec94e09f1269a9` |
| 4 | `fix/windows-exe-self-uninstall-v3-20261216` | `08b24d091eec33ad816d78b76bcc67c3e9af16e6` | NOT_ANCESTOR | **IN** 无冲突合入 | `f2eae2bd1aae0096cae666853f88c00ea9dae7f1` |
| 5 | `fix/lease-warm-pool-20261216` | `ab04546a05c2ac5695ff47e4cc744956617e907b` | NOT_ANCESTOR | **IN** 无冲突合入 | `4300f1d924f97181cb8f0e12bef30832aacaf78a` |

- 冲突处置：本批 5 支均干净合入，无冲突文件，未执行 `merge --abort` 强解（首次尝试因本沙箱缺 git committer 身份假性失败、未起合并，改用环境变量 `GIT_AUTHOR_*/GIT_COMMITTER_*=bridge-lane <lane-mergebridge231448@local>` 后正式合并，见「新问题」第 2 条）。
- 合并规模（相对 `f90ea98`）: 40 files changed, 6055 insertions(+), 131 deletions(-)，主要新增 `internal/providerstatus/`、`internal/dash/session_reconcile.go`、`internal/selfuninstall/`、`internal/sched/warm_pool.go` 等。

## 验收与回测

环境：`go version go1.27.5 linux/amd64`；工作树为上述隔离 worktree，基线 HEAD `4300f1d`（含 5 支合入，未含本报告 docs 提交）。

```text
go build ./...                                        -> exit 0
go test ./cmd/bridge/ ./internal/bridgedb/ ./internal/dash/ ./internal/executor/ \
        ./internal/providerstatus/ ./internal/relay/ ./internal/sched/ ./internal/selfuninstall/
  ok  github.com/stickland1101/bridge/cmd/bridge            31.755s
  ok  github.com/stickland1101/bridge/internal/bridgedb      0.875s
  ok  github.com/stickland1101/bridge/internal/dash          9.117s
  ok  github.com/stickland1101/bridge/internal/executor      0.026s
  ok  github.com/stickland1101/bridge/internal/providerstatus 0.208s
  ok  github.com/stickland1101/bridge/internal/relay         1.468s
  ok  github.com/stickland1101/bridge/internal/sched         2.811s
  ok  github.com/stickland1101/bridge/internal/selfuninstall 0.004s
TEST_EXIT=0
bash scripts/test-sync-bridge-release.sh -> SUMMARY pass=28 fail=0 (exit 0)
```

受影响包按 `f90ea98..4300f1d` diff 文件归属选取：`cmd/bridge`、`internal/bridgedb`、`internal/dash`、`internal/executor`、`internal/providerstatus`、`internal/relay`、`internal/sched`、`internal/selfuninstall`，另附带跑 windows-release 支的脚本测试。

## 推送与合入后核验

- push 前再次 `ls-remote` + `fetch origin beta` 复核远端 beta；若前进则 rebase/重 merge 后重试一次，本批执行时以实际记录为准（见结算消息）。
- 随后只 push `beta` 一次（非 force，`HEAD:refs/heads/beta`，本报告 docs-only commit 随同一次 push，未推 `main`）；thin-pack 403 时以 `git -c pack.window=0` 重试一次的规则仅在出现该错误时触发。
- push 后以 `ls-remote` 核验 beta 新头与本地 HEAD 一致，并复核祖先关系：5 支源头均为 beta 祖先（IN），无 OUT。逐项结果见结算消息 / `lane_notify done`。
- 已合入源支：push 后逐支尝试删除一次；403/无删除权限记 `PENDING` 不重试，移交控制面清理（结果见结算消息）。

## 新问题

1. **无合并冲突、无测试失败（本批净合入）**：5 支均无冲突干净合入，`go build ./...` 与受影响 8 包 `go test` 全绿，`scripts/test-sync-bridge-release.sh` 28/28 通过。除下条沙箱环境问题外，无其他新问题。
2. **沙箱缺 git 身份导致首次 merge 假性失败（已绕过，非冲突）**：隔离 worktree（及主仓本沙箱）未配置 `user.name/user.email`，首次 5 支 merge 均报 `Committer identity unknown / unable to auto-detect email` 后即退出，并非内容冲突；已以环境变量身份 `bridge-lane <lane-mergebridge231448@local>` 重做合并（未写全局配置），5 支随后均干净合入。建议后续沙箱镜像预置中性 git 身份（或 lane 模板明示 env 身份），避免误判为冲突而 abort。
3. **源分支删除权限（预期内）**：capability 可能无删 ref 权限（往批均为 HTTP 403）。已合入支 push 后只试删一次，403 记 `BRANCH-DELETE-PENDING` 移交控制面清理，不阻塞本 lane、不强删、不重试。
