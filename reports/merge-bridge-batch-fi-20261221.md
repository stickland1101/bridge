# MERGE-BRIDGE-FI-20261221

- Marker: `MERGE-BRIDGE-FI-DONE`
- repo: `bridge`
- 分支: `fix/merge-bridge-batch-fi-20261221`（仅推本分支与本批 beta 一次，未推 `main`）
- 隔离 clone: `/work/bridge-mergefi-1133`（唯一后缀 1133；会话临时目录 `/tmp/lane-1133-*`）
- 租约: `lease-cred-prod-20261214`（capability 经 broker，不入日志）
- 未部署、未重启、未改生产配置。

## Gate0

- `/work` 存在，`/work/bridge` 为目标仓 git 仓。
- remote 经 `url.https://code.stickland.top/.../.insteadOf https://github.com/` 指向 broker；隔离 clone 成功。
- `df -h /work`: overlay 108G，可用 107G（>= 20G）。
- 12 位 hex 主机名未作为沙箱证明；隔离目录带唯一后缀 1133。

## 目标与源支核对（ls-remote，合前）

| 分支 | ls-remote 头 | 任务声明 | 结论 |
|---|---|---|---|
| `beta`（目标） | `fc3d00a57b5a` | 7420 后 `fc3d00a5` 或更新 | 一致 |
| `main` | `f3d96344f2c4` | 线上 f3d9634 | 一致，本批未动 |
| `feat/executor-heartbeat-telemetry-20261221` | `b6f44d0c0855` | @b6f44d0 | 一致 |
| `fix/migration-probe-transient-20261221` | `a39f9c055b7e` | @a39f9c0 | 一致 |
| `fix/bridge-beta-promote-precheck-20261221` | `7b115848c770` | @7b11584 | 一致 |
| `fix/contains-batch-closeout-20261221` | `0ac53142c071` | @0ac5314 | 一致 |

- 合后逐支祖先核（对 beta 新头 `dc9ed49f`）：四支均 `ancestor=YES`。
- 无源支缺失；报告两支 merge-tree 均干净，无需跳过。

## 合并顺序与冲突处理

1. `16a6aad3` merge heartbeat 支（有冲突，已解）
   - `cmd/bridge/db.go`：import 并集（`dashcollect` + `execmodel`）；usage 字符串并集（`supply|sched-telemetry` 与 `executor-heartbeat|executor-heartbeat-list`）。
   - `internal/bridgedb/schema.go`：**版本号冲突**。beta 已占用 V9=pool/supply watermark、V10=sched telemetry；heartbeat 支原为 V9。解决：heartbeat 重编号为 **V11**（`schemaV11`、`executorHeartbeatSchemaVersion = 11`），保留 beta 的 V9/V10，迁移表按 9→10→11 追加。
   - `internal/bridgedb/store.go`：`CurrentSchemaVersion = executorHeartbeatSchemaVersion`（=11）。
2. `5d154675` merge migration-probe 支，干净。
3. `3516ea3e` merge precheck 报告支，干净（仅 reports/）。
4. `d9645aba` merge contains 报告支，干净（仅 reports/）。
5. `dc9ed49f` test(bridgedb)：`schema_v9_test.go` 的回滚顺序补上 V11 heartbeat（drop 表 + 删 version=11），与“逆向回滚、旧二进制最后运行”的契约一致。

## 烟雾（模块 / 确切命令 / rc / 结果原文）

| 模块 | 确切命令 | rc | 结果原文（节选） |
|---|---|---|---|
| bridge CLI 迁移 | `/tmp/lane-1133-smoke/bridge db migrate -db /tmp/lane-1133-smoke/bridge.db -json` | 0 | `"status": "ok", "schema_version": 11, "binary_schema_version": 11` |
| bridge CLI 健康 | `/tmp/lane-1133-smoke/bridge db health -db /tmp/lane-1133-smoke/bridge.db -json` | 0 | `"status": "ok", "schema_version": 11` |
| bridge CLI heartbeat 列表 | `/tmp/lane-1133-smoke/bridge db executor-heartbeat-list -db /tmp/lane-1133-smoke/bridge.db -json` | 0 | `[]` |
| execbeat 真隧道组件路径 | `go test ./internal/execbeat -run TestConsumerThroughRealRelayTunnel -count=1 -v` | 0 | `--- PASS: TestConsumerThroughRealRelayTunnel (2.08s)` |
| 迁移 probe 组件路径 | `go test ./cmd/acp-remote -run 'TestMigrationProbeTransientThenRecovers\|TestMigrationProbePersistentTransientCacheDegrades\|TestMigrationProbeExistingCheckoutDegrades\|TestMigrationProbeDeterministic401Terminal\|TestResumableProbeSuspendNeverBareCancelled' -count=1 -v` | 0 | `--- PASS` ×5（0.82s/0.40s/0.41s/0.32s/0.00s） |
| 相关包全量 | `go test ./internal/execbeat/... ./internal/execmodel/... ./internal/bridgedb/... ./internal/server/... ./cmd/bridge/...` | 0 | 全 `ok` |
| acp-remote 全量 | `go test ./cmd/acp-remote/...` | 1 | 仅 `--- FAIL: TestEnvPairsForSessionTmpFallback`（沙箱注入 `BRIDGE_SESSION_TMP`，baseline 同样失败） |

判定：**PASS**（改动模块的启动/关键路径/接口真调用均通过；未把 UNKNOWN 当 PASS）。已知非本批问题见下。

## 新问题

1. **schema 版本号撞车**：heartbeat 支与 beta 都用 V9。已重编号 V11 并同步 `CurrentSchemaVersion`、迁移表、回滚测试。合后 CLI `db migrate`/`db health` 实测 schema_version=11。
2. **`go build ./...` 红（既有）**：`scripts/acceptance/zombie-freeze-20261221` 混包（`attach_revive_test.go` package server vs `pump_no_progress_test.go` package sessionclient）。`git ls-tree origin/beta` 证实两文件在合前 beta 已并存，非本批引入。
3. **`TestEnvPairsForSessionTmpFallback` 失败（既有/环境）**：期望 `TMPDIR=/tmp`，沙箱已有 `BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp`。在 `origin/beta` 基线 worktree 复跑同样失败。
4. **`TestDeferredSessionNewFrameIsSingleLineNDJSON` 一次性 TempDir cleanup 竞态**：`directory not empty`；`-count=3` 复跑全过，未复现。

## 推送与源支删除

- beta 推送一次：`fc3d00a5..dc9ed49f  HEAD -> beta`，rc=0；`ls-remote` 自核 `dc9ed49f... refs/heads/beta`。`main` 保持 `f3d96344`。
- 源支删除尝试（四支均已确认是 beta 头祖先）：
  - `fix/migration-probe-transient-20261221`：首次 rc=0，`- [deleted]`
  - `fix/contains-batch-closeout-20261221`：首次 rc=0，`- [deleted]`
  - `feat/executor-heartbeat-telemetry-20261221`：首次 HTTP 520 rc=1；重试 rc=0，`- [deleted]`
  - `fix/bridge-beta-promote-precheck-20261221`：首次 HTTP 502 rc=1；重试 rc=0，`- [deleted]`
  - 复核 `ls-remote`：四支均无引用。
- 目标头：`dc9ed49fdf6b8fdd9fd2ec3b9b54acbc858e73bd`。
