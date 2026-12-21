# CONTAINS-BATCH-CLOSEOUT 批量收口报告（2026-12-21）

- 分支：`fix/contains-batch-closeout-20261221`；Marker：`CONTAINS-BATCH-CLOSEOUT-DONE`
- 仓库：`bridge`（`stickland1101/bridge.git`）
- 性质：**纯调查报告**（无代码修改，故无冒烟；见 §9）
- 上游：`7072@99990f5c` = `reports/contains-batch-20261220.md`（`fix/contains-batch-20261220`）
- 隔离目录：`/work/bridge-contains-closeout-7426`；会话目录：`/tmp/lane-contains-closeout/`
- 凭据：既有 broker `insteadOf` rewrite；未回显任何凭据值。colab-lab 访问时仅 source `/tmp/.colab-lab/cred-broker/lane-colab-lab.env`，不打印 token。

## 0. Gate0 开工实测

```text
$ hostname
2980f6b9feef
$ ls -d /work
/work
$ df -h /work | tail -1
overlay         108G  1.6G  107G   2% /
$ git config --global --list | grep insteadOf
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof=https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof=git@cnb.cool:
```

| Gate0 项 | 证据 | 结果 |
|---|---|---|
| 控制面 `hcss-ecs-47d5` | 执行主机名 `2980f6b9feef`，非控制面；12-hex 不单独作沙箱证明，已正面核 `/work` | PASS |
| `/work` 存在 | `/work` 存在，隔离 clone 在 `/work/bridge-contains-closeout-7426` | PASS |
| broker insteadOf | github/cnb rewrite 已在全局配置 | PASS |
| 磁盘 >=20G | overlay 108G，可用 107G | PASS |

## 1. 判定法

- 隔离目录做**完整 clone**（`git clone --no-single-branch`，非 blobless/非 shallow），祖先判定全部用本地对象：`GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor <头> <目标>; echo rc=$?`（rc=0 = YES，rc=1 = NO）。
- 支是否存在用 `git ls-remote`；对象是否存在用 `git cat-file -e` / `git rev-parse --disambiguate`。
- 未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对；未整读大文件，只在 reports 中用 `git grep`/`rg` 定位小段。
- 头来源：源支已删时用 merge commit 第二父 `git show -s --format='%p' <merge>` 或上游报告原文还原，并在表中标注。

## 2. 当前基线（本 lane 实测）

```text
bridge: main=f3d96344  beta=09bff671
        main..beta=166  beta..main=0
        git merge-base --is-ancestor origin/main origin/beta; rc=0
colab:  main=d1fe1e0  beta=ea42bfb  merge-base=1d2dd15
        main..beta=11  beta..main=1
```

- bridge：`main` 是 `beta` 严格祖先（整提的前置条件成立）；`beta` 独有 166 个提交。
- colab-lab：`main` 独有 1 个提交 `d1fe1e0 Merge pull request #15 from stickland1101/beta`；`beta` 独有 11 个提交（kaggle verify 系列及 batch merge）。两者已分叉（见 §8）。

## 3. 7072 清单逐项总表

| 项 | 仓 | 头（来源） | 源支现状 | vs main | vs beta | 判定 | 动作 |
|---|---|---|---|---|---|---|---|
| 6888 relay-detach-integrate | bridge | `998020e`（DA 报告 ls-remote 原文） | 已删 | YES rc=0 | YES rc=0 | 已合（main+beta） | 无 |
| 6889 transcript-archive-wiring | bridge | `2c70ee6`（merge `d8bffc9` 第二父） | 已删 | YES rc=0 | YES rc=0 | 已合 | 无 |
| 6894 laneq-shadow-wiring | bridge | `5c49eb2`（merge `d2f55c3` 第二父） | 已删 | YES rc=0 | YES rc=0 | 已合 | 无 |
| 6925 = 6994 collect-cron | bridge | `5b087b4`（merge `2d31875` 第二父） | 已删 | YES rc=0 | YES rc=0 | 已合（两号同支） | 无 |
| 6957 dash-collect | bridge | `81627b7`（merge `db4c419` 第二父） | 已删 | YES rc=0 | YES rc=0 | 已合 | 无 |
| 6958 relay-streamdrop | bridge | `8760405`（merge `ae333b0` 第二父） | 已删 | YES rc=0 | YES rc=0 | 已合（净 delta=0） | 无 |
| 6985 = 6943 telemetry-rotation | bridge | `f305d35`（直接提交，父=旧 main `426434b`） | 无源支 | YES rc=0 | YES rc=0 | 已合（两号同提交） | 无 |
| 6900 spawn-fatal-failover-all | bridge | `4ce8d69`（PR#47 merge `426434b` 第二父） | 已删 | YES rc=0 | YES rc=0 | 已合 | 无 |
| 6893 kaggle-push | colab | `ed4611f6` | 已删 | YES rc=0 | YES rc=0 | 已合（HOLD 已过期） | 无 |
| 6923 kaggle-push-smoke | colab | `54315c69` / merge `3d23654e` | 已删 | YES rc=0 | YES rc=0 | 已合 | 无 |
| 7004 units-backtest-fix | colab | `86130d3d` / 代码 `556537ca` | 已删 | YES rc=0 | YES rc=0 | 已合 | 无 |
| 5800 / 6162 | colab? | 无 slug、无头 | 不存在 | 无法判 | 无法判 | **无 git 身份；身份 UNKNOWN；操作上按被取代/无待办跟踪**（§6） | 无可合 |
| 7072 报告支自身 | bridge | `99990f5` | `fix/contains-batch-20261220` 仍在 | NO rc=1 | NO rc=1 | **被取代**（后续 contains 报告已在 beta） | 不单独繁殖/不合 |

## 4. bridge 逐项证据

完整 clone 内执行；`main=f3d96344`，`beta=09bff671`。

```text
### bridge obj=f3d96344 main=f3d96344 beta=09bff671
-- 6888 998020e
998020e2 2026-12-20 test(relay): guard multi-stream backend-removed drain; settle 6359 superseded
commit
main rc=0
beta rc=0
-- 6889 2c70ee6
2c70ee61 2026-12-19 docs(reports): settle transcript archive wiring lane
commit
main rc=0
beta rc=0
-- 6894 5c49eb2
5c49eb2d 2026-12-19 laneq: wire isolated shadow owner seed and smoke
commit
main rc=0
beta rc=0
-- 6925=6994 5b087b4
5b087b46 2026-12-20 fix(dash): run collect-dash ticker in dash process (60s/50s)
commit
main rc=0
beta rc=0
-- 6957 81627b7
81627b77 2026-12-20 docs(reports): dash collect readside verification 20261220
commit
main rc=0
beta rc=0
-- 6958 8760405
87604052 2026-12-20 docs(report): relay STREAM-DROP rootcause same-criteria retest PASS (RELAY-STREAMDROP-ROOTCAUSE-DONE)
commit
main rc=0
beta rc=0
-- 6985=6943 f305d35
f305d351 2026-12-20 EXECUTOR-TELEMETRY-ROTATION-DONE: add JSONL size/age rotation for executor telemetry
commit
main rc=0
beta rc=0
-- 6900 4ce8d69
4ce8d698 2026-12-20 docs(reports): spawn fatal failover all settlement 20261220
commit
main rc=0
beta rc=0
```

6900 额外证据（PR#47 关系）：

```text
$ git show -s --format='%p' 4ce8d69
839b21a8
$ git show -s --format='%p' 426434b
b2ae06c2 4ce8d698
$ git branch -r --contains 4ce8d69 | grep -E 'origin/(main|beta)$'
  origin/beta
  origin/main
```

源支查询（全部为 0）：

```text
fix/relay-detach-integrate-20261220 remote_count=0
fix/transcript-archive-wiring-20261220 remote_count=0
fix/laneq-shadow-wiring-20261220 remote_count=0
fix/collect-cron-solidify-20261220 remote_count=0
fix/dash-collect-readside-verify-20261220 remote_count=0
fix/relay-streamdrop-rootcause-20261220 remote_count=0
fix/telemetry-rotation-20261220 remote_count=0
fix/spawn-fatal-failover-all-20261220 remote_count=0
```

## 5. colab-lab 逐项证据

完整 clone；`main=d1fe1e0`，`beta=ea42bfb`，`merge-base=1d2dd15`。

```text
### colab main=d1fe1e0 beta=ea42bfb merge-base=1d2dd15
-- 6893 ed4611f6
ed4611f 2026-12-19 fix(kaggle): ship bootstrap template and surface missing-file paths
commit
main rc=0
beta rc=0
-- 6923 54315c69
54315c6 2026-12-20 smoke(kaggle): record push path controller round on 6893
commit
main rc=0
beta rc=0
-- 6923merge 3d23654e
3d23654 2026-12-20 Merge remote-tracking branch 'origin/fix/kaggle-push-smoke-20261220' into merge-colab-bl-202612200156-21835
commit
main rc=0
beta rc=0
-- 7004 86130d3d
86130d3 2026-12-20 merge: fix/executor-units-backtest-fix-20261220 into beta (batch BY)
commit
main rc=0
beta rc=0
-- 7004code 556537ca
556537c 2026-12-20 test(executor): adapt units backtest to _persist_evidence_line tuple return
commit
main rc=0
beta rc=0
```

源支查询（全部为 0）：

```text
fix/kaggle-push-20261220 remote_count=0
fix/kaggle-push-smoke-20261220 remote_count=0
fix/executor-units-backtest-fix-20261220 remote_count=0
```

## 6. 5800 / 6162 UNKNOWN 判定

7072 报告只有编号，没有 slug/头。本轮在**可访问的五个仓库**上做了 ls-remote + 本地对象核查。

bridge（完整 clone，2548 个可达提交；远端 198 refs = HEAD + 146 heads + 45 pulls + 6 tags）：

```text
$ git ls-remote origin | grep -E "5800|6162"; echo rc=$?
rc=1
$ git rev-parse --disambiguate=5800
rc=0                  # 无输出
$ git rev-parse --disambiguate=6162
6162bb27b54791689acb51dcae1cb4640433a359
rc=0
$ git cat-file -t 6162bb27b54791689acb51dcae1cb4640433a359
tree                  # 只是 tree，不是 commit/支头
```

colab-lab（完整 clone，1431 个可达提交；远端 44 refs = HEAD + 28 heads + 15 pulls）：

```text
$ set -a; . /tmp/.colab-lab/cred-broker/lane-colab-lab.env; set +a   # 不打印凭据值
$ git ls-remote origin | grep -E "5800|6162"; echo rc=$?
rc=1
$ git ls-remote origin | wc -l
44
$ git for-each-ref | grep -E "5800|6162"; echo rc=$?
rc=1
$ git rev-parse --disambiguate=5800
rc=0                  # 无输出
$ git rev-parse --disambiguate=6162
rc=0                  # 无输出
$ git log --all --format=%s | grep -E "5800|6162"; echo rc=$?
rc=1                  # 无提交信息命中（含 %H 时只会命中哈希子串）
```

其余仓库 ls-remote 无命中：

```text
newapi    82 refs  grep_rc=1
okx      267 refs  grep_rc=1
one-agent 41 refs  grep_rc=1
```

**判定**：

- 5800/6162 在 bridge、colab-lab、newapi、okx、one-agent 均**不是**存在的分支、PR ref 或 commit 前缀（6162 在 bridge 仅命中一个 tree）。
- 因此无法归入“已合未删”或“未合有价值”：没有对象可做 `merge-base`，也没有可合分支。
- 它们的身份只能是仓库外的 PLAN/账本编号。按操作口径记为**被取代/无待办**（7072 之后已有 5 份 contains 复核报告在 beta，均未找到对应 git 对象）；**身份仍是 UNKNOWN**，拿到 PLAN 的 slug/头后应重开核验，不能据此断言原工作已合或未合。

## 7. 可合 beta 候选与动作

- 7072 清单中可安全合入 beta 的候选：**0**（全部已是 main+beta 祖先）。
- 冲突跳过：**0**。
- 7072 报告支自身 `99990f5`：

```text
$ git merge-base --is-ancestor 99990f5 origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor 99990f5 origin/beta; echo rc=$?
rc=1
$ git cat-file -e origin/beta:reports/contains-batch-20261220.md; echo rc=$?
fatal: path 'reports/contains-batch-20261220.md' does not exist in 'origin/beta'
rc=128
$ git merge-tree --write-tree origin/beta 99990f5 >/dev/null; echo rc=$?
rc=0
```

  merge-tree 虽干净，但该支只含一份报告，且 beta 已有更晚的 `contains-unknown*`、`bridge-contains-unknown`、`contains-watermark-verify` 等报告，结论已被覆盖 → 判**被取代**，按“报告支不单独繁殖”不合并。
- 本轮**未推 beta、未推 main**；只推本报告分支。

## 8. 新问题

1. **colab-lab 403 是凭据上下文问题，不是仓库不可达**：不 source `lane-colab-lab.env` 时 `git ls-remote` 403；source 后可正常枚举 44 refs。此前多轮把“colab 不可访问”当成既知限制，实际应先加载该 env。后续 lane 访问 colab-lab 请统一 source，且不要打印 token。
2. **colab-lab main/beta 已分叉**：`main=d1fe1e0`（merge #15）不在 `beta=ea42bfb` 内；`beta` 另有 11 个提交。不要再假设 colab 的 `main` 是 `beta` 祖先；判定用 `merge-base=1d2dd15`，晋升时需显式合并。
3. **5800/6162 是无 git 身份的外部编号**：五仓全查仍无 slug/头/commit；继续按分支调查只会重复消耗。需要 PLAN/账本给出映射，或按 not-present 关闭。
4. **7072 报告支仍在远端且未合**：`fix/contains-batch-20261220@99990f5` 已被后续报告取代，属清理候选（本 lane 不删支）。

## 9. 冒烟

**纯调查报告，无代码修改，故无冒烟。** 未用 unit/build 代替冒烟。§4–§7 的 `ls-remote`、`merge-base`、`cat-file`、`merge-tree` 均为只读证据命令，不构成冒烟。

## 10. 结算

- 6900：`4ce8d69` 已是 main+beta 祖先（PR#47 第二父），**已合**，无动作。
- 5800/6162：五仓 not-present，**身份 UNKNOWN**；操作上按**被取代/无待办**跟踪，无可合分支。
- 7072 清单其余项：全部已合入 main+beta；源支已删。
- 合并 0 个分支，冲突 0 个；未推 beta，未直推 main；只推 `fix/contains-batch-closeout-20261221`。
- Marker：`CONTAINS-BATCH-CLOSEOUT-DONE`
