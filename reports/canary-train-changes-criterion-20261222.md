# canary train_changes 判定准则修复（2026-12-22）

Marker: `CANARY-TRAIN-CHANGES-CRITERION-DONE`

- Task branch: `fix/canary-train-changes-criterion-20261222`
- Baseline: `5b00853fdad984a7f59050650d58a02a8170c3cb`（beta）
- Code checkpoint head: `a2f8ac8f`
- Registry head: `d2537b52`（本文档提交前的远端头）
- 结论: **PASS（准则修复 + 失败夹具红转绿 + 整树 build/vet + registry validator）；生产 canary 实库判定仍为 UNKNOWN（本租约无生产 DB），不是 PASS。**

## 1. Gate0 正面落点

本次会话迁移后重新核验（不是只凭 12 位 hex 主机名）：

```text
hostname=aecc2144cabd                 # != 控制面 hcss-ecs-47d5
/work                                # 存在
/work/bridge                         # git work tree=true
origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
insteadOf: https://github.com/       -> https://code.stickland.top/v1/cred/v1/git/git/github/
           git@github.com:          -> https://code.stickland.top/v1/cred/v1/git/git/github/
df /work: 107G available (2% used)
```

未匿名直连 github.com；凭据由 capability broker / credential helper 提供，未读取、未复制、未入日志/报告/提交。

## 2. 会话迁移与恢复（新问题）

上一 turn 网关错误后租约迁移，原 worktree 丢失。控制面周期快照恢复包在：

```text
/tmp/recovery-080facbf/080facbf/{manifest.json,untracked.txt,work.patch}
```

- `manifest.json`: branch=`fix/canary-train-changes-criterion-20261222`, head=`5b00853`, dirty=true, patch 为脚本的失败夹具改动。
- `untracked.txt`: 空（无未跟踪内容丢失）。
- 恢复方式：在新 worktree（同上分支、同 baseline）上 `git apply work.patch`，再重放已完成的关系核修复；没有强 apply 到 HEAD 不一致的仓库，也没有改写其他工作树。
- 原主仓在迁移后是新的 main 克隆，未在其上做任何修改。

## 3. `train_changes` 引用逐处判定

`rg -n 'train_changes' --hidden --no-ignore -g '!.git'`：

| 位置 | 类型 | 判定 |
|---|---|---|
| `reports/pipeline-wiring-20261222.md:103,105` | 历史报告 | **不动**（不可变历史；本支 `git diff 5b00853 -- reports` 为空） |
| `scripts/acceptance-next-train-20261222.py` | canary 判定准则 | 改为 `changes/trains/pipeline_events` 关系真行核；不再要求 `train_changes` 表 |
| `docs/lifecycle-registry.md` `owner-pipeline-off` 行 | registry 登记面 | 更新证据：关系是 `trains.change_id -> changes.change_id`，历史是 `pipeline_events`，无独立 `train_changes` 表 |

**历史口径说明（2026-12-22 后续 rootfix 修正）**：以上是 `5b00853` 阶段的判定；同日后继提交 `cdc29222`/`6eb0165e` 已新增 v15 `20261222072121_train_changes` 迁移、owner 同事务写入/对账 `train_changes` 真实关联行、canary `pipeline.relations` 读取核对，并在本支 `fix/train-changes-rootfix-20261222` 中把 `train_changes` 恢复为必需表；详见 `reports/train-changes-rootfix-20261222.md`。

## 4. 失败夹具（先红后绿）

新增 `--self-test` 的 Shape C：真实行 `changes/trains/pipeline_events` 都存在，但把
`trains.change_id` 改成不存在的 `chg-missing`。

**修复前**（只有夹具，没有 `pipeline.relations`）：

```text
PASS    pipeline.changes             rows=1 real=1
PASS    pipeline.trains              rows=1 real=1
PASS    pipeline.pipeline_events     rows=1 real=1
...
SUMMARY pass=17 fail=0 unknown=0 overall=PASS rc=0
CHILD_RC=0
SHAPE_C_ORPHAN_RELATION_RC=0
SELFTEST=FAIL acceptance_first_rc=1 real_rows_rc=0 orphan_relation_rc=0
```

仅查表存在/行数会把孤儿关系判成 PASS。

**修复后**：

```text
FAIL    pipeline.relations           orphans trains.change_id=1 pipeline_events.change_id/train_id=0 (relation is trains.change_id -> changes.change_id; train_changes is not a table)
SUMMARY pass=17 fail=1 unknown=0 overall=FAIL rc=1
CHILD_RC=1
SHAPE_C_ORPHAN_RELATION_RC=1
SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0 orphan_relation_rc=1
```

同一 self-test 的有效设计 Shape B（没有 `train_changes` 表）：

```text
PASS    pipeline.relations           changes/trains/pipeline_events linked; orphans=0 (no separate train_changes table)
SUMMARY pass=18 fail=0 unknown=0 overall=PASS rc=0
SHAPE_B_REAL_ROWS_RC=0
```

## 5. 整树门与冒烟（确切命令 + rc）

在 `/work/bridge-canary-train-changes-criterion-20261222`：

```text
$ go build ./...                         GO_BUILD_RC=0
$ go vet ./...                           GO_VET_RC=0
$ go test ./internal/bridgedb            GO_TEST_BRIDGEDB_RC=0
ok  github.com/stickland1101/bridge/internal/bridgedb  5.839s
$ python3 -m py_compile scripts/acceptance-next-train-20261222.py   rc=0
$ python3 scripts/acceptance-next-train-20261222.py --self-test     rc=0
  SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0 orphan_relation_rc=1
$ python3 scripts/validate-lifecycle-registry.py                    rc=0
GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8
```

真实接口冒烟是 `--self-test`：它会构建当前 `./cmd/bridge`，启动真实 child CLI，打开真实迁移后的 SQLite fixture，并跑 owner healthcheck / spawn / zero-writes；不是只跑 unit。

## 6. 登记面清单

| 项目 | 结论 |
|---|---|
| registry 行 | 已更新 `owner-pipeline-off` 行；validator rc=0（GREEN，行数未因本改动变化）。`reconciler-owner-shadow-tick` 行属于 7806，本支不动。 |
| env | 无新增/修改环境变量。 |
| 双写 | 无。canary 只读打开 DB，`zero_writes` 检查 PASS。 |
| 冲突面（7806） | 7806 最终合入 beta 的提交 `72b132dc` 触及 `docs/bridge-unified-db-design.md`、`docs/lifecycle-registry.md`、`internal/bridgedb/pipeline_test.go`。本支触及同文件 `docs/lifecycle-registry.md` 但为不同行（`owner-pipeline-off`，7806 是 `reconciler-owner-shadow-tick`/`disk-retention`），无同 hunk；schema 关系测试以 7806 结论为准，未重复添加。 |
| schema | 无新表/迁移/schema 版本；未引入 `train_changes`。 |

## 7. 全流程节（资源 / 缺失怎么办 / 债务）

| 资源 | 本支触碰 | 缺失时 |
|---|---|---|
| worktree + 分支 | 从 `5b00853` 新建并推送 | checkout 缺失先查 insteadOf，经 broker fetch beta；仍不通则 BLOCKED 零写停 |
| canary 脚本 | `scripts/acceptance-next-train-20261222.py` | 缺失则该判定面无源可修，如实 blocked，不伪造 |
| registry 行 | `docs/lifecycle-registry.md` `owner-pipeline-off` | 行缺失则按现有规则新增并跑 validator；validator 失败不让步 |
| 临时 fixture DB / bridge 二进制 | self-test 在 `/tmp` 创建并构建 | `/tmp` 或 Go 不可用时 self-test 返回 setup rc=2（不是 PASS） |
| 结算报告 | 本文件 | 缺本节/本文件不算 DONE |

债务进 PLAN：

1. **生产 canary 实库未跑**：本租约没有生产 `bridge.db`，`pipeline.relations` 只在 fixture 上证明。keeper 在生产 canary 上运行同一命令；review 2026-12-29。
2. **与 7806 的合批顺序**：7806 的 schema 关系测试已在 beta 的 1248 批，本支基于 `5b00853` 不含它；合并时先纳 7806，不重复实现。review 2026-12-29。
3. **迁移恢复包在 /tmp**：`/tmp/recovery-080facbf/080facbf` 非持久；若需审计请转存。review 2026-12-23。
4. **旧 schema 兼容分类**：若 canary 指到没有 `pipeline_events.change_id/train_id` 的旧库，`pipeline.relations` 会以 SQLite 错误 FAIL；是否应单列 UNKNOWN 留给 schema 版本门统一决定。review 2026-12-29。

## 8. 新问题节

- 会话迁移导致原 worktree 丢失（已从控制面快照恢复；未跟踪内容为空，无代码丢失）。
- 生产 canary 的 `train_changes MISSING` 红项无法在本仓复现为字面代码：仓库内没有该必需表，唯一 tracked 引用是历史报告。因此本支修的是判定准则本身：关系真行核 + 明确不要求 `train_changes`，并用孤儿关系夹具锁住回归。

## 9. 未完成 / UNKNOWN（不是 PASS）

- 生产 canary 最终判定：**UNKNOWN**（无生产 DB；未部署、未合并 main，本 lane 不做）。
- Docker 真部署冒烟：本 lane 不部署，未做。
- 分支已推、marker 已在本文档；`ls-remote` 自核见 lane 完成通知/最终回复。
