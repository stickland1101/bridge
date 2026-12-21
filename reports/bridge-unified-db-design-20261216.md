# Bridge + colab-lab 统一状态/日志数据库设计 — 结算报告

- Lane: `fix/bridge-unified-db-design-20261216`
- Marker: `BRIDGE-UNIFIED-DB-DESIGN-1022-DONE`
- Branch: `fix/bridge-unified-db-design-20261216`
- Base: `beta` @ `a6786a2`
- 任务时间: 2026-12-16 10:22
- 目标: 调研 colab 与 bridge 的统一日志/状态管理，设计统一 bridge 数据库（lane queue、lease queue、colab/kaggle 生命周期、registry、events、provider status、relay、cred audit、dash metrics 等），给出统一 Go/HTTP/unix-socket API、独立组件无错部署契约、JSON/JSONL 迁移阶段；不部署、不合并 `beta`/`main`。

## 1. 交付内容

| 文件 | 说明 |
|---|---|
| `docs/bridge-unified-db-design.md` | 完整设计文档（1132 行）：现状文件清单与分类、密钥/凭据边界、29 表 schema 与当前态/历史态分离、UUID 主键、索引、每表保留/压缩策略、1.8GB 控制面内存/磁盘预算、WAL/busy_timeout/单写者与多容器 writer 模型、Go 接口 + HTTP/unix-socket API/版本/鉴权边界、colab-lab 共享 schema 与 outbox 决策、独立部署无错契约与降级模式、JSON/JSONL 分阶段迁移、Appendix A 完整 v1 DDL |
| `internal/bridgedb/schema.go` | 可运行原型 schema：`modernc.org/sqlite`、WAL、`busy_timeout`、`_txlock=immediate`、外键、29 张表、schema_migrations、严格 CHECK/lease 状态约束 |
| `internal/bridgedb/store.go` | 原型 Store：独立初始化/降级打开、实例注册与心跳、事件追加/查询与幂等、lane queue 入队/原子 claim/心跳/完成、lease 生命周期转换与历史、provider current/history、元数据级 cred audit |
| `internal/bridgedb/store_test.go` | 验收测试：dash/relay/laneq/colab-lab/kaggle 独立初始化幂等、全部表存在、无凭据列、新 schema 降级、并发 claim 唯一、lease 生命周期、事件/provider/cred audit |
| `reports/bridge-unified-db-design-20261216.md` | 本结算报告 |

核心设计结论：

1. 一个 SQLite 数据库作为控制面可变状态与结构化日志的事实源，复用已合入的
   `modernc.org/sqlite` 纯 Go 依赖（`CGO_ENABLED=0`），不引入新引擎/守护进程。
2. 当前态表与 append-only 历史表分离；UUID 主键，显示名仅作唯一标签；所有写者经统一
   API 写入，SQLite 使用 WAL、`busy_timeout`、`BEGIN IMMEDIATE` 短事务和单写连接。
3. 凭据永不入库：credbroker keystore、master key、token/密码/enrollment-code 哈希、
   MCP relay secret 均留在库外；DB 只保存 `cred_audit` 元数据与脱敏事件。
4. colab-lab 使用共享 schema 而非 per-repo DB；通过 API 写入，不挂载 bridge 数据库
   文件；临时运行时仅可用本地同 schema + `outbox` 作为离线缓冲，恢复后重放。
5. 所有组件独立启动：自动建库/建表/建实例行，缺 peer 时返回空态/降级而非启动错误；
   更新 schema 只读降级；损坏/不可写 DB 显式降级并返回 503/背压。

## 2. 验收结果（实测）

执行环境：hostname `ce8efb8de4b9`，`/work` 存在，`/work` 可用空间约 106G（>=20G Gate0）。
隔离 worktree：`/work/bridge-dbdesign-1022`，基于 `origin/beta` `a6786a2`。

```text
gofmt -l internal/bridgedb        # 无输出
go vet ./internal/bridgedb        # GO VET OK
go test ./internal/bridgedb -count=1 -v
  PASS TestStandaloneInitIdempotentAndAllTables (dash/relay/laneq/colab-lab/kaggle)
  PASS TestSchemaHasRequiredTablesAndNoCredentialColumns
  PASS TestNewerSchemaStartsDegraded
  PASS TestLaneQueueClaimHeartbeatComplete
  PASS TestLaneQueueConcurrentClaimsAreUnique
  PASS TestLeaseLifecycleAndHistory
  PASS TestEventsProviderStatusAndCredAudit
  ok github.com/stickland1101/bridge/internal/bridgedb 1.286s
CGO_ENABLED=0 go test ./internal/bridgedb -count=1
  ok github.com/stickland1101/bridge/internal/bridgedb 0.664s
CGO_ENABLED=0 go build ./...           # PASS（exit 0）
go test ./internal/lanequeue -count=1   # 回归
  ok github.com/stickland1101/bridge/internal/lanequeue 0.391s
```

文档中 Appendix A DDL 由 `schema.go` 的 `schemaV1` 提取注入，含 29 个
`CREATE TABLE IF NOT EXISTS`；无占位符/TODO。未改动现有运行时代码、未部署、未重启服务。

## 3. 推送与远端核对

- 仅推送 `fix/bridge-unified-db-design-20261216` 分支，不推送/合并 `beta` 或 `main`。
- 推送后以 `git ls-remote --heads origin fix/bridge-unified-db-design-20261216`
  核对分支头；最终提交与远端头见结算回复。

## 4. 回滚

本分支仅新增设计文档、独立原型包 `internal/bridgedb` 与本报告，未接入现有
`cmd/bridge` 或部署配置；不合入/不部署即无运行时影响。合入后如需回滚，直接回退
对应提交即可，不涉及数据迁移或服务重启。

## 5. 新问题

1. **会话迁移导致旧沙箱 worktree 丢失（本轮已恢复）**
   - 现象：网关/会话迁移后旧 worktree `/work/bridge-dbdesign-1022` 与
     `/tmp/lane-dbdesign-1022` 不存在；此前已写但未提交的文件不在磁盘上。
   - 处理：从会话 JSONL 的 write/edit 参数重放恢复全部文件并重跑测试；当前磁盘
     状态为权威，已恢复完整设计文档与原型代码。
   - 建议：迁移前持久化未提交工作，或保持 lane worktree 跨迁移保留；长任务应尽早
     提交推送。

2. **`check_user_feedback` 的 MCP broker round-trip 不可用**
   - 现象：本环境调用反馈工具返回
     `broker round-trip failed: No such file or directory (os error 2)`。
   - 影响：运行中无法读取委派者中途反馈；不影响按任务书完成文档与原型，已在结算
     披露。
   - 建议：会话迁移后刷新 codeg MCP parent-connection/socket，或在 broker 缺失时
     返回明确的“迁移后不可用”并自动重建连接。

3. **迁移后的沙箱没有 `lane_notify` MCP 工具/控制面收件箱**
   - 现象：本 harness 工具面只有文件/命令工具，无 `lane_notify`；`/tmp/.pi/mcp.json`
     指向的 `/usr/local/bin/codeg-mcp` 不存在，`/tmp/.bridge-mcp.secret`、
     `/tmp/.bridge-mcp.url` 也不存在；`HOME` 下没有控制面
     `lane-inbox`（`/home/collin/.local/state/bridge/lane-inbox` 不可达）。
   - 影响：无法通过 `lane_notify` 发送 start/milestone/blocked/done 到控制面；
     未伪造本地事件冒充控制面投递。本报告 + 分支推送作为降级通知。
   - 建议：恢复执行端镜像的 `codeg-mcp`/`lane_notify` 工具与 MCP secret，或提供
     不依赖 MCP 的 lane 事件转发通道（如 marker tap）。
