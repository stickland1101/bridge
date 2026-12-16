# delegation socket 缺失时 lane_notify/workspace_* 不再静默消失 — 20261216

Lane: `lane-notifysock1818` · Branch: `fix/lane-notify-socket-restore-v2-20261216`
Marker: `LANE-NOTIFY-SOCKET-V2-1818-DONE`
基线: `origin/beta` @ `9e56422`（开工时 `1977153`；修复分支先按 `1977153` 提交，
随后合入 `origin/beta` 最新头）
工作区: `/tmp/lane-notifysock1818/bridge`（隔离克隆；Gate0 时 `/work/bridge`
不是 git 仓库）

## 结论

`codeg-mcp-workspace` 聚合器在原生 `codeg-mcp` 子进程退出时调用
`os._exit(0)`，把整个 MCP server（包括它自己实现的 `lane_notify` /
`workspace_*`）一起带走。delegation socket（如
`/tmp/codeg-delegation-8.sock`）缺失或 codeg 重启后，子进程必然退出，
于是工具集静默只剩 file/bash/edit/write。本次改为**只降级 codeg-backed
工具面**：socket 不可达时不拉起注定失败的子进程，`initialize` 本地应答，
`tools/list` 至少保留 workspace 工具，`lane_notify` 继续落盘；原生/broker
调用返回明确错误。acp-remote 侧补齐新租约 bootstrap 的提供方门：wrapper
已生效却丢了 `codeg-mcp` 条目时显式拒绝 `session/new`（迁移接管已有
`MIGRATE-TAKEOVER-MCP-FAIL`）。

**本分支尚未部署，不能宣称线上 5592/5591 已恢复；部署后复验口径见文末。**

## 根因与现状

- 旧分支 `fix/lane-notify-migrated-lease-20261216`（`b672308`）已合入
  beta（`git merge-base --is-ancestor` 判定 MERGED），因此本次直接在 beta
  上补残余，不重复其迁移接管修复。
- `deploy/codeg-mcp-workspace.py`：
  - `_rewrite_socket_path_with_diagnostic` 找不到 socket 时只记日志、
    保留原路径，broker 工具随后以 `os error 2` 失败；
  - `watch_child` 在子进程退出时 `os._exit(0)`；`to_child` 写失败也
    `os._exit(0)`；`reader` 结束后无人通知等待中的请求；
  - `initialize` 依赖子进程转发；子进程一死，MCP 握手和工具清单全部消失。
- `cmd/acp-remote/mcp_ready.go`：迁移路径有 `mcpTakeoverGate` 检查
  `codeg-mcp` 提供方；但新租约 bootstrap 的 `mcpReadyGate` 对空
  `mcpServers` 或只有原生 server 的清单直接放行，wrapper 已生效时仍可能
  建出没有 `lane_notify` 的会话。

## 代码改动

### 1. 聚合器降级而不退出

`deploy/codeg-mcp-workspace.py`

- `codeg-mcp` 子进程变为可选：启动时先查 delegation socket 状态，
  非 `present` 时记 `MCP-SOCKET-MISSING` 并跳过 spawn；spawn 异常同样降级。
- `watch_child` / `reader` / `to_child` 不再 `os._exit(0)`：记录
  `MCP-DEGRADED`，清理进行中的请求，后续调用返回明确错误。
- `initialize` 由聚合器本地应答（含降级说明）；子进程的 initialize
  响应被吞掉，避免重复应答。
- `tools/list` 在子进程不可用时回退到 workspace 工具；正常时合并
  子进程工具与 workspace 工具。
- 原生/broker 工具在子进程死亡后立即得到
  `codeg-mcp unavailable: ...; lane_notify/workspace_* are still available`
  （或 socket unavailable）错误，不再挂到客户端超时。

### 2. bootstrap 提供方门

`cmd/acp-remote/mcp_ready.go`

- 新增 `laneNotifyProviderProblem`：对 `-mcp-tunnel=true` 的 Pi 会话，
  wrapper 已生效（eff 非空）但 `mcpServers` 中没有 `codeg-mcp` 时返回
  带 `lane_notify` 字样的错误。
- `mcpReadyGate` 在探活前调用它，失败记
  `MCP-LANE-PROVIDER-FAIL trace=...` 并返回错误；`session/new` 与
  `session/load` 都经过该门。

### 3. 回归测试

- `deploy/test_codeg_mcp_workspace_degraded.py`（新）：
  - socket 路径不存在：不 spawn 子进程；initialize、tools/list
    （含 `lane_notify`/`workspace_info`）、`lane_notify` 落盘均成功；
    broker 调用返回 socket unavailable；日志含 `MCP-SOCKET-MISSING` /
    `MCP-DEGRADED`。
  - socket 存在但 fake 子进程立即退出：聚合器存活（退出码 0），
    `lane_notify` 仍落盘，原生调用返回 `codeg-mcp unavailable`，
    日志含 `MCP-DEGRADED`。
- `cmd/acp-remote/mcp_ready_test.go`：
  - `TestMCPReadyGateFailsClosedWhenLaneNotifyProviderMissing`：
    空清单 / 仅原生 server 两种形态均失败并点名 `lane_notify`，且记
    `MCP-LANE-PROVIDER-FAIL`。
  - `TestMCPReadyGateKeepsLaneNotifyProvider`：`codeg-mcp` 在位时不误伤。

### 4. 文档

`docs/mcp-tunnel.md` §5.1、`docs/lane-notify-inbox.md` §10.1 记录降级行为、
日志关键字与 fail-closed 语义。

## 验收命令与结果

1. 定向回归：

   ```sh
   go test ./cmd/acp-remote \
     -run 'TestMCPReadyGateFailsClosedWhenLaneNotifyProviderMissing|TestMCPReadyGateKeepsLaneNotifyProvider|TestRunTakeoverFailsClosedWhenLaneNotifyProviderMissing' \
     -count=1 -v
   ```

   结果：`PASS`，三个测试（含子用例）全部通过，日志出现
   `MCP-LANE-PROVIDER-FAIL trace=trace-provider` 与
   `MIGRATE-TAKEOVER-MCP-FAIL`。

2. 目标包完整回归（合入最新 beta 后）：

   ```sh
   go test ./cmd/acp-remote -count=1
   ```

   结果：`ok github.com/stickland1101/bridge/cmd/acp-remote 79.706s`，EXIT=0。

3. Python 回归：

   ```sh
   python3 deploy/test_codeg_mcp_workspace_degraded.py   # 2 tests OK
   python3 deploy/test_codeg_mcp_workspace_socket.py     # 28 tests OK
   python3 deploy/test_lane_notify_inbox.py              # 14 tests OK
   python3 deploy/test_codeg_mcp_relay_filter.py         # FAILS: []
   python3 deploy/test_codeg_mcp_relay_lifecycle.py      # 12 tests OK
   python3 deploy/test_codeg_mcp_relay_sandbox.py        # FAILS: []
   ```

4. Gate0 / 分支核验：

   - hostname `039c2fba5eb2`（12 位 hex，不能单独证明沙箱）；`/work/bridge`
     不存在；用 `/usr/local/bin/cred-git-helper`
     （`GIT_CONFIG_GLOBAL=/tmp/.gitconfig`）在隔离目录
     `/tmp/lane-notifysock1818/bridge` 初始化并 fetch，未匿名 clone 私仓。
   - `df`：overlay 108G，可用 107G（>20G）。
   - `git merge-base --is-ancestor origin/fix/lane-notify-migrated-lease-20261216 origin/beta`
     → 已合入。
   - `git ls-remote`（报告提交前）：
     `99c112cbb27b28ea8f93ea0da02e02a262b3ca1a  refs/heads/fix/lane-notify-socket-restore-v2-20261216`，
     `beta` = `9e564220fa60e50066f6f67654f2e70d86bca578`。本报告提交后
     分支头会再前进一个 docs 提交。

## 新问题

1. **现象：本会话 lane_notify / workspace_* 不可用，无法按要求即时上报。**
   **证据**：本执行端 `/tmp/codeg-delegation-8.sock` 不存在，
   `/tmp/.bridge-mcp.url` 与 `/tmp/.bridge-mcp.secret` 也不存在；当前 agent
   工具集只有 file/bash/edit/write。**影响**：只能把 milestone/blocked
   写进本报告，无法调用 lane_notify；这正是本任务要修的场景。**建议
   executor**：部署本分支并重建 control 镜像后复验。

2. **现象：远端拒绝了对本 fix 分支的 force push（HTTP 403）。**
   **证据**：`git push --force-with-lease` 返回
   `RPC failed; HTTP 403 ... Everything up-to-date`。**影响**：rebase 后的
   分支不能强推；已改用「在已推提交上 merge origin/beta」的快进提交
   `99c112c` 正常推送。**建议 executor**：确认凭据能力是否只允许
   快进更新；本次已绕过，不影响内容。

3. **现象：Gate0 现场 `/work/bridge` 不是 git 仓库（只有 `.pi/`）。**
   **证据**：`git -C /work/bridge status` 返回
   `fatal: not a git repository`。**影响**：按任务书用 cred-git-helper 在
   隔离目录克隆 beta 完成工作。**建议 executor**：检查该执行端的工作区
   挂载/初始化是否符合预期。

代码层面无其他新发现。

## 部署后线上复验项（未部署）

1. 重建 control 镜像（`deploy/docker/Dockerfile --target control`）并重建
   `mcp-relay`，确认容器内 `codeg-mcp-workspace` 哈希与仓内一致、工具表含
   `lane_notify`、`BLOCKED_TOOLS` 不含它。
2. 部署包含本分支的 acp-remote。
3. 复现 5592（socket 缺失）：工具集应仍含 `lane_notify`/`workspace_*`，
   日志有 `MCP-SOCKET-MISSING`/`MCP-DEGRADED`，broker 调用报明确错误而不是
   整表消失。
4. 复现 5591（清单只有 file/bash/edit/write）：wrapper 已生效时应记
   `MCP-LANE-PROVIDER-FAIL` 并拒绝建会话，不得静默降级。
5. 正常租约：`tools/list` 仍包含 codeg 原生工具 + workspace 工具，
   `lane_notify` 能写入 `~/.local/state/bridge/lane-inbox/<lane_id>/`。
