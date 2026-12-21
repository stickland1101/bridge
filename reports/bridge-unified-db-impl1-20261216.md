# 统一状态/日志数据库 Phase 1 接入 — 结算报告

- Lane: `fix/bridge-unified-db-impl1-20261216`
- Marker: `BRIDGE-UNIFIED-DB-IMPL1-1103-DONE`
- Branch: `fix/bridge-unified-db-impl1-20261216`
- Base: `beta` @ `2e4202e1fd154d302cb239b836c54aece5efdc81`
- Code commit: `e2e98e674c47986474a9a1cae66ffe02e93dd9d2`
- Merge target: `beta`；`main` 不动。本 lane 只推功能分支，合入由 merge lane 执行。
- 结论：Phase 1 shadow/dual-write + 显式 backfill 已接入 `dash` / `relay` / `lanequeue`，
  默认全部关闭、legacy JSON/SQLite 仍为权威；统一 DB 写入失败只记录日志并回退 legacy。
  密钥/凭据仍留在库外或仅保留单向哈希。

## Gate0 与隔离

- 执行容器主机名 `4e400f66033b`（非控制面 `hcss-ecs-47d5`）；正面核验
  `/work/bridge` 存在且 `origin` 为
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- 磁盘可用约 106G（>=20G 门槛）；`/tmp/.gitconfig` 使用 `credential.helper=!cred-git-helper`。
- 隔离 worktree：`/work/bridge-unifieddb1103`；会话临时目录：
  `/tmp/lane-lane-unifieddb1103`。未部署、未重启服务、未改控制面配置。

## Phase 1 交付范围

| 路径 | 内容 |
|---|---|
| `internal/bridgedb/config.go` | Phase 1 环境开关（`BRIDGE_DB`、`BRIDGE_DB_MODE`、`BRIDGE_DB_ENABLE`、`BRIDGE_DB_WRITE`、`BRIDGE_DB_READ`、`BRIDGE_DB_DUAL_WRITE`）及 `EnabledFor/WriteEnabledFor/ReadRequestedFor`；默认关闭，空/未列出即 legacy only。 |
| `internal/bridgedb/lane_import.go` | `UpsertLaneTicket`（按 `ticket_id` 幂等、状态/字段单调合并）、`LaneQueueQuery`、`LaneQueueStats`；只保存 `prompt_ref`、`payload_json.prompt_sha256`，不保存 prompt 正文。 |
| `internal/bridgedb/relay.go` | relay group 状态同步/查询/按完整快照裁剪；元数据 JSON 上限 4KiB。 |
| `internal/bridgedb/store.go` | 统一 DB 读写辅助（lane ticket 查询、relay group 列表/同步等），保持 schema 新版本只读降级。 |
| `internal/lanequeue/unified.go`、`export.go`、`store.go` | `Open` 可选镜像到统一 DB；入队/认领/派发/完成/取消路径 commit 后 shadow mirror，失败只记 `MirrorError`/日志不阻断 queue；`ExportSnapshot`、`ReadUnifiedView` 提供显式导出与统一 DB 只读视图。 |
| `internal/relayctl/unified.go` | `WriteUnifiedStatus`（在 JSON 仍权威前提下镜像 group 当前态、裁剪 stale group、4KiB 元数据上限）、`LoadUnifiedStatus`（只读读取统一 DB）。 |
| `internal/dash/dash.go`、`relay.go` | dash 在显式 `BRIDGE_DB_READ` 开启时优先尝试统一 DB 视图；空/错误/降级则回退 legacy lanequeue SQLite / relay-status JSON。 |
| `cmd/bridge/laneq.go`、`relaygroups.go`、`dash.go`、`executor.go` | `laneq -unified-db`、`relaygroups -bridge-db`、`dash -bridge-db` 显式 opt-in 接线；默认 legacy 路径不变。 |
| `cmd/bridge/db.go`、`main.go` | `bridge db health|migrate|import-laneq|import-relay`（支持 `-db/-laneq/-relay-status/-json/-dry-run`）；`health` 只读不建库，`migrate` 显式建库/升级，import 默认从 legacy 文件只读导出/回填。 |
| 测试 | `internal/bridgedb/phase1_test.go`、`internal/lanequeue/unified_test.go`、`internal/relayctl/unified_test.go`。 |

真实读写路径：

- 写：`lanequeue.Open(... UnifiedPath: ...)` 在 `BRIDGE_DB_WRITE=1` 或
  `BRIDGE_DB_DUAL_WRITE=1` 且域匹配时，legacy SQLite commit 后镜像 ticket/event 元数据到
  `bridgedb`；relaygroups 在 JSON 写入后镜像 group 状态到 `bridgedb.relay_groups`。
- 读：`BRIDGE_DB_READ` 显式列出 `lane_queue` / `relay` 时，dash / `laneq list` 尝试
  统一 DB 只读视图；任何读取错误、空结果或 schema 降级回退 legacy。
- CLI 回填：`bridge db import-laneq --dry-run/-json`、`import-relay --dry-run/-json`
  只读取 legacy 文件；实际导入为显式 opt-in，legacy 文件保持权威。

## 密钥 / 凭据边界

- prompt 不进入统一 DB：只保存 `prompt_ref` 和 `payload_json.prompt_sha256`（单向
  SHA-256）；`ExportSnapshot` / `UnifiedLaneTicketForExport` 同样不带 prompt 正文。
- lane claim token 仅以 `sha256(token)` 形式存 `lane_queue.claim_token_hash`，不存明文。
- relay token / enrollment code / MCP relay secret 不入库；relay 镜像只保留 group
  状态元数据（无 token 字段）。
- 回归测试直接扫描统一 DB 主文件/WAL/SHM，确认明文 prompt 不存在，仅存在 ref + hash。

## 迁移 / 降级契约

- **opt-in**：所有统一 DB 写/读均默认关闭；未设开关时任何现有路径行为不变。
- **legacy 权威**：Phase 1 中 legacy JSON / SQLite 始终先写成功并保持权威；统一 DB
  写入失败只记录日志；读取失败回退 legacy。
- **forward-only schema**：新版本 schema 打开时统一 DB 返回只读降级
  （`status=degraded` / `degraded_reason=schema_newer`），dash/relayctl/lanequeue 读取
  自动回退 legacy，不自动降级或破坏 DB。
- **显式迁移**：`bridge db migrate` 才创建/升级 schema；`health` 只读不创建文件；
  `import-laneq` / `import-relay` 支持 `-dry-run`，重复导入幂等（relay 快照会裁剪 stale
  group，ticket upsert 幂等且状态单调）。

## 验收结果（实测）

环境：`GOMAXPROCS=2`，Go 1.27.5，最终代码状态（代码提交 `e2e98e6`）。

```text
$ go test ./internal/bridgedb ./internal/lanequeue ./internal/relayctl ./internal/dash ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  1.710s
ok  github.com/stickland1101/bridge/internal/lanequeue  1.081s
ok  github.com/stickland1101/bridge/internal/relayctl   0.119s
ok  github.com/stickland1101/bridge/internal/dash       9.238s
ok  github.com/stickland1101/bridge/cmd/bridge         24.956s

$ go build ./...
exit 0（ALL_TEST_AND_BUILD_OK）

$ git diff --check
exit 0（DIFF_CHECK_OK）
```

覆盖的验收点：

- `phase1_test.go`：开关优先级/默认关闭；独立初始化幂等且 29 表；新 schema 降级只读；
  lane ticket upsert 幂等/单调/无 secret；查询排序与 stats；relay group 同步/裁剪。
- `lanequeue/unified_test.go`：legacy prompt 保留但统一 DB 只有 `prompt_ref` +
  `prompt_sha256`；原始 DB 文件扫描无明文 prompt；新 schema 打开报 degraded 且 legacy
  `ReadView` 可用。
- `relayctl/unified_test.go`：`WriteUnifiedStatus` 往返、4KiB 元数据上限、完整快照裁剪
  stale group、重复写幂等；新 schema degraded 后 legacy `LoadStatus` 回退可用。

CLI 冒烟（临时路径 `/tmp/lane-lane-unifieddb1103/smoke.db`）：

```text
bridge db health -db smoke.db -json   # 文件不存在：exit 1，未创建文件 (no_create_on_health=ok)
bridge db migrate -db smoke.db -json  # ok=true, schema_version=1, binary_schema_version=1
bridge db health -db smoke.db -json   # ok=true, status=ok, schema_version=1, relay_groups=0, lane_queue 统计全 0
```

## 推送与远端核对

本 lane 只推 `fix/bridge-unified-db-impl1-20261216` 分支；不推 `main`，不改 `beta`。
推送后以 `git ls-remote` 核对分支头与 `beta` 头（最终结果见结算回复）。合入 `beta`
由 merge lane 执行，合入后按 `docs/merge-branch-cleanup-20261216.md` 处理源分支。

## 未做项（后续阶段）

- **Phase 2 cutover 未做**：legacy JSON/SQLite 仍是权威，未切换默认读写；未停下 legacy
  写路径；未启用生产默认开关或部署/重启。
- **服务化接口未做**：`BRIDGE_DB_MODE=service` 的 HTTP/unix-socket API、鉴权与多容器
  writer 接入不在本刀；`db import-laneq` 在 service 模式下显式拒绝。
- **其他域未接入**：lease queue、provider status、cred audit、colab/kaggle 生命周期、
  registry、dash metrics 等表未接入真实组件路径；本刀只覆盖 lanequeue 与 relay
  group 状态及 dash 两个读取面。
- **Phase 3 退役 legacy 未做**：未移除 JSON/JSONL/SQLite legacy 文件或迁移全部历史数据；
  未做保留期/压缩/归档策略的执行器、备份恢复演练、outbox 重放。
- **非目标数据未迁移**：transcript / prompt 正文 / event detail 按设计不入统一 DB，
  仍留在原有转录/legacy 存储。
- **测试范围**：已跑 `bridgedb` + 接入包 + `cmd/bridge` 与全仓构建；未跑 race/压力与
  生产控制面部署验证。

## 新问题

- **会话迁移丢失未提交 worktree（本轮已恢复）**：容器迁移后新磁盘上
  `/work/bridge-unifieddb1103` 与 `/tmp/lane-lane-unifieddb1103` 一度不存在，旧未提交
  改动丢失；已从会话 JSONL 的 write/edit 参数与旧命令脚本恢复到新 worktree，并重跑
  全部测试/构建。建议迁移前尽早提交推送或持久化 lane worktree。
- **`lane_notify` MCP 在迁移后的执行容器不可用**：当前工具面没有
  `lane_notify`/`check_user_feedback`，`/usr/local/bin/codeg-mcp`、
  `/tmp/.bridge-mcp.secret`、`/tmp/.bridge-mcp.url` 与 MCP socket 均不存在；
  无法向控制面 lane-inbox 发送 start/milestone/blocked/done，未伪造投递。本报告 +
  分支推送作为结算通知，建议恢复执行端镜像的 MCP/lane_notify 通道。

## 回滚

Phase 1 全部行为由环境开关/命令行 flag 显式 opt-in（默认关闭）；回滚只需不设置开关，
或在合入后回退代码提交 `e2e98e6`。统一 DB 文件为新增旁路数据，legacy 文件未被改写；
删除统一 DB 文件即可回到纯 legacy 状态。
