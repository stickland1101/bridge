# MCP get_session_info / bridge status 缺失路径修复（2026-12-16）

- 分支：`fix/mcp-get-session-info-20261216`
- lane：`lane-mcpsess1018`
- marker：`MCP-GET-SESSION-INFO-1018-DONE`
- 基线：`beta` @ `a6786a234f167fd9c5f69a9ee3949c09f61323f7`（任务书基线 `964fb22` 已前进，仍为其后继）
- 工作区：`/work/bridge-mcpsess1018-recovery-1797389682`（隔离克隆，未使用共享 checkout）
- 本分支只推分支，不合 beta、不推 main、不部署。

## 背景与复现

前序 lane `lane-capbinding0900` 报告两类缺失路径行为：

1. MCP `get_session_info(5436/5437)` 返回
   `broker round-trip failed: No such file or directory (os error 2)`。
2. `bridge status` 在读不到 `/tmp/.config/bridge/backends.json` 时直接按配置加载失败退出。

前序会话已在真实 MCP 链路上复现 5436/5437 的 `broker round-trip failed:
No such file or directory (os error 2)`；说明故障发生在控制面 relay 的
`codeg-mcp-workspace.py` → codeg 委派 broker UDS 路径，而不是 Go 侧 MCP 实现
（本仓没有 `get_session_info` 的 Go handler）。

## 根因

### 1. `get_session_info` 未被识别为 broker 工具

`deploy/codeg-mcp-workspace.py` 已为容器化 `codeg-server` 的
`--socket-path` 做 `/proc/<pid>/root` 改写，并给 `check_user_feedback`
加了缺失 socket 时的本地清晰错误门（`BROKER_TOOLS`）；但
`BROKER_TOOLS` 只有 `{"check_user_feedback"}`，遗漏了
`get_session_info`。因此：

- 当 `/proc` 改写找不到可用的 delegation socket（例如控制面仍运行旧版
  workspace 脚本，或 codeg-server 进程无法按 cmdline/exe 识别且原 socket
  名称漂移）时，`get_session_info` 仍被原样转给 codeg-mcp 子进程，最终只暴露出
  codeg-mcp 的原始 `broker round-trip failed: ... (os error 2)`；
- 没有任何路径诊断或可操作的错误提示。

同时，原有的 socket 名称漂移恢复只扫描“看起来像 codeg-server”的 pid root；
如果 codeg-server 进程完全不可识别，而任意 pid root 下存在唯一一个
`codeg-delegation-*.sock`，旧逻辑仍会漏恢复。

### 2. `bridge status` 对缺失配置没有降级

`cmdStatus` 直接调用 `mustRouter(*cfg)`；该函数对任何 `router.Load` 错误都打印
Stderr 并 `os.Exit(1)`。因此执行器/容器环境里 `$HOME=/tmp`、无
`backends.json` 时，只读健康命令 `bridge status` 以配置错误退出，而不是展示
“未配置后端”的空状态。

## 改动

### `deploy/codeg-mcp-workspace.py`

- `BROKER_TOOLS` 增加 `get_session_info`（与 `check_user_feedback` 一起），
  socket 缺失时返回带有工具名、socket 路径、搜索诊断和修复建议的清晰
  `isError` 文本，不再把原始 `os error 2` 泄漏给调用方；socket 恢复后仍自动放行
  真实 broker round-trip。
- `_find_socket_via_proc` 增加 phase-4 兜底：若无法识别 codeg-server pid，
  扫描所有 pid root 的原 socket 目录；仅当全局恰好存在唯一一个
  `codeg-delegation-*.sock` 时采用，多个候选保持原路径并在诊断中列出
  ambiguous 候选，不猜测。
- 日志中的受影响 broker 工具列表同步为
  `check_user_feedback, get_session_info`。

### `cmd/bridge/exec.go`

- `cmdStatus` 改用 `loadRouterConfig`：
  - `errors.Is(err, os.ErrNotExist)` 时输出
    `no backend config found: <path>` 与配置提示，返回退出码 0；
  - 其他错误（JSON 损坏等）仍按原行为打印 Stderr 并退出 1，不放宽真实配置错误。

### 回归测试

- `deploy/test_codeg_mcp_workspace_socket.py`：
  - `get_session_info` 纳入 `BROKER_TOOLS`、缺失 socket 返回清晰错误；
  - `get_session_info` 在非标准 `codeg-server` 路径下经 socket 改写完成 mock
    UDS broker round-trip，返回会话 JSON 且不含 `os error 2`；
  - 任意 pid root 唯一 socket 名称漂移可恢复；多候选歧义时不猜测。
- `cmd/bridge/exec_cover_test.go`：
  - `-config` 指向不存在文件时 `cmdStatus` 优雅输出并正常返回；
  - `BRIDGE_CONFIG` 指向不存在文件时同样优雅降级。

## 测试证据

```text
$ python3 -m py_compile deploy/codeg-mcp-workspace.py deploy/test_codeg_mcp_workspace_socket.py
# OK

$ python3 deploy/test_codeg_mcp_workspace_socket.py
Ran 26 tests in 0.037s
OK

$ go test -count=1 ./cmd/bridge/... ./internal/router/...
ok  github.com/stickland1101/bridge/cmd/bridge  25.669s
ok  github.com/stickland1101/bridge/internal/router  7.726s
```

缺配置实际二进制回测（临时构建）：

```text
$ HOME=<tmp> BRIDGE_CONFIG=<tmp>/.config/bridge/backends.json bridge status
rc=0
stdout:
no backend config found: <tmp>/.config/bridge/backends.json
status: no backends configured (missing backends.json; set BRIDGE_CONFIG or pass -config)
stderr: (empty)
```

## 部署后回测计划 / 待执行结果

本任务禁止部署，因此以下为**部署后必须执行**的线上回测项；当前分支的单测与
mock round-trip 不能替代线上证据。

1. 合并并部署：
   - 控制面更新到包含本分支的 beta；
   - 刷新 workspace aggregator（既有机制：`touch
     ~/.local/state/bridge/workspace-mcp.reload`；如 relay 镜像/挂载有变更则按
     compose 重建 `mcp-relay`）；
   - 确认控制面 `/home/collin/bridge/deploy/codeg-mcp-workspace.py` 已是新实现
     （`BROKER_TOOLS` 含 `get_session_info`、phase-4 fallback）。
2. 真实会话 `get_session_info` round-trip：
   - 新开 pi 会话调用 `mcp__codeg_mcp__get_session_info(session_id=5436)` 与
     `5437`（若历史会话已清理，改用当前活跃 session id）；
   - 期望：返回会话信息 JSON/状态，**不出现**
     `broker round-trip failed: No such file or directory (os error 2)`；
   - 检查 `workspace-mcp.log`：有 socket-path 改写（或直接路径存在）记录；无
     `broker gate: get_session_info not forwarded`。
3. broker socket 真缺失场景：
   - 临时不可达时调用 `get_session_info`，期望得到
     `get_session_info unavailable: broker socket unavailable: <path> ...`
     的清晰错误（含搜索诊断），而不是裸 `os error 2`。
4. `bridge status` 无配置：
   - 在无 `backends.json` 的执行器/临时 HOME 下运行
     `BRIDGE_CONFIG=$HOME/.config/bridge/backends.json bridge status`；
   - 期望：退出码 0，stdout 含 `no backend config found:` 与
     `no backends configured`，Stderr 为空。
5. 回测记录：把上述命令、退出码、真实 session 响应及日志片段写入后续结算报告。

**当前结果：未部署，线上 5436/5437 尚未复验；部署前不能宣称线上已修复。**

## 新问题

1. **会话迁移后 `/work/bridge` 挂载消失，原隔离工作区/会话目录也丢失**：
   迁移后的执行器 hostname 为 `ce8efb8de4b9`，`/work/bridge` 不存在
   （`/home/collin/bridge` 是指向它的悬空链接），前序 worktree
   `/work/bridge-mcpsess1018-1797388086` 与 `/tmp/lane-mcpsess1018/` 均不在。
   Gate0 的 `/work/bridge` 正面条件在本执行器上无法满足；本次按用户“从磁盘
   现状继续”要求，在独立新目录重新克隆 `beta@a6786a2` 并应用修复，未修改
   控制面、未写 `/work/bridge`。需要运维恢复 `/work/bridge` 共享挂载，或修正
   Gate0 对迁移后执行器的检查口径。
2. **迁移后本会话无 `codeg-mcp`/`lane_notify` 工具入口**：
   `/tmp/.pi/mcp.json` 仍指向 `/usr/local/bin/codeg-mcp`，但该二进制在迁移后的
   执行器不存在；因此本次无法调用 `lane_notify` 立即上报新问题，也无法在当前
   环境直接复跑 MCP 的真实 broker round-trip。需要在执行器镜像/挂载恢复该
   MCP 代理后补发 blocked/milestone 通知。
3. **部署滞后（既有同类问题）**：beta 中已有 socket 改写与 `check_user_feedback`
   gate，但线上仍复现原始 `os error 2`，说明控制面 workspace 脚本/relay 尚未
   更新到含修复的版本；本分支进一步补齐 `get_session_info` 与 phase-4 fallback，
   部署后才能线上复验。
