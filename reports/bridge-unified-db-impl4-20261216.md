# 统一 DB impl4：整合 impl2 双写 + impl3 cred/log 事件查询面 — 结算报告

- Lane: `lane-unifieddb41526`
- Marker: `BRIDGE-UNIFIED-DB-IMPL4-DONE`
- Branch: `fix/bridge-unified-db-impl4-20261216`
- Base: `origin/beta` @ `6e16ead457da40a27a541b982a3b862889f232da`
- Merge target: `beta`；`main` 不动。本 lane 只推本功能分支，不直推 beta/main，不部署不重启不改控制面配置。
- 结论：impl2 的 provider-status 双写在开工审计时已在 beta 祖先内（逐文件与 impl2 tip 一致），impl3 的 cred/log events 查询面以真实 merge 方式整合进 impl4（自动合并无文本冲突，共享文件逐项核验语义），并新增跨面集成测试证明「双写一致 / 查询过滤 / 双限保留不扰动双写当前态」三件事在同一物理 `bridge.db`（bridgedb schema v3）上同时成立。

## 审计：impl2 / impl3 与 beta 的差异（开工实测）

- `git ls-remote` + 本地对象：beta=`6e16ead`，impl2=`4c500b2`，impl3=`ead7e3d`（与任务书一致），impl4 开工时不存在。
- impl2：`git merge-base --is-ancestor impl2 beta` = YES；`beta..impl2` 提交为空。`internal/providerstatus/{providerstatus.go,providerstatus_test.go}` 在 beta 与 impl2 tip 间 diff 为空；beta 在此之上继续推进 49 个提交（schema v3、epoch fencing 等更新语义）。即任务书所称「impl2 未整合」在当前 beta 已不成立——双写已随 impl2 合入 beta，本刀不重复搬运、不回退 beta 新语义，只在其上整合 impl3 并补跨面证明。
- impl3：不在 beta；merge-base=`f830afe`；独有 2 提交（`491ec83` feat、`ead7e3d` docs 报告），触及 `cmd/bridge/db.go|main.go`、`internal/bridgedb/{store.go,events_query_test.go}`、`internal/credevents/{query.go,query_test.go,schema.go,stats.go}`、`internal/dash/{creds.go,creds_events_test.go,dash.go}`。

## 整合方式与冲突取舍

从 `origin/beta` 建 `fix/bridge-unified-db-impl4-20261216`，`git merge --no-ff impl3` 自动合并成功（无文本冲突）。共享文件逐项核验（冲突取新语义=impl3 新查询面 + 保留 beta 更新语义）：

- `cmd/bridge/db.go`：impl2 的 `import-provider-status` 与 impl3 的 `cred-events|cred-denials|prune-cred-events` 子命令及 flag 共存（`git grep` 实测四个子命令与用法行齐全）。
- `internal/bridgedb/store.go`：impl3 仅给通用 `events` 的 `EventQuery` 加法字段（LaneID/LeaseID），合入后 `CurrentSchemaVersion` 仍为 beta 的 `3`，未被 impl3 基线回退。
- `internal/credevents/schema.go|stats.go`、`internal/dash/creds.go`：impl3 新面原样落地（cred schema v2 索引迁移、DeniedStatsFor + by_ref、RetentionPolicy/PruneEvents、dash `/api/creds/events`）。

## 新增测试（impl4 增量）

`internal/providerstatus/impl4_integration_test.go` — `TestImpl4DualWriteQueryRetentionCoexist`，同一物理 DB 文件依次验证：

1. 双写一致：impl2 `Writer.Write` 写 JSON+镜像后，JSON 的每个 backend 在 DB `provider_status` 当前态表有同 state/health/load/sessions/instance 行，`events` 表有 `provider_status%` 镜像事件。
2. 查询过滤：impl3 `credevents` 在同一文件上按 lane+repo+ref+decision / ref / decision / 时间窗过滤命中数精确（1/3/1/2），无命中为 0，`until<since` 被拒。
3. 保留策略：`PruneEvents{MaxRows:2}` dry-run 不删（deleted_total=2 且 4 行俱在），真删后只剩最新 2 行（ts+3000/+2000）；随后 `provider_status` 行数与 `provider_status%` 事件数与清理前完全一致——保留只作用于 `cred_events`。另含缺失 DB `OpenForQuery` 不建库契约复验。

## 验收结果（实测）

环境：Go 1.27.5，隔离目录 `/tmp/lane-lane-unifieddb41526/repo`。

```text
$ go build ./...   # exit 0
$ go test ./internal/bridgedb/ ./internal/credevents/ ./internal/providerstatus/ ./internal/dash/ ./cmd/bridge/ -count=1
ok  internal/bridgedb        5.323s
ok  internal/credevents      1.750s
ok  internal/providerstatus  0.937s   （含新增 TestImpl4DualWriteQueryRetentionCoexist PASS 0.38s）
ok  internal/dash            15.085s
ok  internal/cmd/bridge      33.802s
$ go vet ./internal/providerstatus/ ./internal/credevents/ ./internal/bridgedb/ ./internal/dash/ ./cmd/bridge/  # exit 0
```

线上/代码复验说明：双写一致与查询/保留均由上述集成测试在代码层对同一临时 `bridge.db` 实证（非文件存在性断言）；未跑 race/压测，未触碰生产 DB、未部署、未重启服务、未改控制面配置（符合任务约束）。impl2/impl3 自带测试套件在合并后全绿，无回归。

## Gate0 与隔离

- 首轮主机 `73d9e5b0cafc`（非 `hcss-ecs-47d5`），`/work` 可写，`df` 可用 108G>20G；cred 经 capability broker 推送式 git 代理远端（非匿名 clone），未使用 `--no-filter/--unshallow/--find-object`/批量 blob 比对。
- 隔离目录 `/tmp/lane-lane-unifieddb41526/repo`（唯一后缀），未使用共享 checkout。

## 新问题 / new issues

1. **会话迁移丢失未推送本地工作**：首轮已构建分支并本地合并 impl3（本地 commit `f57e49f`，未推送），网关错误后会话迁移到新沙箱（主机 `b3b6c388fb94`），`/tmp/lane-lane-unifieddb41526/` 整个丢失，本地合并被迫按确定性重建（新 merge commit `c6a1f44`，tree 内容与首轮一致）。现象：旧租约传输中断 + 本地未推送提交随沙箱销毁；证据：新沙箱 `ls /tmp/lane-lane-unifieddb41526` 不存在、`git ls-remote` impl4 分支不存在、beta/impl2/impl3 远端 SHA 与首轮一致；影响：多花一轮克隆/合并/重测（结论未变）；建议：长任务在首个可验证节点即推送功能分支（本轮合并后即推、稳定后更新），或控制面为 lane 提供按会话保留的工作区快照。
2. **任务书状态与 beta 实际漂移**：任务书称 impl2 未整合、impl3 正在合 beta，实测 impl2 已在 beta 祖先内、impl3 仍未入 beta。影响：照字面「搬运 impl2」会重复劳动甚至回退 beta 新语义；本刀以实测祖先关系为准处理。建议派单前以 `ls-remote + merge-base --is-ancestor` 复核再下发。
3. 沿用 impl3 报告既有未决项（不重复立项）：cred schema 版本共文件协调、双限默认常量未按生产速率校准、通用 events 无 dash HTTP 面、`check_user_feedback` broker 失败（本轮恢复会话首调 lane_notify 经新租约通道使用；若仍失败另报）。

## 回滚

- 代码：回退 impl4 分支 merge 提交即回 beta `6e16ead` 状态；cred schema v2 为纯索引迁移，回退二进制可打开新库（同 impl3 报告结论）。
- 运行面：本次未部署，回滚仅涉及分支：merge lane 勿合入该分支即可。

BRIDGE-UNIFIED-DB-IMPL4-DONE
