# 远端 codeg-mcp：WebSocket 桥（Colab）

## 1. 问题

`codeg-mcp` 必须与 codeg-server 同机：`--parent-pid` 是 codeg 的 PID，
delegation socket 只在本机。常驻执行端（agent-sandbox）用控制面 → 执行端的
SSH `-R` 把 MCP stdio 转回控制面；Colab 不能被控制面 SSH 回连，因此远端
自定义 agent 会提示 `MCP server "codeg-mcp" failed to start`。

## 2. 架构

```text
Colab codeg-mcp (wrapper)                 control
  /usr/local/bin/codeg-mcp                 127.0.0.1:18990
        │  WSS /v1/mcp                            ▲
        └────────► HTTPS/WSS 入口 ──► bridge mcp-bridge ─┘
                   (Cloudflare/nginx)     127.0.0.1:18995
                                               │
                                        codeg-mcp-relay.py
                                               └─ codeg-mcp
```

- `bridge mcp-bridge`：WebSocket ↔ TCP 桥；校验 `X-Bridge-Mcp-Secret`，
  把 secret + 客户端首帧的 args 写进 TCP relay 的 JSON 头。
- 客户端是 `internal/mcpbridge/client.py`，`acp-remote -mcp-tunnel`（默认开）
  会在每次会话前安装到执行端 `/usr/local/bin/codeg-mcp`，并把
  `/tmp/.bridge-mcp.secret`、`/tmp/.bridge-mcp.url` 下发为 0600。
- 不覆盖已有的非 bridge 客户端：检测到文件存在但不含
  `bridge-ws-mcp-client` 标记时保留并告警。

## 3. 控制面启动

```bash
# 与现有 codeg-mcp-relay 共用同一个 secret（默认 0600）
~/.local/bin/bridge mcp-bridge \
  -listen 127.0.0.1:18995 \
  -target 127.0.0.1:18990 \
  -secret-file ~/.local/state/bridge/mcp-relay.secret
```

用 `deploy/mcp-bridge-keepalive.sh` + 用户 cron 常驻（已在 crontab）：

```bash
deploy/mcp-bridge-keepalive.sh start|status|stop
# * * * * * /bin/bash .../deploy/mcp-bridge-keepalive.sh
```

`/healthz` 返回 `ok`。

## 4. 公网入口

**已通过 Cloudflare remote-managed tunnel 生效**（2026-11-22）：

```text
colab.uglycat.cc/v1/mcp -> http://127.0.0.1:18995
```

ingress 由 `colab-lab/harness/deploy_cf.py` 的 API token 下发，不需要 root；
backup 在 `~/.local/state/bridge/cf-ingress-backup-*.json`。验证：

```bash
curl -s -o /dev/null -w '%{http_code}\n' https://colab.uglycat.cc/v1/mcp   # 401
```

如果换域名/入口，要求：

- 保留 `Upgrade`/`Connection` 头（WebSocket）；
- 只允许 HTTPS/WSS；secret 在 WebSocket 头里，不要放进 URL 查询串；
- 若使用 Cloudflare Tunnel，hostname 的 ingress 指向
  `http://127.0.0.1:18995`（或同机 nginx）。
- 默认客户端 URL 是 `wss://colab.uglycat.cc/v1/mcp`；用
  `acp-remote -mcp-url wss://.../v1/mcp` 或环境变量 `CODEG_MCP_WS_URL`
  覆盖。

**没有这条入口时**：`mcp-bridge` 和客户端都已安装/测试，但 MCP 连接会失败，
ACP 会话本身仍然可用（host fs/terminal 由 codeg 提供）。

2026-11-22 回归：Colab 上的 Python 客户端经
`wss://colab.uglycat.cc/v1/mcp` → 控制面 bridge → fake TCP relay，
收到 `ECHO:hello`，TCP 头含 secret/args；错误 secret 在公网返回 401。
随后用真实 codeg-mcp 参数验证：initialize 返回 `codeg-mcp 0.47.0`，
`tools/list` 返回 13 个工具（含 `get_session_info`、`workspace_*`）。

## 5. 验证

本地/无公网入口时：

```bash
# 1) Go 桥端到端（fake TCP relay）
go test ./cmd/bridge -run MCPBridge -v

# 2) Python 客户端端到端（在 Colab/执行端，用 websockets 起 echo 服务）
#    客户端应输出 META:{...} 和后继 ECHO:<bytes>

# 3) acp-remote 安装检查
acp-remote -backend colab ... -log
# 远端应看到：
#   /usr/local/bin/codeg-mcp       0755，首行 #!/usr/bin/env python3
#   /tmp/.bridge-mcp.secret        0600
#   /tmp/.bridge-mcp.url           0600
```

接入真实 codeg 后，远端 Claude 的 `codeg-mcp` host tools
（feedback/sessions/automations/taskboard）应恢复；如果仍失败，先看
`/tmp/codeg-mcp-relay-client.log` 和 bridge 的 `mcp-bridge` 日志。

## 5.1 delegation socket 缺失/子进程退出时的降级（LANE-NOTIFY-SOCKET-V2）

`codeg-mcp-workspace` 聚合器自己实现 `lane_notify` 与 `workspace_*`，原生
`codeg-mcp` 只是它代理的子进程。子进程不可用时聚合器不再退出：

- 启动时 `--socket-path` 不可达：记 `MCP-SOCKET-MISSING`，不拉起注定失败的
  子进程；
- 子进程中途退出/写失败：记 `MCP-DEGRADED`，只把 codeg-backed 工具标为不可用；
- `initialize` 由聚合器本地应答（含降级说明），`tools/list` 至少返回
  `lane_notify`/`workspace_*`；
- `check_user_feedback`/`get_session_info` 等 broker 工具与原生工具返回明确
  错误（`codeg-mcp unavailable: ...` 或 socket unavailable），不再静默消失或
  挂到客户端超时。

acp-remote 侧就绪门只对真正的 `session/new`/`session/load` RPC 生效（不按
字符串子串匹配，prompt 文本里出现 `session/new` 不会误触发）。门由
`BRIDGE_MCP_READY_GATE` 控制：

- 默认（未设/空/`degrade`/`warn`/`warn-only`）：降级模式。wrapper 晚落位
  先在 cwd 门路径有界等待 `2s+4s+8s=14s`，initialize 探活按 `2s+4s=6s`
  重试；仍缺失（含 `codeg-mcp` 条目丢失、wrapper 未生效/缺失/握手失败、
  原生 server 探活失败）只记结构化
  `MCP-READY-WARN trace=<trace> servers=<n> reason=<reason> err=<err> mode=degrade`
  然后继续跑 lane（可能没有 `lane_notify`，但优先干活，绝不秒杀）；
- `strict`/`on`/`1`/`true`/`yes`/`fail-closed`：严格模式。仍按旧行为显式拒绝：
  `MCP-LANE-PROVIDER-FAIL` / `MCP-WRAPPER-FAIL` / `MCP-READY-FAIL` 回
  JSON-RPC 错误并拒绝 `session/new`，迁移接管记
  `MIGRATE-TAKEOVER-MCP-FAIL` 拒绝 `session/load`；
- `off`/`0`/`false`/`no`/`disable`/`disabled`：运维逃生口，整门跳过（不等待、
  不探活、不拒绝）。未识别的值按默认降级处理。

## 6. 安全边界

- secret 与现有 `mcp-relay.secret` 相同；泄露它等于能调用控制面的
  `codeg-mcp-workspace`。入口必须 TLS，且只暴露 `/v1/mcp`。
- 桥只允许 `codeg-mcp-relay` 白名单里的参数；单参数 <=8KB、最多 64 个。
- 客户端/secret 在执行端为 0600；`acp-remote` 显式 chmod（旧执行端的
  tar 解包会按 0644 落盘）。
