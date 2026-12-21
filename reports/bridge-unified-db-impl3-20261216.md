# 统一 DB impl3：cred_events/log_events 查询面 — 结算报告

- Lane: `lane-unifieddb31448`
- Marker: `BRIDGE-UNIFIED-DB-IMPL3-DONE`
- Branch: `fix/bridge-unified-db-impl3-20261216`
- Base: `origin/beta` @ `f830afed823069a157e60c4ed7dcf1aefa12069c`
- Code commit: `491ec83`（feat(credevents): impl3 query surface for cred/log events with dual-limit retention）
- Merge target: `beta`；`main` 不动。本 lane 只推功能分支，合入由 merge lane 执行（禁直推 main/beta）。
- 结论：cred_events 查询面补齐 ref 过滤与按 ref 拒绝分布、新增双限保留清理策略、缺失 DB 空态 fail-open，并向 dash 暴露只读参数化事件接口 `/api/creds/events` 与三个只读/清理 CLI 子命令。真实密钥/token 永不入表断言测试覆盖全部事件字段。

## 与 impl2 的依赖关系（先行核实）

任务下达时 impl2（provider-status 双写 @4c500b2）标记为「已结算待 merge 批 23 合 beta」。开工时实测 `origin/beta` 已推进到 `f830afe`（含 merge-lane `merge-lane-mergebridge231448` 的多路合入），`git diff origin/beta...origin/fix/bridge-unified-db-impl2-20261216` 为空、`internal/providerstatus` 与 `bridge db import-provider-status` 均已在 beta 代码内。故 impl2 接口缺失的风险不成立：本刀未依赖 impl2 的 providerstatus 包做任何改动，与其接口冲突面为零（仅 `cmd/bridge/db.go` 追加子命令与共用 flag，不改 import-provider-status/health 逻辑；`internal/bridgedb/store.go` 只给通用 events 的 `EventQuery` 加可选字段）。

## Gate0 与隔离

- 执行主机名 `880c0035d70a`（非 `hcss-ecs-47d5`）；`/work` 可写（touch+rm 验证）；`df` 可用 106G（>=20G 门槛）。
- 隔离 worktree `/tmp/lane-lane-unifieddb31448/work`（唯一后缀），分支从 `origin/beta` 新建；未读真实密钥文件（`BRIDGE_CRED_TOKEN` 等环境凭据未被使用或落盘），未部署、未重启服务、未直推 main/beta、未匿名 clone（沿用 origin 凭据 helper）。

## 交付范围

| 路径 | 内容 |
|---|---|
| `internal/credevents/schema.go` | `EventQuery` 新增 `Ref` 过滤；`until<since` 显式 `ErrInvalid`；nil store 防御；cred schema v1->v2（纯索引迁移 `idx_cred_events_ref`、`idx_cred_events_repo_ref`、`idx_cred_events_lane_decision`，幂等 `IF NOT EXISTS`，不改列）。 |
| `internal/credevents/stats.go` | 新增 `DenialQuery{SinceMS,UntilMS,Lane,Repo,Ref,Entry,RecentLimit}` + `DenialStatsFor`；`DenialStats` 结果新增 `until_ms` 与 `by_ref` 桶；旧 `DenialStats(since,limit)` 签名不变（委托新实现）。拒绝分布桶（code/reason/entry/lane/repo/ref）只统计拒绝行，窗口/scope 与 totals 同口径。 |
| `internal/credevents/query.go`（新增） | `DBExists` / `OpenForQuery`（缺失文件返回 `(nil,false,nil)` 且不建库）/ `EmptyDenialStats`；双限保留 `RetentionPolicy{MaxAgeMS,MaxRows,DryRun}` + `PruneEvents`（先删超龄再删超行数最旧行 `(ts,id)`、单事务、执行后重数校准；默认 `DefaultRetentionMaxAgeMS`=90 天、`DefaultRetentionMaxRows`=1,000,000；显式调用才清理，`Open`/`AppendEvent` 永不自动删）。 |
| `internal/bridgedb/store.go` | 通用 `events`（log_events 面）`EventQuery` 新增 `LaneID`/`LeaseID` 过滤（加法字段，impl1/impl2 调用方零影响；不改 bridgedb schema/checksum）。 |
| `internal/dash/creds.go` | 新增 `GET /api/creds/events`（admin-only 只读；`lane/repo/ref/decision/code/entry/trace/since_s/since_ms/until_ms/until_s/limit`；decision 非 allow/deny 返回 400；缺失 DB 返回 200 空列表 `missing_db=true` 且不建文件）；`/api/creds/denials` 增加 `lane/repo/ref/entry/until_ms` scope 参数；audit/denials/renewals 统一经 `OpenForQuery` 改为缺失 DB 空态 fail-open（不再为读查询建库）。 |
| `internal/dash/dash.go` | 路由新增 `/api/creds/events`。 |
| `cmd/bridge/db.go`、`main.go` | 新增 `bridge db cred-events`（lane/repo/ref/decision/code/entry/since-ms/until-ms/limit 只读查询）、`bridge db cred-denials`（拒绝分布聚合）、`bridge db prune-cred-events`（`-max-age-days/-max-rows/-dry-run`，0=双限默认，不带 `-dry-run` 才真删）；三者缺失 DB 均返回 `ok=true,missing_db=true` 空态 exit 0 且不建库。 |
| 测试（新增） | `internal/credevents/query_test.go`、`internal/dash/creds_events_test.go`、`internal/bridgedb/events_query_test.go`。 |

## 安全边界（真实密钥/token 永不入表）

- 写边界不变：`credevents.AppendEvent/Sink` 的脱敏+截断仍是唯一写入门；本刀新断言在每个事件字段（actor/entry/kind/capability/trace/session/lane/lease/backend/repo(URL userinfo)/ref/scope/grant_type/target_ref/code/reason/detail/metadata_json）植入假 cbt_/cbk_/ghp_/github_pat_/sk- 字面量与 URL 口令，断言：返回事件、查询结果、拒绝分布桶键、以及 DB 主文件+WAL/SHM 原始字节均不含任一植入字面量，且 `cred_events`/`cred_capabilities` 无 token/secret/hash/password/private/cipher 列。
- dash `/api/creds/events` 与 denials 响应测试断言不回显植入 token；权限维持 admin-only（viewer 403）。
- 注：脱敏是模式匹配（已知 token 形态+URL userinfo），任意随机口令字符串若被调用方塞进自由文本字段不保证识别——写入方仍须遵守「事件只带坐标与码」契约（与 cred-events v2 既有边界一致，本刀不扩大该承诺）。

## 缺失 DB 空态契约

- `OpenForQuery`：文件不存在 -> `(nil,false,nil)`，不创建目录/文件；文件存在 -> 正常 `Open`（幂等迁移）。损坏文件仍报错（503/CLI exit 1），不静默吞。
- dash 三个读端点与 CLI 三个子命令在缺失时渲染零值空结果（桶为 `[]` 非 null、`missing_db=true`），exit/HTTP 均为成功态。

## 验收结果（实测）

环境：Go 1.27.5，工作树 `/tmp/lane-lane-unifieddb31448/work`，代码提交 `491ec83`。

```text
$ go test ./internal/credevents ./internal/bridgedb ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/credevents  1.051s
ok  github.com/stickland1101/bridge/internal/bridgedb    2.352s
ok  github.com/stickland1101/bridge/internal/dash       11.894s

$ go test ./internal/providerstatus ./internal/credbroker ./internal/lanequeue ./internal/relayctl -count=1
ok  internal/providerstatus / credbroker / lanequeue / relayctl（全绿）

$ go test ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  32.474s

$ go build ./...        # exit 0
$ go vet ./internal/credevents ./internal/dash ./internal/bridgedb ./cmd/bridge  # OK
$ git diff --check      # OK
```

覆盖点：ref/lane/repo/allow-deny/时间窗过滤（含 until<since 拒绝）、`by_ref` 与 lane+repo+ref scope 拒绝分布、旧签名兼容、双限保留（dry-run 不删、真删后只剩最旧高水位 2 行、幂等、零策略 no-op、负值拒绝、默认 90d/1M 常量）、缺失 DB 空态不建库（credevents+dash+CLI 三层）、凭据永不入表全字段植入断言、dash viewer 403 与错误 decision 400、bridgedb lane/lease 过滤。

CLI 冒烟（测试数据，临时库 `/tmp/lane-lane-unifieddb31448/smoke/bridge.db`，python sqlite3 种 3 行）：

- 缺失库：`bridge db cred-events -json` -> `ok=true,missing_db=true,count=0`，exit 0，文件未创建；
- `migrate` 后 `cred-events -lane lane-a -decision deny -ref refs/heads/main` -> count=1 命中种子行；
- `cred-denials` -> total=3/allowed=1/denied=2，`by_ref=[refs/heads/main:2]`、`by_code=[protected-ref:2]`；加 `-lane lane-b` 后 total=1；
- `prune-cred-events -max-rows 2 -dry-run` -> deleted_by_cap=1/remaining=2（不删）；真跑后 remaining=2，再查 count=2。

## 未做项（后续阶段）

- **自动清理调度未做**：`PruneEvents` 只有显式调用（CLI/`bridge db prune-cred-events`），未接定时器/leader、无 VACUUM（删后空间靠 WAL checkpoint/后续维护）、未对 `cred_capabilities` 与 bridgedb 通用 `events` 做保留清理（后者可复用同一双限策略模式另起一刀）。
- **通用 events 仪表面未扩**：bridgedb `events` 只加 lane/lease 过滤，dash 未新增其 HTTP 查询端点（任务的 dash 消费面以 cred_events 为准）；通用 events 按 ref 无列可查（payload 内坐标不在本刀结构化）。
- **分页游标未做**：`QueryEvents` 仍是 newest-first + LIMIT（上限 2000），dash/CLI 同之；深翻页需 keyset cursor（id/ts）另行设计。
- **凭据 schema v2 的 PRAGMA user_version 仍只在 0 时播种**：与既有 bridgedb 共文件策略一致，权威版本在 `cred_schema_migrations`；若未来多域各自升版需统一协调（见新问题）。
- **未跑** race/压测/生产控制面部署验证；未改任何生产开关默认值（全部查询/清理显式触发，dash 读端点为既有 admin 面扩展）。

## 新问题 / new issues

1. **`check_user_feedback` broker 持续失败**：本轮两次调用均 `broker round-trip failed: No such file or directory (os error 2)`；而 `lane_notify`（start seq 1）同通道可用。与 impl2 报告同一已知问题，建议修复执行端 broker 通道稳定性。本报告+分支推送兜底结算。
2. **cred schema 升至 v2 与共文件版本协调**：`CredSchemaVersion` 由 cred-events 域独占（迁移表 `cred_schema_migrations` 权威，`PRAGMA user_version` 仅空值播种），但物理文件与 bridgedb 共用；若后续域也升各自版本，需约定谁有权写 `user_version`，避免互相覆盖播种值。当前实现不覆盖非零值，安全但版本号语义弱（health 已同时暴露 `db_user_version` 与 `cred_schema_version`）。
3. **双限保留的默认行数偏保守**：默认 1,000,000 行/90 天为拍板常量，真实 broker 事件速率未实测校准；上线自动清理前应以生产 `cred_events` 行数/日增为准复核，并考虑「拒绝行保留更久、allow 行先删」的分级策略（当前双限不分 decision）。
4. **dash 读查询不再建库的连带影响**：`/api/creds/{audit,denials,renewals}` 在 DB 缺失时由「建空库返回零值」改为「空态返回且不建库」。语义等价于零值，但若有外部脚本依赖「调一次 audit 即生成 bridge.db 文件」会感知差异；写路径（Sink/KeyStore 审计双写）建库行为不变。

## 回滚

- 代码：回退 `491ec83`（含本报告提交）即回到 impl2/cred-events v2 状态；cred schema v2 为纯索引，已建索引无列变更，回退二进制对 v2 库可正常打开（迁移表多一行不影响旧读写路径）。
- 运行：新端点/CLI 为加法面，停用路由或不调用；误跑 `prune-cred-events` 删除的行不可恢复（设计即异步清理），恢复需从 spool/JSONL 审计重放（开启期事件仍在）——故生产首跑务必先 `-dry-run`。

BRIDGE-UNIFIED-DB-IMPL3-DONE
