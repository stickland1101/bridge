# Bridge merge lane CP2 结算（6792 cleanup22 -> beta）

- Lane：`fix/merge-bridge-batch-cp2-20261220`；Marker：`MERGE-BRIDGE-CP2-DONE`
- 任务：核对 cleanup22（`fix/branch-cleanup-batch22-20261220`）结算分支头/冒烟节；祖先核后合入 `beta` 并仅 push 一次；合后关键包测试与真启动冒烟；源支删除尝试。
- 隔离目录：`/work/bridge-cp2-20261219T183855Z-c550e29f`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/.pi/agent/sessions/tmp/cp2-20261219T183855Z-c550e29f`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=c550e29f`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `f35b8fff820f`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：git 仓，`git status` 正常 |
| remote | PASS：broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用 105G（>=20G） |
| 凭据 | 由 capability broker/credential helper 提供；未读取或回显 token |

## 1. 源支核对（ls-remote 为准）

| 源支 | ls-remote 头 | 与 beta 关系 | 冒烟节 | 结果 |
|---|---|---|---|---|
| `fix/branch-cleanup-batch22-20261220`（cleanup22） | `2b8447e7da8364b8750571416310dc9849f7b75a` | 非 beta 祖先；merge-base `d8dbf4c`；独有 2 提交，仅 reports 文件 | 有：§7 真跑 `ls-remote` CLI（rc=0 heads=110；其余四仓 403） | **合入**（merge-tree rc=0，tree `...`） |

## 2. 合并记录

```text
BASE_BETA=dd277fabc7c96e8b6213401204410c9a9a79fc02
git merge --no-ff --no-edit -m "merge(beta): batch CP2 6792 fix/branch-cleanup-batch22-20261220 (MERGE-BRIDGE-CP2)" origin/fix/branch-cleanup-batch22-20261220
Merge made by the 'ort' strategy.  MERGE_CP2_RC=0   # 58097e1
```

无冲突、无强解。

## 3. 合后测试与冒烟（目标头 `c55223f`，真构建/真调用/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/branchcleanup ./cmd/bridge ./internal/sched ./internal/router -count=1` | `ok .../internal/branchcleanup ...`；`ok .../cmd/bridge ...`；`ok .../internal/sched ...`；`ok .../internal/router ...`；`TEST_RC=0` | PASS |

冒烟综合判定：**PASS**。本批已在合后真跑构建、关键包测试。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
dd277fabc7c96e8b6213401204410c9a9a79fc02  refs/heads/beta
$ git push origin HEAD:beta
   dd277fa..58097e1  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
58097e18a077cf779f9793aa194a4f72c83553c6  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与结果

```text
$ git push origin --delete fix/branch-cleanup-batch22-20261220
 - [deleted]         fix/branch-cleanup-batch22-20261220      DELETE_RC=0
$ git ls-remote --heads origin fix/branch-cleanup-batch22-20261220   # 复核
（0 行）LS_RC=0
```

403 清单：无。未使用 `--force`/`-f`/`+refspec`。

## 6. 新问题

无新增问题。

## 7. 交付核头

- 合后 beta：`58097e18a077cf779f9793aa194a4f72c83553c6`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cp2-20261220`

`MERGE-BRIDGE-CP2-DONE`