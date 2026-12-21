# Docker 部署：分发端（relay）与执行端（serve）

本文给出 bridge 的容器化部署方式。**默认交付仍是单二进制 + systemd**；Docker
方案适合不方便装 systemd、需要统一镜像/资源限额、或想在一台机器上快速起
relay 与多个执行端的场景。

术语与项目保持一致：

| 角色 | 组件 | 职责 |
|---|---|---|
| 分发端 | `bridge relay` | 控制面中继：接收执行端主动注册，为每个后端开本机端口供 shim 连接 |
| 执行端 | `bridge serve -connect` | 只发起一条出站 WSS，把 exec / session / fs / sysinfo 挂到 relay 上 |
| 控制面 shim | `bridge shim` | 仍跑在宿主/codeg 侧，`backends.json` 指向 relay 的后端端口 |

```
codeg/pi-acp ──► bridge shim ──► 127.0.0.1:19001（relay 容器后端端口）
                                      ▲
                                      │ 同一隧道
执行端容器 bridge serve ──出站 WSS──► relay:8780/v1/tunnel/register
```

---

## 1. 镜像与构建

文件：

| 文件 | 作用 |
|---|---|
| `deploy/docker/Dockerfile` | 多阶段构建，`--target relay` / `--target executor` |
| `deploy/docker/entrypoint-relay.sh` | 读 `RELAY_TOKEN(_FILE)`、拼 `-backend`、exec |
| `deploy/docker/entrypoint-executor.sh` | 读 `BRIDGE_TOKEN(_FILE)`、拼 serve 参数、以 bridge 用户运行 |
| `deploy/docker/healthcheck-*.sh` | relay 查 `/v1/health`；executor 查 PID 1 |
| `deploy/docker/compose.relay.yml` | 分发端 compose（可选 Caddy TLS profile） |
| `deploy/docker/compose.executor.yml` | 执行端 compose |
| `deploy/docker/relay.env.example` / `executor.env.example` | 环境变量模板 |
| `deploy/docker/smoke-test.sh` | 起临时 relay+executor 做注册/转发/写入冒烟 |

构建（Docker 20.10+，classic builder 即可；有 buildx 也可以）：

```bash
make docker-build VERSION=2.0.0
# 等价于：
docker build --target relay    --build-arg VERSION=2.0.0 -t bridge-relay:2.0.0    -f deploy/docker/Dockerfile .
docker build --target executor --build-arg VERSION=2.0.0 -t bridge-executor:2.0.0 -f deploy/docker/Dockerfile .
```

两个最终镜像都：

- 静态二进制（`CGO_ENABLED=0`），运行时不依赖 Go/libc；
- 以非 root 用户运行：`relay` 固定 `collin`（uid/gid 1000，与宿主策略/状态
  目录属主一致），`executor` 固定 `bridge`（uid/gid 10001）；
- 只读根文件系统可正常工作（`read_only: true`）；
- 支持 `*_TOKEN_FILE`，可接 Docker secret；
- 不包含 pi/claude/node/python，执行端镜像只提供 bridge 守护进程和基础工具
  （bash/git/ssh/curl），需要时自行扩展（见 §6）。

> **2026-12-16 relay 重建事故（uid 10001 读不了策略目录）**：旧 relay 镜像默认
> uid 是 10001，而宿主 `~/.config/bridge/executors` 是 `0700`（属主 collin
> 1000）。直接重建后入口读策略目录失败，旧逻辑会静默退化为单后端，导致
> 18881/19002-19005 全部消失。现在：Dockerfile `relay` 阶段默认
> `USER 1000:1000` + `ENV HOME=/home/bridge`；`compose.relay.yml` 仍显式固定
> `user: "1000:1000"`、`env_file: relay.env`、`HOME=/home/bridge`；
> 控制面重建也必须显式用 `1000:1000`（包括旧镜像），并加载宿主
> `/home/collin/.config/bridge/relay.env`。当前入口遇到不可读策略目录或
> 策略文件会报路径和 uid 并退出，不再静默降级。不要依赖旧镜像的入口脚本。

---

## 2. 分发端（relay）

**重建控制面的 `bridge-relay`**：用 `python3 deploy/relay-spec-guard.py plan`
先查看 canonical 计划，维护窗口内再通过同一入口的 `rebuild` 重建。计划和实际
`docker run` 都固定 `--user 1000:1000 --env-file /home/collin/.config/bridge/relay.env`，
并要求容器以 `/home/bridge/.config/bridge/executors` 的策略跑 `executor relay -all`
（各组见 [relay-groups.md](relay-groups.md) 第 6 节）。宿主 `relay.env` 必须可读
（建议权限 `0600`），不进 Git。缺失或不可读时，守卫在移除旧容器前退出。
`docker inspect` 只显示生效的环境变量，**不记录** `--env-file` 来源，不能据此手抄重建命令。

全栈部署的 `compose.control.yml` 也把这份宿主文件作为 relay 服务必需的 `env_file`；
`run-control-compose.sh` 的 `--env-file deploy/docker/control.env` 只用于 Compose 插值，不能替代它。
`run-control-docker.sh` 的 relay `docker run` 同样传入宿主文件。不要用下面的
`compose.relay.yml` 重建控制面：它仅供独立 relay，使用项目目录内的 `relay.env`，没有控制面策略挂载。

### 2.1 启动

```bash
cd deploy/docker
cp relay.env.example relay.env
chmod 600 relay.env

# 生成 >=24 字符的共享密钥，填到 relay.env 的 RELAY_TOKEN
head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'

docker compose -f compose.relay.yml up -d --build
```

默认暴露：

- `0.0.0.0:8780`：注册端点（执行端主动连 `ws://<host>:8780/v1/tunnel/register`）。
- `127.0.0.1:19001`：后端端口，**只给本机 shim 用**，不要公开。
- 容器内同时监听 `8780` 和 `19001`；`/v1/health`、`/v1/agents` 可直接查询。

验证：

```bash
curl -s http://127.0.0.1:8780/v1/health     # {"ok":true,"role":"relay","agents":0}
curl -s http://127.0.0.1:8780/v1/agents     # {"agents":[],"count":0} 即空载正常
```

端口冲突处理：compose 里的 `RELAY_BIND` / `RELAY_PUBLISH_PORT` /
`RELAY_BACKEND_PORT` 是 **compose 插值变量**（放 `.env` 或 shell，不要写进
`relay.env`）。宿主已有 relay 占用 19001 时，例如：

```bash
echo 'RELAY_BACKEND_PORT=19101' >> .env
```

则容器内仍是 `agent=:19001`，宿主 shim 的 `backends.json` 改指
`http://127.0.0.1:19101`。

多个执行端：编辑 `relay.env` 的 `RELAY_BACKENDS`，并在 compose 里增加后端端口
映射（每个后端一个本机端口）：

```ini
RELAY_BACKENDS=agent=:19001,agent2=:19002
```

```yaml
ports:
  - "0.0.0.0:8780:8780"
  - "127.0.0.1:19001:19001"
  - "127.0.0.1:19002:19002"
```

### 2.2 控制面 shim 配置

宿主（控制面）的 `~/.config/bridge/backends.json` 把远端后端指向 relay 的后端端口，
`token_file` 的内容必须等于 `RELAY_TOKEN`：

```json
{
  "backends": [
    { "name": "agent", "url": "http://127.0.0.1:19001",
      "token_file": "~/.config/bridge/agent.token",
      "priority": 90, "session": true, "exec": true, "max_concurrent": 0 },
    { "name": "local", "local": true, "priority": 0,
      "session": true, "exec": true, "max_concurrent": 0 }
  ],
  "path_map": { "/home/collin": "/work" },
  "fallback_local": true
}
```

```bash
printf '%s' "$RELAY_TOKEN" > ~/.config/bridge/agent.token
chmod 600 ~/.config/bridge/agent.token
```

### 2.3 TLS（可选，Caddy）

生产环境建议只暴露 443。compose 带一个 `tls` profile：

```bash
cat > .env <<'EOF'
BRIDGE_DOMAIN=relay.example.com
RELAY_BIND=127.0.0.1       # 8780 只给 Caddy，不再对公网
EOF
docker compose -f compose.relay.yml --profile tls up -d --build
```

- Caddy 自动申请证书，反向代理到 `relay:8780`（配置见 `deploy/docker/Caddyfile`）。
- 执行端改用 `BRIDGE_CONNECT=wss://relay.example.com/v1/tunnel/register`。
- 需要放行 80/443；后端端口仍只绑 `127.0.0.1`。

用自己的 nginx/云负载均衡时，记得保留 WebSocket upgrade：

```nginx
location /v1/tunnel/register {
    proxy_pass http://127.0.0.1:8780;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 3600s;
}
```

---

## 3. 执行端（serve）

### 3.1 准备

```bash
cd deploy/docker
cp executor.env.example executor.env
chmod 600 executor.env
# 必填：BRIDGE_TOKEN（与 relay 相同）、BRIDGE_CONNECT、BRIDGE_NAME（与后端名相同）
```

workspace 目录属主必须是镜像里的 `bridge`（uid 10001），否则 agent 无法写入：

```bash
mkdir -p workspace
sudo chown -R 10001:10001 workspace
```

如果希望宿主机当前用户直接拥有文件，可在 compose 覆盖 `user: "${UID}:${GID}"`；
此时入口不再 su-exec，HOME 使用 `/tmp`（状态不持久，workspace 仍用挂载目录）。

### 3.2 启动

```bash
docker compose -f compose.executor.yml up -d --build
docker logs -f bridge-executor
```

期望日志：

```
executor-entrypoint: starting as uid=10001 ...
bridge serve [reverse] name=agent relay=wss://... roots=[/work /tmp] ...
reverse: connected name=agent relay=wss://... mux=v2
```

分发端确认：

```bash
curl -s http://<relay-host>:8780/v1/agents
# count=1，且 name=agent
```

执行端**不监听任何入站端口**，只需能出站访问 relay 的 8780/443。

### 3.3 资源限额

`compose.executor.yml` 默认：

- `mem_limit: "${BRIDGE_MEM_LIMIT:-0}"`：默认 `0`（不设硬顶），执行端按容器
  cgroup 余量/宿主 `MemAvailable` 动态计算可接会话数（`BRIDGE_SESSION_MEM_MB`
  默认 0=关闭预设成本帽；显式正数才启用实测驱动折算，见 `executor.env.example`）。
- 不预置 `cpus`/`pids_limit` 自设硬限；需要真实资源边界时由部署显式设置。
- `cap_drop: ALL` + `no-new-privileges:true`

需要给容器留内存安全边界时，在 shell 或 `/opt/bridge/docker/.env` 设置
`BRIDGE_MEM_LIMIT`（如 `2g`）；它会被当作 cgroup 硬顶参与动态准入。
`BRIDGE_SESSION_MEM_MB` 只有显式设正数时才作为无成熟实测样本的冷启动声明值；
显式设置时要覆盖 CLI 子进程、MCP client 和会话缓冲。

控制面 compose、独立 relay compose、systemd relay/dash 的 cgroup 内存默认值、
覆盖变量、回滚方式与 `/metrics` 内存字段见 `docs/container-memory-limits.md`。

### 3.4 工作区语义

- `/work`：挂载宿主目录（`BRIDGE_WORKSPACE`），也是 serve 的 `-roots` 默认值。
- `/home/bridge`：named volume，保存 `~/.local/state/bridge`、child home 等；
  `BRIDGE_CHILD_HOME` 默认 `/work/.home`（与 systemd 一致）。
- 执行端只看到自己的 `/work`；控制面的 `/home/collin` 不会自动出现在容器里。
  如果还需要做控制面↔执行端路径镜像/工作区同步，沿用 `docs/claude-offload-mcp-tunnel.md`
  中的 `workspace_*` MCP 方案（Docker 执行端同样适用）。

---

## 4. 密钥与安全

- `RELAY_TOKEN` / `BRIDGE_TOKEN` ≥24 字符，三处必须一致：
  relay 容器、executor 容器、控制面 `backends.json` 的 `token_file`。
- 推荐 Docker secret / 只读挂载：

  ```yaml
  services:
    relay:
      volumes:
        - ./secrets/relay_token:/run/secrets/relay_token:ro
  ```

  ```ini
  # relay.env
  RELAY_TOKEN_FILE=/run/secrets/relay_token
  ```

  executor 同理使用 `BRIDGE_TOKEN_FILE=/run/secrets/bridge_token`。
- 轮换步骤：先停执行端 → 改 relay.env → 重启 relay → 改 executor.env 与
  `agent.token` → 启动执行端。token 不一致时注册会失败，业务请求 401。
- 分发端：非 root、`cap_drop: ALL`、`no-new-privileges`、只读根、后端端口只绑
  `127.0.0.1`。对外只开 443（或由云 LB 终止 TLS）。
- 执行端：非 root、`cap_drop: ALL`、只读根、无入站端口；workspace 与 home 是
  唯一可写路径。

---

## 5. 升级与回滚

```bash
# 新版本
make docker-build VERSION=2.1.0
docker compose -f compose.relay.yml up -d --build       # 分发端
docker compose -f compose.executor.yml up -d --build    # 执行端（每台）

# 回滚：用旧 tag 覆盖镜像
BRIDGE_RELAY_IMAGE=bridge-relay:2.0.0 \
  docker compose -f compose.relay.yml up -d
```

- relay 重启会断开所有隧道；执行端按 `BRIDGE_RECONNECT_DELAY` 指数退避重连
  （封顶 30s）。在途会话可能断一次，可恢复会话在宽限期内接回。
- 新旧二进制协议兼容（注册握手协商 `mux`），可以滚动升级。

---

## 6. 执行端必须自带 agent 运行时（否则会静默故障）

镜像只带 bridge 守护进程和最小工具集。**会话模式的执行端必须能真正 fork agent**，
否则会出现最恶劣的一类故障：`serve` 正常挂载、`/v1/health` 也 ok，客户端直到
`start_session` 才拿到 `fork/exec ...: no such file or directory`，整条 ACP 会话退出
（2026-11-22 事故即此，见 `docs/postmortem-2026-11-22-executor-start-failed.md`）。

两道闸：

1. **启动预检**：`BRIDGE_PREFLIGHT_BINS` 声明本执行端承诺能跑的运行时，缺一个就
   拒绝以 session 模式挂载（进程退出、健康检查失败），而不是挂着吸引流量。

   ```bash
   # executor.env，逗号分隔，可用绝对路径
   BRIDGE_PREFLIGHT_BINS=pi,/opt/bridge/bin/claude
   ```

   确实只想做 exec 执行端（不接会话）时显式关掉会话：`BRIDGE_SESSION=false`。

2. **控制面 fail-open**：远端在“起进程”阶段就失败时，shim 用 agentwrap 透传的
   `BRIDGE_FALLBACK_ARGS`（原始 argv）本地重跑，不再把会话打死。前提是 `BRIDGE_FALLBACK=1`
   （默认）。

### 把宿主工具链挂进容器

alpine 的 musl 与 `claude-real` / Node SEA 这类 **glibc 预编译二进制不兼容**。
直接挂宿主 `/opt/bridge/bin` 通常能列目录、但一执行就 `not found`。可行路线：

```dockerfile
# A. 换 glibc 基底（推荐，和宿主同 ABI）
FROM debian:bookworm-slim
COPY --from=bridge-executor:2.0.0 /usr/local/bin/bridge /usr/local/bin/bridge
COPY --from=bridge-executor:2.0.0 /usr/local/bin/entrypoint /usr/local/bin/entrypoint
COPY --from=bridge-executor:2.0.0 /usr/local/bin/healthcheck /usr/local/bin/healthcheck
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata bash git curl \
    && rm -rf /var/lib/apt/lists/*
# node/pi/claude 按宿主版本安装或挂载
```

```dockerfile
# B. 留在 alpine，装 gcompat 后挂宿主二进制
FROM bridge-executor:2.0.0
USER root
RUN apk add --no-cache gcompat libstdc++ nodejs npm python3
USER bridge
```

```yaml
# compose：只读挂载工具链与凭据（凭据文件别进镜像）
volumes:
  - /work:/work
  - /opt/bridge/bin/claude:/opt/bridge/bin/claude:ro
  - /opt/bridge/bin/claude-real:/opt/bridge/bin/claude-real:ro
  - /opt/bridge/bin/claude.env:/opt/bridge/bin/claude.env:ro
```

无论走哪条路，都要先在容器里亲自跑一次 `BRIDGE_PREFLIGHT_BINS` 里的每个路径，
再让执行端挂上隧道。

---

## 7. 冒烟测试

不需要 compose，直接用镜像跑一次注册链路：

```bash
RELAY_IMAGE=bridge-relay:2.0.0 \
EXECUTOR_IMAGE=bridge-executor:2.0.0 \
  bash deploy/docker/smoke-test.sh
```

脚本会创建临时网络/容器/卷，验证：

1. relay `/v1/health` 可响应（空载正常）；
2. executor 用同一 token 注册，`/v1/agents` 出现 `count=1`；
3. relay 后端端口确实转发到执行端（未鉴权请求返回 4xx 而不是 503）；
4. 执行端 `/work` 对 uid 10001 可写；
5. 两个容器的 Docker healthcheck 都变成 `healthy`。

---

## 8. 已知限制

- 分发端 relay 仍是单点；它重启后执行端会自动重连，但在途流会断一次。
- 执行端镜像不是完整 agent 运行时；`pi`/`claude`/node/python 需自行扩展。
- 容器内 `/work` 是隔离的；控制面的工作区可见性需要走 `workspace_*` MCP
  （见 `docs/claude-offload-mcp-tunnel.md`），不要假设两边路径天然相同。
- `docker compose` 需 v2（`docker compose` 而非 `docker-compose`）；后端端口和
  资源限额字段按 v2 语法编写。
- 若宿主 Docker 未启用 buildx，使用 classic builder 即可（Dockerfile 不依赖
  BuildKit 特性）。
