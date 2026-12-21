# 统一状态/日志数据库 Phase 1 接入（impl2：provider-status 双写）— 结算报告

- Lane: `lane-unifieddb21402`
- Marker: `BRIDGE-UNIFIED-DB-IMPL2-DONE`
- Branch: `fix/bridge-unified-db-impl2-20261216`
- Base: `beta` @ `b79f2d5b4b4ae3ee4d5171cd619d27da47e5d7c8`（本 lane 建 worktree 时的 `origin/beta`；期间其他 lane 继续推进 `origin/beta` 到 `8d2e477`，本分支未 rebase/未改写历史，合入由 merge lane 处理）
- Code commit: `16659535b868a40f3f44ec861fa97335278af5fc`
- Merge target: `beta`；`main` 不动。本 lane 只推功能分支 `fix/bridge-unified-db-impl2-20261216`。
- 结论：在保持 provider-status JSON 为权威、读路径完全不变的前提下，新增统一 DB 双写适配器与显式回填命令：
  每个 backend 写 `provider_status` 当前态表 + `provider_status_history` 历史表，并把状态变化 / 生命周期事件 append 到 `events` 表。
  DB 写入失败只计数/告警、不阻断 JSON 主路径（fail-open）；DB 文件缺失时按空状态处理并在首次写入自动建库。
  默认全部关闭（沿用 impl1 `BRIDGE_DB*` opt-in 开关）。

## 范围确认（impl1 已落地，不重做）

阅读了 `origin/beta` 上 impl1 报告 `reports/bridge-unified-db-impl1-20261216.md` 与代码：

- impl1 已覆盖 `relay`、`lane_queue`（含 `dash` 读取面）与 `cmd/bridge/db.go` 的 `health|migrate|import-laneq|import-relay`。
- `internal/bridgedb/schema.go` 已存在 `provider_status`、`provider_status_history`（索引 `source,provider,backend,observed_at`）与 `events` 表，但 impl1 未接入 provider-status 真实写路径。
- 因此本 lane 按原任务执行 provider-status 双写，**不切换**到 lane-queue 域（lane-queue 已由 impl1 交付）。

## 改动文件

| 路径 | 变更 |
|---|---|
| `internal/providerstatus/providerstatus.go`（新增） | provider-status 双写适配器：复用 `dash.ProviderStatus` 类型契约；`LoadFile/LoadDir` 发现既有 provider-status JSON（目录优先级与 `default`/`provider-status.d` 约定一致）；`AtomicWriteFile` 原子写 JSON（0600，临时文件+fsync+rename+syncDir）；`InferSource/NormalizeSource`、`UnifiedState`/`UnifiedKind` 归一化；`Mirror` 调用 impl1 的 `Store.UpsertProviderStatus` / `Store.AppendEvent`；`Writer.Write/WriteToPath` 先写 JSON 再 best-effort 镜像统一 DB，镜像失败 `MirrorFailures++` + `Logf("unified DB mirror failed (JSON remains authoritative): ...")` 并返回 nil；`SanitizeText/ClipText` 脱敏并限制文本长度；`WriterStats/MirrorError/Close`。 |
| `internal/providerstatus/providerstatus_test.go`（新增） | 验收单测见下节。 |
| `internal/bridgedb/store.go` | `ProviderStatusInput` 增加可选 `UpdatedAt int64`（发布者毫秒时间戳；为 0 时仍用 store 时钟），`UpsertProviderStatus` 用同一时间写当前态/历史/返回结构，保持与 impl1 现有 schema/写入接口兼容。 |
| `internal/bridgedb/config.go` | 在 `BRIDGE_DB_ENABLE/WRITE/READ` 域允许列表中加入 `provider_status`（别名 `provider_status|provider-status|provider|providers|provider-status.d`）；未新增独立环境变量，开关语义与 impl1 完全一致。 |
| `internal/bridgedb/phase1_test.go` | 域列表断言加入 `provider_status`，保持默认关闭与 opt-in 断言。 |
| `cmd/bridge/db.go` | 新增 `bridge db import-provider-status`：按 dash discovery 顺序读取 provider-status JSON，按 provider 去重（较新的 `UpdatedAt` 优先），拒绝空导入与 degraded DB、拒绝 `BRIDGE_DB_MODE=service`；支持 `-db/-provider-status-dir/-dry-run/-json`；`health` 输出/文本新增 `provider_status` 当前态行数统计。 |
| `cmd/bridge/main.go` | usage 增加 `import-provider-status`。 |

真实路径行为：

- 写：`providerstatus.Writer.Write` 先原子写 JSON 文件（保持 JSON 权威）；随后若 `bridgedb.WriteConfiguredPath("provider_status")` 非空且在 embedded 模式，则 lazily `bridgedb.Open` 并对每个 backend 做当前态 upsert + 历史 insert，同时对状态变化/生命周期事件做幂等 append。
- 读：**不变**。dash 仍通过 `internal/dash/provider_status.go` 扫描 JSON 目录；本 lane 未启用/新增任何 DB 读取路径。
- 回填：`bridge db import-provider-status` 显式 opt-in，读取 legacy JSON 并镜像统一 DB；legacy JSON 不被改写。
- 开关示例：`BRIDGE_DB=/path/state.db BRIDGE_DB_ENABLE=provider_status`（或用 `BRIDGE_DB_DUAL_WRITE=1` 启用全局域）；`BRIDGE_DB_WRITE=0` 仍为写 kill switch。未设置开关时行为与现有路径字节一致。

## 接口连续性与 impl1 复用

- 复用 impl1 的 `bridgedb.Open`、`Store.Health`、`Store.UpsertProviderStatus`、`Store.AppendEvent`、`ProviderStatusInput`/`EventInput` 与 `normalizeJSON` 约束（payload 上限 16384 字节）。
- 复用 impl1 的配置接口：`WriteConfiguredPath("provider_status")` / `WriteEnabledFor` / `EnabledFor` / `DefaultDirs` 思路；没有新增表、没有修改 schema、没有新建常驻服务、没有新增迁移脚本。
- `ProviderStatusInput.UpdatedAt` 是向后兼容的新增字段（零值使用原 store 时钟），现有调用方无需改动。
- 事件幂等：状态变化使用 `provider-status-state:<source>:<provider>:<backend>:<occurredAt>:<from>:<to>` 去重；生命周期事件使用内容哈希去重；重复写入同一 JSON 不重复追加事件。
- 统一枚举：`UnifiedState` 将常见 provider 状态映射为 `active/starting/degraded/draining/lost/stopped/unknown`；`UnifiedKind` 根据 lease 映射为 `leased`，否则 `resident`，原始状态保留在 `payload_json`。
- 安全边界：事件/详情文本写入 DB 前做 secret 模式脱敏（GitHub/GL PAT/sk-/Bearer/x-access-token 等）并截断；不写入任何 token/secret 明文。prompt 正文不入库（本域无 prompt；事件只含脱敏 detail）。

## 验收单测与回测结果

测试覆盖三个必测点（`internal/providerstatus/providerstatus_test.go`）：

1. **双写成功 / 幂等重试**（`TestWriteDualWriteSuccessAndIdempotentRetry`）：2 个 backend 写入后 `provider_status` 当前态 2 行、`provider_status_history` 2 行、`events` 4 条（2 条状态变化 + health + error 生命周期）；JSON 文件权限 0600；显式 `null` 的 lease/balance 与 null/缺失的 `sessions.max` 保留；凭据被脱敏；重复写同一快照不追加重复事件。
2. **DB 失败 fail-open**（`TestWriteDBFailureFailOpen`）：把 DB 路径放在普通文件下模拟打开失败，`Write` 仍返回 nil，JSON 成功落盘，`MirrorFailures=1`，日志包含 `unified DB mirror failed`，JSON 保持权威。
3. **缺失 DB 空状态 + 自动建库**（`TestMissingDBAutoCreateAsEmptyThenWrite`）：无 DB 文件时读取为空状态不报错；空快照写入自动创建 DB 且当前态 0 行；随后写入 1 个 backend 得到 1 行（`SourceExternal`、`kind=resident`、`state=active`）。
4. 另覆盖 `TestProviderStatusDomainConfigOptInAndAliases`（默认关闭、域别名、写开关、显式 `BRIDGE_DB` 路径）与 `TestSourceKindStateMappingSanitizeAndClip`（来源/状态/kind 映射、脱敏、UTF-8 安全截断）。

实测环境：`GOMAXPROCS=2`，Go 1.27.5，代码提交 `1665953` 后执行：

```text
$ GOMAXPROCS=2 go test ./internal/providerstatus ./internal/bridgedb ./internal/dash ./internal/executor ./internal/relayctl ./internal/lanequeue ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/providerstatus  0.384s
ok  github.com/stickland1101/bridge/internal/bridgedb       1.822s
ok  github.com/stickland1101/bridge/internal/dash           12.036s
ok  github.com/stickland1101/bridge/internal/executor       0.096s
ok  github.com/stickland1101/bridge/internal/relayctl       0.222s
ok  github.com/stickland1101/bridge/internal/lanequeue      1.295s
ok  github.com/stickland1101/bridge/cmd/bridge              25.755s

$ go build ./cmd/bridge ./internal/providerstatus ./internal/bridgedb
exit 0

$ git diff --check
exit 0
```

CLI 冒烟（绑定临时路径，未触碰生产文件）：

- 构造 colab provider-status fixture，执行 `bridge db import-provider-status -db <tmp>/smoke.db -provider-status-dir <tmp>/provider-status.d -json`；
- 首次输出：`backends:1, history_rows:1, events:1, state_events:1`；
- 第二次同命令：`state_events:0`（幂等，不重复追加事件）；
- `bridge db health -db <tmp>/smoke.db -json`：`ok=true`、`schema_version=1`、`provider_status=1`；
- `bridge build ./cmd/bridge` 成功。

## 推送与远端核对

- 本 lane 仅推 `fix/bridge-unified-db-impl2-20261216`；不推 `main`，不改 `beta`。
- 推送后以 `git ls-remote` 核对分支头，合入 `beta` 由 merge lane 执行。
- 通知：本 lane 已通过控制面 MCP `lane_notify` 发送 start（seq 1，会话迁移前）与 milestone（seq 2，`lane-unifieddb21402`）；结算 done 在分支推送与报告提交后发送。

## 未做项（后续阶段）

- **Phase 2 cutover 未做**：provider-status JSON 仍是权威，未切换读取默认到 DB；未启用生产默认开关，未部署或重启任何服务。
- **读路径未改**：dash 的 provider-status discovery/scan 仍只读 JSON；本 lane 不引入统一 DB 读取或双读。
- **真实发布器接线**：见新问题第 1 条；本刀提供双写适配器 + 显式回填 CLI，不修改仓库外的发布器。
- **服务化接口未做**：`BRIDGE_DB_MODE=service` 仍拒绝（import-provider-status 与 impl1 其他 CLI 一致）；未实现 HTTP/unix-socket 服务或多容器 writer。
- **其他域未做**：lease queue、cred audit、colab/kaggle 生命周期、registry、dash metrics 等不在本刀。
- **测试范围**：已跑上述包单测与 `cmd/bridge`、构建；未跑 race/压力/生产控制面部署验证。

## 新问题 / new issues

1. **provider-status JSON 发布器在本仓之外**：`reports/dash-data-envelope-20261216.md:131` 记录真实 provider-status 文件发布器不在本仓；`cmd/bridge/executor_onboard.go` 只向 stdout 打印 JSON，不落 provider-status 文件。因此本 lane 的双写适配器已就绪并可回填/供在仓写入方调用，但生产实时双写仍需外部发布器接线到 `providerstatus.Writer`（或等价调用）。这是集成缺口，不阻塞本刀接口与单测验收。
2. **`balance` 没有数据源**：当前 provider-status JSON 的 `balance` 字段可能为空/缺失；适配器只保留显式空值与已有字段，不合成/猜测余额数据。后续若需要余额统一展示，需要发布器补数据源。
3. **迁移后 MCP/lane_notify 初态与 `check_user_feedback` 错误**：容器迁移后 `/home/collin/.local` 与本地 `lane_notify` CLI 一度不存在，且此前调用 `mcp__codeg_mcp__check_user_feedback` 返回 `broker round-trip failed: No such file or directory (os error 2)`。本次通过 `/usr/local/bin/codeg-mcp` + `/tmp/.pi/mcp.json` 的真实参数已成功调用 `lane_notify`（milestone seq 2）；建议修复执行端 broker/MCP 通道稳定性，避免迁移后通知丢失。
4. **迁移后旧 worktree 丢失**：上一会话的 worktree 路径 `/work/bridge-unifieddb2-061043-47017` 在新容器不存在；本会话已重新创建隔离 worktree `/work/bridge-unifieddb2-0628-35365` 并恢复全部改动/重跑测试。与 impl1 报告的迁移丢失 worktree 问题同类，建议迁移前确保提交推送或持久化 worktree。

## 回滚

- 默认关闭：不设置 `BRIDGE_DB*` 开关时所有行为保持 legacy JSON 路径；或设 `BRIDGE_DB_WRITE=0` 立即关闭写入。
- 代码回退：回退代码提交 `1665953`（以及报告提交）即可移除适配器/CLI 接线；统一 DB 文件为旁路数据，删除统一 DB 文件即回到纯 JSON 状态，legacy provider-status JSON 未被改写。
