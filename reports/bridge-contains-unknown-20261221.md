# BRIDGE-CONTAINS-UNKNOWN 5800/6162 收口报告（2026-12-21）

- 任务分支：`fix/bridge-contains-unknown-20261221`
- Marker：`BRIDGE-CONTAINS-UNKNOWN-DONE`
- 仓库：`bridge`
- 性质：纯调查报告；不改代码、不删分支、不合并；只推送本报告分支。
- 隔离目录：bridge `/tmp/contains-closeout-20261221-005838-28761`，colab-lab `/tmp/contains-closeout-colab-*`（唯一后缀，未使用共享 checkout 做否定结论）。

## 1 Gate0

| 项 | 观测 | 结论 |
|---|---|---|
| hostname | `bc0f764fe060`（12 hex） | 未命中 `hcss-ecs-47d5`；12 hex 本身不作为沙箱证明 |
| `/work/<repo>/.git` | `/work/bridge/.git` 存在 | pass |
| 磁盘 | `df` overlay 108G，约 105G 可用 | > 20G，可做轻量工作 |
| broker rewrite | `url.*.insteadOf`：github/git@github/cnb.cool → `code.stickland.top` | 已验证 |
| credential helper | `credential.helper=!cred-git-helper` | 已验证 |

## 2 当前基线（钉 SHA，观测时间 2026-12-21T01:10:50Z）

| repo | main | beta | merge-base | main-only | beta-only | 关系 |
|---|---|---|---|---|---|---|
| bridge | `f3d96344f2c4161f9efa5454f066d4bbc948657c` | `a303cae9c9fd90c36df05ac8e4e1506ed9095620` | `f71f9ec29a75352caf2c5e05992c94081064cec1` | 2 | 152 | 分叉，互不为祖先 |
| colab-lab | `d1fe1e090bff83540d22a0e8b74f3a7de00e20c5` | `bbf718915bde25ce2277a671b785761b18acaea1` | `1d2dd155d91a8ab73a9d7883bd2e8268afb384cb` | 1 | 5 | 分叉，互不为祖先 |

证据：

```
$ git merge-base --is-ancestor origin/main origin/beta; echo rc=$?
rc=1
$ git merge-base --is-ancestor origin/beta origin/main; echo rc=$?
rc=1
$ git rev-list --left-right --count origin/beta...origin/main
152	2      # bridge
5	1        # colab-lab
```

bridge main-only：`f3d9634 Merge pull request #50 ...`、`1bd5bd4 fix(spawn-probe): ...`。
colab main-only：`d1fe1e0 Merge pull request #15 from stickland1101/beta`。

> 注意：bridge beta 在本次调查期间从 `6a15fbbd` 移动到 `a303cae`。以上是观测时刻的钉值；旧报告的 pin 不能当作当前值。

## 3 5800/6162 定位证据

### 3.1 refs（全量，非仅 heads）

| repo | all refs | heads | pull | tags | `grep -E '5800|6162'` | pull max |
|---|---:|---:|---:|---:|---|---:|
| bridge | 192 | 140 | 45 | 6 | rc=1（无匹配） | 50 |
| colab-lab | 45 | 29 | 15 | 0 | rc=1（无匹配） | 15 |

```
$ git ls-remote origin 'refs/heads/*5800*' 'refs/heads/*6162*'
# 无输出；rc=0（服务端过滤，仅证明无匹配 heads）
$ git for-each-ref | grep -E '5800|6162'
# bridge: rc=1；colab-lab: rc=1
```

两仓库 advertised `refs/pull` 的最大编号分别为 50（bridge）和 15（colab-lab），因此 5800/6162 也不是当前 advertised 的 PR ref。

### 3.2 commit / object

```
$ git rev-parse --disambiguate=5800
# bridge: 无输出；colab-lab: 无输出
$ git rev-parse --disambiguate=6162
# bridge: 6162bb27b54791689acb51dcae1cb4640433a359  (type=tree，不是 commit)
# colab-lab: 无输出
```

完整可达历史的 commit message 搜索：

```
$ git log --all --oneline --regexp-ignore-case --grep='5800\|6162'
# bridge: 只命中 5800/6162 调查本身的历史报告提交
#         e28c225, e01181e, 3c552cf, 11e7dd6, 3b0ed23
# colab-lab: 无输出
```

colab-lab 使用带 lane 凭据的完整（blobless）clone 搜索，可达提交数 main=1392、beta=1396；bridge 完整历史 main=2164、beta=2312。没有依赖 `/work/colab-lab` 的 shallow checkout 做否定结论。

## 4 分类表

| item | 可定位对象 | bridge main `f3d9634` | bridge beta `a303cae` | colab main `d1fe1e0` | colab beta `bbf7189` | 分类 |
|---|---|---|---|---|---|---|
| 5800 | 无 ref / commit / object | not-present | not-present | not-present | not-present | **not-present（git 层）**；身份语义 UNKNOWN |
| 6162 | 无 ref / commit；bridge 仅有 tree `6162bb27` | not-present | not-present | not-present | not-present | **not-present（git 层）**；身份语义 UNKNOWN |

说明：

- `not-present` 指在观测时刻两仓库的 advertised refs 与完整可达历史中没有可定位的 branch/commit/PR 对象；这不等同于证明历史上从未有过已删除的分支。
- 因为没有 commit/head，`ancestry` 与 `code-equivalent` 均无法评估，不能记为 PASS。
- 若 5800/6162 是外部 PLAN/账本 ID 而不是 git 标识，则仓库侧证据只能支持 not-present，ID 到具体工作项的映射仍是 UNKNOWN；需要 PLAN 原文才能进一步判定。

## 5 Smoke

纯调查报告，无代码修改，无 smoke（不适用）。

## 6 结算

- 5800：not-present（bridge + colab-lab，四个当前头均无可定位对象）；身份语义 UNKNOWN。
- 6162：not-present（同上；bridge 仅存在 tree `6162bb27`，非 commit）。
- 当前基线：bridge main `f3d9634` / beta `a303cae`；colab-lab main `d1fe1e0` / beta `bbf7189`（2026-12-21T01:10:50Z）。
- 分支：`fix/bridge-contains-unknown-20261221`；分支头：本报告提交（push 后 SHA 见 `lane_notify`）。
- `BRIDGE-CONTAINS-UNKNOWN-DONE`
