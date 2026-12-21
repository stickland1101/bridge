# merge 合入后删源分支根治（MERGE-DELETE-BRANCH-0548）

- lane: `lane-mergedel0548` / task `a37e637f`
- branch: `fix/merge-delete-branch-20261216`
- base: `beta` @ `8963576f9ca564e3ebb82fdd18b0cc0f58ec64c0`（`git ls-remote` 实测）
- marker: `MERGE-DELETE-BRANCH-0548-DONE`

## 落点

新增独立协议包 `internal/branchcleanup` 与 CLI `bridge branch cleanup`
（`cmd/bridge/branch.go`）。lanequeue、dispatch、credbroker 的删除策略均未修改：
队列/收据层不持有 git 工作区，不应自动删远端 ref；broker 仍保持
fail-closed，普通 lane capability 无 delete 权限时返回 `delete-denied` /
`protected-ref` / HTTP 403。

## 改动

- `internal/branchcleanup/branchcleanup.go`
  - 合入后删源分支流程：保护名单 → `ls-remote --heads` 预检 → 以远端 tip
    做 `merge-base --is-ancestor` 合入证明 → `git push <remote> --delete`
    → 删除后再次 `ls-remote` 复核为空。
  - 保护名单：`main`、`master`、`beta`、`backup`/`backup/*`/`backup-*`、
    `live`/`live/*`/`live-*`，以及 `-keep` 追加项和 `-merged-into` 目标本身。
  - 绝不 force、绝不 `:refspec` 删除、不收窄 broker 策略。
  - 状态与退出码：`deleted`/`already-absent`=0；`skipped-protected`/
    `skipped-not-merged`=2；`pending-delete-denied`=4；其余失败=1。
  - `report_marker` / `report_action` 供结算报告和 `lane_notify` 直接引用；
    删除输出对 URL userinfo 与 token 形状脱敏。
- `cmd/bridge/branch.go` + `cmd/bridge/main.go`
  - 新增 `bridge branch cleanup -source BRANCH [-merged-into beta]
    [-remote origin] [-keep ...] [-json]`，主 usage 增加入口。
- `internal/branchcleanup/branchcleanup_test.go`、`cmd/bridge/branch_test.go`
  - 单测覆盖成功删除、已不存在、全部保护分支、源=目标、未合入、四类拒绝码
    （delete-denied/protected-ref/403/denyDeletes）、其他删除失败、删除后仍
    存在、复核命令失败、预检/祖先检查失败、非法分支名、输出脱敏、退出码；
    另含真实 git 裸仓端到端删除与保护分支不触碰远端。
- `docs/merge-branch-cleanup-20261216.md`（新协议/报告模板/上报路径）；
  `docs/cred-broker-merge-capability-20261215.md`、
  `docs/cred-broker-capability-update-20261215.md`、
  `docs/lane-queue-mvp-20261216.md` 增加操作侧引用与边界说明。

## 删除失败时的上报路径

1. `pending-delete-denied`（exit 4，capability 无 delete 权限）：
   保留分支；在结算报告「合入后删源分支」节写 `cleanup_status`、
   `denial_code`、删除输出与 `post_delete_tip`；发 `lane_notify`：
   `kind=milestone` + `BRANCH-DELETE-PENDING <ref> code=<denial>`；若删除是
   done 硬门禁则改 `kind=blocked`，收到控制面清理确认前不写 done；控制面用
   有删除权限的凭据先验证祖先关系再删除并 `ls-remote` 复核。绝不 force，
   绝不要求放宽 capability。
2. `delete-failed` / `verify-failed`（exit 1）：立即
   `lane_notify blocked`，marker 为工具返回的
   `BRANCH-DELETE-FAILED <ref> code=...`，报告附删除输出与 `ls-remote`
   证据；不得标记 done。
3. 预检/祖先检查基础设施失败：修复 git/credential/本地对象后重跑；持续失败
   按 blocked 上报。

## 验证

工作目录 `/work/mergedel0548-c6dd22`（broker git relay 浅克隆，beta 基线）：

```text
go test ./internal/branchcleanup ./internal/lanequeue ./internal/dispatch ./cmd/bridge -count=1
ok internal/branchcleanup
ok internal/lanequeue
ok internal/dispatch
ok cmd/bridge

go vet ./internal/branchcleanup ./cmd/bridge
CGO_ENABLED=0 go build ./cmd/bridge
桥接验证：bridge branch cleanup -source beta -json -> skipped-protected, exit 2
```

`git diff --check` 通过；新增 Go 源文件无非 ASCII 乱码。

## 控制面本地旧分支清理建议（本 lane 不执行）

`/home/collin/bridge/.git/worktrees/` 中以下 worktree 的 gitdir 指向已不存在的
`/tmp` 目录，属 stale metadata，建议控制面核验后 `git worktree prune`：
`bridge-cnb-20261209`（HEAD→`refs/heads/feat/cnb-bridge-20261209`，gitdir
`/tmp/bridge-cnb-20261209/.git`）、`bridge-main-0b7503c`（gitdir
`/tmp/bridge-main-0b7503c/.git`）。其余 worktree（bridge-agy、bridge-codex、
bridge-p0、ops-verify 等）本 lane 未取得目录失效证据，不列入删除建议。
远端源分支清理仍按本文协议逐条执行；`main`/`beta`/`backup*`/`live*` 不在此列。

## 新问题

- **write 工具曾产出损坏 UTF-8/乱码**：初版 `branchcleanup.go` 的
  `joinOutput()` 被写成 `make([]string, 很快就会0, 3)`、`strings.ain`、
  `RubberBand(单品)` 等；`edit` 精确匹配失败，改为整文件重写 + `gofmt` +
  `cat -v`/非 ASCII 扫描修复。建议后续写 Go 文件后强制 `gofmt -l` 与乱码检查。
- **partial clone 经 broker relay 的 promisor 按需 fetch 报 HTTP 400**：
  `--filter=tree:0 --no-checkout` + sparse-checkout 失败（`RPC failed; HTTP
  400` / `could not fetch ... from promisor remote`）；改用
  `git clone --depth=1 --branch beta --single-branch` 完成隔离克隆。
- **GitHub 直连不可用**：`cbt_` capability token 不是 GitHub PAT，直连
  `github.com` 报 `Invalid username or token.`；必须使用 broker git relay
  URL（`/v1/cred/v1/git/git%2Fgithub/<owner>/<repo>.git`）。
- **capability 删除拒绝是预期而非新故障**：broker 全平面仍
  `delete-denied`/`protected-ref`；本协议已把它归一为可上报 pending，未尝试
  绕过。
- 控制面与 bash 运行面视图分裂：bash 为 Colab 容器 `/work`，控制面
  `/home/collin/bridge` 为完整仓库；本 lane 写操作均落在隔离克隆，未改控制面。
