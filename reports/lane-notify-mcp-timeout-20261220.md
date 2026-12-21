# lane_notify MCP 不可达：根因与修复（2026-12-20）

分支：`fix/bridge-lane-notify-mcp-20261220`
marker：`LANE-NOTIFY-MCP-DONE`
lane：`lane-notify-mcp-20261220`
基线：`main` `426434b`（隔离 clone `/work/bridge-notify-mcp-20261220`）

## Gate0 / 隔离

- 执行器 hostname：`8c22f97494ba`（12 位 hex 不单独当沙箱证据）；正面确认
  `/work` 存在且目标仓可经 capability broker 凭据访问（`cred-git-helper` +
  `code.stickland.top` insteadOf rewrite），`df -h /work` 可用约 107 GiB
  （>= 20 GiB）。
- 用 broker 凭据 URL `git clone` 到隔离目录，分支只推自己的
  `fix/bridge-lane-notify-mcp-20261220`；未匿名克隆私仓、未直推 main。
- 临时文件只写 `/tmp/lane-notify-mcp/`。

## 结论

**根因（已复现）**：聚合器 `deploy/codeg-mcp-workspace.py` 的 `tools/list`
会同步等待原生 `codeg-mcp` child 最多 **30s**；而 pi-mcp 的默认单请求超时
也是 **30s**（`DEFAULT_REQUEST_TIMEOUT_MS = 30_000`）。当 child 进程活着、
但拨不通 relay（ws wrapper 对不可达 URL 无限重试）时，child 永远不回
`tools/list`，聚合器等满 30s 才回退本地工具表；客户端在 30s 已经先超时，
整个 MCP server 被判失败，`lane_notify` 从未注册，inbox 自然没有事件。
这同时解释了「codeg-mcp 连接超时」和「lane_notify/inbox 缺失」，与超时
URL 指向哪个 host 无关。

## 假设表与 probe 证据

| # | 假设 | 检查点 | 证据 | 判定 |
|---|---|---|---|---|
| H1 | mcp-relay override 挂载旧/缺聚合器，导致 `lane_notify` 工具表缺失 | `deploy/docker/compose.control.yml` 的 bind、`CODEG_MCP_BIN`、`deploy/check_mcp_relay_override.py` | `PASS static: Dockerfile/compose/aggregator/relay/docs`；override 源为 `../codeg-mcp-workspace.py` → `/usr/local/bin/codeg-mcp-workspace-override`，`CODEG_MCP_BIN` 指向该路径；`test_mcp_relay_override_persist.py` 43 tests OK | 排除（当前 main） |
| H2 | `lane_notify` 定义/分发被删，或被 relay 的 `BLOCKED_TOOLS` 摘除 | `WORKSPACE_TOOLS`、`def lane_notify`、`name == "lane_notify"`、relay 默认封禁名单 | 定义与 dispatch 均在；默认封禁只有 `workspace_bash,workspace_sync,workspace_control_bash`；`test_lane_notify_inbox.py` 14 tests OK | 排除 |
| H3 | 租约侧 `mcp.json` 注入丢 `lane` feature / 指错命令 | `cmd/acp-remote/mcp_rewrite.go` 的 `ensureLaneFeature`/basename swap；`pi-acp-mcp-patched-dist.js` 的 `writeProjectMcpConfig` | `lane` 会补进 codeg-mcp 条目的 `--features`；command 按 wrapper 路径改写；全仓 `example.test` 只出现在测试/fixture，生产配置没有 | 未证实 `example.test` 来源；需 7082/7085 原文 |
| H4 | child 活着但不可达 → `tools/list` 等 30s，撞客户端 30s 超时 | 挂起 child 端到端 probe；pi-mcp 超时常量 | probe：`elapsed=30.1s` 才回 `tools/list`（含 lane_notify）；pi-mcp `DEFAULT_REQUEST_TIMEOUT_MS = 30_000` | **确认，主因** |

H3 附注：本会话 `/tmp/.bridge-mcp.url` 指向配置的 relay（非 `example.test`），
`.pi/mcp.json` 的 codeg-mcp 条目有可用的 delegation socket 路径。仓库与本地
状态里没有 `7082/7085` 的结算原文，因此无法确认报告里 `example.test` 是真实
URL、占位/脱敏值，还是别的会话写进共享 `/tmp` 文件的旧值。

## 修复（最小）

`deploy/codeg-mcp-workspace.py`：

1. `tools/list` 等 child 的上限从硬编码 30s 改为 `CHILD_LIST_TIMEOUT`，
   默认 **10s**，可用 `CODEG_MCP_CHILD_LIST_TIMEOUT` 覆盖（非正数/非法值
   回落默认）。给 pi-mcp 的 30s 预算留出余量。
2. 超时后把 pending 条目标记 `discard`：child 迟到的 `tools/list` 回包被
   吞掉，不再作为带旧 id 的 unsolicited response 发给客户端；child 死亡
   清理时也跳过这些条目。

`deploy/test_codeg_mcp_workspace_degraded.py`：新增
`test_hung_child_keeps_lane_tools_within_client_budget`，用真实聚合器
stdio 端到端驱动一个「活着但永不回答」的 child，断言 1s 预算内回退且
`lane_notify` 仍在。

## 冒烟

修改模块（真实聚合器脚本，非纯 unit）：

```
# 修复后
python3 deploy/test_codeg_mcp_workspace_degraded.py
# Ran 3 tests in 1.316s / OK

# 同一新测试跑在 HEAD 旧聚合器上（先失败证据）
python3 -m unittest ...test_hung_child_keeps_lane_tools_within_client_budget
# subprocess.TimeoutExpired: ... timed out after 30 seconds
# Ran 1 test in 30.081s / FAILED (errors=1)

# 迟到回包 probe（timeout=1s，child 2s 后才回 tools/list）
# id2_responses=1  contains_late_bogus=False  contains_lane_notify=True
```

真实 `lane_notify` MCP 调用（本会话，原文脱敏为关键字段）：

```
{"ok": true, "lane_id": "lane-notify-mcp-20261220", "seq": 1, "kind": "start",
 "path": "~/.local/state/bridge/lane-inbox/lane-notify-mcp-20261220/1-start-...json",
 "dedup": false}
{"ok": true, "lane_id": "lane-notify-mcp-20261220", "seq": 2, "kind": "milestone",
 "path": "~/.local/state/bridge/lane-inbox/lane-notify-mcp-20261220/2-milestone-...json",
 "dedup": false}
```

其它回归：

```
python3 deploy/test_lane_notify_inbox.py                        # 14 tests OK
python3 deploy/test_codeg_mcp_workspace_socket.py               # 30 tests OK
python3 deploy/test_mcp_relay_override_persist.py               # 43 tests OK
python3 deploy/check_mcp_relay_override.py                      # MCP-RELAY-OVERRIDE-CHECK-OK
python3 deploy/test_codeg_mcp_relay_filter.py                   # FAILS: []
python3 deploy/test_codeg_mcp_relay_lifecycle.py                # 12 tests OK
```

未覆盖：真实 control 面容器重建后的 live MCP 握手；本沙箱没有 Docker
daemon / 活跃 lease。上线后需重建 mcp-relay 并做一次真实会话复测。

## 新问题

1. `/tmp/.bridge-mcp.url` 与 `/tmp/.bridge-mcp.secret` 是固定共享路径（非
   每会话）。同一宿主机上并发会话会互相覆盖 URL/secret；旧的或别处的
   内容也可能让 wrapper 拨向错误 URL。这与报告中的 `example.test` 现象
   一致，但本沙箱没有原文可证实。建议 PLAN：改为每会话目录或由
   acp-remote 注入 `CODEG_MCP_WS_URL_FILE`/`CODEG_MCP_WS_SECRET_FILE`。
2. `forward()` 对已发出但客户端已取消/超时的调用仍保留 pending；child
   迟到回包会带旧 id 发出（本次只修了 `tools/list` 路径）。建议 PLAN：
   统一 discard/cancel 处理。
3. `7082/7085` 的结算原文与 `example.test` 的真实来源不在本沙箱；若该 URL
   来自 lease 的 `-mcp-url` 或共享 `/tmp` 文件，需按上面 1 继续收紧。
   本次修复保证即使 URL 不可达，`lane_notify` 也不会因 30s 等待而丢失。
