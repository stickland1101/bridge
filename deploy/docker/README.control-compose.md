# 控制面胶水层：Docker Compose 设计

一句话：**codeg 留在宿主 systemd，9 个胶水 service 进一个 Compose 栈，一行命令部署。**

## 现在是什么

控制面原来靠 5 条 cron（每分钟）+ 5 个 keepalive 脚本保活，`offload-keepalive.sh`
一个脚本里管 4 件事：mcp-relay :18990、transcript-sync daemon、exec-path-mirror，
以及一条控制面 -> 执行端的 SSH -R 隧道。该隧道已于 2026-12-02 随执行端下线删除，
2026-12-06 从 keepalive 脚本中同步移除；写死的 path-mirror 也退役，改由配置驱动的
executor-link 承担，不再复活旧转发。relay 和 dash 已经在 Docker 里
（`run-control-docker.sh`），其余 6 个还是宿主进程 + pidfile。

## Compose 里有什么

文件：`deploy/docker/compose.control.yml`，镜像 `bridge-control:local`（Dockerfile
新增 `control` target），9 个 service 只换 command/entrypoint：

| service | 跑什么 | 端口 | 特殊点 |
|---|---|---|---|
| relay | `bridge executor relay -all` | 18881/19002/19003/19004/19005（18880/19001 随 agent.json 删除已停用，2026-11-28 C6） | 沿用 run-control-docker.sh 的命令 |
| dash | `bridge dash` | 8765 | 必须 `pid: host`，否则 /proc 看不到宿主 |
| dash-tasks | `bridge dash`（带 tasks） | 8767 | 凭据只传 `-auth-file`（0600 文件），口令不进 argv/ps |
| mcp-relay | Python `codeg-mcp-relay` | 18990 | 必须 `pid: host` + 挂宿主 `/tmp` + `/usr/local/bin/codeg-mcp`；aggregator 烘入 control 镜像 |
| mcp-bridge | `bridge mcp-bridge` | 18995 | 依赖 mcp-relay healthy |
| transcript-sync | Python `claude-transcript-sync` | — | 挂 `~/.claude` + state + `.ssh`（目录只读，仅 known_hosts 单文件可写） |
| ui-proxy | `bridge ui-proxy` | 18771 | 入口先等 codeg 3080 就绪 |
| executor-link | `bridge executor-link run` | — | 配置驱动 tunnel/path-mirror；无目标空转健康，单目标隔离；见 `deploy/executor-link.example.yaml` |
| a2a-server | `a2a-server`（A2A v1.0） | 18993 | 强制 bearer 文件 + 镜像内 ACP adapter；见下节 |

共同点：`network_mode: host`（沿用原端口，外部零改动）、`restart: unless-stopped`、
`user: "1000:1000"`（与宿主 volume 属主一致）、`read_only: true`、
`cap_drop: ALL`、`healthcheck` + `init: true`。

## a2a-server 的两个必传参数（缺一个就崩溃循环）

`cmd/a2a-server` 现在在启动时强制要求两样东西，`compose.control.yml` 已经把两者
写进 command；entrypoint 只做校验/兜底，不会替你生成密钥：

1. **bearer 凭据** `-bearer-token-file /home/bridge/.local/state/bridge/a2a/bearer-token`
   （即宿主 `~/.local/state/bridge/a2a/bearer-token`，0600）。文件缺失、不可读或
   没有有效 token 时，entrypoint 直接退出并打印生成命令与重启命令，不再无声崩溃循环。
   生成（值不进 git、不进 argv、不被脚本打印）：
   ```bash
   umask 077
   mkdir -p ~/.local/state/bridge/a2a
   python3 -c 'import secrets; print(secrets.token_urlsafe(32))' > ~/.local/state/bridge/a2a/bearer-token
   chmod 0600 ~/.local/state/bridge/a2a/bearer-token
   ```
2. **真实 ACP adapter** `-acp-command /opt/bridge/acp-bun/claude-agent-acp`。
   control 镜像在 Dockerfile 的 control 阶段用
   `COPY --from=executor /opt/bridge/acp-bun /opt/bridge/acp-bun` 带上与执行端同一份
   claude-agent-acp 发布包（v0.109.1，构建时 sha256 校验），不依赖宿主 npm 全局安装。
   这个二进制是 bun 编译、glibc 动态链接，Alpine/musl 镜像自身跑不起来，所以
   a2a-server 像 mcp-relay 一样挂宿主 `/lib64`、`/lib/x86_64-linux-gnu`、`/etc/ld.so.cache`。
   连不上/被删掉时入口报“ACP adapter 不可执行”并提示重建 control 镜像。

adapter 凭据走 `-acp-env-file /home/bridge/.local/state/bridge/a2a/acp.env`
（宿主 0600）。文件不存在时 entrypoint 会创建一个空的 0600 文件并告警：
service 仍能 healthy、`/healthz` 与 AgentCard 可用，但真实 turn 会因缺凭据失败。
内容形如（值只写文件里）：`ANTHROPIC_AUTH_TOKEN=…`、`ANTHROPIC_BASE_URL=…`、
`ANTHROPIC_DEFAULT_SONNET_MODEL=…`、`DISABLE_TELEMETRY=1`。

`-cwd /home/bridge/.local/state/bridge/a2a/work` 是 `read_only: true` 下唯一可写的
scratch workspace（entrypoint 会 `mkdir -p`）；`HOME` 同样指到 state volume 的
`a2a/home`，让 claude/adapter 能写自己的配置。

验证：
```bash
curl -fsS http://127.0.0.1:18993/healthz                      # 200
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:18993/.well-known/agent-card.json  # 401
curl -fsS -H "Authorization: Bearer $(cat ~/.local/state/bridge/a2a/bearer-token)" \
  http://127.0.0.1:18993/.well-known/agent-card.json         # 200 + bridge-bearer
```

## 两个不能踩的坑

1. **mcp-relay 不能只挂端口。** 它 spawn 的 `codeg-mcp-workspace` 要连宿主
   `/tmp/codeg-delegation-<codeg-pid>.sock`，`--parent-pid` 必须是宿主 codeg 的
   真实 pid。容器隔离的 pid 命名空间 + 隔离的 /tmp 会让它直接失效，所以这个
   service 必须 `pid: host`，并把宿主 `/tmp`、`/usr/local/bin/codeg-mcp` 挂进去。
   aggregator 本体由 control 镜像烘入 `/usr/local/bin/codeg-mcp-workspace`
   （源 `deploy/codeg-mcp-workspace.py`），**不要**再挂宿主旧
   `~/.local/bin/codeg-mcp-workspace` wrapper、旧 checkout 的
   `deploy/codeg-mcp-workspace.py` 单文件或 `deploy-overrides/` 手工 override。
2. **dash 的 cgroup 水位在 compose 里会变差。** `run-control-docker.sh` 用的
   `--cgroupns=host` 在 compose 文件里没有对应字段，dash 的 codeg.service
   cgroup 卡片可能读到容器的视图而不是宿主的。如果这块卡片对你很重要，
   dash 就别进 compose，继续用 `run-control-docker.sh` 的方式跑。

## mcp-relay 重建（固化 lane_notify override）

`deploy/codeg-mcp-workspace.py` 是 aggregator 唯一源；control 镜像构建时把它
COPY 到 `/usr/local/bin/codeg-mcp-workspace`，`compose.control.yml` 的
`CODEG_MCP_BIN` 指向该路径，并显式固化
`CODEG_MCP_RELAY_BLOCKED_TOOLS=workspace_bash,workspace_sync,workspace_control_bash`
（`lane_notify` 不在名单）。按仓内文档重建即可自动带 `lane_notify` 工具表与
`BLOCKED_TOOLS` 配置，不再依赖宿主旧 checkout 或手工单文件挂载。

只重建 mcp-relay（控制面 repo 根目录执行，需 sudo docker）：

```bash
sudo docker build -f deploy/docker/Dockerfile --target control \
  --build-arg VERSION="$(./bridge version 2>/dev/null | awk '{print $NF}' || echo dev)" \
  -t bridge-control:local .
sudo docker compose -f deploy/docker/compose.control.yml up -d --force-recreate mcp-relay
python3 deploy/check_mcp_relay_override.py --live
```

`check_mcp_relay_override.py` 默认做静态校验（Dockerfile/compose/仓内工具表）；
加 `--live` 会进容器核对 `/usr/local/bin/codeg-mcp-workspace` 的 sha256 与仓内
`deploy/codeg-mcp-workspace.py` 一致，且 `WORKSPACE_NAMES` 含 `lane_notify`、
relay 的 `BLOCKED_TOOLS` 为三件套且不含 `lane_notify`。全栈重建仍用
`bash deploy/docker/run-control-compose.sh`（先静态预检、末尾自动跑同一 `--live`
校验，失败即整脚本失败）。

缺失时 fail-loud（MCP-RELAY-NOTIFY-OVERRIDE-V2）：Dockerfile 构建期 grep 断言
镜像内 aggregator 含 `lane_notify` 定义/handler 与 `check_user_feedback` 的
`BROKER_TOOLS` 门；relay 本身默认 `CODEG_MCP_BIN` 即镜像内路径，启动时
`aggregator_problems()` 校验缺失/不可执行/缺 handler/broker 门/`BLOCKED_TOOLS`
封禁必备工具，任一命中即打日志退出不监听（不再是 TCP 健康检查绿但工具静默
消失）。`CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK=1` 是显式测试/调试逃生口，
生产 compose 禁止设置（静态校验会拦）。

## 密钥

不在 env 里。`mcp-relay.secret` / `ui-proxy.auth` / `dash-tasks.auth` 仍是
`~/.local/state/bridge` 下的 0600 文件，经 state volume 以原路径挂进容器。
`control.env.example` 里只有镜像名、版本、执行端地址，不要往里面写密钥。

口令也不进命令行参数：dash-tasks 的 entrypoint 只传
`-auth-file /home/bridge/.local/state/bridge/dash-tasks.auth`，
`ps` / `docker top` 只能看到路径。`bridge dash -auth user:pass` 仍兼容但已废弃；
`-auth-file` 权限不是 0600（组/其他位有任何权限）时 dash 拒绝启动。
轮换（值只写文件，不要贴到聊天/工单；重启面板后生效）：

```bash
umask 077
python3 -c 'import secrets; print("collin:" + secrets.token_urlsafe(24))' \
  > ~/.local/state/bridge/dash-tasks.auth
chmod 0600 ~/.local/state/bridge/dash-tasks.auth
docker compose -f deploy/docker/compose.control.yml up -d --no-deps dash-tasks
```


## 上线

先确认 `deploy/docker/control.env` 存在（从 `control.env.example` 复制并
`chmod 600`）；脚本会强制用 `docker compose --env-file deploy/docker/control.env`，
缺失时直接退出，避免漏掉镜像/版本变量后回到默认旧镜像。

```bash
cp deploy/docker/control.env.example deploy/docker/control.env
chmod 600 deploy/docker/control.env
bash deploy/docker/run-control-compose.sh
```

它会先打 `bridge sched leases` 让你看一眼当前会话，停掉旧拉起源，注释掉
4 条 bridge keepalive cron（colab-lab 的 harness 不动），构建镜像，`up -d`，
最后自检 9 个端口 + 两个 health 端点。relay 服务在 compose 中固定
`user: "1000:1000"`（读宿主 0700 executors 策略目录）；若策略目录不可读，
入口会直接失败退出且 healthcheck 报不健康，不会静默降级为单后端。

**切的时机：** 隧道和 relay 重启会有约 30 秒的 MCP / relay 闪断，正在跑的
会话的 MCP 调用会断一下。等主任务 Phase 4 验证完、没有活跃会话时再切，
或者接受这 30 秒闪断。transcript-sync 重启是安全的，它按轮次恢复。

## 回滚

```bash
sudo docker compose -f deploy/docker/compose.control.yml down
crontab ~/.local/state/bridge/crontab.bak-<日期>   # 恢复 cron
```

1 分钟内 cron 把宿主进程全部拉回；relay/dash 用回 `run-control-docker.sh`。
容器停了之后宿主端口会空出来，不会抢端口。

## 校验（不动现网）

```bash
docker compose -f deploy/docker/compose.control.yml config   # 只解析，不启动
python3 deploy/test_mcp_relay_override_persist.py             # 静态回归
python3 deploy/check_mcp_relay_override.py                    # 静态部署校验
```

`config` 能过只说明 YAML 和变量没错，不代表镜像能建成。构建要 sudo
（collin 不在 docker 组里），上线那一步才会真正 build。
