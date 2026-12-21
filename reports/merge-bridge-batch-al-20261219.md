# Bridge beta 合批 AL（2026-12-19）

- Lane：`fix/merge-bridge-batch-al-20261219`
- Marker：`MERGE-BRIDGE-BATCH-AL-DONE`
- 合入目标：`beta`
- 结论：**本批 0 支合入**。`6245` 不满足任务内容条件跳过；`6241` 与 beta 冲突按规则跳过；`6243` 按任务要求本批不合。beta 代码面未变，仅追加本结算报告。

## Gate0 与隔离环境

- `hostname`：`4aa7a25eaa56`（12 位 hex 仅作事实记录，不单独作为沙箱证明；非控制面 `hcss-ecs-47d5`）。
- `/work/bridge` 存在且为真实 git 仓（`git rev-parse --show-toplevel` = `/work/bridge`），因此 Gate0 的 BLOCKED 条件不成立。
- 磁盘：`df -h /work /tmp` 可用约 `103G`（>= 20G 门槛）。
- 隔离目录：会话专属 `/tmp/lane-MERGE-BRIDGE-BATCH-AL-20261219-31968/`（唯一后缀），隔离 clone 为 `.../repo`；未改动共享 checkout `/work/bridge`。
- `git config --global --get-regexp insteadof` 实测含 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/`（以及 `git@github.com:`、cnb 两项）；隔离 clone 走 broker URL，未匿名直连私仓。

## 逐支核对（ls-remote 实测头）

推送前实测：

```
f73a18cc2dd2804a1c4dcd3cfab8445a73b41961	refs/heads/beta
5aa2352b6e6bf48eb5d91f8e720e3fbcacebbc5c	refs/heads/fix/channel-health-failover-20261219
baefcd429c59cbe93547280b0df4cafd12de8c7a	refs/heads/fix/cred-secrets-unified-db-20261219
```

（任务称 beta 约 `35d965a`；实测 `f73a18c`，`35d965a` 为其父提交，以 ls-remote 为准。）

| 批次 | 源支 | 远端 SHA | 祖先核对 | 独有提交 | 冒烟节查收 | 冲突预判 | 处理 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 6241 | `fix/cred-secrets-unified-db-20261219` | `baefcd429c59cbe93547280b0df4cafd12de8c7a` | NOT_ANCESTOR（merge-base `b4ce142`） | 10（本支自有 2：`15f4dfd`、`baefcd4`；另 8 为 main 线共享提交，beta 未含） | 有：报告 §6 真进程 broker+dash+临时 DB，`SMOKE_RESULT PASS`/`rc=0` | **冲突**：`git merge-tree --write-tree` rc=1，3 文件 | **跳过，未合入，未强解** |
| 6245 | `fix/channel-health-failover-20261219` | `5aa2352b6e6bf48eb5d91f8e720e3fbcacebbc5c` | NOT_ANCESTOR（merge-base `b4ce142`） | 10（本支自有 2：`d5c11e4`、`5aa2352`） | 有（报告「冒烟」节） | 2 文件冲突（辅助证据） | **跳过**：任务要求的内容条件不满足 |
| 6243 | 未给定分支名 | - | - | - | - | - | 按任务：冲突支本批不合（待 DS 语义 rebase） |

### 6241 冲突明细

`git merge-tree --write-tree --name-only beta origin/fix/cred-secrets-unified-db-20261219`（rc=1）与一次 `git merge --no-commit --no-ff` 试验均报：

```
CONFLICT (content): Merge conflict in cmd/acp-remote/migrate.go
CONFLICT (content): Merge conflict in cmd/acp-remote/migrate_preserve_source.go
CONFLICT (content): Merge conflict in cmd/bridge/dash.go
```

已 `git merge --abort`；按「冲突跳过报告不强解」未做人工、`-X ours` 或 cherry-pick 强解。注：`migrate.go`、`migrate_preserve_source.go` 的冲突来自该支携带的 main 线共享提交与 beta 现行实现的差异；`dash.go` 冲突块同时覆盖本支自有改动与 beta 新字段。

### 6245 内容条件核对

要求：`STABLE_MODEL/TEMP_MODEL` 双变量定版（401/402 连 1 转移、429/503 连 2、链 `subq > openrouter/free > TEMP_MODEL`、未 PASS 不入、-1214 代码拒绝）。实测该头 **不含**：

- `internal/channelhealth/config.go` 仅有 `TEMP_MODEL`（默认通道与链 `DS->subq->TEMP_MODEL`、`TEMP_MODEL->subq->DS`、`subq->TEMP_MODEL->DS`），无 `STABLE_MODEL`，无 `openrouter/free`。
- 在 `internal/channelhealth/*.go`、`cmd/bridge/channelhealth.go`、测试、`test/channel_health_smoke.sh`、报告中定向 grep `STABLE_MODEL`/`openrouter` 均无命中；未发现 401/402 连 1、429/503 连 2 的定版阈值逻辑（仅有通用 `ConsecutiveFailures` 熔断计数）。
- `-1214` 的代码拒绝存在（配置校验 + 判定双拒），但不满足双变量定版整体条件。

按任务「不含则跳过报告勿合」：**跳过，未合入**。

## 测试与冒烟

本批无合入、无代码变更，因此未执行「合后目标头构建/关键包测试」，也无受影响模块冒烟；按规则注明：**纯报告批次，无冒烟**。6241/6245 的冒烟节仅做查收，未在本 lane 重跑。

## 推送与远端核对

- 推送范围：仅 `beta` 与本 lane 分支 `fix/merge-bridge-batch-al-20261219`（同一 HEAD，单次普通 push，无 force），不推 `main`。
- 源支删除：无合入支，未尝试删除。
- 推送后远端头以独立 `git ls-remote` 实测及 `lane_notify done` 摘要为准。

## 新问题

- 6241：与 beta 冲突 3 文件，需语义 rebase/人工合并后再派批；本批按规则未强解。
- 6245：当前头不含任务要求的「双变量定版」，需该支更新后再核。
- 6243：按任务等待 DS 语义 rebase。
- 其他：无。
