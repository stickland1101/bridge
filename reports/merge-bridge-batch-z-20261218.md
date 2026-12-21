# Bridge beta 合批 Z

- Lane：`fix/merge-bridge-batch-z-20261218`
- Marker：`MERGE-BRIDGE-BATCH-Z-DONE`
- 目标：将 `fix/cred-delete-stale-rebase-20261218@08dcb45` 语义合入最新 `beta`；保留 beta 的 `instance+repo` 作用域隔离（stale-cleanup/reprobe 语义），合入 cooldown/无备用租约等待与结构化 blocked 逻辑；仅普通 push `beta` 一次，不改 `main`；相关包测试 + 真启动/真接口冒烟；源分支仅尝试删除一次并如实记录结果。未部署、未重启生产。

## Gate0 与隔离环境

- `hostname=4b1032f0f9bb`（非拦截主机名；12 位 hex 不单独当沙箱证据）。已正面核实：`/work` 与 `/work/bridge` 存在且 `/work/bridge` 为有效 git 仓；`git config --get-regexp 'url\..*\.insteadof'` 确认 GitHub/CNB 重写到 broker `code.stickland.top`（未读取/回显凭据值）；`df` 可用约 `105G`（>=20G）：Gate0 PASS。
- 隔离克隆：`/work/bridge-lane-h-z-20261218`（`git clone https://github.com/stickland1101/bridge.git`，经 insteadOf 走 broker，未改共享 checkout、未匿名直连 GitHub）；会话临时目录：`/tmp/lane-h-z-20261218/`。仓库本地提交身份：`bridge-lane <bridge-lane@localhost>`。

## 合前远端复核

- 初始 fresh fetch 复核：`origin/beta=26eea485ee94bf939442b3935897a902982f69db`（与批 Y 后预期一致）；`origin/fix/cred-delete-stale-rebase-20261218=08dcb45ca2ff4795b429206754f417ab6a86de27`（与任务给定一致）。
- 源支相对 beta 带入的代码变更与 beta 的批 Y 报告改动不重叠；源支头含 `2484081 fix(sched): expire stale checkout quarantine with read-only reprobe` 与 `683b616 fix(acp-remote): wait for no-alt migration and surface structured blocked` 等变更，无冲突。

## 合入结果

- 在 `origin/beta=26eea485` 上合入 `origin/fix/cred-delete-stale-rebase-20261218@08dcb45`：**无文本冲突**，merge commit `30742e9`（first parent `26eea485`，可直接 fast-forward `beta`），带入 12 个文件（`cmd/acp-remote/*` 与 `internal/sched/*`）。
- 语义确认：`internal/sched/checkout.go` 保留 beta 的 `instance+repo` 作用域 quarantine、过期判定与只读 reprobe/stale-cleanup 语义，并合入源支的 stale quarantine 过期清理逻辑；`cmd/acp-remote` 合入无备用租约等待、结构化 blocked 与迁移 inbox 逻辑。
- 合入测试中发现 `cmd/acp-remote/migrate.go` 的一处真实上报缺陷：迁移截止时间重检返回空 `why` 时会覆盖已有 `noAlt` 原因，导致终态错误上报为 `migration_exhausted`。已最小修复（仅当 `why != ""` 时更新 `noAlt`），提交 `13388fc fix(acp-remote): preserve no-alt reason across migration deadline`（1 file, +7/-1）。
- 本批代码头（报告提交前）：`13388fc86c44dc66f2197aa80d90624813f9ef04`；相对合前 `beta=26eea485` 为上述代码合入 + 一行缺陷修复。

## 相关测试（当前合入树 `13388fc` 实跑）

| 命令 | 结果原文（脱敏） |
|---|---|
| `go test ./internal/sched -count=1` | `ok github.com/stickland1101/bridge/internal/sched 3.017s`（rc=0） |
| `go test ./internal/credbroker -count=1` | `ok github.com/stickland1101/bridge/internal/credbroker 73.406s`（rc=0） |
| `go test ./cmd/bridge -count=1` | `ok github.com/stickland1101/bridge/cmd/bridge 47.038s`（rc=0） |
| `go test ./cmd/acp-remote -count=1` | `ok github.com/stickland1101/bridge/cmd/acp-remote 86.263s`（rc=0） |
| `go test ./cmd/acp-remote -run 'TestMigrationNoAlt' -count=20` | `ok github.com/stickland1101/bridge/cmd/acp-remote 12.364s`（rc=0） |

## 冒烟

### `internal/sched`（真实 `bridge sched` CLI + quarantine API 真调用）

- 模块：`internal/sched`（`checkout.go` / `colab.go` 的 quarantine、scope、TTL、renew/clear、stale reprobe 路径）。
- 真实构建：`go build -o /tmp/lane-h-z-20261218/bin/bridge ./cmd/bridge`（rc=0）。
- 确切命令（隔离 `HOME`，fixture leases/colab-lease/colab-health）：
  - `HOME=/tmp/lane-h-z-20261218/smoke-sched/home /tmp/lane-h-z-20261218/bin/bridge sched status`
  - `HOME=/tmp/lane-h-z-20261218/smoke-sched/home /tmp/lane-h-z-20261218/bin/bridge sched colab`
  - `HOME=/tmp/lane-h-z-20261218/smoke-sched/home /tmp/lane-h-z-20261218/bin/bridge sched why sid:smoke-key -no-affinity`
- 结果原文（脱敏，rc=0）：
  - `colab state: lease=.../home/.config/bridge/colab-lease.json control=.../home/.local/state/bridge/colab-control.json health=.../home/.local/state/bridge/colab-health.json`
  - `lease colab-smoke id=inst-smoke-1 status=active role=active draining=false expires=2026-12-19T11:36:28（剩 24h0m0s） wait_reason=ok`
  - `would be:   local / local`
  - `reason:     local_first`
  - `wait_reason: ok（无需等待，可直接运行）`
  - `local:      headroom=9956MB cli=0 adapters=8 working=1644MB`
- quarantine API 真调用：临时程序 `.smoke-tmp/main.go`（运行后已删除、未入库；`go run ./.smoke-tmp`）真实调用 `QuarantineCheckoutFor`、`ActiveCheckoutQuarantine`、`CheckoutQuarantineExpiredFor`、`RenewCheckoutQuarantineFor`、`ClearCheckoutQuarantineFor`。
- 结果原文（脱敏，rc=0）：
  - `after_quarantine records=2 activeA=true activeWrongInst=false activeWrongRepo=false ttl=30m0s`
  - `after_ttl expiredA=true expiredB=true stillActiveA=false`
  - `after_renew records=2 activeA=true reason=dirty-checkout expires_minus_now=900 activeB=false cooldown=0`
  - `after_clearA records=1 activeA=false activeB=false top_quarantined=true`

### `cmd/acp-remote`（真实 relay + 双 serve + 真实 ACP stdio + 迁移关键路径）

- 模块：`cmd/acp-remote`（`main.go` / `migrate.go` / `deferred.go` / `fatal.go` / `migrate_inbox.go`）。
- 真实构建：`go build -o /tmp/lane-h-z-20261218/bin/acp-remote ./cmd/acp-remote`（rc=0）；同时启动真实 `/tmp/lane-h-z-20261218/bin/bridge relay` 与两个 `bridge serve`（`lease-a`/`lease-b`，隔离 `child-home` 与 `HOME`）。
- 确切命令（基础会话关键路径，隔离目录 `$D=/tmp/lane-h-z-20261218/smoke-acp`）：
  `HOME=$D/home BRIDGE_SESSION_MIGRATE=0 BRIDGE_ABNORMAL_CLOSE_RETRIES=0 /tmp/lane-h-z-20261218/bin/acp-remote -backend lease-a -config $D/backends.json -cwd $D/remote-work -adapter $D/adapter.sh -env '' -sync none -mcp-tunnel=false -ensure=false -log -tasks off -settings /dev/null -env-from $D/env`，经 stdin 真实发送 `initialize` / `session/new` / `session/prompt`。
- 结果原文（脱敏，rc=0）：
  - `BACKEND_18881_HEALTH=200`、`BACKEND_18882_HEALTH=200`
  - `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}`
  - `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sid-smoke"}}`
  - `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"from-serve-a-home"}}}}`
  - `{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`
- 确切命令（异常断连迁移关键路径，隔离目录 `$D=/tmp/lane-h-z-20261218/smoke-acp-migrate`）：
  `HOME=$D/home BRIDGE_SESSION_MIGRATE=1 BRIDGE_ABNORMAL_CLOSE_RETRIES=0 BRIDGE_SESSION_MIGRATE_RECHECK=100ms BRIDGE_SESSION_MIGRATE_BUDGET=20s /tmp/lane-h-z-20261218/bin/acp-remote -backend lease-a -config $D/backends.json -cwd $D/remote-work -adapter $D/adapter.sh -env '' -sync none -mcp-tunnel=false -ensure=false -log -tasks off -settings /dev/null -env-from $D/env`；首回合后 kill `lease-a` 的 `bridge serve` 制造 1006 异常断连，再发第二回合。
- 结果原文（脱敏；断言全部通过后由脚本终止进程，`ACP_RC=143`）：
  - `STEP_SESSION_NEW=ok`、`STEP_PROMPT_A=ok`、`STEP_SYNC_START=ok`、`STEP_MIGRATE_TAKEOVER=ok`、`STEP_PROMPT_B=ok`
  - `MIGRATE-START trace=e03a57d1 from=lease-a reason=ws read: websocket: close 1006 (abnormal closure): unexpected EOF code=transport_abnormal_close budget=20s leases=3`
  - `MIGRATE-SESSION-PUSH trace=e03a57d1 to=lease-b path=.../serve-b-home/.pi/agent/sessions/--tmp-lane-h-z-20261218-smoke-acp-migrate-remote-work--/1797594052027_sid-smoke-mig.jsonl degraded=false cursor_base=0`
  - `MIGRATE-TAKEOVER-OK trace=e03a57d1 sid=sid-smoke-mig`
  - `MIGRATE-DELIVERY-OK trace=e03a57d1 to=lease-b sid=sid-smoke-mig cursor=1（已确认投递，非转录增长）`
  - `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"from-serve-b-home"}}}}`
  - `{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}`

### 附加未改动二进制回归冒烟

- `bridge relay` + `bridge serve` 真启动：`HEALTH_HTTP=200`，`/v1/health` 返回含 `"cred_helper":true,"cred_lease":true,"cred_plane":["dispatch-env","git-helper","lease"],"cred_spawn_gate":true,"max_jobs":4,"max_sessions":4`。
- `cred-broker` 真启动（隔离 unix admin socket）：`DATA_HEALTH_HTTP=200` body `{"ok":true}`、`ADMIN_CAPS_HTTP=200` body `{"capabilities":[]}`、`ADMIN_SOCK_MODE=600`。

## 源支删除

- 合入后按固定要求尝试删除源分支一次：`git push origin --delete fix/cred-delete-stale-rebase-20261218`。
- 结果原文（脱敏）：
  - `DELETE_RC=1`
  - `error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`
  - `send-pack: unexpected disconnect while reading sideband packet`
  - `fatal: the remote end hung up unexpectedly`
- 未重试、未放宽权限；随后 `git ls-remote` 确认源分支仍为 `08dcb45ca2ff4795b429206754f417ab6a86de27`。

## 新问题

- `cmd/acp-remote` 既有用例 `TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked` 在全包首跑时偶发失败（单独 `-count=10` / `-run TestMigrationNoAlt -count=50` 均通过）。定位为 `migrateSessionRound` 中迁移截止时间重检返回空 `why` 时覆盖已有 `noAlt` 原因的真实上报缺陷；已修复并提交 `13388fc`，修复后全包 `-count=1` 与目标用例 `-count=20` 均通过。
- 首次 push 本 lane `fix/merge-bridge-batch-z-20261218` checkpoint 时 broker 返回瞬时 `502`（rc=128，无远端变更）；立即 `ls-remote` 与重试普通 push 成功，未修改权限/凭据配置。已在 `lane_notify` milestone seq 3 同步。
- 首次普通 push `HEAD:beta` 时 broker 返回瞬时 `522`（rc=128）；立即 `ls-remote` 确认远端 `beta` 仍为 `26eea485` 未变，随后普通 fast-forward push 成功（`26eea48..7402c55`），未 force、未触碰 `main`、未放宽权限。已在 `lane_notify` milestone seq 4 同步。
- 其余无。

`MERGE-BRIDGE-BATCH-Z-DONE`
