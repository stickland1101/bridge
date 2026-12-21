# bridge 未合分支增量检查（2026-12-19）

- 任务分支：`fix/branch-audit-incremental-20261219`
- Marker：`BRANCH-AUDIT-INCREMENTAL-DONE`
- 性质：**纯报告/只读核对**。未合并、未删除任何分支，未推 `main`/`beta`。无运行时代码修改。
- 基线（任务所称“6330报告”）：`reports/branch-cleanup-verify-20261219.md` + `.tsv` @ `origin/fix/branch-cleanup-verify-20261219`（314 heads / 已合未删 193 / 不明保留 119 / 保护 2）。
- 当前快照：`git ls-remote --heads origin` = **318 heads**；`main=7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`（未变），`beta=fa2078e9478e00e0296a54b5339388de74ca15c5`（基线为 `386e417df37fcc33963c5a8ef20610584a6f6cc7`，已验证旧 beta 是新 beta 祖先，rc=0，属快进）。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `bc05e500ad3b`（12 位 hex，**不能单独证明沙箱**；本次未命中 `hcss-ecs-47d5`） |
| /work/bridge | PASS：`git rev-parse --show-toplevel` -> `/work/bridge` |
| remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| url.*.insteadOf | `.../github/` ← `https://github.com/`；同前缀 ← `git@github.com:`；`.../cnb/` ← `https://cnb.cool/`、`git@cnb.cool:` |
| credential.helper | `!cred-git-helper`（走 capability broker，未匿名直连 github.com） |
| 磁盘 | overlay 108G，Avail **106G** ≥ 20G |
| 隔离目录 | `/work/bridge-audit-inc-0548`（唯一后缀 `0548`，独立 clone） |
| 会话专属 /tmp | `/tmp/branch-audit-0548` |

## 2. 隔离与判定口径

- 在 `/work/bridge-audit-inc-0548` 做独立全量 clone（`--no-tags`，broker URL，`.git` 约 16M；`git rev-parse --is-shallow-repository` -> `false`，非 shallow/partial，未用 `--no-filter`/`--unshallow`）。
- 基线报告不在 `/work/bridge` 的 main 工作树中；通过只读对象库 `/work/bridge-merge-av-0548` 的 `origin/fix/branch-cleanup-verify-20261219` 取出（314 heads / 193 与任务给定数字吻合，故认定为“6330报告”）。只读，未修改该目录。
- 祖先/内容判定**只用隔离 clone 的本地对象 + `ls-remote`**，clone 后未对任何分支 tip 做懒取回。
- 判定命令：
  ```bash
  git ls-remote --heads origin
  git merge-base --is-ancestor <tip> origin/main   # rc=0 祖先
  git merge-base --is-ancestor <tip> origin/beta   # rc=0 祖先
  git rev-list --left-right --count origin/beta...<tip>
  git merge-tree --write-tree origin/beta <tip> >/dev/null; echo $?   # 0 clean / 1 冲突
  git diff --name-only $(git merge-base origin/beta <tip>) <tip>
  ```
- 分类优先级（本次口径）：`保护(main/beta)` > `已合未删` > `报告已入账(纯 reports/docs)` > `冲突` > `未合有价值` > `UNKNOWN`。`UNKNOWN` 仅在对象缺失/判定命令无法给出结论时使用。

## 3. 增量总账（基线 314 -> 当前 318）

| 项目 | 基线 | 当前 | 增量 |
|---|---:|---:|---|
| 远端 heads | 314 | **318** | +6 新支，-2 消失（净 +4）；1 个共同支 tip 变化 |
| 已合未删（beta 祖先，不含 beta 自身） | 193 | **204** | **+11** |
| 不明保留 | 119 | 110（同 tip 仍未证） | 119 = 6 已可证合 + 1 tip 变化后已合 + 2 已消失 + 110 仍未证 |
| 保护 | 2（main/beta） | 2（main/beta） | 0 |

`+11` 的构成：6 个基线“不明保留”因 beta 前进而可证已合；4 个新支已合；1 个共同支（`fix/merge-bridge-batch-ar-20261219`）tip 快进后已合。193+6+4+1=204。

## 4. 新支分类（6）

| 支@头（12 位） | 判定 | 依据 |
|---|---|---|
| `fix/merge-bridge-batch-au-20261219@368f025a8366` | **已合未删** | beta 祖先（该 tip 曾是 beta 头，已被 `fa2078e` 快进包含） |
| `fix/dash-calibrated-recheck-20261219@98dfc03c3625` | **已合未删** | beta 祖先 |
| `fix/executor-checkout-missing-verify-20261219@0ca12eeb7cfd` | **已合未删** | beta 祖先 |
| `fix/transcript-archive-rebase2-20261219@df42a69b30dc` | **已合未删** | beta 祖先 |
| `fix/branch-cleanup-verify-20261219@4f2fee3f5946` | **报告已入账** | 非 main/beta 祖先；`merge-tree(beta)` rc=0；diff 仅 `reports/branch-cleanup-verify-20261219.md/.tsv`；ahead/behind beta=68/1 |
| `fix/relay-streamdrop-kerneldead-investigate-20261219@28c24112b1e0` | **报告已入账** | 非 main/beta 祖先；`merge-tree(beta)` rc=0；diff 仅 `reports/relay-streamdrop-kerneldead-investigate-20261219.md`；ahead/behind beta=68/1 |

新支小计：已合未删 **4**、报告已入账 **2**、未合有价值 **0**、冲突 **0**、保护 **0**、UNKNOWN **0**。

## 5. tip 变化与消失（不删除，仅记录）

| 支 | 基线 tip | 当前 tip | 结论 |
|---|---|---|---|
| `beta` | `386e417df37f` | `fa2078e9478e` | 快进（旧头是新头祖先，rc=0） |
| `fix/merge-bridge-batch-ar-20261219` | `fe63d8c40e7d` | `be3fa80d8bd4` | 快进（rc=0）；现为 beta 祖先 -> 已合未删（基线：不明保留） |
| `fix/laneq-deploy-owner-20261219` | `daf2a571ce5d` | 无此 ref | 基线不明保留；tip 未被其他 ref 复用 |
| `fix/relay-entrypoint-root-test-20261219` | `70f0a591cf1d` | 无此 ref | 基线不明保留；tip 未被其他 ref 复用 |

## 6. 基线“不明保留”的增量解析（补充，不是全量复审）

116 个同 tip 的基线不明保留：**6** 个现可证为 beta 祖先；**110** 个仍未证。对 110 个用本地对象做 beta 合并判定：`merge-tree` **52 clean / 57 冲突 / 1 其他**；其中 **39** 个为纯 reports/docs 变更。此节只作分类参考，本任务不据此删除任何分支。

## 7. 保护

`main`、`beta` 两个长期分支。离线无法读取 PR head/推送时间，故未把“近期提交”当作保护覆盖内容分类；新支中无额外保护判定。

## 8. 验收 / 冒烟

**纯报告支：无运行时模块修改，无冒烟。** 仅做文档路径与远端 head 自核：

```text
$ git diff --name-only origin/main...HEAD
reports/branch-audit-incremental-20261219.md
reports/branch-audit-incremental-20261219.tsv
rc=0

$ git ls-remote --heads origin refs/heads/fix/branch-audit-incremental-20261219   # 推送后
<见 lane_notify done 摘要中的自核结果>  refs/heads/fix/branch-audit-incremental-20261219
rc=0
```

报告文档无法自包含其提交后的 SHA；推送后的实际 head 记录在 `lane_notify done`（marker `BRANCH-AUDIT-INCREMENTAL-DONE`）摘要中。

## 9. 新问题

无。

## 10. 附：本次明细清单

`reports/branch-audit-incremental-20261219.tsv`：6 个新支、1 个 tip 变化、2 个已消失、6 个基线不明->已合，共 15 行数据 + 表头。
