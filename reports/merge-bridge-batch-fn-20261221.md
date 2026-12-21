# MERGE-BRIDGE-FN-20261221

- **本班冻结 SHA 候选（置顶）：`41eeeb45213b19c1fe6204d8df122ee553d55fd9`（`refs/heads/beta`，推送后 ls-remote 实核）**
- Marker: `MERGE-BRIDGE-FN-DONE`
- repo: `bridge`
- Lane 分支: `fix/merge-bridge-batch-fn-20261221`（本报告；另仅推本批 `beta` 一次）
- 隔离 clone: `/work/bridge-fn-1458`；会话临时目录: `/tmp/lane-fn-1458/`
- 未合 `main`、未合其他支、未部署、未重启、未改生产配置。

## Gate0（正面核落点）

- `hostname` = `a3f1fe7753d7`，**不是**控制面 `hcss-ecs-47d5`；12 位 hex 主机名未单独当作沙箱证明。
- `/work` 存在；`/work/bridge` 是 git 仓；隔离目录 `/work/bridge-fn-1458` 由 broker clone 新建（rc=0）。
- remote 经全局 `insteadOf` 指向 broker：`https://github.com/` 与 `git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`；`origin` 即 broker URL。未匿名直连 github.com。
- `df -h /work`：`overlay 108G 1.6G 107G 2% /`，可用 107G，充足。
- 凭据走 capability broker（`cred-git-helper`），未入日志/报告/提交，未抄录凭据值。

## 目标与源支核对（合前 ls-remote，实测为准）

| 分支 | ls-remote 头 | 任务声明 | 祖先/独有 | 结论 |
|---|---|---|---|---|
| `beta`（目标） | `a015bef7a73be2d433876340692c1ff3d6e44e93` | 基线 `a015bef7` | — | 一致，未漂移 |
| `main`（不碰） | `f3d96344f2c4161f9efa5454f066d4bbc948657c` | 不动 | — | 本批未动，合后仍同 |
| `fix/dynamic-concurrency-no-18-cap-20261221`（7454） | `1290d66203ff85e9bc32fb99634a12d8519a8cf7` | 7454 | 非祖先；merge-base `e7ce9f63`；beta...支 = 24/2；独有 2（`82812f77`、`1290d662`） | 合入 |
| `fix/schema-v12-rollback-verify-20261221`（7482） | `658c45059fdf670faf9a23b58e534837208dc063` | `@658c450` | 非祖先；merge-base `ed80073e`；beta...支 = 14/3；独有 3（`1c2c8f93`、`bfc5d99b`、`658c4505`） | **冲突，跳过，未合** |

已祖先者：无（两支均非 beta 祖先）。非前置支未顺带合入。

## 合并顺序与冲突处理

1. `7454` `fix/dynamic-concurrency-no-18-cap-20261221`：`git merge --no-ff` 成功，合并提交 **`41eeeb45`**（无冲突）。
   - 内容：去掉 18 槽帽；`hard_max/user_max=0` 表示不限，`8` 仅低水位告警；显式正数硬限仍截断；revision=1 的旧默认 18/18 迁移为 0/0；补 measured hard-limit（load/df/lease reject）快速降档。
2. `7482` `fix/schema-v12-rollback-verify-20261221@658c450`：**冲突，按规则跳过，未强解**。
   - 冲突文件：`internal/bridgedb/store.go`（`openReadOnly`）。
   - 根因：beta 侧 `2d180971 bridgedb: timestamp migrations and applied-set pending` 已改为 `_, schemaNewer, preAuthority, err := readOnlyLedgerStatus(...)`；7482 基于旧代码，仍用 `v.Valid` 取 diskVersion 并插入 `verifySchema(ctx, db, diskVersion)`。
   - 处理：`git merge --abort`，未手工改写、未 `-X ours/theirs`、未 cherry-pick。源支 `658c450` **保留**。

## 整树门与相关包（合并后 41eeeb45 树）

| 项目 | 确切命令 | rc | 结果 |
|---|---|---|---|
| 整树构建 | `go build ./...` | 0 | 无输出 |
| 整树 vet | `go vet ./...` | 0 | 无输出 |
| merge gate 真跑 | `scripts/merge-gate.sh` | 0 | `MERGE_GATE_BUILD_RC=0`、`MERGE_GATE_VET_RC=0`、`MERGE_GATE=PASS` |
| bridgedb | `go test ./internal/bridgedb/...` | 0 | `ok ... internal/bridgedb 12.438s` |
| dynconc | `go test ./internal/dynconc/...` | 0 | `ok ... internal/dynconc 3.694s` |
| lanequeue | `go test ./internal/lanequeue/...` | 0 | `ok ... internal/lanequeue 22.586s` |

无既存红，无本批红；未把 UNKNOWN 报成 PASS。

## 冒烟（模块 / 确切命令 / rc / 原文）

| 模块 | 确切命令 | rc | 结果原文（节选） |
|---|---|---|---|
| dynconc 真跑（fixtures 走真实 RunTick/DB/采集路径） | `/tmp/lane-fn-1458/bridge dynconc demo -dir /tmp/lane-fn-1458/demo` | 0 | `PASS heavy_beyond_18 want=desired>18, clamped==desired, no 18 cap got=clamped=21 desired=21 ...`；`dynconc demo: 7 fixtures passed` |
| lanequeue 真 CLI：无帽 desired 25 | `/tmp/lane-fn-1458/bridge laneq slots -db /tmp/lane-fn-1458/laneq-smoke.db -slot-target 13 -slot-hard-max 0 -slot-min 8 -slot-desired 25 -json` | 0 | `"effective": 25`，`"hard_max": 0`，`"desired": 25`，`"watermark": 8` |
| lanequeue 真 CLI：显式硬限 20 | `/tmp/lane-fn-1458/bridge laneq slots -db /tmp/lane-fn-1458/laneq-smoke.db -slot-hard-max 20 -json` | 0 | `"effective": 20`，`"hard_max": 20` |
| dynconc 默认策略真 CLI | `/tmp/lane-fn-1458/bridge dynconc policy -db /tmp/lane-fn-1458/dyn-smoke.db -show -json` | 0 | `"hard_max": 0`、`"user_max": 0`、`"min": 8`（无 18 回填） |
| dynconc 显式硬限真 CLI | `/tmp/lane-fn-1458/bridge dynconc policy -db /tmp/lane-fn-1458/dyn-smoke.db -set hard_max=20 -set baseline=25`；随后 `... status` | 0 | `dynconc policy saved revision=1 baseline=20 watermark=8 cap=20 ...`；status 同行 `cap=20` |
| schema replay/回滚（**仅 7482 源支 standalone，不在 beta**） | 7482 worktree `658c450` 下 `SCHEMA_V12_WORK=/tmp/lane-fn-1458/schema-verify bash scripts/verify-schema-v12-rollback-20261221.sh` | 0 | `SUMMARY pass=13 fail=0 unknown=0`（含 coldstart、v11→v13、v12→v13、快照回滚 v12、降级重放、旧 v10 二进制、半缺表/半缺行/checksum drift、真实 consumer） |

判定：已合模块（dynconc/lanequeue）真启动/关键路径/接口真调用 PASS。7482 未合入 beta，其 13/13 仅证明源支自身可用，**不代表 beta 已包含该修复**。

## 新问题

1. **7482 与 beta 冲突（未解，需后续 rebase lane）**：`internal/bridgedb/store.go` 的 `openReadOnly`。建议 rebase 到 `41eeeb45` 后，用 `readOnlyLedgerStatus` 已返回的 `maxVersion`（现被 `_` 丢弃）作为 `verifySchema` 入参，再接 `schemaNewer` 分支；重跑本报告整树门与 13/13 后才可合入。当前 beta 不含 v12 半完成表/行 fail-closed 修复。
2. 无其他新问题；源支删除未遇 403。

## 推送与源支删除

- beta 只推一次：`a015bef7..41eeeb45  HEAD -> beta`，rc=0；推后 `git ls-remote origin refs/heads/beta` = `41eeeb45213b19c1fe6204d8df122ee553d55fd9`。
- `main` 保持 `f3d96344f2c4161f9efa5454f066d4bbc948657c`（未推）。
- 已合源支删除：`fix/dynamic-concurrency-no-18-cap-20261221` → rc=0，`- [deleted]`；**403 清单：空**。
- 未合源支保留：`fix/schema-v12-rollback-verify-20261221` = `658c450`（ls-remote 复核仍在）。
- 本报告分支单独推送，不并入 beta。

## 全流程：资源 / 缺失处理 / 欠账

- **碰的资源**：本地 `/work/bridge-fn-1458`（隔离 clone + `merge/fn-1458` + 本报告分支）、`/tmp/lane-fn-1458/`（日志、demo DB、`schema-src` worktree、`schema-verify` 证据）；远端 `beta`（更新一次）、7454 源支（已删）、7482 源支（保留）、本报告分支（推送）。未碰生产路径、部署、`main`。
- **不存在怎么办**：隔离目录不存在 → 先核 `insteadOf`（已存在）→ broker clone；会话临时目录不存在 → `mkdir -p`；仓库内无 `PLAN` 文件 → 欠账只记本报告，无法勾 PLAN；7482 需要独立验证 → 在 `/tmp` 建 detached worktree，不污染 beta。
- **欠账（入 PLAN 建议）**：`[ ] 7482 schema-v12-rollback-verify rebase 到 beta@41eeeb45，解 openReadOnly 冲突，重跑 verify 13/13 + 整树 build/vet/merge-gate + bridgedb 测试后重新派批`。
