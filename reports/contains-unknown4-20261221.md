# CONTAINS-UNKNOWN4 5800 / 6162 复核报告（2026-12-21）

- 任务分支：`fix/contains-unknown4-20261221`；Marker：`CONTAINS-UNKNOWN4-DONE`
- 仓库：`bridge`（`stickland1101/bridge.git`）
- 性质：**纯调查报告**。不删分支、不合并、不改代码；只推本报告分支。
- 上游来源：`reports/contains-unknown2-5800-6162-20261221.md`（`fix/contains-unknown2-20261221` @ `3c552cff`）以及 `reports/contains-batch-20261220.md`（`fix/contains-batch-20261220` @ `99990f5c`）
- 隔离目录：`/tmp/lane-1e7b6452/`（会话专属；唯一后缀 `repo-contains-unknown4-9efa393d`；未使用共享 `/work/bridge` 改分支）

## 0. Gate0 开工实测头与增量

```text
$ hostname            # 12 位 hex，按规则不单独据此判沙箱
9efa393d72f7
$ ls -la /work        # 目标仓 checkout
bridge  /work/bridge
$ git rev-parse --git-dir
.work/.git
$ df -h / | tail -1   # /dev/root  108G  1.7G  107G   2%
overlay         108G  1.7G  107G   2% /
$ git config --global --list | grep insteadOf
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof=https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof=git@cnb.cool:
$ which cred-git-helper
/usr/local/bin/cred-git-helper
```

| Gate0 项 | 证据 | 结果 |
|---|---|---|
| 控制面 hcss-ecs-47d5 | 当前主机名 `9efa393d72f7`，非 `hcss-ecs-47d5` | PASS |
| `/work` 存在 | `/work/bridge` 存在，目标仓 checkout | PASS |
| broker insteadOf rewrite | github→code.stickland.top 已全局提供 | PASS |
| cred-git-helper | `/usr/local/bin/cred-git-helper` 已存在 | PASS |
| 磁盘 df>=20G | overlay 108G，可用 107G（>=20G） | PASS |
| 12-hex 主机名不单独 | `9efa393d72f7` 不单独作沙箱证明，已正面核 /work | PASS |

| 远端 ls-remote | 命令 | rc | 结果 |
|---|---|---|---|
| bridge | `git ls-remote origin > bridge-lsremote.txt` | rc=0 | allrefs=187，heads=136 |
| bridge 5800/6162 | `git ls-remote origin 'refs/heads/*5800*' 'refs/heads/*6162*'` | rc=0 | 无任何输出（服务端过滤成功，无匹配） |

## 1. 判定法

- 隔离 blobless clone（`--filter=tree:0 --no-checkout`），显式 refspec fetch；祖先判定 `GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor <头> <目标>; echo rc=$?`。
- 源支已删时：从 beta 上的 merge commit 取第二父 `git show -s --format='%p' <merge>` 还原头；或从结算报告中的 ls-remote 原文取头。还原头一律标注来源。
- 代码 diff：`git diff --stat <merge>^1 <merge> -- . ':(exclude)reports'`（该项净入 beta 的代码增量）；已完全在 main 的项给 0。无 merge 记录的项注明“算不了/UNKNOWN”。
- 未合项冲突预判：`git merge-tree --write-tree origin/main <头>` rc（轻量，无 blob）。
- 未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对。
- 禁整读大文件，rg 定位小段读。

## 2. 5800 / 6162 两项

### 2.1 bridge（本 lane 目标仓）

```text
$ git ls-remote origin > bridge-lsremote.txt; echo rc=$?
rc=0
$ grep -E '5800|6162' bridge-lsremote.txt; echo rc=$?
rc=1           # 无任何命中
$ git ls-remote origin 'refs/heads/*5800*' 'refs/heads/*6162*'; echo rc=$?
rc=0           # 服务端过滤成功，无输出
$ git for-each-ref | grep -E '5800|6162'; echo rc=$?
rc=1           # 本地 refs 无命中
```

SHA 前缀消歧：

```text
$ git rev-parse --disambiguate=5800
# 无输出
$ git rev-parse --disambiguate=6162
6162bb27b54791689acb51dcae1cb4640433a359
```

`6162` 命中的是一个 **tree** 对象（`git cat-file -t 6162bb27b54791689acb51dcae1cb4640433a359` = `tree`），不是 commit，也不是分支头；`5800` 无任何对象。

### 2.2 colab-lab（7072 报告归属仓）

```text
$ ( set -a; . /tmp/.colab-lab/cred-broker/lane-colab-lab.env; set +a; \
    git ls-remote https://github.com/stickland1101/colab-lab.git ); echo rc=$?
rc=128
fatal: Authentication failed for 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/colab-lab.git/'
```

该 env 的非敏感元数据：

```text
BRIDGE_CRED_URL=https://code.stickland.top/v1/cred
BRIDGE_CRED_EXPIRES=2026-12-20T18:31:03Z
BRIDGE_CRED_MAX_EXPIRES=2026-12-21T01:31:03Z
BRIDGE_CRED_LANE=lane-cred-colab-lab
BRIDGE_CRED_LEASE=lease-cred-colab-lab-20261216
```

当前时间约 `2026-12-20T21:28Z`，token 已过期；`/work/.colab-lab/workspace-provision.json` 记录 `"state": "expired"`、`"refresh_error": "... declaration_file_missing"`，本机也没有可用的 cred socket。因此**无法枚举 colab-lab 的 heads**，更不能核 `colab beta/main`。

本地没有可替代的 colab 快照：

```text
$ ls -d /work/colab-lab* /work/colab-cleanup31-1248
ls: cannot access '/work/colab-lab*': No such file or directory
ls: cannot access '/work/colab-cleanup31-1248': No such file or directory
```

### 2.3 bridge beta/main 基线

```text
$ git merge-base origin/main origin/beta
f71f9ec29a75352caf2c5e05992c94081064cec1
$ git merge-base --is-ancestor origin/main origin/beta; echo rc=$?
rc=0
$ git merge-base --is-ancestor origin/beta origin/main; echo rc=$?
rc=1
# main=f71f9ec，beta=b029b680，beta ahead main=99，main ahead beta=0
```

即当前 bridge：`main` 是 `beta` 的祖先，`beta` 独有 99 个提交，`main` 无独有提交。

### 2.4 5800 / 6162 分类表

| 项 | 确切支名/头 | 对 bridge beta/main | 对 colab beta/main | 分类 |
|---|---|---|---|---|
| 5800 | 未定位：7072 报告无 slug/头；bridge 全 refs、服务端模式查询、本地 refs、SHA 消歧均无命中 | 无法判（无对象可做 `merge-base`） | 无法判（colab 403 / 认证失败，无本地快照） | **UNKNOWN**，不能归入已合未删/未合有价值/被取代 |
| 6162 | 未定位：同上；`6162` 仅命中 tree `6162bb27`，非 commit/支头 | 无法判（tree 不是分支头） | 无法判（同上） | **UNKNOWN**，不能归入三类 |

## 3. bridge 逐项证据

无可逐项核证：5800 和 6162 均无 slug、无头、无本地 commit 对象，无法做 `merge-base --is-ancestor`，也无法做 `git diff --stat`。

## 4. 结论（供 keeper 入 PLAN）

| 项 | 判定 | 证据头 |
|---|---|---|
| 5800 | **UNKNOWN** | bridge `git ls-remote origin` 全 refs 无匹配；`rev-parse --disambiguate=5800` 无输出；colab `ls-remote` rc=128（token 过期、无 cred socket）；无本地 colab 快照 |
| 6162 | **UNKNOWN** | bridge `git ls-remote origin` 全 refs 无匹配；`rev-parse --disambiguate=6162` 命中 tree `6162bb27`（非 commit/支头）；colab 不可访问（同 5800） |

两项都不能证明对应分支存在，也不能证明不存在；无 merge 候选。继续所需证据仍是：原 lane/账本给出确切 slug 或头 SHA，或恢复 colab-lab 的远端访问后执行 `git ls-remote origin 'refs/heads/*5800*' 'refs/heads/*6162*'`。

## 5. 新问题

无新问题。5800/6162 仍是“无 slug、无头、无本地对象”的既有 UNKNOWN，与含 unknown2 轮结论一致。colab-lab 访问不可用为既知限制，非本轮新增。

## 6. 冒烟

**纯调查报告，无代码修改，故无冒烟。** 也未用 unit/build 代替冒烟。本文所有命令均为只读证据采集（`ls-remote`、`for-each-ref`、`rev-parse`、`cat-file`、`merge-base`、`rev-list`），不构成冒烟。

## 7. 结算

- 5800：**UNKNOWN**（无支名/头；bridge 无命中；colab 不可访问）。
- 6162：**UNKNOWN**（无支名/头；bridge 无命中；colab 不可访问；`6162` 仅为 tree 子串）。
- 无分支被删除，无合并，无代码改动；仅推送本分支 `fix/contains-unknown4-20261221`，不推 `main`/`beta`。
- Marker：`CONTAINS-UNKNOWN4-DONE`
