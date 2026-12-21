# Bridge merge lane DI 结算（merge-bridge-batch-dg / dh -> beta）

- Lane：`fix/merge-bridge-batch-di-20261220`；Marker：`MERGE-BRIDGE-BATCH-DI-DONE`
- 任务：`ls-remote` 核 bridge `beta` 头；逐支核已结算报告支
  `fix/merge-bridge-batch-dg-20261220`（6972）、`fix/merge-bridge-batch-dh-20261220`（6973）
  的头/祖先/冒烟节。已祖先 no-op 入清理清单；未合干净的逐个合 `beta` 且只 push 一次；
  合后在 `beta` 头真跑关键包测试与二进制/CLI 冒烟；源支删除尝试（403 如实记清单）。
- 隔离目录：`/work/bridge-merge-di-1318`（唯一后缀，独立 clone，未共享既有 checkout）
- 会话临时目录：`/tmp/bridge-merge-di-1318`
  （`TMPDIR`/`GOCACHE`/`GOPATH`/构建产物/日志均落此）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （`url.…insteadOf` 将 `github.com`/`cnb.cool` 重写至 broker `code.stickland.top`；
  `credential.helper=!cred-git-helper`；未匿名直连 GitHub，凭据未入日志/报告）
- 日期：2026-12-20（UTC）

## 0. Gate0

| 条件 | 实测 | 结论 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE` 存在；`hostname`=`ee8bfec42f3f`（12 位 hex 仅作记录，不单独证明沙箱） | PASS |
| workdir 是 git 仓 | `/work/bridge`：`git rev-parse --show-toplevel` = `/work/bridge` | PASS |
| remote 经 insteadOf 指向 broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*insteadOf'` 含 github/cnb 的 https 与 ssh -> broker | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 **106G**（≥20G） | PASS |

Gate0 PASS；无 BLOCKED，未走绕行 clone。

## 1. 合前核验（ls-remote 快照）

```text
c2c03be8056a7d542992dea688e783736af87632  refs/heads/beta
40f3f0b4e861ffd8bebd183b5c26f117831f6535  refs/heads/fix/merge-bridge-batch-dh-20261220
# fix/merge-bridge-batch-dg-20261220：0 行（不存在）
```

| 报告支 | 头 | 与合前 beta(`c2c03be`) 关系 | 冒烟节 | 处置 |
|---|---|---|---|---|
| `fix/merge-bridge-batch-dg-20261220`（6972） | **不存在**（`ls-remote` 0 行） | 无 head 可比；其报告对应的 `fix/branch-cleanup30` 合并提交 `ff9633f` 为 beta 祖先（`git merge-base --is-ancestor ff9633f beta` rc=0） | 报告节：纯报告/审计 lane；`go test ./internal/sessionclient ./internal/sched ./internal/lanequeue ./internal/dash ./internal/credbroker -count=1` 全 rc=0；`bridge dash` 真启动 + `/api/state` HTTP 200 | **no-op，入清理清单**（无分支可合/可删） |
| `fix/merge-bridge-batch-dh-20261220`（6973） | `40f3f0b` | 非祖先（`--is-ancestor` rc=1）；`beta...dh` 仅 `reports/merge-bridge-batch-dh-20261220.md`（+157）；`merge-tree --write-tree` rc=0 | 报告节：相关 5 包全绿 rc=0；真 relay/serve 冒烟 PASS；dash 真启动 `/api/state` HTTP=200 | **干净合入（fast-forward）** |

`dg` 的远端 ref 缺失，但其报告所述 CLEANUP30 工作已在 `beta` 历史（`ff9633f`）；
无可合 head，按已祖先 no-op 处理并列入清理清单。`dh` 无冲突，无需跳过。

## 2. 合并

```text
$ git merge --no-edit origin/fix/merge-bridge-batch-dh-20261220
Updating c2c03be..40f3f0b
Fast-forward
 reports/merge-bridge-batch-dh-20261220.md | 157 ++++++++++++++++++++++++++++++
 1 file changed, 157 insertions(+)
 create mode 100644 reports/merge-bridge-batch-dh-20261220.md
MERGE_DH_RC=0
```

合后本地 `beta` = `40f3f0b`（`git log --oneline -1`）。

## 3. 测试与冒烟（最终 beta `40f3f0b`）

测试（`TMPDIR`/`GOCACHE`/`GOPATH` 落会话临时目录）：

```text
$ go test ./internal/dash ./internal/dashcollect ./internal/bridgedb ./internal/relay \
    ./internal/sessionclient ./internal/sched ./internal/lanequeue ./internal/credbroker \
    ./cmd/bridge -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/dash          52.920s
ok  github.com/stickland1101/bridge/internal/dashcollect    5.743s
ok  github.com/stickland1101/bridge/internal/bridgedb      18.240s
ok  github.com/stickland1101/bridge/internal/relay          5.232s
ok  github.com/stickland1101/bridge/internal/sessionclient 19.539s
ok  github.com/stickland1101/bridge/internal/sched          8.070s
ok  github.com/stickland1101/bridge/internal/lanequeue     54.786s
ok  github.com/stickland1101/bridge/internal/credbroker   459.798s
ok  github.com/stickland1101/bridge/cmd/bridge            185.679s
GO_TEST_FINAL_RC=0
```

二进制/CLI 冒烟：

| 模块 | 确切命令 | 结果原文 | 判定 |
|---|---|---|---|
| 主二进制 | `go build -trimpath -o $TMPD/bridge ./cmd/bridge` | `GO_BUILD2_RC=0 ELAPSED=251s`（冷缓存首次 1201s 超时中止，重试成功） | PASS |
| CLI 入口 | `./bridge --help` | `BRIDGE_HELP_RC=0`（输出用法/子命令清单） | PASS |
| CLI 实调用 | `./bridge status` | `BRIDGE_STATUS_RC=0`；`no backend config found: …/backends.json` / `status: no backends configured …` | PASS |
| CLI 实调用 | `./bridge db migrate -db $TMPD/smoke-bridge.db` | `DB_MIGRATE_RC=0`；`migrated: …/smoke-bridge.db` / `schema: 8 (binary 8)` / `status: ok` | PASS |

冒烟综判：**PASS**（真构建 + 真启动 CLI 入口 + 真迁移临时 SQLite；均为实际调用，不只 unit/build）。
本次合并仅新增 `reports/` 文件，无源码模块改动；上述关键包测试仍全绿。

## 4. push 与源支删除

`beta` 实际更新成功仅一次：

```text
$ git push origin beta
   c2c03be..40f3f0b  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
40f3f0b4e861ffd8bebd183b5c26f117831f6535  refs/heads/beta
```

源支删除（合入后一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---:|---|---|
| `fix/merge-bridge-batch-dh-20261220` | `git push origin --delete fix/merge-bridge-batch-dh-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-dh-20261220` | 0 行 |
| `fix/merge-bridge-batch-dg-20261220` | 未执行（分支本就不存在） | — | `ls-remote` 0 行 | 0 行 |

**403 清单：无。**

## 5. 新问题

无。`dg` 报告支缺失已按其底层提交 `ff9633f` 是 beta 祖先的事实处理为 no-op，
未发现需要修复的新缺陷，未触发 `lane_notify blocked`。

## 6. 推送本分支

本报告提交在 `fix/merge-bridge-batch-di-20261220`（基于最终 `beta` `40f3f0b`），
并推送该分支；`beta` 不再二次推送。

`MERGE-BRIDGE-BATCH-DI-DONE`
