# Bridge merge lane ER 结算（collect-cron-verify / merge-batch-eq -> beta）

- Lane：`fix/merge-bridge-batch-er-20261221`；Marker：`MERGE-BRIDGE-ER-DONE`
- 任务：核 `fix/collect-cron-verify-20261221` 与 `fix/merge-bridge-batch-eq-20261221`
  （远端存在才处理，先 `ls-remote`）的头/祖先/冒烟节，干净则合入 beta 只 push 一次；
  合后对受影响模块做冒烟；尝试删除源支；报告 beta 头与 403 清单。本报告推本 lane 分支。
- 隔离目录：`/work/bridge-lane-merge-bridge-batch-er-20261221-20261220T214541Z-16224/bridge`
  （唯一后缀，独立 clone，未共享 checkout）
- 会话临时目录：`/tmp/lane-merge-bridge-batch-er-20261221-20261220T214541Z-16224/`
  （`TMPDIR`/`GOCACHE`/`HOME`/`GOPATH`/日志均落此）
- 远端：broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （`/tmp/.gitconfig` 既有 insteadOf github/cnb rewrite；`credential.helper=!cred-git-helper`；
  未匿名直连、未输出凭据）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`9efa393d72f7`（12 位 hex 仅记录，不单独证明沙箱）；`/work` 存在（`drwxr-xr-x`） | PASS |
| `/work` | 存在且可写；本 lane 在其下建独立目录 | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 106G（>=20G） | PASS |
| insteadOf | github/cnb 的 https 与 ssh -> `code.stickland.top` broker（`file:/tmp/.gitconfig`） | PASS |
| credential | `credential.helper=!cred-git-helper` | PASS |

Gate0 PASS（非 `hcss-ecs-47d5` 且 `/work` 存在）；无 BLOCKED。

## 2. 合前核验（ls-remote 快照）

```text
38be2d3b582a0819629402a6fcaf24a39f3e03de  refs/heads/beta
abb83e3877974feca1725be47e0d0060fc33e690  refs/heads/fix/collect-cron-verify-20261221
38be2d3b582a0819629402a6fcaf24a39f3e03de  refs/heads/fix/merge-bridge-batch-eq-20261221
```

| 源支 | 头 | 与 beta 关系 | 独有内容（`beta...src`） | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/collect-cron-verify-20261221` | `abb83e3` | 非祖先，领先 1 提交（merge-base `93a635c`） | 3 文件 +436：报告、验收脚本第 5 节、只读新鲜度核对脚本 | 有（报告含确切命令与结果；验收脚本真构建/真进程/真 DB） | `git merge-tree --write-tree` rc=0，树 `27f99a2` | **合入**（merge commit） |
| `fix/merge-bridge-batch-eq-20261221` | `38be2d3` | 已祖先（头等于 beta 头） | 无（no-op） | 不适用（已合入） | 不适用 | **no-op，入清理清单** |

## 3. 合并与目标头

```text
$ git checkout -B beta origin/beta          # beta @ 38be2d3
$ git merge --no-edit origin/fix/collect-cron-verify-20261221
Merge made by the 'ort' strategy.
 reports/collect-cron-verify-20261221.md            | 124 +++++++++++
 .../acceptance-collect-cron-solidify-20261220.sh   |  79 ++++++
 scripts/verify-collect-cron-freshness.py           | 233 +++++++++++++++++
 3 files changed, 436 insertions(+)
MERGE_COLLECT_RC=0
```

`fix/merge-bridge-batch-eq-20261221` 已是 beta 祖先，未产生额外合并提交。
合并后 beta 头：`bb464ff7a2bbcb3dbbc9d664ef27e74d7e19ccc6`。

## 4. 冒烟（合后 `bb464ff`，真构建/真进程/真 DB）

模块：collect cron 安装 + 真实 `collect-dash` 一轮 + dash 读侧逐池对账 + 只读新鲜度核对。

确切命令：

```bash
TMPDIR=/tmp/lane-merge-bridge-batch-er-20261221-20261220T214541Z-16224/tmp \
  bash scripts/acceptance-collect-cron-solidify-20261220.sh
```

结果原文（节选，路径为隔离临时目录）：

```text
== build ==
build_rc=0
== 1. cron installer idempotence ==
cron_files=1 sha_after_2=9d515e0... sha_after_3=9d515e0...
PASS: installer is idempotent, dry-run is write-free, and --disable/--uninstall removes only the managed target
== 2. collect-dash reads CN + AI ModelScope leases ==
PASS: collect-dash leases=5 including CN and AI ModelScope
== 3a. dash read-side per-pool reconcile: matching fixture ==
PASS: lease_reconcile ok; colab=2/2 kaggle=1/1 modelscope=2/2
== 3b. dash read-side per-pool reconcile: one legacy colab row missing in DB ==
PASS: mismatch detected per pool (colab legacy=3 db=2), kaggle stays ok
== 4. bridge.db row counts change across real collect passes ==
pass1_leases=5 pass2_leases=6
db_counts={'backends': 0, 'leases': 6, 'sessions': 0, 'events': 0} db_lease_kinds={'colab': 3, 'kaggle': 1, 'modelscope': 2} distinct_lease_ids=6 observations={'components': 0, 'leases': 6, 'sessions': 0, 'events': 0}
PASS: bridge.db absent->5->6 leases; per-kind 3/1/2; no duplicates; observation=6
== 5. read-only freshness verifier: cron source match + bridge.db observations ==
rc=0 {..."cron": {"ok": true, ..., "state": "installed"}, "db": {..., "domains": {..."leases": {..., "status": "ok"}, ...}, "ok": true}, "ok": true}
PASS: cron installed from repo; four domains observed and fresh; read-only sha256 unchanged
stale_rc=1 {... "ok": false}
PASS: stale observations fail with per-domain stale status
missing_rc=1 {... "db": {..., "state": "missing"}, "ok": false}
PASS: missing DB reports no_data, exits 1, and is not created
drift_rc=1 {... "cron": {..., "state": "drift"}, "ok": false}
PASS: drifted cron fails
ALL PASS
EXIT:0
```

`SMOKE_RC=0`，耗时 162s。冒烟综判：**PASS**。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
   38be2d3..bb464ff  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
bb464ff7a2bbcb3dbbc9d664ef27e74d7e19ccc6  refs/heads/beta
```

源支删除尝试（合入后逐支一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/collect-cron-verify-20261221` | `git push origin --delete fix/collect-cron-verify-20261221` | 0 | ` - [deleted]           fix/collect-cron-verify-20261221` | 0 行 |
| `fix/merge-bridge-batch-eq-20261221` | `git push origin --delete fix/merge-bridge-batch-eq-20261221` | 0 | ` - [deleted]           fix/merge-bridge-batch-eq-20261221` | 0 行 |

403 清单：**空**（两支均删除成功）。

本报告推本 lane 分支 `fix/merge-bridge-batch-er-20261221`（基于 beta `bb464ff`）。

## 6. 新问题

无。

`MERGE-BRIDGE-ER-DONE`
