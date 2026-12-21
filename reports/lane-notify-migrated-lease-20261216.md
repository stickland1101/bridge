# 迁移接管后 lane_notify 提供方 fail-closed 修复 — 20261216

Lane: `lane-notifymig1103` · Branch: `fix/lane-notify-migrated-lease-20261216`
Marker: `LANE-NOTIFY-MIGRATED-LEASE-1103-DONE`
基线: `origin/beta` @ `d1bb7c827a174327df3271e97d37dbb45c8e705c`
工作区: `/work/bridge-lane-notifymig1103`（隔离 worktree，会话隔离目录
`/tmp/lane-lane-notifymig1103`）

## 结论

迁移/延迟绑定接管路径的 MCP 最后一道门原本缺失：`runTakeover` 不调用
`mcpReadyGate`，而 `mcpReadyGate` 对“空 mcpServers”或“清单里没有
`codeg-mcp`”直接放行。因此即使目标租约 wrapper 没装好/不可执行，或捕到的
清单丢了 `codeg-mcp`（`lane_notify` 提供方），接管仍会 `session/load` 成功，
恢复后的工具集只能退回原生工具。本次在写任何 initialize/session/load 报文前
加入迁移 MCP 门：缺提供方或 wrapper 不可用即显式失败；wrapper 在位时仍先做
存在性/可执行与 initialize 探活，成功后才下发 `session/load`。相关包测试 PASS。

**本分支尚未部署，不能宣称线上 5461/5472/5467/5470 已恢复；部署后复验口径见文末。**

## 根因与现状

- beta 已含先前的 `LANE-NOTIFY-MIGRATION-1948`、`MCP-TUNNEL-FAILOPEN-2128`、
  `MCP-FAILOPEN-V2-0633` 修复（`eaa0f1c` / `75057b1` / `454cbc0` 均为
  `origin/beta` 祖先），`prepareMigrationLease` 已会安装 wrapper 并记录
  `migrate.go` 的 `ensureMCPTunnel`。
- 但接管函数 `runTakeover`（`cmd/acp-remote/migrate.go`）在拼装
  `session/load` 前只做 `takeoverMCP` 改写，从未跑就绪门。`mcpReadyGate`
  本身在没有 wrapper 可探时（`mcpServers=[]` 或没有 `codeg-mcp` 条目）
  也直接 `return nil`；`runDeferredSession` 仅在能构造出非空 session/new 行
  时才调用旧门。
- 结果：迁移时 `ensureMCPTunnel` 返回空 eff（如 secret 缺失旧行为
  `("", nil)`）、目标租约 wrapper 缺失/不可执行、或捕到清单缺 `codeg-mcp`
  时，旧路径都能静默完成 `session/load`，工具集缺少 `lane_notify`、模型落回
  bash，`done` 回执无法进 lane inbox。

## 代码改动

### 1. 迁移接管专用门 `mcpTakeoverGate`

`cmd/acp-remote/mcp_ready.go`

- 对声明了隧道（`-mcp-tunnel=true`）的 Pi 会话，在迁移/延迟绑定接管前强制
  要求 mcpServers 中仍有 bridge wrapper（`codeg-mcp`）条目；缺失时返回带
  `lane_notify` 字样的显式错误并记 `MIGRATE-TAKEOVER-MCP-FAIL`。
- 条目在位时复用 `mcpReadyGate`：wrapper effective 为空、wrapper 缺失/不可
  执行、保 stdin 的 initialize 握手失败均 fail-closed；原生 server 仍按原
  逻辑探活。
- `BRIDGE_MCP_READY_GATE=off|0|false|no` 运维逃生口与 `-mcp-tunnel=false`
  显式关闭语义保持不变；非 Pi/未开隧道路径行为不变。

### 2. `runTakeover` 在写报文前过门

`cmd/acp-remote/migrate.go`

- 先做 `takeoverMCP` 改写与 `buildSessionLoadParams`，再把改写后的清单送入
  `mcpTakeoverGate`；门失败时在写 `initialize` 之前返回
  `MCP takeover not ready: ...`，`session/load` 不会发生，避免先建出工具
  残缺的会话。

### 3. 延迟绑定不再因空清单绕过门

`cmd/acp-remote/deferred.go`

- `runDeferredSession` 无条件调用 `mcpTakeoverGate`（含空清单场景），门失败
  继续返回 `ErrorCode=mcp_tunnel_unavailable`，明确拒绝降级绑定。

### 4. 回归测试

`cmd/acp-remote/mcp_migration_test.go`

- `TestRunTakeoverFailsClosedWhenTunnelWrapperMissing`：wrapper 不可执行时
  接管失败且零报文写入。
- `TestRunTakeoverFailsClosedWhenTunnelNotEffective`：effective 为空（如
  secret 缺失旧路径）时接管失败且零报文写入。
- `TestRunTakeoverFailsClosedWhenLaneNotifyProviderMissing`：空清单 / 仅原生
  server 两种形态均失败并点名 `lane_notify`，不探活其它 server。
- `TestRunTakeoverProbesRewrittenWrapperBeforeLoad`：把捕到的 `codeg-mcp`
  改写到目标租约 wrapper 后，先做存在性 + initialize 探活，再按序写
  initialize / initialized / session/load，最终 load 清单 command 指向新租约。

## 验收命令与结果

1. 定向回归（修改后）：

   ```sh
   go test ./cmd/acp-remote -run 'TestRunTakeover|TestTakeoverMCP|TestMCPReadyGate|TestEnsureMCPTunnel|TestProbe' -count=1 -v
   ```

   结果：`PASS`，`ok github.com/stickland1101/bridge/cmd/acp-remote 0.024s`，
   新增 4 个回归（含子用例共 5 项）全部 PASS。

2. 目标包完整回归：

   ```sh
   go test -count=1 ./cmd/acp-remote/...
   ```

   结果：`ok github.com/stickland1101/bridge/cmd/acp-remote 84.295s`，EXIT=0。

   说明：首次完整跑在同一命令中出现一次与本改动无关的临时目录清理失败：
   `TestDeferredSessionNewFrameIsSingleLineNDJSON` 报
   `TempDir RemoveAll cleanup ... directory not empty`。单独
   `go test ./cmd/acp-remote -run '^TestDeferredSessionNewFrameIsSingleLineNDJSON$' -count=3`
   PASS，随后完整包重跑 PASS（84.295s），判断为既有异步清理抖动，非本分支断言失败。

3. Gate0 / 分支基线核验：

   - `workspace_info`：`control_host=hcss-ecs-47d5`、
     `local_root=/home/collin/bridge`（控制面 repo origin
     `https://github.com/stickland1101/bridge.git`，已验证 `.git/config`）、
     `remote_root=/work/bridge` 存在。
   - `df -Pk / /tmp /work`：可用 110728196 KB（约 105.6 GiB，>20 GiB）。
   - `git ls-remote --heads origin beta fix/lane-notify-migrated-lease-20261216`：
     目标分支推送前远端不存在；`origin/beta` =
     `d1bb7c827a174327df3271e97d37dbb45c8e705c`。
   - 隔离 worktree 从 `origin/beta` 创建，分支
     `fix/lane-notify-migrated-lease-20261216`。

## 新问题

1. **现象：本执行端 `get_session_info` / `check_user_feedback` 经 capability
   broker 失败。** 调用 5461/5472/5467/5470 与会话反馈检查均报
   `broker round-trip failed: No such file or directory (os error 2)`。
   **证据**：本次执行端 MCP web 侧工具 `workspace_*` 与 `lane_notify` 可用，
   但 broker-backed 会话读取/反馈不可用；无法直接读取四个复现会话详情与用户
   中途反馈。**影响**：本次只能基于代码/既有 lane 证据定位并修复残余接管门，
   无法线上核对四会话日志；不影响分支提交与测试。**建议 executor**：检查
   执行端到控制面的 capability broker socket/round-trip 配置与挂载，恢复后
   补读四个会话并做部署后复验。（已通过 `lane_notify` milestone 报告。）

2. **现象：先前修复已合入 beta 但尚未部署。** 既有报告
   `reports/mcp-tunnel-failopen-v2-20261216.md` 明确记录未部署；本次修复同样
   只在分支。**证据**：分支基于 beta `d1bb7c8`，未改控制面部署/配置。
   **影响**：线上四个复现会话要等部署包含本分支及先前修复的 acp-remote 后
   才能复验恢复；当前不能把测试 PASS 当作线上已恢复。**建议 executor**：
   按正常发布流程部署后，用下列复验项核对日志与 `lane_notify` 工具。

## 部署后线上复验项（未部署）

1. 部署包含本分支的 acp-remote，核对运行版本 commit。
2. 迁移/延迟绑定正常路径：目标租约应出现 `MIGRATE-MCP-TUNNEL-OK`，接管前
   有 wrapper 存在性与 initialize 探活成功；恢复后工具集包含 `lane_notify`，
   `done` 能写入 `~/.local/state/bridge/lane-inbox/`。
3. 缺 `codeg-mcp` 条目：接管前应失败并记 `MIGRATE-TAKEOVER-MCP-FAIL`，不得
   静默 `session/load` 出无 `lane_notify` 的会话。
4. wrapper 缺失/不可执行或 effective 为空：应记 `MCP-READY-FAIL` /
   `MCP-WRAPPER-FAIL` 并显式失败；不得成功恢复成降级工具集。
5. 延迟绑定失败返回 `mcp_tunnel_unavailable`；正常会话仍保持原生 server 探活。
6. 运维逃生口 `BRIDGE_MCP_READY_GATE=off` 与 `-mcp-tunnel=false` 行为符合文档。
