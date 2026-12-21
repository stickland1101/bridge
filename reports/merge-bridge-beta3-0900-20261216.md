# Bridge beta 批合报告（MERGE-BRIDGE-BETA3-0900-DONE）

- lane_id: `lane-mergebridge30900`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA3-0900-DONE`
- 基线 beta: `f8607c239a766ecbda765b0547366aa4c2efb828`（push 前 `ls-remote` 实测）
- 隔离目录: `/work/lane-mergebridge30900/repo`
- 临时目录: `/tmp/lane-mergebridge30900`

## Gate0

- hostname: `c7f73a69c8ba`（12 位 hex，未单独作为沙箱证明）
- 正面核验: `/work` 存在且可写；目标仓 `stickland1101/bridge` 经 capability 凭据 URL `ls-remote` 可达
- 凭据: 走 capability broker（`cred-git-helper`），未匿名克隆私仓，未打印密钥
- 磁盘预检: `df -h /work` 可用约 107G（>=20G）
- 克隆: `git clone --filter=tree:0 --no-checkout --single-branch --branch beta <capability-url> repo`
- 说明: 会话迁移后 `/tmp` 重建，已在隔离目录按最新 beta 头 `f8607c2` 重新合并并完成全量构建/测试；期间并发批将 beta 由 `86a7669` 推进到 `f8607c2`（仅新增 beta4 报告文档）。

## 分支核查与合并

| # | 源分支 | 远端头 | beta 祖先判定 | 处置 |
|---|---|---|---|---|
| 1 | `fix/share-bundle-backend-20261216` | `f3afadd0ab0355726d3f79f26aedcaae03e49400` | NOT_MERGED | 合并 `9d8c7388c9774b5e1707e1e28ef394585bd06d2a`（无冲突） |
| 2 | `fix/dash-windows-command-20261216` | `4ef05e4fe9a2dd79b046af6db8b31c5e0b9989e7` | ALREADY_MERGED | 已在 beta 祖先中，跳过并注明 |
| 3 | `fix/bridge-keeper-integration-internal-20261216` | `73c8e5242204cc35964dc24a637db6727d0a0021` | NOT_MERGED | 合并 `55315abac6a3a205f3ea823f33f5e6fabaee69ec`（无冲突，3 提交） |
| 4 | `fix/keeper-integration-mapping-20261216` | `6f294f811d5bc4093183c9df6659a35ab9d72e5b` | NOT_MERGED | 合并 `55c040509192e3a03fda7360d9045bbcd24c7646`（无冲突，2 提交） |
| 5 | `fix/laneq-batch-tick-20261216` | `ced2d68fa53491a9a37a887c9f7103f45c7182ed` | ALREADY_MERGED | 已在 beta 祖先中，跳过并注明 |

- 冲突支: 无（未执行任何强解）。
- 合入内容: `internal/dash/share_bundle.go`、`internal/dash/share_bundle_test.go`、
  `docs/keeper-integration-internal-20261216.md`、`docs/keeper-integration-mapping-20261216.md`。
- 合并后复核 5 支均为最终本地 HEAD 的祖先（`merge-base --is-ancestor = YES`）。

## 验收与回测

环境：go1.27.5 linux/amd64；工作树 `/work/lane-mergebridge30900/repo`。

```bash
go build ./...
go vet ./...
go test -count=1 ./...
git diff --check origin/beta..HEAD
```

结果：

```text
BUILD_RC=0          (real 5m15s)
VET_RC=0            (real 2m15s)
TEST_ALL_RC=0       (全部 79 包 PASS；internal/dash ok 11.238s)
DIFF_CHECK_RC=0     （无空白错误）
```

## 推送与源分支清理

- push 前复核 `ls-remote origin refs/heads/beta`（见结算消息）；若已移动则重新 fetch/merge/重测后再推
- 只向 `beta` 执行一次 push；未推 `main`，未部署、未重启、未改生产配置
- push 后 `ls-remote` 核验 beta 新头（见结算消息；报告文件无法内嵌自身提交的 sha）
- 已合源分支删除尝试在 push 后执行；`403`/`delete-denied` 记录不阻塞，
  `main`/`beta` 不删除。逐支结果见结算消息「合入后删源分支」节。

## 新问题

- 无新的阻塞问题；并发批导致的 beta 头漂移（`86a7669` → `f8607c2`）已按流程 fetch 新头重新合并并重测。
- 非阻塞环境事件：会话迁移导致 `/tmp` 重建，已在新隔离目录重做验证并保留本报告。
