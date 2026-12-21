# CONTAINS-UNKNOWN3 收口：5800/6162 UNKNOWN + bridge beta/main 祖先关系（2026-12-21）

- 任务分支：`fix/contains-unknown3-20261221`
- Marker：`CONTAINS-UNKNOWN3-DONE`
- 仓库：`bridge`（`stickland1101/bridge.git`）
- 性质：**纯调查报告**。不删分支、不合并、不改代码；只推本报告分支。
- 上游：`reports/contains-batch-20261220.md`（7072，`fix/contains-batch-20261220` @ `99990f5c`）、
  `reports/contains-unknown-5800-6162-20261221.md`（上一轮核实，已随 EF 批合入 `beta`）、
  `reports/contains-unknown2-5800-6162-20261221.md`（`fix/contains-unknown2-20261221` @ `3c552cf`）。

## 1. Gate0

| 项 | 实测证据 | 结果 |
|---|---|---|
| hostname | `dcf20ac9dd9d`（12 位 hex；**不是** `hcss-ecs-47d5`，按规则也不单独据此判沙箱） | 需继续正面核 /work |
| `/work` | `drwxr-xr-x root root /work` 存在且可写 | PASS |
| 目标仓 checkout | `git -C /work/bridge rev-parse --show-toplevel` = `/work/bridge`，HEAD = `d7847e4` | PASS |
| 磁盘 | `overlay 108G 4.0G 104G 4% /`（可用 104G） | PASS（>20G） |
| 隔离目录 | `/work/bridge-contains-unknown3-1797797662-18620`（本分支唯一后缀；复制租约仓，未用共享 checkout 改分支） | PASS |
| broker rewrite | `url.https://code.stickland.top/.../github/.insteadof https://github.com/`（另有 `git@github.com:`、CNB 两条） | PASS |
| credential helper | `credential.helper !cred-git-helper`；`/usr/local/bin/cred-git-helper` 存在且可执行 | PASS |

会话临时目录：`/tmp/contains-unknown3-1797797911-23662`（唯一后缀，证据文件放此处）。

## 2. 方法与范围

- 远端取证：对 bridge origin 做完整 `git ls-remote`（只读），并在服务端做支名模式过滤。
- 本地对象：隔离目录从租约仓 `/work/bridge` 复制；用 broker origin 显式 `git fetch --unshallow origin`
  取得 `main` 全历史，再显式 fetch `beta`、`fix/contains-unknown2-20261221`、
  `fix/contains-batch-20261220`。`git rev-parse --is-shallow-repository` = `false`。
- 未使用 partial clone / lazy fetch：没有 `--filter`，比较时对象均在本地；也没有为 132 个 head
  全量拉对象（避免“全量取回”）。
- 祖先结论一律钉在固定 SHA 上，不用“当前分支名”代替对象；`beta` 是移动目标（见 §3）。

## 3. bridge beta/main 祖先关系（固定 SHA）

```text
$ git ls-remote origin refs/heads/beta refs/heads/main
554b1f5d1347518a547a88dc6674b6a2831f76dc	refs/heads/beta
d7847e40723a06cfa32e2fc6a07ec839c2d4918e	refs/heads/main

$ git rev-parse origin/beta origin/main
554b1f5d1347518a547a88dc6674b6a2831f76dc
d7847e40723a06cfa32e2fc6a07ec839c2d4918e

$ git merge-base origin/main origin/beta
d7847e40723a06cfa32e2fc6a07ec839c2d4918e
$ git merge-base --is-ancestor origin/main origin/beta; echo rc=$?
rc=0
$ git merge-base --is-ancestor origin/beta origin/main; echo rc=$?
rc=1
$ git rev-list --left-right --count origin/beta...origin/main
75	0
$ git rev-list --count origin/main; git rev-list --count origin/beta
2158
2233
```

**结论：`main`（`d7847e4`）是 `beta`（`554b1f5`）的祖先；`beta` 领先 75 个提交，`main` 独有 0 个。**
两者不是分叉关系，`beta` 是 `main` 的严格后继。

移动目标记录：上一轮报告在 `beta` = `c4f502e` 时测得领先 66；本轮首测 `ls-remote` 为 `edb5ab2`，
随后固定为 `554b1f5` 并以此计算。`beta` 在调查期间继续前进，但方向结论（main 祖先、beta 领先、main 独有 0）
在所有观测点一致。

## 4. 5800 / 6162 两项

### 4.1 已知来源

7072 报告只有一行记录，且**没有给出 slug、分支头或 PR 号**：

```text
| 5800 / 6162 相关支 | colab | 未定位（refs/commit msg 均无） | UNKNOWN | UNKNOWN | 算不了 | UNKNOWN：需 colab 远端访问恢复后 `ls-remote` 核支名 |
```

### 4.2 bridge 侧重核（本轮）

完整 `ls-remote`：`allrefs=182`，其中 `heads=132`、`pull=43`（PR 号最大仅 **48**）、`tags=6`。
因此 5800/6162 不可能是 bridge 的 PR 号。

```text
$ grep -nE '5800|6162' lsremote_all.txt; echo rc=$?
rc=1

$ git ls-remote origin 'refs/heads/*5800*' 'refs/heads/*6162*' 'refs/*/*5800*' 'refs/*/*6162*'
# 服务端过滤 rc=0，无输出

$ git for-each-ref --format='%(refname) %(objectname)' | grep -E '5800|6162'; echo rc=$?
rc=1

$ git log --all --oneline --regexp-ignore-case --grep='5800\|6162'
3c552cf report(contains): re-verify 5800/6162 UNKNOWN, colab access blocked 20261221
11e7dd6 Merge remote-tracking branch 'origin/fix/contains-unknown-5800-6162-20261221' into fix/merge-bridge-batch-ef-20261221
3b0ed23 report(contains): verify 5800/6162 UNKNOWN evidence 20261221
```

三条提交信息命中都是**上一轮调查自身**（报告支/合并），不是 5800/6162 目标支。

SHA 前缀消歧（本地对象）：

```text
$ git rev-parse --disambiguate=5800
# 无输出
$ git rev-parse --disambiguate=6162
6162bb27b54791689acb51dcae1cb4640433a359
$ git cat-file -t 6162bb27b54791689acb51dcae1cb4640433a359
tree
```

`6162` 命中的是一个 **tree**（main 历史中 `reports/` 目录的树；`git log --all --find-object=6162bb27`
可追到多个 docs 提交），不是 commit，也不是分支头；`5800` 无任何对象。

`beta`/`main` 报告文本内搜索 `5800|6162`：除本次调查自身的报告外，只剩
`reports/hibernate-suspend-ttl-merge-20261202.md` 中的哈希子串 `090b61620a...`，与支名无关。

### 4.3 colab-lab 侧

本会话仍无法枚举 colab-lab 远端 refs，且按任务规则不直连 GitHub 重试认证：

- `/work/.colab-lab/workspace-provision.json`：`colab-lab` 状态 `failed`、`reason=auth_or_403`，
  capability `state=expired`、`refresh_error=...declaration_file_missing`。
- `/tmp/.colab-lab/cred-broker/lane-colab-lab.env`：`BRIDGE_CRED_EXPIRES=2026-12-20T18:31:03Z`
  （当前约 `2026-12-20T20:18Z`，已过期），无可用 socket/declaration 可续租。
- `/work/colab-lab*` 本地 checkout/快照不存在；只有 `/work/.colab-lab` 配置目录。

### 4.4 分类

| 项 | 确切支名/头 | 对 bridge beta/main | 对 colab beta/main | 分类 |
|---|---|---|---|---|
| 5800 | 未定位：7072 无 slug/头；本轮 bridge 全 refs、服务端模式、本地 refs、提交信息、SHA 消歧均无命中 | 无法判（无对象） | 无法判（colab 凭据过期，无本地快照） | **UNKNOWN** |
| 6162 | 未定位：同上；`6162` 仅为 tree 前缀，非 commit/支头 | 无法判（tree 不是分支头） | 无法判（同上） | **UNKNOWN** |

**结论：两项既不能证明对应分支存在，也不能证明不存在；无 merge 候选。**
解开的条件仍是：原始 lane/账本给出确切 slug 或头 SHA，或恢复 colab-lab 远端访问后执行
`git ls-remote origin 'refs/heads/*5800*' 'refs/heads/*6162*'`。

## 5. 新问题

- **无新增独立问题。** 既有阻塞继续存在：colab-lab 凭据过期且不可续租，无法完成 colab 侧判定。
- `beta` 是移动目标；本报告所有祖先结论已钉在 `554b1f5` / `d7847e4`。

## 6. 冒烟

**纯调查报告，无代码修改，故无冒烟。** 未用 unit/build 代替冒烟；本文命令均为只读证据采集
（`ls-remote`、`for-each-ref`、`rev-parse`、`merge-base`、`rev-list`、`cat-file`）。

## 7. 结算

- 5800：**UNKNOWN**（无 slug/头；bridge 无命中；colab 不可访问）。
- 6162：**UNKNOWN**（无 slug/头；bridge 无命中；`6162` 仅为 tree 前缀；colab 不可访问）。
- bridge `beta`/`main`：`main` 是 `beta` 的祖先（`d7847e4` → `554b1f5`），`beta` 领先 75，`main` 独有 0。
- 无分支删除、无合并、无代码改动；只推送本分支，不推 `main`/`beta`。
- Marker：`CONTAINS-UNKNOWN3-DONE`
