# Merge bridge batch r5 → beta（MERGE-BRIDGE-R5-20261223-DONE）

- lane / 分支：`fix/merge-bridge-r5-20261223`
- marker：`MERGE-BRIDGE-R5-20261223-DONE`
- repo：`bridge`
- 隔离：worktree `/work/bridge-merge-r5-20261223-74b3-r2`（由 `/work/bridge` 派生；
  会话专属 `/tmp/merge-r5-r2-ad3977`；未在共享 checkout 写入）
- 任务基线 beta：`f911b83`；本会话 ls-remote 复核现值：`c40763536`（期间 r8 批推进）
- 日期：2026-12-23（UTC）

## 0. Gate0 / 隔离

| 条件 | 实测 | 结论 |
|---|---|---|
| hostname | `ad3977f46805`（12 位 hex，租约正常形态；非 `hcss-ecs-47d5`，但 `/work` 存在，按规则接受） | PASS |
| `/work` 存在 | `/work/bridge` 可读可写；任务仓在 `/work/bridge` | PASS |
| remote 双 URL | fetch=`https://github.com/stickland1101/bridge.git`；pushurl=`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| 取支方式 | 逐支显式 refspec（`git fetch origin refs/heads/<b>:refs/remotes/origin/<b>`），repo 为 `tree:0` 过滤；未全量懒取 | PASS |
| 凭据 | `credential.helper=!cred-git-helper`；日志不含凭据 | PASS |
| 磁盘 | `/work` overlay Avail 2.5T（>= 20G） | PASS |
| 会话迁移恢复 | 迁移后旧 worktree 目录消失但 `.git/worktrees/...` 管理项与分支提交仍在（`git worktree list` 显示 prunable，head `1902fea70`）；将管理项备份到 `/tmp/merge-r5-r2-ad3977/worktree-admin-backup` 后，在同一分支上重建 worktree，未重做远端合并 | PASS |

## 1. 逐支核验（对当前 beta `c40763536`）

先 `ls-remote` 核对每支头并逐支取回；头与任务清单一致。ancestry/unique 均对
`origin/beta=c40763536a1c` 计算（`git merge-base --is-ancestor`、`git rev-list --count beta..head`）：

| lane | 候选支 | 远端头 | 对 beta ancestry | unique | 本批结果 |
|---|---|---|---|---:|---|
| 8377 | `fix/cred-bytes-coverage-r2-20261223` | `6d3dd137` | 已祖先 | 0 | **跳过**（已在 beta，防双合） |
| 8379 | `fix/tunnel-sync-incremental-r2-20261223` | `6e5a7cba` | 已祖先 | 0 | **跳过**（已在 beta） |
| 8381 | `feat/traffic-clone-tier-r2-20261223` | `1ee0af68` | 已祖先 | 0 | **跳过**（已在 beta） |
| 8382 | `fix/wsync-four-repo-checkout-20261223` | `0f7bf14b` | 已祖先 | 0 | **跳过**（已在 beta） |
| 8383 | `feat/task-tracking-s2-claim-r2-20261223` | `a6127991` | 非祖先 | 3 | **冲突跳过**：`cmd/bridge/tasks.go`、`cmd/bridge/tasks_db.go` |
| 8385 | `feat/dynamic-routing-cutover-20261223` | `52ec95cd` | 非祖先 | 3 | **冲突跳过**：`internal/preflight/preflight.go` |
| 8372 | `fix/merge-bridge-r3-20261223` | 远端不存在 | n/a | n/a | 未触碰；仍 in_progress。其 8260/8261/8262/8263/8265 不在本批，防双合 |

- 两次冲突均以 `git merge --abort` 干净退出，未手解、未硬合，源支保留。
- 任务支最初在旧 beta `f911b83` 上合过 4 支（头 `1902fea7`）；beta 推进后按规则
  fetch 并重合并（未 force）。重算发现 4 支均已是 beta 祖先，合入内容为零：
  `git diff --stat origin/beta HEAD` 为空，两边 tree 均为 `6988fe05`。
  为不把重复 merge commit 推到 beta，任务支最终以 `origin/beta` 为基线，仅追加本结算报告。
- **本批未向 beta 合入任何新提交**：4 支已祖先、2 支冲突。beta 头保持 `c40763536`，
  因此没有 beta 推送（也无被拒/force 场景）。
- 既有同类结算：`reports/merge-bridge-batch-r5-20261223-2048.md`（同 marker，已在 beta）。
  本 lane 是同一批次的重复派发，本次未重复合并。
- main：任务给 `880dd98`，现值 `260b97b`；`880dd98` 是现值祖先（main 已前进），未推 main。

## 2. 合后整树门与相关测试（最终树 = beta `c40763536`）

| 命令 | rc | 关键输出 |
|---|---:|---|
| `go build ./...` | 0 | `BUILD_ALL_RC=0`（无输出） |
| `go vet ./...` | 0 | `VET_ALL_RC=0`（无输出） |
| `go test ./internal/credevents ./internal/credbroker ./cmd/acp-remote ./cmd/bridge -count=1` | 0 | `credevents 4.080s`、`credbroker 83.061s`、`cmd/acp-remote 103.627s`、`cmd/bridge 63.526s`，全部 `ok` |
| `python3 deploy/test_claude_transcript_sync.py` | 0 | `Ran 8 tests ... OK`（3.540s） |
| `python3 scripts/validate-lifecycle-registry.py` | 0 | `GREEN registry=docs/lifecycle-registry.md rows=117 cap=44 dead-code=7 dual-write=16 kill-switch=26 shadow=16 workaround=8` |
| 冒烟：`go build -o /tmp/merge-r5-r2-ad3977/bridge ./cmd/bridge && /tmp/merge-r5-r2-ad3977/bridge version` | 0 | `bridge dev` |

修改模块真冒烟：本批没有落地任何代码合并（0 个新提交），故没有“被本批修改的模块”；
上表是最终树上的真实执行（编译、vet、4 个相关包测试、Python 验收、CLI 运行），
不是仅 unit/build 的结论。

## 3. 登记面清单

| 面 | 结论 | 理由 / 证据 |
|---|---|---|
| registry | 无改动 | 本批 0 合并；最终树 == beta；validator GREEN rows=117 |
| env | 无新增环境变量 | 无代码 diff（`git diff origin/beta HEAD` 为空）；未开任何 flag |
| 双写面 | 无新增第二 DB writer | 未落地代码；credbroker 单写路径不变 |
| schema / migration | 无 DDL / migration | 未落地代码；未触碰 `internal/bridgedb` |
| 冲突面 | 2 支冲突未合 | 8383 `cmd/bridge/tasks.go`、`cmd/bridge/tasks_db.go`；8385 `internal/preflight/preflight.go` |
| 部署 / 配置 | 无改动 | 未改 deploy/docker、systemd、`.cnb.yml`；不部署 |

## 4. 新问题

1. **8383 `feat/task-tracking-s2-claim-r2-20261223` 与 beta 冲突**（`cmd/bridge/tasks.go`、
   `cmd/bridge/tasks_db.go`）→ 建议以当前 beta rebase 后重提；与既有 r5 报告结论一致。
2. **8385 `feat/dynamic-routing-cutover-20261223` 与 beta 冲突**
   （`internal/preflight/preflight.go`）→ 建议 rebase 并复核 preflight 接口；feature 保持关闭。
3. **同一 r5 批次被重复派发**：`merge-bridge-batch-r5-20261223-2048` 已用同 marker 结算并进 beta，
   本 lane 仅复核；建议调度侧去重，避免重复 lane。
4. 任务元数据 `main=880dd98` 已过期（现 `260b97b`）；非代码问题，仅记录。

## 5. 推送与最终头

- 任务支 `fix/merge-bridge-r5-20261223` 推送到 origin（fetch GitHub / push code.stickland.top）。
- beta 头（ls-remote）：`c40763536a1c33150d60014a85b96cb80a7261c5`（未变，本批无新合并）。
- main 未推送。

MERGE-BRIDGE-R5-20261223-DONE
