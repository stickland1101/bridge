# CLEANUP-BRIDGE38-DONE

- lane: `fix/cleanup-bridge38-20261221`
- repo: bridge（`stickland1101/bridge`）
- isolated clone: `/work/bridge-cleanup38-0144`（唯一后缀 `cleanup38-0144`；未使用共享 checkout）
- session tmp: `/tmp/lane-cleanup38`
- marker: `CLEANUP-BRIDGE38-DONE`
- date: 2026-12-20 UTC（快照约 17:50Z）
- 性质：纯报告/分支核对 lane。未修改代码模块；未推 `main`/`beta`/`crawl`；未删除任何远端分支。

## 1. Gate0

| 检查 | 实测 | 结论 |
|---|---|---|
| hostname | `43919bcc058f`；控制面主机名为 `hcss-ecs-47d5`，当前不是该主机 | OK |
| /work 正面存在 | `ls -ld /work` -> `drwxr-xr-x 14 root root 4096 Dec 20 17:13 /work` | OK |
| /work/bridge 是 git checkout | `git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge` | OK |
| remote 经 insteadOf 指向 broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；rewrite 见下 | OK |
| 磁盘 | `df -h /work /tmp` -> overlay 108G，Avail **106G**（>= 20G） | OK |
| 隔离 | clone 带唯一后缀；`/tmp/lane-cleanup38` 为会话专属；未用共享 checkout | OK |

`insteadOf` 关键行（不含凭据）：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

12 位 hex 主机名**不单独作为沙箱证明**；以上 `/work` 实际存在、工作区 checkout 与 broker rewrite 共同作为正面条件。Gate0 PASS。

## 2. 凭据

使用本 lane 的 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入；`credential.helper=!cred-git-helper`。凭据值不入日志/报告。本 lane 只操作 bridge 仓库。

## 3. 远端快照

- `git ls-remote --heads origin`：rc=0，**122 heads**（排序前原文 sha256 `60049976a1f672dd831b44918486e8a8e07f9b1691767e7887ff0a95602746ea`；排序后 refname sha256 `06dc1523a6747de25c44c9a8f802660aeeaf96fc3a8951bdd0247e71ec049a91`）。
- `main` = `d7847e40723a06cfa32e2fc6a07ec839c2d4918e`
- `beta` = `4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45`
- `refs/pull/*/head`：**43** refs，sha256 `3ef71301ba1618d49578a434c013cb671ee4814b3cee9b87adbb886d317d0ea5`；PR-serving head 分支：`fix/capability-binding-live-20261216` @ `eba7d64ec776`。
- 隔离 clone 的 remote-tracking tips 与实时 `ls-remote` 快照逐支一致：122/122，tip mismatch 0，only-live 0，only-clone 0（`REFS_IN_SYNC`）。
- clone 为完整 clone：`git rev-parse --is-shallow-repository` -> `false`；未使用 partial clone，未做 promisor 懒取回。

## 4. 方法

1. 隔离 clone：`git clone --no-checkout https://github.com/stickland1101/bridge.git /work/bridge-cleanup38-0144`；实际 URL 经 insteadOf 生效为 broker（`git ls-remote --get-url origin` 已核）。
2. 一次性 `git ls-remote --heads origin` 取清单；未逐分支 fetch，未使用 `--no-filter`/`--unshallow`/`--find-object`。
3. 祖先判定：对 122 个 head 逐个执行 `git merge-base --is-ancestor <tip> refs/remotes/origin/main` 与 `... refs/remotes/origin/beta`；**只有 rc=0 记为已合入**，rc=1 或其他一律不删。对象均已在本地完整 clone 中，未为比对懒取全量对象。
4. 保护判定（保守，沿用 cleanup37 同族规则）：`main`/`master`/`beta`；`backup*`/`live*`/`*-backup*`/`*-live*`；`investigate/*`；`branch-cleanup*`/`cleanup*`/`merge-*`/`*/merge-*`；在飞窗口（tip 提交 <12h，或分支名含 `20261219`/`20261220`/`20261221`）；tip 命中 `refs/pull/*/head` 的 PR-serving 分支。
5. 分类优先级：`protected` > `merged-not-deleted` > `unmerged-valuable`。未证祖先且未保护的一律保留为 `unmerged-valuable`，不盲删。
6. 另核本机 `/work` 下活跃 checkout：仅 `/work/bridge-merge-eg-0103` 在 `fix/merge-bridge-batch-eg-20261221`（该名不在当前远端 heads 清单）；本 lane 自己的 clone 在待推报告分支。

## 5. 结果（122 heads）

| 分类 | 数量 |
|---|---:|
| 已合未删 merged-not-deleted（非保护） | **0** |
| 保护 protected | **42** |
| 未合有价值 unmerged-valuable（保留） | **80** |

- 祖先检查共 **244** 次（122 x 2）：rc=0 共 **4** 次，rc=1 共 **240** 次。
  - 对 `main`：rc=0 仅 1 次（`main` 自身）。
  - 对 `beta`：rc=0 共 3 次（`beta` 自身、`main`（main 是 beta 的祖先）、`fix/merge-bridge-batch-ef-20261221`（tip 与 beta 相同））。
- 非主线已证祖先分支：**1** 个，即 `fix/merge-bridge-batch-ef-20261221` @ `4dfc4903de7b`（= beta tip）；已由 `report-merge-evidence;inflight-window` 保护。
- 删除候选：**0**；删除尝试：**0**；`git push --delete` 未执行；**403：0**（无可列清单）。
- 保护原因计数（可重叠，合计 57 个原因 / 42 支）：`backup-live` 4、`inflight-window` 32、`investigate-evidence` 6、`permanent-mainline` 2、`pr-serving` 1、`report-merge-evidence` 12。
- 逐支明细（tip、日期、两条祖先 rc、PR、领先提交数、保护原因、分类）：`reports/branch-cleanup-bridge38-20261221.tsv`（122 行数据）。

## 6. 与 cleanup37 的增量（不重复其结论）

cleanup37 快照为 125 heads（2026-12-20T15:39Z，报告 `reports/branch-cleanup-bridge37-20261220.md`，已结算）。本批只判定其后的新增/变化：

| 项 | 数量 | 明细 |
|---|---:|---|
| 新增 head | 1 | `fix/merge-bridge-batch-ef-20261221` @ `4dfc4903de7b`（= beta tip） |
| 消失 head | 4 | `fix/bridge-beta-promote-verify2303-20261220`、`fix/merge-bridge-batch-ec-20261220`、`fix/merge-source-precheck2-20261220`、`fix/sched-telemetry-policy-20261220` |
| tip 变化 | 1 | `beta`：`442b715bc2a8` -> `4dfc4903de7b` |
| 其余共有 head tip 不变 | 120 | 与 cleanup37 的 common 121 支中除 beta 外全部相同 |

- cleanup37：已合未删 0。本轮：已合未删 0。下一批唯一新增 `fix/merge-bridge-batch-ef-20261221` 已被保护，因此**下一批可删清单仍为空**。
- 未新增任何删除动作，也未重试历史 403。

## 7. 保护名单（42）

| branch | tip(12) | 保护原因 |
|---|---|---|
| `beta` | `4dfc4903de7b` | permanent-mainline;inflight-window |
| `feat/lane-queue-live-20261217` | `6bd50c2d0016` | backup-live |
| `fix/branch-cleanup-batch19-20261220` | `039a4a7d878c` | inflight-window |
| `fix/bridge-beta-promote-verify-2233-20261219` | `301cb21cf66e` | inflight-window |
| `fix/capability-binding-live-20261216` | `eba7d64ec776` | backup-live;pr-serving |
| `fix/contains-batch-20261220` | `99990f5c3c06` | inflight-window |
| `fix/cred-derive-live-debug-20261215` | `bb78d9a78ec9` | backup-live |
| `fix/laneq-auto-settle-20261219` | `cf9fd87f927a` | inflight-window |
| `fix/laneq-dispatch-sink-20261219` | `58bfdbfb6c57` | inflight-window |
| `fix/laneq-inflight-ledger-20261219` | `9aadab954c47` | inflight-window |
| `fix/merge-bridge-batch-ce-20261219` | `5d8a8f124e70` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-cj-20261220` | `71e27cb5da51` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-co-20261220` | `e5e494174b5c` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-cr-20261220` | `abe8945ecc71` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-cs-20261220` | `52f4ff77672d` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-cv-20261220` | `c3a6fe78484d` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-do-20261220` | `79f459826338` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-dp-20261220` | `c1eee9a17ce1` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-dq-20261220` | `749d65470ab2` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-dt-20261220` | `e162024e20de` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-dx-20261220` | `178d3df974d0` | report-merge-evidence;inflight-window |
| `fix/merge-bridge-batch-ef-20261221` | `4dfc4903de7b` | report-merge-evidence;inflight-window |
| `fix/relay-detach-backend-stream-20261219` | `28865652552a` | inflight-window |
| `fix/retention-delete-to-main-20261219` | `97ad6c843714` | inflight-window |
| `fix/session-backups-retention-20261217` | `19eb31c1d9d8` | backup-live |
| `fix/spawn-canary-20261220-0402` | `f27f19022ef6` | inflight-window |
| `fix/spawn-canary-20261220-0452` | `65d28429d1ce` | inflight-window |
| `fix/spawn-canary-20261220-3442365` | `d76b6ba6c5c0` | inflight-window |
| `fix/spawn-canary-20261220-d1fe1e0` | `6c04509b2a48` | inflight-window |
| `fix/spawn-canary-20261220-d7847e4` | `5efc29b59a3b` | inflight-window |
| `fix/spawn-canary-20261220-pool-recover-0645` | `6c1358356052` | inflight-window |
| `fix/spawn-canary-20261220-poolrecover-1110` | `cd2500e67087` | inflight-window |
| `fix/spawn-verdict-table-20261220` | `604b3053671b` | inflight-window |
| `fix/transcript-archive-disk-20261219` | `bf9845ca35ae` | inflight-window |
| `fix/unicom-windows-lane-paths-20261219` | `a4668cdc268e` | inflight-window |
| `investigate/bridge-beta-ready-9cb3104-20261215` | `4f7abbb68756` | investigate-evidence |
| `investigate/bridge-beta-ready-dba1e135-20261215` | `969491bf1dee` | investigate-evidence |
| `investigate/bridge-control-image-49b66bb-20261215` | `402d1ff5dd97` | investigate-evidence |
| `investigate/bridge-deploy-ready-2f7a154-20261215` | `1794a73717e5` | investigate-evidence |
| `investigate/bridge-deploy-ready-49b66bb-20261215` | `b90b46ba53e0` | investigate-evidence |
| `investigate/bridge-image-ready-49b66bb-20261215` | `a7d82ec42c69` | investigate-evidence |
| `main` | `d7847e40723a` | permanent-mainline;inflight-window |

## 8. 新问题

- 仓库侧：无。
- 环境侧：无。
- 观察（非新问题）：当前 122 heads 中 80 支未证祖先且未命中保护，按保守策略保留；42 支保护；非保护已合未删仍为 0。历史分支持续累积，但不构成本轮新的删除证据。

## 9. 冒烟

纯报告 lane，未修改代码模块，**无冒烟**（不把 unit/build 当冒烟）。只读证据命令：`git ls-remote --heads origin`、`git merge-base --is-ancestor`、`git rev-list --count`；结果见上。

## 10. 结算

- marker: `CLEANUP-BRIDGE38-DONE`
- 已合未删候选：0；删除尝试：0；删除成功：0；删除被拒/403：0。
- 保护保留：42；未合有价值保留：80。
- 本分支：`fix/cleanup-bridge38-20261221`（只推此分支，不推 `main`/`beta`/`crawl`）。
- 分支头可核：推送后执行 `git ls-remote --heads origin refs/heads/fix/cleanup-bridge38-20261221`，输出与本报告提交头一致（见 lane_notify done 摘要）。
- 状态：DONE（分支已推 + marker 已提交）。
