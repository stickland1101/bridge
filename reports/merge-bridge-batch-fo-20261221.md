# MERGE-BRIDGE-FO-20261221

MERGE-BRIDGE-FO-DONE

- **本班冻结 SHA（置顶）：`402346e627d1f36a06bb71e3b1a52b61c66a3d58`（合并后 `refs/heads/beta` 终头，推送后 ls-remote 实核）**
- Marker: `MERGE-BRIDGE-FO-DONE`
- repo: `bridge`
- 任务分支：`fix/merge-bridge-batch-fo-20261221`（本报告分支，随附推送）
- 隔离 clone：`/work/bridge-merge-fo-1518`；会话临时目录：`/tmp/lane-merge-fo-1518/`
- 本班只完成唯一前置 7482 schema-v12；未合其他非前置支、未合 `main`、未部署、未重启、未改生产配置。

## Gate0（正面核落点）

- `hostname` = `a3f1fe7753d7`，**不是**控制面 `hcss-ecs-47d5`；12 位 hex 主机名未单独当作沙箱证明。
- `/work` 存在；`/work/bridge` 是 git 仓（`git rev-parse --is-inside-work-tree` = `true`）；隔离目录 `/work/bridge-merge-fo-1518` 由 broker clone 新建（rc=0，`true`）。
- 全局 `insteadOf` 已存在：`https://github.com/`、`git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（`/tmp/.gitconfig`）；`origin` 即 broker URL。未匿名直连 github.com。
- `df -h /work`：`overlay 108G 3.3G 105G 3% /`，可用 105G，充足。
- 凭据走 capability broker（`cred-git-helper`），未入日志/报告/提交，未抄录凭据值。

## 目标与 7482 源支核对（合前 ls-remote，只查两行）

```
git ls-remote origin refs/heads/beta refs/heads/fix/schema-v12-rollback-verify-20261221
41eeeb45213b19c1fe6204d8df122ee553d55fd9	refs/heads/beta
658c45059fdf670faf9a23b58e534837208dc063	refs/heads/fix/schema-v12-rollback-verify-20261221
```

- beta 合前头 = `41eeeb45`，与任务前置一致；7482 源支 `@658c450` 存在。
- 合前只合本前置，未碰 `main` 与其他支。

## rebase 与冲突语义解（7482 → beta@41eeeb45）

- 在隔离 clone 本地将 7482 源支 3 个提交 rebase 到 `origin/beta@41eeeb45`：
  - `1c2c8f93` → `ab31a50d`（红夹具脚本）
  - `bfc5d99b` → `f56a824c`（schema fail-closed 修复）
  - `658c4505` → `0426152b`（验证报告）
- 冲突仅 `internal/bridgedb/store.go`（`openReadOnly`）；`init` 已按 beta 新迁移执行器自动融合。
- 语义解（未用 `-X ours/theirs`）：
  - `openReadOnly` 接收 beta `readOnlyLedgerStatus` 已返回的 `maxVersion`（不再丢弃为 `_`），在 `schemaNewer` 降级判定前调用 `verifySchema(ctx, db, int(maxVersion))`，失败即关闭连接返回错误；保留 beta 的 `schemaNewer`/`preAuthority` 语义。
  - `init` 保留 beta 的 `validateMigrations` + `applyMigrations` 事务路径，在 `applyMigrations` 之后读事务内 `MAX(version)` 作为 `finalVersion` 调用 `verifySchema(ctx, tx, finalVersion)`，失败回滚不提交。
- 语义结果：沿用 beta 单真相源迁移账本身份/版本规则，同时把 7482 的半完成 v12/v13 表/列/索引/ledger fail-closed 校验接入写路径与只读路径。
- `git merge --no-ff fix/schema-v12-rollback-verify-20261221` 合入 beta，合并提交 **`402346e6`**；合并前后树与已验证 rebase 支 `git diff --stat` 为空（`diff_rc=0`）。

## 整树门与相关包（合并后 beta `402346e6` 树）

| 项目 | 确切命令 | rc | 结果原文/摘要 |
|---|---|---|---|
| 整树构建 | `go build ./...` | 0 | 无输出 |
| 整树 vet | `go vet ./...` | 0 | 无输出 |
| merge gate 真跑 | `bash scripts/merge-gate.sh` | 0 | `MERGE_GATE_BUILD_RC=0`、`MERGE_GATE_VET_RC=0`、`MERGE_GATE=PASS` |
| schema v12 回滚夹具 | `SCHEMA_V12_WORK=/tmp/lane-merge-fo-1518/schema-verify-postmerge bash scripts/verify-schema-v12-rollback-20261221.sh` | 0 | `SUMMARY pass=13 fail=0 unknown=0 work=/tmp/lane-merge-fo-1518/schema-verify-postmerge` |
| bridgedb | `go test ./internal/bridgedb/... -count=1` | 0 | `ok github.com/stickland1101/bridge/internal/bridgedb 19.537s` |
| dynconc | `go test ./internal/dynconc/... -count=1` | 0 | `ok github.com/stickland1101/bridge/internal/dynconc 4.243s` |
| lanequeue | `go test ./internal/lanequeue/... -count=1` | 0 | `ok github.com/stickland1101/bridge/internal/lanequeue 26.788s` |

夹具 13/13 逐项 PASS：`build_current_binary`、`coldstart_empty_db`、`old_v11_upgrade_through_v12`、`v12_upgrade_to_current`、`snapshot_backup_restore_v12`、`schema_downgrade_v12_to_v11_reapply`、`old_v10_binary_on_v12`、`repeated_start_idempotent`、`bad_corrupt_file`、`bad_half_missing_v12_table`、`bad_half_missing_v12_row`、`bad_v12_checksum_drift`、`real_consumer_smoke`。rebase 树与合并后树各跑一次均 `pass=13 fail=0 unknown=0`。无红、无 UNKNOWN。

## 冒烟（模块 + 确切命令 + rc 原文）

模块：`bridgedb` schema v12 fail-closed（迁移/只读健康校验）+ 真实消费者 `dynconc` CLI（migrate/status/tick 真启动、真实 SQLite/WAL 路径、真实接口读写）。

夹具脚本构建当前 `402346e6` 树二进制并还原 v12 快照产物：

```
cp /tmp/lane-merge-fo-1518/schema-verify-postmerge/smoke.db /tmp/lane-merge-fo-1518/fo-smoke-postmerge.db
/tmp/lane-merge-fo-1518/schema-verify-postmerge/bridge db migrate -db /tmp/lane-merge-fo-1518/fo-smoke-postmerge.db -json
/tmp/lane-merge-fo-1518/schema-verify-postmerge/bridge dynconc status -db /tmp/lane-merge-fo-1518/fo-smoke-postmerge.db -json
/tmp/lane-merge-fo-1518/schema-verify-postmerge/bridge dynconc tick -db /tmp/lane-merge-fo-1518/fo-smoke-postmerge.db -json
```

rc 原文与关键输出：

```
POST_MIGRATE_RC=0 POST_STATUS_RC=0 POST_TICK_RC=0
migrate health status/schema: ok 13
status baseline/revision: 15 1
tick_id: dyn-1797838444409-eca0a8acd16c
```

另：夹具脚本内 `real_consumer_smoke` PASS 原文：`bridge db migrate + bridge dynconc status + bridge dynconc tick rc=0 on restored snapshot`。非纯 unit/build。

## 推送与源支删除

- beta 只推一次：`git push origin beta:beta` rc=0；原文：
  - `41eeeb45..402346e6  beta -> beta`
- 推后 `git ls-remote origin refs/heads/beta` = `402346e627d1f36a06bb71e3b1a52b61c66a3d58`（冻结 SHA）。
- 7482 源支删除尝试：`git push origin --delete fix/schema-v12-rollback-verify-20261221` rc=1：
  - `error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`
  - `send-pack: unexpected disconnect while reading sideband packet`
  - `fatal: the remote end hung up unexpectedly`
- 删后 `git ls-remote origin refs/heads/fix/schema-v12-rollback-verify-20261221` 仍在：`658c45059fdf670faf9a23b58e534837208dc063`。
- **403 清单**：`fix/schema-v12-rollback-verify-20261221`（删除被 broker 403 拒绝；未强推、未绕权，源支保留）。
- 本报告分支 `fix/merge-bridge-batch-fo-20261221` 单独推送，不并入 beta；`main` 未推、未部署。

## 新问题

1. **7482 源支删除遇 HTTP 403**：删除请求被远端 broker 拒绝（rc=1），源支仍保留在 `658c450`；按规则如实列 403，未重试绕权/未伪造删除成功。beta 已包含其 rebase 后语义（`ab31a50d`/`f56a824c`/`0426152b` 合入 `402346e6`）。
2. 无其他新问题；无红项、无 UNKNOWN 冒充 PASS。

## 全流程节（资源 / 缺失处理 / 欠账入 PLAN）

- **碰的资源**：
  - 本地 `/work/bridge-merge-fo-1518`（隔离 clone；`beta`、rebase 后备支、本报告分支）。
  - `/tmp/lane-merge-fo-1518/`（日志、verify 工作目录 `schema-verify` 与 `schema-verify-postmerge`、显式冒烟 DB 与输出 JSON）。
  - 远端 `beta`（唯一一次更新 `41eeeb45..402346e6`）、7482 源支（删除尝试 rc=1 403，仍存在）、本报告分支（推送）。
  - 未碰 `main`、生产路径、部署/配置、其他非前置分支、凭据文件/值。
- **不存在怎么办**：
  - 初始 `/work/bridge-merge-fo-1518` 与 `/tmp/lane-merge-fo-1518` 均不存在 → 先核 Gate0/insteadOf → 经 broker 隔离 clone、`mkdir -p` 建会话目录；均成功。
  - `insteadOf` 缺失兜底：本次全局已存在，未手动补；若缺失按规则补 GitHub→broker rewrite 后 clone 验证，仍不通则 blocked 零写停。
  - 仓库内无 `PLAN` 文件（`find . -maxdepth 2 -iname 'PLAN*'` 为空）→ 欠账写入本报告 PLAN 节，无法勾仓库 PLAN。
  - 源支删除 403 → 记录 403/rc/原文，保留源支，不伪报删除。
- **PLAN 欠账**：
  - `[ ] 7482 源支 fix/schema-v12-rollback-verify-20261221 删除受 403 阻塞，需凭据/权限侧允许删除后清理；当前保留 @658c450，beta 已含等价 rebase 语义`。
  - `[x] 7482 rebase 到 beta@41eeeb45，解 openReadOnly 冲突（readOnlyLedgerStatus maxVersion 接 verifySchema），13/13 + 整树 build/vet/merge-gate + bridgedb/dynconc/lanequeue 测试 + 真实消费者冒烟全绿，合入 beta 并推送一次`。
