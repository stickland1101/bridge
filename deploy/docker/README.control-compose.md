# 控制面胶水层：Docker Compose 设计

一句话：**codeg 留在宿主 systemd，10 个常驻胶水 service（另 3 个 profile 服务）进一个 Compose 栈，一行命令部署。**

## 现在是什么

控制面原来靠 5 条 cron（每分钟）+ 5 个 keepalive 脚本保活，`offload-keepalive.sh`
一个脚本里管 4 件事：mcp-relay :18990、transcript-sync daemon、exec-path-mirror，
以及一条控制面 -> 执行端的 SSH -R 隧道。该隧道已于 2026-12-02 随执行端下线删除，
2026-12-06 从 keepalive 脚本中同步移除；写死的 path-mirror 也退役，改由配置驱动的
executor-link 承担，不再复活旧转发。relay 和 dash 已经在 Docker 里
（`run-control-docker.sh`），其余 6 个还是宿主进程 + pidfile。

## Compose 里有什么

文件：`deploy/docker/compose.control.yml`，镜像 `bridge-control:local`（Dockerfile
新增 `control` target），10 个常驻 service + 3 个 profile 服务只换 command/entrypoint：

| service | 跑什么 | 端口 | 特殊点 |
|---|---|---|---|
| relay | `bridge executor relay -all` | 依策略；本 compose 的健康检查为 18881 | 需要宿主 `/home/collin/.config/bridge/relay.env` |
| dash | `bridge dash` | 8765 | 必须 `pid: host`，否则 /proc 看不到宿主 |
| dash-tasks | `bridge dash`（带 tasks） | 8767 | 凭据只传 `-auth-file`（0600 文件），口令不进 argv/ps |
| mcp-relay | Python `codeg-mcp-relay` | 18990 | 必须 `pid: host` + 挂宿主 `/tmp` + `/usr/local/bin/codeg-mcp`；只读挂仓内 aggregator 单文件 |
| mcp-bridge | `bridge mcp-bridge` | 18995 | 依赖 mcp-relay healthy |
| transcript-sync | Python `claude-transcript-sync` | — | 挂 `~/.claude` + state + `.ssh`（目录只读，仅 known_hosts 单文件可写） |
| ui-proxy | `bridge ui-proxy` | 18771 | 入口先等 codeg 3080 就绪 |
| executor-link | `bridge executor-link run` | — | 配置驱动 tunnel/path-mirror；无目标空转健康，单目标隔离；见 `deploy/executor-link.example.yaml` |
| a2a-server | `a2a-server`（A2A v1.0） | 18993 | 强制 bearer 文件 + 镜像内 ACP adapter；见下节 |
| laneq-owner（profile `laneq`） | `entrypoint-laneq-owner.sh`：`bridge laneq sink`（shadow）+ `bridge laneq serve` | 127.0.0.1:8791 / 127.0.0.1:8790 | 默认不启动；需宿主 0600 `/home/collin/.config/bridge/laneq.env`（`BRIDGE_LANE_DISPATCH_TOKEN`）；loopback-only、默认 shadow，real 需 `BRIDGE_LANE_ALLOW_REAL=1` + `CODEG_TOKEN`；见 `scripts/laneq-deploy-owner-smoke.sh` |
| reconciler-owner（常驻默认） | `entrypoint-reconciler-owner.sh`：`bridge reconciler-owner serve`（默认 60s shadow tick，单写者） | — | 随默认 `up -d` 启动；写 `bridge.db` 的 `lanes`/`lane_events`/`dynconc_*`，只观测不派发；state rw + codeg 只读挂载；healthcheck 校验 `status` fresh 且四表非空；见 `scripts/reconciler-owner-coldstart-smoke.sh` |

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

## reconciler-owner 默认常驻（shadow 单写者）

`reconciler-owner` 没有 profile，默认 `up -d` 就会启动；`deploy-chain switch`
遇到 `bridge-reconciler-owner` 容器缺失时会默认自动创建（不再被 absent-skip
静默跳过），并对它执行 `healthcheck-reconciler-owner` 探针。它不派发、不改
codeg 设置，只做 lane 对账和 dynconc shadow tick，并写入统一 DB 的
`lanes`、`lane_events`、`lane_queue`、`lane_bindings`、`changes`、`trains`、
`pipeline_events`、`dynconc_ticks`、`dynconc_state`、`dynconc_metrics`。
queue/bindings 与 pipeline 三表默认开启（`BRIDGE_OWNER_MATERIALIZE=1` /
`BRIDGE_OWNER_PIPELINE=1`），healthcheck 会在对应表为空时 fail-closed；
逃生开关为 `BRIDGE_OWNER_MATERIALIZE=0`（仅停两表物化）与
`BRIDGE_OWNER_PIPELINE=0`（仅停三表物化，healthcheck 同步跳过三表非空要求；
其余 tick/表继续）。非法开关值 entrypoint/healthcheck 都 fail-closed。
`pipeline_events` 默认每个 tick 做双限保留（最新 200000 行 / 30 天，最旧的先删，每个现存 change/train 的最新事件始终保留），逃生开关
`BRIDGE_OWNER_PIPELINE_RETENTION=0`；上下限用
`BRIDGE_OWNER_PIPELINE_RETENTION_MAX_ROWS` / `_MAX_AGE_DAYS` 覆盖（0 分别表示不设该限）。
默认 `BRIDGE_RECONCILER_ENABLED=1`；逃生关闭设 `BRIDGE_RECONCILER_ENABLED=0`
（容器保持 Up、不跑 tick、不写库，healthcheck 返回 disabled 健康态）。
单写者由 `bridge reconciler-owner serve` 在 `bridge.db` 旁持有的
`.reconciler-owner.lock`（flock 排他锁，进程退出内核自动释放）保证，第二个
owner 进程会 fail-closed 退出 1。
状态自检：

```bash
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env \
  exec -T reconciler-owner /usr/local/bin/healthcheck-reconciler-owner
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env \
  exec -T reconciler-owner /usr/local/bin/bridge reconciler-owner status \
    -db /home/bridge/.local/state/bridge/bridge.db -max-age 3m
```

宿主 systemd 等价单元是 `deploy/systemd/bridge-reconciler-owner.service`（不要与
compose 同时启用，二者都靠 SQLite writer lock 保证单写者）。临时停用可
`docker compose ... stop reconciler-owner`；持久回滚可移除该 service 或停用
systemd unit，已落库的只读观测行保留供审计。

## laneq-owner canary 启用/回滚（profile `laneq`）

默认 `docker compose ... up -d` 不会启动 `laneq-owner`；opt-in 步骤如下：

```bash
# 宿主生成 0600 env 文件（值不进 git/argv/日志）
umask 077
python3 -c 'import secrets; print("BRIDGE_LANE_DISPATCH_TOKEN=" + secrets.token_urlsafe(32))' \
  > /home/collin/.config/bridge/laneq.env
printf '%s\n' 'BRIDGE_LANE_SINK_MODE=shadow' >> /home/collin/.config/bridge/laneq.env
# Shadow isolation is mandatory: the entrypoint/serve guard refuses shared or
# implicit production state. /tmp is host-shared and mounted into the container.
printf '%s\n' \
  'BRIDGE_LANE_QUEUE=/tmp/laneq-shadow/lane-queue.db' \
  'BRIDGE_DISPATCH_LEDGER=/tmp/laneq-shadow/dispatches.jsonl' \
  'BRIDGE_LANE_SINK_LEDGER=/tmp/laneq-shadow/laneq-sink.jsonl' \
  >> /home/collin/.config/bridge/laneq.env
chmod 0600 /home/collin/.config/bridge/laneq.env

# 只启动 laneq canary（默认 shadow 记账；不触碰生产 codeg 设置）
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env \
  --profile laneq up -d laneq-owner
curl -fsS http://127.0.0.1:8790/healthz
curl -fsS http://127.0.0.1:8791/healthz
```

`run-control-compose.sh` 在检测到 0600/0400 的 `laneq.env` 时也会自动带
`--profile laneq` 全栈启动；不能启用时保持文件不存在即可。回滚：

```bash
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env \
  --profile laneq stop laneq-owner
# 彻底移除并回到无 owner/shadow 记账状态：
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env \
  --profile laneq down --remove-orphans laneq-owner
```

`laneq serve` 的 pause/resume 仍走 `bridge laneq pause|resume`（队列 DB 卷内），
pause 时只停新派发且 sink 保持 loopback 健康；真实派发不在默认 canary 范围。

切流到常驻 owner 前先跑只读闸门（keeper 备票>=6 / 双派零 / 补位<=1min；
无证据时故意 NO-GO）：

```bash
BRIDGE_LANE_QUEUE=/tmp/laneq-shadow/lane-queue.db \
BRIDGE_DISPATCH_LEDGER=/tmp/laneq-shadow/dispatches.jsonl \
  bash scripts/laneq-cutover-preflight.sh
```

## 两个不能踩的坑

1. **mcp-relay 不能只挂端口。** 它 spawn 的 `codeg-mcp-workspace` 要连宿主
   `/tmp/codeg-delegation-<codeg-pid>.sock`，`--parent-pid` 必须是宿主 codeg 的
   真实 pid。容器隔离的 pid 命名空间 + 隔离的 /tmp 会让它直接失效，所以这个
   service 必须 `pid: host`，并把宿主 `/tmp`、`/usr/local/bin/codeg-mcp` 挂进去。
   aggregator 由 Compose 从同一 checkout 单文件挂入。**不要**再叠加宿主旧
   `~/.local/bin` wrapper、旧 checkout 或 `deploy-overrides/` 手工挂载。
2. **dash 的 cgroup 水位在 compose 里会变差。** `run-control-docker.sh` 用的
   `--cgroupns=host` 在 compose 文件里没有对应字段，dash 的 codeg.service
   cgroup 卡片可能读到容器的视图而不是宿主的。如果这块卡片对你很重要，
   dash 就别进 compose，继续用 `run-control-docker.sh` 的方式跑。

## mcp-relay 重建（固化 lane_notify override）

`compose.control.yml` 把同一 checkout 的 `deploy/codeg-mcp-workspace.py`
只读挂到 `/usr/local/bin/codeg-mcp-workspace-override`（源路径相对 Compose 文件，
不走 `/home/collin/bridge` 工作区挂载）。`CODEG_MCP_BIN` 指向该挂载点，且显式固化
`CODEG_MCP_RELAY_BLOCKED_TOOLS=workspace_bash,workspace_sync,workspace_control_bash`
（放行 `lane_notify`）。此目标不烘入镜像，缺挂载不会回落到镜像副本。

只重建 mcp-relay（在包含本修复的 checkout 根目录执行；需 Docker Compose v2、
`deploy/docker/control.env` 及系统 Python 的 PyYAML，例如 `python3-yaml`）：

```bash
python3 deploy/check_mcp_relay_override.py
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env build mcp-relay
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env up -d --force-recreate mcp-relay
sudo python3 deploy/check_mcp_relay_override.py --live
```

静态校验检查源文件、Compose 挂载/env 与工具定义。`--live` 还用 Docker 核对
容器的只读 bind 来源、文件 SHA256、实际工具表与 `BLOCKED_TOOLS`。全栈重建仍用
`bash deploy/docker/run-control-compose.sh`：先预检，末尾 `--live`，失败即退出。

缺失时 fail-loud：bind 使用 `create_host_path: false`，源文件不存在时 Docker
报错，不创建目录；漏挂、挂入不可执行文件、缺 `lane_notify` 定义/handler/dispatch、
缺 `check_user_feedback` 的 broker 门或封禁必备工具时，relay 在监听前报错退出。
`CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK=1` 仅供本地调试，生产 Compose 禁止设置。

## 密钥

`mcp-relay.secret` / `ui-proxy.auth` / `dash-tasks.auth` 仍是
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

两类文件都必须存在且可读（建议权限 `0600`）：

- `deploy/docker/control.env`：从 `control.env.example` 配置，脚本通过 Compose 的
  `--env-file` 读取镜像名、版本等插值变量。
- `/home/collin/.config/bridge/relay.env`：直接注入 relay 服务的环境（服务级
  `env_file`），不是 Compose 插值文件。文件不进 Git，不要打印其内容。

启动脚本会在停旧服务之前检查这两个文件。只重建生产 `bridge-relay` 请用
`python3 deploy/relay-spec-guard.py plan` / `rebuild`，不要改用独立 `compose.relay.yml`。
守卫固定 `--user 1000:1000 --env-file /home/collin/.config/bridge/relay.env`；
`docker inspect` 无法显示注入环境变量的文件来源。

```bash
cp deploy/docker/control.env.example deploy/docker/control.env
chmod 600 deploy/docker/control.env
bash deploy/docker/run-control-compose.sh
```

它会先打 `bridge sched leases` 让你看一眼当前会话，停掉旧拉起源（含宿主
`bridge-reconciler-owner.service`，避免和 compose 默认单写者双跑），注释掉
4 条 bridge keepalive cron（colab-lab 的 harness 不动），构建镜像，`up -d`，
最后自检 9 个端口 + 两个 health 端点，并用 `healthcheck-reconciler-owner` 确认
默认常驻 owner 已跑出新鲜 shadow tick；失败直接退出，不宣称部署完成。relay 服务在 compose 中固定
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
docker compose -f deploy/docker/compose.control.yml config --quiet # 不打印展开的环境值
python3 deploy/relay-spec-guard-regress.py                   # fake Docker/Curl，不启容器
python3 deploy/test_mcp_relay_override_persist.py             # 静态回归
python3 deploy/check_mcp_relay_override.py                    # 静态部署校验
```

`config` 能过只说明 YAML 和变量没错，不代表镜像能建成。构建要 sudo
（collin 不在 docker 组里），上线那一步才会真正 build。
