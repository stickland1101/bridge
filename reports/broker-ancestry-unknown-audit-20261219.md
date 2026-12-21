# broker ancestry/update-delete 残留 UNKNOWN 三头 + 6205 删支根治审计（2026-12-19）

- Lane: `lane-broker-ancestry`
- Branch: `fix/broker-ancestry-unknown-audit-20261219`
- Marker: `BROKER-ANCESTRY-UNKNOWN-AUDIT-DONE`
- 性质: 纯审计报告；无代码改动，无冒烟（见末节）。
- 结论: `a598ac0`、`6e16ead`、`33ecfc3` 与 6205 的 `b3415ea` 全部已是
  `origin/beta` 和 `origin/main` 的祖先。没有待合头，也没有废弃头。
  三个仍存在的 `fix/*` 源支可由 keeper/有权限者删除；本 lane 未删除任何远端分支。
- 时点: 2026-12-18T20:07Z 左右开始，`beta` 在审计期间仍在前进（见下），
  本文所有结论均用固定 SHA 复核过祖先关系，不以“当前 head 名字”代替对象。

## 1. Gate0 与隔离环境

- `hostname` = `553cc7e3d152`（12 位 hex；按规则不单独作为沙箱证明）。
- `/work` 存在且可写，`/work/bridge` checkout 存在，`git remote -v` 的 origin 为
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （broker/capability 通路；未直连 GitHub，未猜 URL）。
- `df -h /work`：overlay 108G，可用约 106G（>20G 门）。
- `git config --get-regexp insteadOf` 已存在 GitHub/CNB 到 broker 的 rewrite；
  本次隔离 clone 直接使用上述 broker origin URL，不依赖 rewrite。
- 隔离全量 clone：`/work/bridge-broker-ancestry-1797624101`
  （`git clone --no-checkout <broker-origin>`；`git rev-parse --is-shallow-repository`
  = `false`）。祖先判定全部在本地对象上执行，未使用 partial clone/lazy fetch。

## 2. 现场 refs 与部署态

审计开始与结束之间 `beta` 前进了 10 个提交，说明它是移动目标：

| 时点 | beta | main |
| --- | --- | --- |
| 初次 `ls-remote` | `7c64fdefa6ae1afa10019d1ece7f78cf813e7be8` | `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` |
| 写报告前再次 fetch/复核 | `f096a22fde5f6cc8f1510e2e261dee8c53bcecc9` | `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` |

`beta` 与 `main` 当前**互不为祖先**：

```
$ git rev-list --left-right --count origin/beta...origin/main
21	22
$ git merge-base origin/beta origin/main
b9a5a8d88174b85485e80ffb2959cf1d2df5c82a
$ git merge-base --is-ancestor origin/beta origin/main; echo $?
1
$ git merge-base --is-ancestor origin/main origin/beta; echo $?
1
```

部署态（本执行端可实测的部分）：

```
$ bridge version
bridge 4c29f40
$ readlink -f /proc/21346/exe
/usr/local/bin/bridge
$ ps -o lstart= -p 21346
Fri Dec 18 19:29:56 2026
$ git merge-base --is-ancestor 4c29f4071923f937ac4be9c7ca7b4feb0636055c origin/beta; echo $?
0
$ git merge-base --is-ancestor 4c29f4071923f937ac4be9c7ca7b4feb0636055c origin/main; echo $?
0
```

即：正在跑的 executor `bridge serve` 是 `4c29f40`，它是 beta/main 的共同祖先，
但落后 `origin/beta` 302 个提交、落后 `origin/main` 303 个提交。**当前
beta tip 和 main tip 都没有部署在本执行端。** 控制面（`hcss-ecs-47d5`）的部署
版本无法从本执行端证明，标 **UNKNOWN（不猜）**。

## 3. 逐头结论

“独有提交”分两栏：相对 beta/main 的差集（祖先则为 0），以及该分支当时引入的提交。

| Head | 当前 ref | beta/main 祖先 | 相对 beta/main 独有 | 分支引入提交 | 合入点 | 与 6205 (`b3415ea`) | 建议 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `a598ac0` | `fix/broker-ancestry-update-delete-v2-20261216`（仍存在） | 是/是 | 0 | 2：`6020efe` 代码，`a598ac0` 报告 | `b07822c`（MERGE-BRIDGE-BETA-251503） | 是 `b3415ea` 的祖先；反向否 | PLAN 可勾“已合”；源支可删 |
| `6e16ead` | 无 ref 指向（分支归属 **UNKNOWN**，不猜） | 是/是 | 0 | 1：仅 docs，新增 `reports/lane-mergebridge251503-20261216.md` | 直接落在 beta first-parent（非合并引入） | 是 `b3415ea` 的祖先；反向否 | 历史 beta tip，已合；PLAN 可勾；无分支可删 |
| `33ecfc3` | `fix/broker-delete-branch-probe-v4-20261216`（仍存在） | 是/是 | 0 | 3：`07f91cb`、`868dc7c` 探针，`33ecfc3` 报告 | `439c465`（MERGE-BRIDGE39-1948-DONE） | 是 `b3415ea` 的祖先；反向否 | PLAN 可勾“已合”；源支可删 |
| `b3415ea`（6205） | `fix/merge-delete-branch-root-20261218`（仍存在） | 是/是 | 0 | 2：`00fdc40` 代码根治，`b3415ea` 结算报告 | `4da99a2`（merge into beta） | 自身；是三头后代 | 根治已合 beta+main；PLAN 可勾；源支可删；无需再改代码 |

补充：`6e16ead` 是单父 docs 提交，位于 beta first-parent 上：

```
$ git log -1 --format='%H %P %s' 6e16ead457da40a27a541b982a3b862889f232da
6e16ead457da40a27a541b982a3b862889f232da 5b872d633cfe08e0df9607dacb9c40f4acfc35c7 docs: record MERGE-BRIDGE-BETA-251503-DONE settlement report
$ git rev-list --first-parent origin/beta | grep -q 6e16ead457da40a27a541b982a3b862889f232da; echo $?
0
```

它是当时 beta 的 tip（2026-12-16 07:20:44 UTC），不是现在某个分支的 tip。
没有证据把它归到某个已删分支，因此该项按 **UNKNOWN** 记录，不猜分支名。

## 4. 证据命令原文（关键段）

### 4.1 祖先关系（对固定 SHA，两个目标都测）

```
$ for c in a598ac0541d284fbc22a547b344649e14d26b9ea 6e16ead457da40a27a541b982a3b862889f232da \
           33ecfc3c3155cb589913e2c5df1f901be42095a0 b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370; do
    for t in origin/beta origin/main; do
      git merge-base --is-ancestor $c $t && echo "$c ANCESTOR $t YES" || echo "$c ANCESTOR $t NO"
    done
  done
a598ac0541d284fbc22a547b344649e14d26b9ea ANCESTOR origin/beta YES
a598ac0541d284fbc22a547b344649e14d26b9ea ANCESTOR origin/main YES
6e16ead457da40a27a541b982a3b862889f232da ANCESTOR origin/beta YES
6e16ead457da40a27a541b982a3b862889f232da ANCESTOR origin/main YES
33ecfc3c3155cb589913e2c5df1f901be42095a0 ANCESTOR origin/beta YES
33ecfc3c3155cb589913e2c5df1f901be42095a0 ANCESTOR origin/main YES
b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370 ANCESTOR origin/beta YES
b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370 ANCESTOR origin/main YES

$ git rev-list --count origin/beta..a598ac0541d284fbc22a547b344649e14d26b9ea
0
$ git rev-list --count origin/main..a598ac0541d284fbc22a547b344649e14d26b9ea
0
```

（`6e16ead`、`33ecfc3`、`b3415ea` 的 `origin/beta..` 与 `origin/main..` 计数同为 0，
即不存在“相对 beta/main 的独有提交”。）

### 4.2 源支 tip 与合入提交

```
$ git log --all --merges --format='%H %P %s' | grep a598ac0541d284fbc22a547b344649e14d26b9ea
b07822cdb0a7c79bc8d8f3fc7105ccb4225a8e89 26d1896992f834fdec67334b1e26eaedfadc4ad7 a598ac0541d284fbc22a547b344649e14d26b9ea Merge fix/broker-ancestry-update-delete-v2-20261216 into beta (MERGE-BRIDGE-BETA-251503)

$ git log --all --merges --format='%H %P %s' | grep 33ecfc3c3155cb589913e2c5df1f901be42095a0
439c4659519b8213b0f2dbfb60cd5718a0d7528d 205dea99a01a07d17871f7871a1c060d11f8a8eb 33ecfc3c3155cb589913e2c5df1f901be42095a0 Merge fix/broker-delete-branch-probe-v4-20261216 into beta (MERGE-BRIDGE39-1948-DONE)

$ git log -1 --format='%H %P %s' 4da99a27818dc28cf0e4c63e328fde8c885b415f
4da99a27818dc28cf0e4c63e328fde8c885b415f 5decf0ccbc7b4863cb30096991280e171be71f92 b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370 Merge remote-tracking branch 'refs/remotes/origin/fix/merge-delete-branch-root-20261218' into beta
```

这三个合入提交均经 `git merge-base --is-ancestor` 复核为 `origin/beta` 和
`origin/main` 的祖先（exit 0）。

### 4.3 分支当时引入的提交

```
$ git log --reverse --format='%h %ci %s' f90ea98..a598ac0
6020efe 2026-12-16 07:06:17 +0000 fix(credbroker): push-options pack offset and bundle-plane merged-source delete
a598ac0 2026-12-16 07:06:55 +0000 docs: broker ancestry update-delete v2 settlement report

$ git log --reverse --format='%h %ci %s' 651ddf4..33ecfc3
07f91cb 2026-12-16 10:17:24 +0000 probe: broker ancestry capability update/delete (v4)
868dc7c 2026-12-16 10:17:59 +0000 probe: second push update attempt (v4)
33ecfc3 2026-12-16 10:28:14 +0000 probe: broker delete/update root-cause report (BROKER-DELETE-PROBE-V4-1803-DONE)
```

### 4.4 6205 根治

- 分支 `fix/merge-delete-branch-root-20261218`，tip `b3415ea`，含 2 个提交：
  `00fdc40`（`fix(credbroker): permit beta-merged source branch cleanup via static gate and ancestry proof`）
  与 `b3415ea`（结算报告）。
- 报告 `reports/merge-delete-branch-root-20261218.md` 记录的根因：`fcf4b56` 把删除
  额外绑定到显式 `Grant.Delete`，而常规 lane capability 不带 `Delete=true`，
  所以 live ancestry 已证明 merged 时仍在静态门返回 `delete-denied`/403；
  `00fdc40` 改为保留 `fix/*`/`feat/*`、保护模式、`push`/`ref_allow`/`ref_deny`
  与 live ancestry 证明，不再要求 `Grant.Delete`。
- 合入链：`b3415ea` → `4da99a2`（beta）→ 后续进入 main。当前 `b3415ea`
  同时是 `origin/beta` 与 `origin/main` 的祖先。

### 4.5 6205 两份报告口径差异的解释

- `reports/merge-bridge-batch-ai-20261218.md`：6205 当时 `NOT_ANCESTOR`，随后普通
  merge 成功，合并提交 `4da99a2`，源支保留。
- `reports/merge-bridge-batch-aj-20261219.md`：6205 `ANCESTOR`，no-op，仅记录。

两者不矛盾：前者是合入前/合入时快照，后者在 `4da99a2` 之后复核。当前实测
`b3415ea` 是 beta/main 祖先，支持后者的最终状态。

## 5. New issues

1. **beta/main 已分叉**：`origin/beta` = `f096a22`（相对 main 独有 21 个提交），
   `origin/main` = `7d80b3e`（相对 beta 独有 22 个提交），merge-base =
   `b9a5a8d`。二者互不为祖先。影响：不能把 “promote beta → main” 当成
   fast-forward/reset；需显式 merge 集成并重验。建议 keeper/提升 lane 明确
   目标分支与合并方向后再部署。
2. **部署落后**：执行端运行 `bridge 4c29f40`，落后 beta 302、main 303 个提交，
   两个当前 tip 都未部署。若 PLAN 认为“当前 beta/main 已部署”，该假设不成立；
   控制面部署版本本端不可见，标 UNKNOWN。
3. **broker ancestry/update-delete 族未发现新的代码缺口**：四个对象都已合入，
   本次没有需要改代码的单机制缺口，故未做代码修改。

## 6. 冒烟

纯报告，无代码改动，无冒烟（不适用）。未把 unit/build/vet 当作冒烟。
