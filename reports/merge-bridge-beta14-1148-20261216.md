# Bridge beta 批合报告（MERGE-BRIDGE-BETA14-1148-DONE）

- lane_id: `lane-mergebridge141148`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA14-1148-DONE`
- 基线 beta: `2e4202e1fd154d302cb239b836c54aece5efdc81`（`ls-remote` 实测，批13 `lane-mergebridge131133` 尚未推送）
- 合并后（报告提交前）HEAD: `1a751f11ae2f56cfee8a51b2e7e4a06475fa5478`
- 隔离 worktree: `/work/bridge-mergebridge141148`（唯一后缀）
- 临时目录: `/tmp/lane-mergebridge141148`

## Gate0

- hostname: 12 位 hex 容器主机名（未单独作为沙箱证明）
- 正面核验: `/work` 存在；`origin` = capability broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （目标仓 `stickland1101/bridge`），`ls-remote` 可达
- 磁盘预检: `df -h /work` 可用约 108G（>=20G）
- 凭据: 走 capability broker（`cred-git-helper`），未匿名克隆私仓，未读取/打印真实密钥
- 抓取方式: 单分支显式 refspec `fetch --no-tags --filter=tree:0 origin +refs/heads/<branch>:refs/remotes/lane/<branch>`；
  未使用 `--no-filter` / `--unshallow` / `--find-object`，未做批量 blob 比对

## 分支核查与合并

逐支 `ls-remote` 核头（均与任务指定短 sha 一致），以 `git merge-base --is-ancestor` 判定是否已是 beta 祖先：

| # | 源分支 | 远端头 | beta 祖先判定 | 处置 |
|---|---|---|---|---|
| 1 | `fix/broker-investigate-ref-allow-20261216` | `de19c8f034e751af843f2fd0b0b7fbcf5ddfcd9c` | NOT_MERGED | 无冲突合入 `715806d` |
| 2 | `fix/lane-notify-migrated-lease-20261216` | `b67230846d9b253b09aa5c9cdb717b2e73bd86a6` | NOT_MERGED | 无冲突合入 `2eeea59` |
| 3 | `fix/check-user-feedback-oserror-20261216` | `70a7cc908169cc68703aac08c7d8d0dba9a25a2a` | NOT_MERGED | 无冲突合入 `1a751f1` |

- 三支均无冲突合入，无跳过支。
- 合入后 `merge-base --is-ancestor` 复核三支均 `ANCESTOR_OK`。

## 验收与回测

环境：`go version go1.27.5 linux/amd64`；工作树 `/work/bridge-mergebridge141148`。

```text
go build ./...
BUILD_EXIT=0

go test -count=1 -timeout=900s ./internal/credbroker ./cmd/acp-remote ./internal/mcpbridge
ok  github.com/stickland1101/bridge/internal/credbroker  133.034s
ok  github.com/stickland1101/bridge/cmd/acp-remote        86.658s
ok  github.com/stickland1101/bridge/internal/mcpbridge     0.583s
TEST_EXIT=0

python3 deploy/test_lane_notify_inbox.py        -> PY_LANE_EXIT=0 (Ran 14 tests OK)
python3 deploy/test_codeg_mcp_workspace_socket.py -> PY_WS_EXIT=0 (Ran 28 tests OK)
git diff --check -> 0
```

## 推送与合入后删源分支

- 只向 `refs/heads/beta` 执行一次非 force push（`HEAD:refs/heads/beta`）；未推 `main`，未部署/重启/改生产配置。
- push 前复核 `ls-remote origin refs/heads/beta` 仍为 `2e4202e`。
- push 后 `ls-remote` 核验 beta 新头，并对三支源分支执行 `bridge branch cleanup -dir <worktree> -remote origin -source <branch> -merged-into beta -json` 删除尝试。
- 常规 lane capability 无 delete 权限时工具返回 `status=pending-delete-denied`（exit 4，403/delete-denied），分支保留、不重试、不 force；逐支 `source_ref`、`denial_code`、`post_delete_tip` 与 `report_marker` 记录在结算消息「合入后删源分支」节并交控制面清理：
  - `refs/heads/fix/broker-investigate-ref-allow-20261216`
  - `refs/heads/fix/lane-notify-migrated-lease-20261216`
  - `refs/heads/fix/check-user-feedback-oserror-20261216`

## 新问题

无。
