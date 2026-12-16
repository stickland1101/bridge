# 统一 DB impl5：通用 events 双限保留清理（另起一刀）— 结算报告

- Lane: `lane-unifieddb51745`
- Marker: `BRIDGE-UNIFIED-DB-IMPL5-1745-DONE`
- Branch: `fix/bridge-unified-db-impl5-20261216`
- Base: `origin/beta` @ `651ddf4b3025acf6fad4a38568e9e456a3d80475`
- Code commit: `60e72d7`（报告提交后分支头再前进一次，最终以 `git ls-remote origin refs/heads/fix/bridge-unified-db-impl5-20261216` 为准）
- Merge target: `beta`；`main` 不动。本 lane 只推本功能分支，不直推 beta/main，不部署、不重启、不改控制面配置。
- 结论：在 beta 最新头上补齐通用 `events` 的显式双限保留清理（按设计分级：debug/info 30 天、warn/error/critical 90 天，再按 1,000,000 行上限删最旧行），并新增 `bridge db prune-events`。`Open`/`AppendEvent` 永不自动删历史；缺失 DB 为空态且不建库。

## 开工核查：impl4 与 beta 祖先关系（ls-remote + 本地对象）

```text
$ git ls-remote <broker-git-url> refs/heads/beta refs/heads/fix/bridge-unified-db-*
651ddf4b3025acf6fad4a38568e9e456a3d80475  refs/heads/beta
ead7e3d73cb61e8603ff5ef9cb04bbd4d04c8672  refs/heads/fix/bridge-unified-db-impl3-20261216
bdc1f932b476312bc5e735563d60b5fc66a418f8  refs/heads/fix/bridge-unified-db-impl4-20261216

$ git fetch --filter=tree:0 origin refs/heads/fix/bridge-unified-db-impl4-20261216:refs/remotes/origin/fix/bridge-unified-db-impl4-20261216
$ git merge-base --is-ancestor origin/fix/bridge-unified-db-impl4-20261216 HEAD
# exit 0 -> impl4 IS ancestor of beta
```

- beta 已含 impl4 merge 提交 `79d9b50`，impl4 头 `bdc1f93` 是 beta 祖先；impl3 头 `ead7e3d` 也随 impl4 合入。故**不重复搬运 impl3/impl4**。
- 密钥库日志面：`fix/cred-events-unified-db-v2-20261216` 已合入 beta（merge `ac09e91`），`cred_events`/`cred_capabilities` 已是统一 DB 的一部分。故本刀选 impl3/impl4 报告继承的下一项：通用 `events` 保留清理（impl3 未做项原文「可复用同一双限策略模式另起一刀」，impl4 报告 §新问题 3 明确沿用不重复立项）。

## 本增量范围

| 路径 | 内容 |
|---|---|
| `internal/bridgedb/retention.go`（新增） | `EventRetentionPolicy{MaxAgeMS, MaxSevereAgeMS, MaxRows, DryRun}` + 默认常量（30d / 90d / 1,000,000 行）+ `EventPruneResult` + `Store.PruneEvents`。单事务：先按等级分层删超龄（debug/info，再 warn/error/critical），再按 `(occurred_at, seq)` 删超行数最旧行；执行后重数校准 `Remaining`；不触碰同库其他表。 |
| `cmd/bridge/db.go` | 新增 `bridge db prune-events`：`-db/-max-age-days/-max-severe-age-days/-max-rows/-dry-run/-json`；0 表示默认值。缺失 DB 输出 `missing_db=true` 空态、exit 0 且不创建文件；不传 `-dry-run` 才真删。usage 同步。 |
| `internal/bridgedb/retention_test.go`（新增） | 分级超龄、行数上限保留最新、dry-run 不删、幂等、负值拒绝、provider_status 不受影响。 |

安全/边界：只删通用 `events` 历史行；`cred_events`、`cred_audit`、`cred_capabilities`、`provider_status`、队列/租约当前态均不在本刀删除范围。真实密钥/token 本就不入这些表，本刀不扩大任何写边界。

## 验收结果（实测）

环境：Go 1.27.5，隔离克隆 `/tmp/lane-unifieddb51745/bridge`（beta 单分支 `tree:0`）。

```text
$ go test ./internal/bridgedb -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  1.227s

$ go test ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  31.090s

$ go test ./internal/credevents ./internal/providerstatus ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/credevents   0.892s
ok  github.com/stickland1101/bridge/internal/providerstatus 0.463s
ok  github.com/stickland1101/bridge/internal/dash          9.303s

$ go build ./...                              # exit 0
$ go vet ./internal/bridgedb ./cmd/bridge      # exit 0
$ git diff --check                            # exit 0
```

CLI 冒烟（临时库 `/tmp/lane-unifieddb51745/smoke/bridge.db`，python sqlite3 种 4 行 event + 1 行 provider_status）：

- 缺失库：`prune-events -db missing.db -json` -> `missing_db=true, ok=true`，文件未创建；
- 默认策略 dry-run：`deleted_by_age=1, deleted_by_severe_age=1, deleted_total=2, remaining=2`，4 行俱在；
- 真跑：同样删 2 行，剩 `info-recent, warn-recent`；
- 再跑：`deleted_total=0, remaining=2`（幂等）；
- 全程 `provider_status` 仍为 1 行。

## Gate0 与隔离

- 本会话主机名 `e16d48fb777f`（非控制面 `hcss-ecs-47d5`）；正面核验落点：`/work` 存在且可写，`df -h /work` 可用 108G（>=20G 门槛），Gate0 通过。
- 本会话 `/work/bridge` 不存在（迁移后工作区未保留），按空仓 fallback：在会话专属 `/tmp/lane-unifieddb51745/` 内用已配置的 `cred-git-helper` 从 broker git 代理 URL（非匿名克隆）单分支 `tree:0` 克隆 beta；隔离目录带 lane 唯一后缀，未共用其他 lane checkout，临时文件只写本目录。
- 分支核查只用 `ls-remote` + 本地对象；未使用 `--no-filter/--unshallow/--find-object`/批量 blob 比对。

## 未做项（后续阶段）

- **自动清理调度未做**：`PruneEvents` 仍只有显式调用（CLI），未接定时器/leader/advisory lock；本次不新增守护进程。
- **cred_capabilities 保留未做**：当前态表（撤销/过期行）的清理策略未定义，本刀只清通用 `events`。
- **通用 events 的 dash HTTP 面未做**：impl4 报告列的「通用 events 无 dash HTTP 面」仍是未决项；本刀只提供 CLI 清理，未加 `/api/events`。
- **分页游标未做**：查询仍是 `seq` 游标 + LIMIT，未做 keyset 深翻页。
- **VACUUM/checkpoint 未做**：删除后空间靠 SQLite 复用与 WAL checkpoint，未在清理命令内跑 `PRAGMA optimize`/`VACUUM`。
- **默认常量未按生产速率校准**：30d/90d/1M 行沿用设计文档常量，未用生产行数/日增复核。
- **未跑** race/压测/生产控制面部署验证；未改任何生产开关默认值（清理必须显式触发）。

## 新问题 / new issues

1. **本会话没有 lane_notify/check_user_feedback MCP 工具面**：当前工具列表只有文件/命令工具，`/tmp/codeg-delegation-8.sock` 不存在，无法发送 start/milestone/blocked/done。现象：任务要求的 lane_notify 无法调用；证据：会话 MCP 配置存在但 delegation socket 缺失、工具未暴露；影响：通知只能由本报告+已推分支兜底；建议：恢复执行端 MCP/lane_notify 通道或提供离线的 lane inbox 写入方式。
2. **会话迁移再次清空本地工作区**：上一 turn 的 `/tmp/lane-unifieddb51745/` 在新沙箱不存在，`/work/bridge` 也不存在。已按 fallback 重新克隆并重跑全部测试，无未推送工作丢失（本轮首个可验证节点后即推分支）。建议迁移前保留 lane 工作区或维持「尽早推分支」纪律。
3. **沿用既有未决项（不重复立项）**：cred schema 版本与核心 schema 共文件协调、双限默认常量未按生产速率校准、通用 events 无 dash HTTP 面、`check_user_feedback` broker 失败。详见 impl3/impl4 报告。

## 回滚

- 代码：回退 `60e72d7`（及报告提交）即回到 beta `651ddf4` 状态；本刀只新增 CLI 子命令与方法，无既有路径行为变化。
- 数据：`prune-events` 默认不自动运行；误跑真删的行不可恢复（历史表设计即异步清理），生产首跑必须先 `-dry-run`，需要恢复时从备份/统一 DB 快照还原。本刀未部署、未改生产配置。

BRIDGE-UNIFIED-DB-IMPL5-1745-DONE
