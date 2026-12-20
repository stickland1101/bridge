# CONTAINS-BATCH 祖先收口表（contains-batch-20261220）

- 分支：`fix/contains-batch-20261220`；Marker：`CONTAINS-BATCH-DONE`
- 目标：对 2026-12-20 五路调查点名项做可信祖先判定（vs main / vs beta），先于一切新修复。
- 性质：纯调查/判定，无代码冒烟；每项附判定命令原文 + rc 作为冒烟等价证据。
- 隔离目录：`/tmp/lane-contains-28125`（唯一后缀 28125；未使用共享 `/work/bridge` 改分支）。
- Gate0：hostname `39f07d766136`（12 位 hex，不单独作沙箱证明）；正面核 `/work` 存在 → PASS。`df -h`：overlay 108G，可用 106G（>=20G）。
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经既有 insteadOf broker rewrite；未匿名直连，未读取/回显凭据值）。

## 0. 开工实测头与增量

```text
$ git ls-remote origin refs/heads/main refs/heads/beta      # bridge
426434bc2fdb547e970fec41e57c817d85afdb2d	refs/heads/main
85afde470c1b03370da26d46c702261eb87c197e	refs/heads/beta
$ git rev-parse --short origin/main    # 426434b  2026-12-20 11:16:27 +0800
$ git rev-parse --short origin/beta    # 85afde4  2026-12-20 10:01:07 +0000
$ git rev-list --count origin/main..origin/beta
99
$ git rev-list --count origin/beta..origin/main
0
$ git diff --stat origin/main origin/beta -- . ':(exclude)reports'
 68 files changed, 7727 insertions(+), 99 deletions(-)
```

colab-lab（远端本会话 403，见 §5；以下为本地只读快照）：

```text
$ git ls-remote https://github.com/stickland1101/colab-lab.git HEAD
fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/colab-lab.git/': The requested URL returned error: 403
ls_remote_rc=128
main 3442365c 2026-12-20 12:25:52 +0800   # 3442365cf7d16071622ea9a1b4e29a8b9b739968
beta 36fc69a3 2026-12-20 10:10:32 +0000   # 36fc69a3467bbd5863a84a4b51771d03d7dcc667（10:10 fetch 快照，无法核远端）
$ git rev-list --count 3442365c..origin/beta   # 在非 shallow 的 /work/colab-cleanup31-1248 只读算（beta a8755ec 快照）
50
$ git rev-list --count origin/beta..3442365c
0
$ git diff --stat main origin/beta -- . ':(exclude)reports'
 7 files changed, 467 insertions(+), 7 deletions(-)
```

> 注：`/work/colab-lab` 是 shallow（`.git/shallow` = `3442365c`），直接对它跑 `merge-base --is-ancestor X main` 会产生**假 NO**（实测 kaggle 项被误判 rc=1）。colab 的 vs-main 判定一律在非 shallow 的 `/work/colab-cleanup31-1248` 只读执行，目标固定 `3442365c`。

## 1. 判定法

- 隔离 blobless clone（`--filter=tree:0 --no-checkout`），显式 refspec fetch；祖先判定 `GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor <头> <目标>; echo rc=$?`。
- 源支已删时：从 beta 上的 merge commit 取第二父 `git show -s --format='%p' <merge>` 还原头；或从结算报告中的 ls-remote 原文取头。还原头一律标注来源。
- 代码 diff：`git diff --stat <merge>^1 <merge> -- . ':(exclude)reports'`（该项净入 beta 的代码增量）；已完全在 main 的项给 0。无 merge 记录的项注明“算不了/UNKNOWN”。
- 未合项冲突预判：`git merge-tree --write-tree origin/main <头>` rc（轻量，无 blob）。
- 未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对。

## 2. 祖先总表

| 项 | 仓 | 支@头 | vs main | vs beta | 代码 diff（排除 reports） | 下一步 |
|---|---|---|---|---|---|---|
| 6888 relay-detach-integrate | bridge | `fix/relay-detach-integrate-20261220` 源支不存在（已删）；记录头 `998020e`（DA 报告 ls-remote 原文） | NO rc=1 | YES rc=0 | 1 file +113（仅测试 `relay_detach_multi_stream_test.go`） | 合 beta 未提升供 PR（测试守卫，低优先）；DA 记录无 merge 记录需补 |
| 6889 transcript-archive-wiring | bridge | `fix/transcript-archive-wiring-20261220` 源支不存在（已删）；头 `2c70ee6`（merge `d8bffc9` 第二父） | NO rc=1 | YES rc=0 | 5 files +1026 | 合 beta 未提升供 PR |
| 6894 laneq-shadow-wiring | bridge | `fix/laneq-shadow-wiring-20261220` 源支不存在（已删）；头 `5c49eb2`（merge `d2f55c3` 第二父） | NO rc=1 | YES rc=0 | 10 files +953/−2 | 合 beta 未提升供 PR |
| 6925 = 6994 collect-cron | bridge | 定一支：`fix/collect-cron-solidify-20261220` 源支不存在（已删）；头 `5b087b4`（merge `2d31875` 第二父） | NO rc=1 | YES rc=0 | 8 files +106/−1 | 定一支（两号同支，6994 与 6925 重复）后合 beta 未提升供 PR |
| 6957 dash-collect | bridge | `fix/dash-collect-readside-verify-20261220` 源支不存在（已删）；头 `81627b7`（merge `db4c419` 第二父） | NO rc=1 | YES rc=0 | 2 files +29/−1 | 合 beta 未提升供 PR（部署镜像 426434b 不含） |
| 6958 relay-streamdrop | bridge | `fix/relay-streamdrop-rootcause-20261220` 源支不存在（已删）；头 `8760405`（merge `ae333b0` 第二父） | NO rc=1 | YES rc=0 | 净合入 delta 0（代码此前已入 beta，见 §3.6） | no-op（已在 beta），随 beta 整体提升；如需回测先提升 |
| 6985 = 6943 telemetry-rotation | bridge | 源支不存在；头 `f305d35`（直接提交，父=`426434b`） | NO rc=1 | YES rc=0 | 2 files +736 | 合 beta 未提升供 PR；6943 与 6985 同路径同提交，判同一项 |
| 6900 spawn-fatal-failover-all | bridge | `fix/spawn-fatal-failover-all-20261220` 源支不存在（合后删）；头 `4ce8d69` | YES rc=0 | YES rc=0 | 0（已在 main；PR#47 本身 4 files +860） | 已部署待回测 |
| 6893 kaggle-push | colab | 源支不存在；相关头 `ed4611f6`（kaggle fix）+ `54315c69`（明确记录 6893 的 smoke） | YES rc=0 | YES rc=0 | 0（已在 main） | 已部署待回测；HOLD 记录已过期，建议关 HOLD |
| 6923 kaggle-push-smoke | colab | 源支 `fix/kaggle-push-smoke-20261220` 不存在；头 `54315c69`（/ `3d23654e` merge） | YES rc=0 | YES rc=0 | 0（已在 main） | 已部署待回测；6926 BL 声称合入属实 |
| 7004 units-backtest-fix | colab | 源支不存在；merge `86130d3d`，代码头 `556537ca` | NO rc=1 | YES rc=0 | 1 file +266（测试） | 合 beta 未提升供 PR；7009 BY 声称只对 beta 成立 |
| 5800 / 6162 相关支 | colab | 未定位（refs/commit msg 均无） | UNKNOWN | UNKNOWN | 算不了 | UNKNOWN：需 colab 远端访问恢复后 `ls-remote` 核支名 |

## 3. bridge 逐项证据

头来源统一命令（还原 merge 第二父）：

```text
$ git show -s --format='%p' d8bffc9   # f9a0d1b 2c70ee6
$ git show -s --format='%p' d2f55c3   # fa41069 5c49eb2
$ git show -s --format='%p' 2d31875   # 2d0a935 5b087b4
$ git show -s --format='%p' db4c419   # ae333b0 81627b7
$ git show -s --format='%p' ae333b0   # ea15eae 8760405
```

### 3.1 6888 `relay-detach-integrate-20261220`

```text
$ git ls-remote origin 'refs/heads/*relay-detach-integrate*' | wc -l
0                                  # 源支不存在（已删/未推）
$ git merge-base --is-ancestor 998020e origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor 998020e origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree origin/main 998020e >/dev/null; echo rc=$?
rc=0
$ git diff --stat 998020e^ 998020e -- . ':(exclude)reports'
 internal/relay/relay_detach_multi_stream_test.go | 113 +++++++++++++++++++++++
 1 file changed, 113 insertions(+)
```

判定：头 `998020e` 在 beta、不在 main；DA 结算报告（`reports/merge-bridge-batch-da-20261220.md` @776ce07）记录该支以 fast-forward 入 beta（beta 头由 `f9a0d1b` 变 `998020e`），但无 merge commit，故“声称合入无记录”属实=记录缺失而非未合。生产侧 detach drain 修复 `c1f9349` 同时是 main/beta 祖先（rc=0/0）。冲突预判：merge-tree rc=0（干净）。

### 3.2 6889 `transcript-archive-wiring-20261220`

```text
$ git ls-remote origin 'refs/heads/*transcript-archive-wiring*' | wc -l
0                                  # 源支不存在（已删/未推）
$ git merge-base --is-ancestor 2c70ee6 origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor 2c70ee6 origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree origin/main 2c70ee6 >/dev/null; echo rc=$?
rc=0
$ git diff --stat d8bffc9^1 d8bffc9 -- . ':(exclude)reports'
 cmd/bridge/main.go                         |   3 +
 cmd/bridge/transcript.go                   | 708 +++++++++++++++++++++++++++++
 cmd/bridge/transcript_test.go              | 224 +++++++++
 deploy/cron/bridge-transcript-archive.cron |  20 +
 docs/transcript-archive.md                 |  71 +++
 5 files changed, 1026 insertions(+)
```

判定：真实代码在 beta、不在 main；未合 main 待提升。

### 3.3 6894 `laneq-shadow-wiring-20261220`

```text
$ git ls-remote origin 'refs/heads/*laneq-shadow-wiring*' | wc -l
0                                  # 源支不存在（已删/未推）
$ git merge-base --is-ancestor 5c49eb2 origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor 5c49eb2 origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree origin/main 5c49eb2 >/dev/null; echo rc=$?
rc=0
$ git diff --stat d2f55c3^1 d2f55c3 -- . ':(exclude)reports'
 10 files changed, 953 insertions(+), 2 deletions(-)
```

判定：在 beta、不在 main；未合 main 待提升。

### 3.4 6925 / 6994 collect-cron（定一支）

```text
$ git ls-remote origin 'refs/heads/*collect-cron*' | wc -l
0                                  # 源支不存在（已删/未推）
$ git merge-base --is-ancestor 5b087b4 origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor 5b087b4 origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree origin/main 5b087b4 >/dev/null; echo rc=$?
rc=0
$ git diff --stat 2d31875^1 2d31875 -- . ':(exclude)reports'
 8 files changed, 106 insertions(+), 1 deletion(-)
```

判定：两号指向同一支 `fix/collect-cron-solidify-20261220` @`5b087b4`（merge `2d31875`，结算 `98b3368` 同时列 DM/telemetry/collect-cron/cleanup31）。**定一支：保留该支，6925 与 6994 合并为一个工作项**。在 beta、不在 main。

### 3.5 6957 dash-collect

```text
$ git ls-remote origin 'refs/heads/*dash-collect-readside*' | wc -l
0                                  # 源支不存在（已删/未推）
$ git merge-base --is-ancestor 81627b7 origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor 81627b7 origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree origin/main 81627b7 >/dev/null; echo rc=$?
rc=0
$ git diff --stat db4c419^1 db4c419 -- . ':(exclude)reports'
 internal/dash/unified_sources.go      |  8 +++++++-
 internal/dash/unified_sources_test.go | 22 ++++++++++++++++++++++
 2 files changed, 29 insertions(+), 1 deletion(-)
```

判定：在 beta、不在 main。线上镜像头 `426434b`（main，11:16）早于本项，**必未部署**；包含性只能判到 beta。

### 3.6 6958 relay-streamdrop

```text
$ git ls-remote origin 'refs/heads/*relay-streamdrop-rootcause*' | wc -l
0                                  # 源支不存在（已删/未推）
$ git merge-base --is-ancestor 8760405 origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor 8760405 origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree origin/main 8760405 >/dev/null; echo rc=$?
rc=0
$ git diff --stat ae333b0^1 ae333b0 -- . ':(exclude)reports'
                                   # 空：净代码 delta=0，分支内容此前已入 beta
```

判定：头在 beta、不在 main；merge `ae333b0` 净代码增量为 0（重复/已合内容），判“代码等价在内(beta)”。必未部署（beta 未部署）。

### 3.7 6985 telemetry-rotation / 6943 executor-telemetry

```text
$ git ls-remote origin 'refs/heads/*telemetry-rotation*' | wc -l
0                                  # 源支不存在（已删/未推）
$ git merge-base --is-ancestor f305d35 origin/main; echo rc=$?
rc=1
$ git merge-base --is-ancestor f305d35 origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree origin/main f305d35 >/dev/null; echo rc=$?
rc=0
$ git show -s --format='%h %p %s' f305d35
f305d35 426434b EXECUTOR-TELEMETRY-ROTATION-DONE: add JSONL size/age rotation for executor telemetry
$ git diff --stat f305d35^ f305d35 -- . ':(exclude)reports'
 internal/telemetry/rotation.go      | 368 ++++++++++++++++++++++++++++++++++
 internal/telemetry/rotation_test.go | 368 ++++++++++++++++++++++++++++++++++
 2 files changed, 736 insertions(+)
```

判定：`f305d35` 父即 main 头 `426434b`，直接在 beta 线上提交（无源支/无 merge 记录）→ 在 beta、不在 main。6943 与 6985 指向同一路径同一提交，**判同一项**。必未部署。

### 3.8 6900 spawn-fatal-failover-all

```text
$ git ls-remote origin 'refs/heads/*spawn-fatal-failover*' | wc -l
0                                  # 源支不存在（合后删）
$ git merge-base --is-ancestor 4ce8d69 origin/main; echo rc=$?
rc=0
$ git merge-base --is-ancestor 4ce8d69 origin/beta; echo rc=$?
rc=0
$ git diff --stat 426434b^1 426434b -- . ':(exclude)reports'
 cmd/acp-remote/main.go                             | 129 ++++++++
 cmd/acp-remote/spawn_breaker.go                    | 364 +++++++++++++++++++++
 ...acceptance-spawn-fatal-failover-all-20261220.sh |  50 +++
 .../spawn503_fixture_test.go.fixture               | 317 ++++++++++++++++++
 4 files changed, 860 insertions(+)
```

判定：`4ce8d69` 同时是 main/beta 祖先；PR#47（`426434b`）已合 main，main 又是 beta 祖先（`git merge-base --is-ancestor origin/main origin/beta` rc=0）→ main 与 beta 都含。已部署待回测。

## 4. colab-lab 逐项证据

远端定位命令（本会话 403，无法 ls-remote）：

```text
$ git ls-remote https://github.com/stickland1101/colab-lab.git HEAD
fatal: unable to access '...colab-lab.git/': The requested URL returned error: 403
ls_remote_rc=128
```

vs-main 判定在非 shallow 的 `/work/colab-cleanup31-1248`（只读；目标固定 `3442365c`）：

### 4.1 6893 kaggle-push（复核 HOLD）

```text
$ git merge-base --is-ancestor ed4611f6 3442365c; echo rc=$?
rc=0
$ git merge-base --is-ancestor ed4611f6 origin/beta; echo rc=$?   # 该 clone beta=a8755ec 快照
rc=0
```

判定：`ed4611f6 fix(kaggle): ship bootstrap template and surface missing-file paths` 已是 main 祖先（也即 beta 祖先，因 main 是 beta 祖先：`git rev-list --count origin/beta..3442365c` = 0）。**HOLD 记录与代码事实不符**，代码已在 main/beta。源支已删，`ed4611f6` 为相关头而非可证的确切 tip。

### 4.2 6923 kaggle-push-smoke（6926 BL 声称合入 UNKNOWN）

```text
$ git merge-base --is-ancestor 54315c69 3442365c; echo rc=$?
rc=0
$ git merge-base --is-ancestor 54315c69 origin/beta; echo rc=$?
rc=0
$ git merge-base --is-ancestor 3d23654e 3442365c; echo rc=$?
rc=0
```

判定：`54315c69 smoke(kaggle): record push path controller round on 6893` 与 `3d23654e Merge ... fix/kaggle-push-smoke-20261220` 均是 main 祖先 → BL 声称属实（且已进 main）。

### 4.3 7004 units-backtest-fix（7009 BY 声称合，无头记录）

```text
$ git merge-base --is-ancestor 86130d3d 3442365c; echo rc=$?
rc=1
$ git merge-base --is-ancestor 86130d3d origin/beta; echo rc=$?
rc=0
$ git merge-base --is-ancestor 556537ca 3442365c; echo rc=$?
rc=1
$ git merge-base --is-ancestor 556537ca origin/beta; echo rc=$?
rc=0
$ git merge-tree --write-tree 3442365c 86130d3d >/dev/null; echo rc=$?
rc=0
$ git diff --stat 86130d3d^1 86130d3d -- . ':(exclude)reports'
 tests/test_executor_units_backtest_20261215.py | 266 +++++++++++++++++++++++++
 1 file changed, 266 insertions(+)
```

判定：在 beta、不在 main。BY 的“已合”只对 beta 成立；未合 main 待提升。冲突预判 merge-tree rc=0。

### 4.4 5800 / 6162 相关支

```text
$ git for-each-ref | grep -E '5800|6162'; echo rc=$?
rc=1
$ git log --all --oneline --grep='5800'   # 无输出
$ git log --all --oneline --grep='6162'   # 无输出
$ git grep -l -E '5800|6162' origin/beta -- reports
origin/beta:reports/executor-prod-verify-20261215.md
origin/beta:reports/hibernate-suspend-ttl-merge-20261202.md
```

判定：refs/提交信息均无 5800/6162 支；两份报告命中经查为无关（`090b6162...` 等哈希子串/旧日期文本），不能证明支存在。**UNKNOWN**：需 colab 远端访问恢复后 `git ls-remote origin 'refs/heads/*5800*' 'refs/heads/*6162*'`，或由知道原支名的人给出确切 slug。

## 5. UNKNOWN 清单

| 项 | 未知点 | 已查过 | 谁需查什么 |
|---|---|---|---|
| 5800 / 6162 | 支是否存在、头、与 3442365 关系 | colab-lab + cleanup31 全部 refs、commit msg、beta reports 文本 | colab 远端访问责任人恢复凭据后 ls-remote；或原 lane 提供支名/头 |
| 6893 | 源支确切 tip（已删） | kaggle 相关提交、merge 记录 | 无需阻塞：相关提交已在 main；如要精确 tip 查 lane 结算原文 |
| 6958 | 分支自身完整代码 diff（净 merge delta=0） | merge delta、tip 祖先 | 无需阻塞：beta 已含等价代码；若要逐文件证据查更早 stream-drop merge |

## 6. 新问题

1. **colab-lab broker 403**：本会话对 `stickland1101/colab-lab.git` 的 ls-remote/clone 均 403（bridge 正常）。导致 colab beta 只能取本地 10:10 快照 `36fc69a3`，无法核远端最新头。
2. **/work/colab-lab 是 shallow（graft=`3442365c`）**：直接 `merge-base --is-ancestor X main` 对 kaggle 项给出假 NO（实测 rc=1，全历史 clone 为 rc=0）。后续 lane 必须在全历史 clone 判定，或显式处理 shallow 边界。
3. **源支先删后记**：6888/6889/6894/6925/6957/6958 等源支均已不存在，头只能从 merge 第二父或结算报告考古。结算应强制记录“源支名@头”。
4. **6888 DA 结算无 merge 记录**：该支是 fast-forward 入 beta（beta 头变 `998020e`），没有 merge commit；报告与分支记录脱节。
5. **6958 重复合入**：`ae333b0` 净代码 delta=0，内容此前已在 beta；分支清理应标 no-op，避免重复结算。
6. **`f305d35` 直接提交在 beta**：父为 main 头 `426434b`，无源支/无 merge，绕过支线流程；需确认是否有意。

## 7. 结论

- bridge：8 项中 7 项仅在 beta（6888/6889/6894/6925=6994/6957/6958/6985=6943），1 项（6900）main+beta 均在。main 已是 beta 祖先，故所有 main 项必在 beta。
- colab：6893/6923 已在 main（HOLD 过期）；7004 仅 beta；5800/6162 UNKNOWN。
- 无一项处于“既不在 main 也不在 beta”的状态；未定位项均为源支删除或 colab 403 所致。

CONTAINS-BATCH-DONE
新头：本报告提交（`fix/contains-batch-20261220` tip；push 后哈希见 lane_notify）
