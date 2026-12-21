# Bridge beta 批合结算报告（MERGE-BRIDGE-BETA13-1133-DONE）

- lane_id: `lane-mergebridge131133`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA13-1133-DONE`
- 合并前基线 beta: `faf48f5eab15dfba517d26efcf10fd9574d11d06`（`ls-remote` 实测；批14/15/16/17 已先行推进）
- 合入本批后 HEAD（报告提交前）: `ab3aba6e1b442276154ed455c8a97448fa7e1924`
- 隔离 worktree: `/work/bridge-mergebridge131133`（唯一后缀）
- 会话临时目录: `/tmp/lane-mergebridge131133/`
- 约束: 只合入/推送 `beta`，不直推 `main`，不 force，不部署/重启/改生产配置

## Gate0

- hostname: `21b54c0cb586`（12 位 hex；未单独作为沙箱证明）
- 正面核验: `/work` 存在且可写；`/work/bridge` 存在，`origin` 为 capability
  broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （目标仓 `stickland1101/bridge`），`ls-remote` 可达
- 主机正面条件: hostname 非控制面 `hcss-ecs-47d5`
- 磁盘预检: `df -BG /work` 可用约 107G（>=20G）
- 凭据: 走 capability broker（`cred-git-helper`），未匿名 clone 私仓，未读取/打印真实密钥值
- 抓取方式: 单分支显式 refspec + `--filter=tree:0`（beta 与两支分别 fetch）；
  未使用 `--no-filter` / `--unshallow` / `--find-object`，未做批量 blob 比对

## 分支核查与合并

逐支 `ls-remote origin refs/heads/<branch>` 核头，均与任务指定短 sha 一致：

| # | 源分支 | 远端头 | beta 祖先判定 | 处置 |
|---|---|---|---|---|
| 1 | `fix/cross-executor-interaction-20261216` | `a34bb763b04a15621289f710fbf285b3da21e262` | NOT_ANCESTOR | 无冲突合入，merge commit `ab3aba6` |
| 2 | `fix/cred-lease-renew-too-soon-20261215` | `5293b68622136219b7bcf7eea564d4a31507b7cc` | ALREADY_ANCESTOR | 已是 beta 祖先，跳过不重复 merge |

- 第 1 支仅新增 `docs/cross-executor-interaction.md` 与
  `reports/cross-executor-interaction-20261216.md`，无冲突、无强解。
- 第 2 支 `merge-base --is-ancestor` 判定为 beta 祖先，按规则跳过；其 tip 提交
  `5293b68` 为 docs 结算报告，相关修复已包含在 beta 历史中。
- 合并后复核：两支均 `merge-base --is-ancestor <branch> HEAD` 通过。
- 冲突支: 无。

## 验收与回测

环境：`go version go1.27.5 linux/amd64`（租约 2 CPU），工作树
`/work/bridge-mergebridge131133`，`GOMAXPROCS=2`，会话专属 `GOCACHE`。

```text
go build ./...
BUILD_RC=0

go test ./internal/credtools ./cmd/cred-lease ./internal/branchcleanup ./cmd/acp-remote ./internal/credbroker
ok  github.com/stickland1101/bridge/internal/credtools   0.282s
ok  github.com/stickland1101/bridge/cmd/cred-lease        0.124s
ok  github.com/stickland1101/bridge/internal/branchcleanup 0.690s
ok  github.com/stickland1101/bridge/cmd/acp-remote        89.165s
ok  github.com/stickland1101/bridge/internal/credbroker   107.866s
TEST_RELEVANT_RC=0

git diff --check
DIFF_CHECK_RC=0
```

- `go test ./...` 全仓回测在本 2 CPU 并发租约上超时未完整跑完，按任务
  “`go build ./...` 与相关包 `go test`，条件允许跑 `go test ./...`” 采用相关包回测；
  本批实际代码变更为零（仅 docs/合并提交），相关凭据与协议包均 PASS。
- 本批无源码修改（仅合入文档分支 + 合并提交 + 本报告）。

## 推送与合入后删源分支

- 只向 `refs/heads/beta` 执行一次非 force push（`HEAD:refs/heads/beta`）；不推
  `main`，不部署/重启/改生产配置。
- push 前复核远端 beta 仍为 `faf48f5`；push 后 `ls-remote` 核验 beta 新头，
  并复核两支源分支均为新 beta 祖先（结果见 lane 结算消息）。
- push 后对两支源分支各尝试一次
  `bridge branch cleanup -dir /work/bridge-mergebridge131133 -remote origin -source <branch> -merged-into beta -json`；
  若为已知 `pending-delete-denied`（403/delete-denied）则保留分支、不重试、不强删，
  逐支结果记录在结算消息「合入后删源分支」节。

## 新问题

无。未发现本批合入引入的新代码问题或冲突；仅存在已在既有报告中记录的迁移环境
限制（本会话 MCP `lane_notify` 不可用，本次通过 `deploy/codeg-mcp-workspace.py`
同构实现写隔离 HOME 本地收件箱留痕，不冒充控制面投递）。
