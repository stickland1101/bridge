# Bridge merge lane EI 结算（7224 collect-cron 代码支 / 7221 merge-EH 报告 / 7217 bridge38 清理报告）

- lane: `fix/merge-bridge-batch-ei-20261221`
- marker: `MERGE-BRIDGE-EI-DONE`
- repo: bridge，隔离目录 `/work/bridge-merge-ei-0203`（唯一后缀 0203）
- 目标: `beta`（只推 beta 一次；不部署、不合 main）

## 1. Gate0 与环境

| 检查 | 结果 |
|---|---|
| hostname | `8788ec2f0987`（12 位 hex，单独不能证明沙箱） |
| `/work/<repo>` checkout | `/work/bridge` 存在（`git worktree list` 可见），隔离 worktree `/work/bridge-merge-ei-0203` 由它创建 |
| git remote 可达 | `git ls-remote --heads origin` rc=0，返回 beta 等 head |
| credential/insteadOf | `credential.helper=!cred-git-helper`；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:`（已配置，无需手补） |
| 磁盘 | `/work` 可用约 106G（>20G） |

Gate0 通过，未 BLOCKED。

## 2. 源支核对（派发前 ls-remote / 祖先）

合并前 `git ls-remote origin refs/heads/beta`：`4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45`。

| 源支 | ls-remote 头 | 相对 beta（`merge-base --is-ancestor`） | 独有内容（`beta..src`） | 处置 |
|---|---|---|---|---|
| `fix/collect-cron-solidify-20261221`（7224，代码支） | `b184e7934a422d070e599f6a53755155742bfd9b` | not-ancestor | `74d1263b` test(collect-cron) 断言 bridge.db 行数；`b184e793` 结算报告 | 第一个合并 |
| `fix/merge-bridge-batch-eh-20261221`（7221） | `db119887a97287e6bd355760da0387c7bda2048f` | not-ancestor | `db119887` MERGE-BRIDGE-EH-DONE 结算报告（7205 EG takeover；源均 no-op） | 合并 |
| `fix/cleanup-bridge38-20261221`（7217） | `7b77464d6b710ab98469588a48a8732bdfcbd87a` | not-ancestor | `7b77464d` bridge38 分支清理审计（122 heads；0 merged-not-deleted） | 合并 |

- 三支均存在且头与上表一致；**无**未推支（不存在）需记为结算不合。
- 祖先核对：三支均非 beta 祖先，无 no-op 项，清理清单为空。
- 独有内容量：collect-cron `2 files +161/-8`（acceptance 脚本 + 报告）；eh `+104` 报告；cleanup `+272` 报告/TSV。

## 3. 合并（代码支优先，无冲突）

在 `/work/bridge-merge-ei-0203`（`merge/ei-0203`，基线 `origin/beta`=`4dfc4903`）执行：

```text
git merge --no-ff --no-edit origin/fix/collect-cron-solidify-20261221  # 1a1b2dc0 rc=0
git merge --no-ff --no-edit origin/fix/merge-bridge-batch-eh-20261221  # daa2d164 rc=0
git merge --no-ff --no-edit origin/fix/cleanup-bridge38-20261221       # 328c97d1 rc=0
```

三次合并均为 `Merge made by the 'ort' strategy`，**无冲突、无跳过支**。合并头（本报告提交前）：`328c97d195f446deabcb8394c36041695197435f`。

## 4. 推送 beta（一次）

- 推前复核：`git ls-remote origin refs/heads/beta` = `4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45`，与本地基线一致。
- 推送内容：上述 3 个合并 + 本报告提交；命令 `git push origin HEAD:beta`。
- 推后自核：`git ls-remote origin refs/heads/beta` 的目标头与源支删除结果记录于 lane_notify `MERGE-BRIDGE-EI-DONE`（commit 字段）及本会话结算回复；beta 仅此一次推送。

## 5. 冒烟（模块 / 确切命令 / 结果原文脱敏 / rc）

受影响模块：collect-dash（collect cron / 三池 lease reconcile / bridge.db 行数）。运行源支带来的真实验收脚本（真构建二进制、真起 collect 进程、真起 dash HTTP、真读 SQLite）：

```text
mkdir -p /tmp/lane-merge-ei-0203
TMPDIR=/tmp/lane-merge-ei-0203 bash scripts/acceptance-collect-cron-solidify-20261220.sh
# acceptance_rc=0
```

结果原文（节选，脱敏）：

```text
== build ==
build_rc=0
== 1. cron installer idempotence ==
cron_files=1 sha_after_2=9d515e00...e5505 sha_after_3=9d515e00...e5505
PASS: installer is idempotent, dry-run is write-free, and --disable/--uninstall removes only the managed target
== 2. collect-dash reads CN + AI ModelScope leases ==
collect_rc=0
PASS: collect-dash leases=5 including CN and AI ModelScope
== 3a. dash read-side per-pool reconcile: matching fixture ==
PASS: lease_reconcile ok; colab=2/2 kaggle=1/1 modelscope=2/2
== 3b. dash read-side per-pool reconcile: one legacy colab row missing in DB ==
PASS: mismatch detected per pool (colab legacy=3 db=2), kaggle stays ok
== 4. bridge.db row counts change across real collect passes ==
pass1_leases=5 pass2_leases=6
db_counts={'backends': 0, 'leases': 6, 'sessions': 0, 'events': 0} db_lease_kinds={'colab': 3, 'kaggle': 1, 'modelscope': 2} distinct_lease_ids=6 observations={'components': 0, 'leases': 6, 'sessions': 0, 'events': 0}
PASS: bridge.db absent->5->6 leases; per-kind 3/1/2; no duplicates; observation=6
ALL PASS
```

冒烟三态：**PASS**（rc=0，collect 真跑两轮 5→6 leases，dash 真起服务并返回 reconcile）。FAIL：无；UNKNOWN：无。
7221/7217 两支为纯报告，无代码模块，按纯报告口径不做模块冒烟。

## 6. 源支删除尝试

推后执行（先确保合并已发布到 beta，避免丢失唯一远端引用），逐支 `git push origin --delete`；结果记录于 lane_notify 与结算回复。

## 7. 新问题

无。
