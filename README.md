# bridge — 反向挂载执行端与会话级分流

把 agent 的重活从控制面小机器挪到挂载进来的执行端，同时保证**本地体验不变**。
单二进制、无 SSH、无 rsync、无 shell 拼接、无容器、无云厂商启停脚本。

**唯一挂载方式**：执行端通过反向隧道（relay）主动挂载到控制面。没有正向监听、
没有证书、没有公网入站端口；挂载即在线，掉线即空载，空载时分流整体失效、
会话回落本地 agent——不做任何启停或唤醒。

---

## 1. 为什么重写

旧方案（bash shim + SSH stdio 代理 + rsync）能跑，但有三处硬伤，都是实测踩出来的：

| 问题 | 现象 | 根因 |
|---|---|---|
| 磁盘 IO 雪崩 | codeg 进程进 `Dsl` 态，所有 API 超时 51s+ | 每 60 秒 `rsync --delete` 整个 75M 目录，小机器页缓存被打穿 |
| 部署依赖重 | 为多平台各维护一套镜像/Dockerfile，构建慢、面大 | 容器运行时本身是额外依赖，更新要重建镜像 |
| 安全面大 | 密钥以明文出现在请求头，命令靠 shell 拼 | `ssh user@host "cd X && exec Y"` 本质是字符串拼接 |

新版把这三件事分别解决：**tar over HTTP** 取代 rsync、**单二进制 + systemd** 取代容器、
**argv 直传 + HMAC** 取代 shell 拼接。执行端是静态二进制，`make bundle` 打出分发包，
目标机 `install.sh` 一条命令装成 systemd 服务，不依赖 Docker / 任何容器运行时。

---

## 2. 架构

```
                    ┌─────────────────────────────────────────┐
                    │  控制面（shim + relay + dash）           │
                    │                                          │
  codeg-server ──► pi-acp ──► [bridge shim]  (6MB 常驻)        │
                    │            │                             │
                    │       backends.json  ── 健康探测/优先级    │
                    │            │                             │
                    │   ┌────────▼──────────┐                  │
                    │   │ bridge relay      │                  │
                    │   │ :18880 注册端点    │                  │
                    │   │ :19001 后端端口    │◄── shim HTTP/WSS  │
                    │   └────────▲──────────┘                  │
                    └────────────┼─────────────────────────────┘
                                 │ WSS 注册 + 反向隧道（唯一出站连接）
                    ┌────────────┴────────────┐
                    ▼                         ▼
          ┌──────────────────┐      ┌──────────────────┐
          │ 执行端 A          │      │ 执行端 B         │
          │ serve -connect    │      │ serve -connect    │
          │ (NAT 后，不监听)   │      │ (可随时挂载/掉线) │
          └──────────────────┘      └──────────────────┘

  空载（无执行端挂载）：relay 后端端口返回 503 → 分流失效 → 会话回落 local。
```

**交付形态**：`make bundle` 产出一个 `dist/bridge-<版本>.tar.gz`，内含静态二进制、
systemd unit（执行端 + 控制面 relay）、env 模板与安装器。默认纯二进制，无需 Docker；
另提供可选的分发端/执行端 Docker 镜像与 compose 模板（`deploy/docker/`，见
`docs/docker-deploy.md`）。Windows 云桌面可直接跑原生执行端（无 WSL2/Docker），
用 `make windows-dist` 交叉编译，安装/验收见 `docs/windows-serve.md`。

## 2.1 反向挂载（唯一模式）

控制面 `shim` 不直接拨执行端，而是连 `relay` 在本机开的后端端口；执行端主动外连
relay 注册，所有流量走同一条隧道的逻辑流：

```
   控制面 shim ──HTTP/WSS──► [relay 中继] ◄──WSS 注册+反向隧道── 执行端 serve -connect
   (零改动)                  :18880 注册端点                   (不监听任何对外端口)
                              :19001 后端端口
                                   │
                          relay 把每条进来的 TCP 连接
                          映射成隧道里的一条逻辑流，
                          字节原样透传给执行端本地 handler
```

**为什么 shim 零改动**：HMAC 签名基于 `method|path|bodyhash`。relay 只做字节透传，
不解析、不改写任何业务字节，所以签名在 shim 与执行端之间首尾一致。shim 侧只需把
`backends.json` 里该后端的 `url` 指向 relay 的后端端口。

**启动顺序**（密钥：relay 用 `RELAY_TOKEN`，执行端用 `BRIDGE_TOKEN`，值必须相同）：

```bash
# 1) 控制面：启动中继。每个后端占一个本机端口供 shim 连接。
#    静态写法（后端列表固定）：
RELAY_TOKEN=... ./bridge relay -listen :18880 \
  -backend agent=127.0.0.1:19001 -backend agent2=127.0.0.1:19002
#    托管写法（推荐）：后端列表来自执行端策略目录，加/删账号不用重启 relay。
#    每 2s 轮询一次；systemctl reload（SIGHUP）可立即重扫。改同一后端的监听端口
#    也会热生效：先开新端口，成功后再关旧端口，坏配置不会踢掉在线执行端。
RELAY_TOKEN=... ./bridge relay -listen :18880 \
  -policy-dir ~/.config/bridge/executors -policy-relay-port 18880

# 2) 执行端：主动外连注册（无 -listen / 无证书 / 无公网端口）
BRIDGE_TOKEN=... ./bridge serve -connect wss://relay.example.com:18880/v1/tunnel/register \
  -name agent -roots /work,/tmp

# 3) backends.json 里把 url 指向 relay 的后端端口，其余字段不变
{ "name": "agent", "url": "http://127.0.0.1:19001", "token_file": "...",
  "priority": 90, "session": true, "exec": true, "max_concurrent": 0 }
```

关键性质：

- **执行端不需要入站端口**：只发起一条到 relay 的出站 WSS，所有流量（exec / session /
  fs / sysinfo）都在这条连接的逻辑流上双向复用（见 `internal/tunnel`）。
- **空载即不生效**：relay 上没有任何执行端挂载时，后端端口直接返回 503；shim 健康探测
  判其不可用，会话回落本地 agent。不等待、不唤醒、不启停。
- **断线指数退避重连**：隧道断开后按 `-reconnect-delay`（默认 1s）做指数退避重连，封顶
  30s；注册成功即清零退避。relay 重启后自动恢复。
- **断联即时感知**：执行端掉线时 relay 立即注销该后端、RST 所有挂起的流并把后端切回
  空载；shim 侧健康探测失败不缓存，下一次选路立即重探，不会把会话继续压给已断联的挂载。
- **鉴权不变**：注册时用 HMAC 校验 `name`（`REGISTER` 方法签名），业务请求的 HMAC 由
  shim↔执行端首尾校验，relay 不持有密钥、也看不到明文业务内容之外的路由信息。

端到端测试：`go build ./... && bash test/regress.sh ./bridge && bash test/reverse_test.sh ./bridge`
（覆盖空载 503、注册发现、exec、cwd 透传、WS 会话双工、断线重连、断联归零）。

执行端只暴露三条能力 + 画像/运维端点：

- `POST /v1/exec` — 一次性任务，NDJSON 流式返回
- `GET  /v1/session` — WebSocket 双工 stdio（pi 会话走这里）
- `POST/GET /v1/fs/{put,get,stat}` — tar 搬运目录
- `GET  /v1/sysinfo` — 执行端主机画像（内存/Swap/CPU/负载/磁盘/网络/zram）
- `GET  /v1/procs` — 进程快照（CPU/RSS/运行时长，命令已脱敏）
- `POST /v1/kill` — 终止执行端进程（信号白名单 + 属主校验，面板"一键 kill"走这里）
- `GET  /v1/sessions` — 会话生命周期快照（QUEUED/ACTIVE/SUSPENDED/EXITED，不含令牌）
- `POST /v1/sessions/kill` — 按会话 id 销毁（整个进程组，槽位随进程退出归还）
- `GET  /v1/fs/file` — 单文件读取（`offset` 增量），会话文件同步不再打包整个目录

### 2.1.1 单进程多 relay group

一个 `bridge executor relay -all` 进程可以同时托管多条注册入口：每条
`listen.relay` 是一个 **relay group**，有自己的 token 文件、后端端口和执行端
注册表。默认部署里 18880（agent）和 18881（colab）就属于同一个进程的两个
group；停用一个 group 不会影响另一个。

面板“Relay 域”页可以启停 group：dash 写
`~/.local/state/bridge/relay-control.json`，relay 轮询并应用，再把实际状态写进
`relay-status.json`。停用会拒绝该域新注册并断开已挂载执行端，但注册端点保留，
`/v1/health` 仍会报告 `enabled:false`。实现与迁移见
[`docs/relay-groups.md`](docs/relay-groups.md)。

---

## 2.2 资源调度：本地保留 1 个，其余溢出到执行端

控制面只有 2C2G，**不能按“优先级”无限把 agent 留在本地**。`internal/sched`
在每次会话启动/接续时做一个准入决策：

```
claude / pi 启动
      │
      ▼
placement.json（硬 pin）──► sched.Decide ──► local | remote | queue | fail
                                      │
                     leases.json（flock）── 谁在跑、在哪、PID/starttime
                     affinity.json（flock）── 上次在哪个执行端（跨 codeg 重启）
                                      │
                     cgroup 水位（anon+kernel、high、PSI）
```

**默认策略**（`~/.config/bridge/sched.json`，`deploy/sched.json.example`）：

| 项 | 默认 | 含义 |
|---|---|---|
| `mode` | `observe` | 只记录预测，不改选路；确认后改 `enforce` |
| `local.max_local_cli` | 1 | 本地 agent CLI 名额（“本地只留一个”） |
| `local.max_local_adapters` | 8 | 本地 node adapter 名额；**远端会话也占一个** |
| `local.agent_cost_mb.claude` | 450 | 本地 claude 会话预算（adapter+CLI） |
| `local.adapter_cost_mb.claude` | 120 | 远端 claude 在本地只留 adapter 的预算 |
| `agents.claude` | local / spill remote | 本地优先，满了去执行端 |
| `agents.pi` | remote / spill local | 执行端优先，无执行端回落本地 |
| `affinity` | 开启，TTL 168h | 记住每条 `sid:` 会话上次的执行端；`wait_s` 默认 15s，`strict` 默认 false（等不到就回默认选路） |

关键点：

- **远端 claude 仍占本地 adapter（~100MB）**。`CLAUDE_CODE_EXECUTABLE` 只替换
  CLI，不替换 codeg 的 node adapter；所以本地预算分“CLI”和“adapter”两本账。
- **运行中的进程不迁移**。调度只影响新建/接续；已经在跑的会话要换地方，必须先结束。
- **无执行端时 P2 优先**：`overflow_no_executor=true` 时允许超过本地名额回落本地，
  不让“空载即失效”的语义被调度器破坏。
- **失败不重启**：调度器只做准入，不杀会话、不重启 codeg；内存压力不会触发
  看门狗（codeg-watchdog 已移除）。

### 观测

```bash
bridge sched status                 # 本地水位、预算、策略、亲和条数
bridge sched leases                 # 当前租约（谁在本地/执行端）
bridge sched affinity               # 持久落点（跨 codeg 重启仍保留）
bridge sched colab                  # Colab 租约/准入/排空/冷却
bridge sched why <sid|cwd>          # dry-run：解释“这条会话会怎么放”（-resume 按恢复预测）
curl -s -H 'X-Forwarded-User: <user>' http://127.0.0.1:8765/api/sched
```

面板概览多了「本地预算」一栏：本地 CLI/上限、cgroup 余量、adapter 数量、模式。

### claude 接入

```bash
# 1) 安装带调度的 wrapper
install -m 0755 deploy/claude-sched /home/collin/.local/bin/claude-sched
# 2) codeg 的 claude_code agent 环境里设置
#    CLAUDE_CODE_EXECUTABLE=/home/collin/.local/bin/claude-sched
# 3) 先 observe 跑一天，再改 sched.json 的 mode=enforce
```

远端 claude 的 MCP 有两种模式（`sched.json` 的 `agents.claude.remote_mode`）：

- `transparent`：保留 `--mcp-config`，把 `codeg-mcp` 改写成执行端的
  `codeg-mcp-relay`，由 `deploy/offload-keepalive.sh` 维持的控制面 relay 把
  host tools 留在控制面执行（控制面 -> 执行端的 SSH -R 反向隧道已于
  2026-12-02 随执行端下线删除，此模式需要执行端能直连控制面 mcp-bridge）。
  **要求 relay 正在跑**；wrapper 会检查 pidfile，
  不在就退回 `autonomous`。
- `autonomous`：剥掉 `--mcp-config`，远端 claude 用自己的 Bash/Read/Edit 在远端
  工作区跑；UI 文件树不实时。

**恢复会话的落点由持久 affinity 决定**：enforce 模式下，每条有稳定 `sid:` 的会话会把
“上次在哪个执行端跑”写进与 `leases.json` 同目录的 `affinity.json`（0600，默认 7 天，
`BRIDGE_AFFINITY` 可覆盖路径）。codeg 重启后 shim 的租约（PID）已失效，但 affinity
仍会把 resume 送回同一个执行端，而不是按默认排序拉回本地。

### 2.3 Colab 临时执行端调度

Colab CPU runtime 有 TTL、会被回收、每账号只有一个槽位，不能按常驻机器对待。
`internal/sched/colab.go` 在通用准入之上增加：

- **租约准入门**：只接受 `status=active` 且剩余时间 > `min_remaining_s` 的租约；
- **临期排空**：最后 `drain_before_s` 内不再接新会话，已有会话继续跑完；
- **保留槽位**：默认给接续/应急留 1 个会话槽，避免两个普通任务占满；
- **runtime 级 affinity**：Colab 换代后作废旧落点，不再把 `--resume` 送给新 runtime；
- **失败冷却**：连续连不上按指数退避，冷却期内不再往上送新会话；
- **可解释拒绝**：`bridge sched why` / `bridge sched colab` 显示每个后端的拒绝原因。

```bash
bridge sched colab                  # 租约、准入、排空、冷却
bridge sched drain colab -for 30m -reason maintenance
bridge sched resume colab
```

完整配置、状态文件与部署步骤见 [docs/colab-scheduling.md](docs/colab-scheduling.md)。
### 2.4 提交前预检与远端工件

`bridge exec` / `acp-remote` 不再“先连、503 再发现”：

- 提交前统一预检健康、槽位、内存/负载、Colab 租约（active/临期/排空/冷却）；
- `-agent pi|claude` + `-est-mb N` 按任务内存估算选端；`-why` 只打印结论和
  每个后端被拒的原因；`-fallback` 在显式后端不可用或首个 503 时改选下一个；
- `-wait 5m` 在暂时没有可用目标时按同一套预检每 2s 重试（一次性任务的轻量
  队列），槽位释放/租约恢复后自动开始；预检命中饱和缓存时会强制重探，不会被
  `health_ttl_s` 拖到 30s；
- 只有**远端没有产生任何输出**时才换端/回落，避免重复副作用；
- 错误和日志带 `trace=<id>`，并作为 `BRIDGE_TRACE_ID` / `BRIDGE_TASK_ID`
  下发给远端任务；`exec -v` 每 10s 采一次任务进程树的 RSS（`/v1/procs?pid`），
  可把控制面提交、shim 日志与远端 PID/内存对上。

远端 adapter/CLI 用声明式清单管理（sha256 + 内容寻址缓存 + TTL 清理）：

```bash
bridge artifacts list
bridge artifacts ensure -backend colab -v
bridge artifacts gc -backend colab -ttl 168h
```

`acp-remote` 默认 `-ensure`，启动前按 adapter 路径自动补齐；远端不可用时可用
`-local-adapter`（或 `ACP_REMOTE_LOCAL_ADAPTER`）回退本地。详见
[docs/artifacts.md](docs/artifacts.md)。

新 Colab runtime 的 `/work/<cwd>` 可能不存在；`acp-remote -sync-if-missing`
（默认开）会先把本地工作区用带 Content-Length 的 tar 推上去，再启动会话。
显式同步用 `-sync push|pull|both`，默认 `-sync-max-mb 0` 不设目录大小帽；
只有显式正数才限制 push 体积。

任务生命周期写入 `~/.local/state/bridge/tasks.jsonl`（0600，8MB 轮转，
`BRIDGE_TASKS` 可覆盖）。每条记录按 `trace` 合并 start/end，包含落点、EstMB、
排队/耗时、退出码、远端 PID、峰值 RSS、租约剩余、回退来源和远端 stderr 尾部；
完整 argv 不落盘，只记 basename。`bridge tasks list` 展示最近记录，
`bridge tasks show <trace>` 查看单条，`-json` 供脚本使用。

`-wait` 现在使用跨进程 FIFO 票据队列（`~/.local/state/bridge/exec-queue.json`，
`BRIDGE_QUEUE` 可覆盖）：只有队首能跑预检，崩溃票据按 PID+starttime 回收，
`bridge queue list` 可查看等待者。

`acp-remote` 默认按 `path_map` 双向改写 ACP 消息里的已知路径字段
（`cwd/path/rootUri/additionalDirectories/mcpServers.command/args` 等），
用户 prompt/文本内容不改；`-path-rewrite=false` 可关闭。

密钥轮换：`~/.config/bridge/acp-remote.env`（0600）优先于 codeg spec 注入的
进程环境，换文件即可轮换；`-env-from PATH` 可指定别处。远端 env 文件会显式
chmod 0600（旧执行端 tar 解包会落成 0644），异常退出由 `artifacts gc` 兜底。

远端 codeg-mcp：`bridge mcp-bridge` 把 WebSocket 接到控制面的
`codeg-mcp-relay`；`acp-remote -mcp-tunnel`（默认开）会在远端安装
`/usr/local/bin/codeg-mcp` 客户端、下发 URL/secret，且不会覆盖已有的非 bridge
客户端。还需要在 HTTPS/WSS 入口把 `/v1/mcp` 反代到 `127.0.0.1:18995`
（见 [docs/mcp-tunnel.md](docs/mcp-tunnel.md)）；没有入口时 ACP 会话仍正常，
只是 MCP host tools 不可用。



- claude：只有 `deploy/claude-transcript-sync.py` 的 `push-session` 成功（执行端能拿到
  这份 transcript）时才远端恢复，否则本地恢复。`BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE=1`
  显式放开到任意有能力后端，`=0` 强制本地。同步脚本当前只面向单个执行端；配置了多个
  远端后端时，affinity 模式的 claude 远端恢复会保持本地（需要时用 `=1` 显式放开，
  并自行确认目标执行端已有 transcript）。
- pi：沿用会话文件同步；回到执行端后由执行端上的会话文件续上。
- 执行端 `-session-detach-grace` 默认 **90s**，之后把仍在运行的进程冻结（SIGSTOP）
  再保活 `-session-suspend-ttl`（默认 2h，释放会话槽位）：网络抖动不再等于工作白做。
  只有显式 `-session-detach-grace=0` 才回到"断开即回收"。
- 隧道失联超过 `-watchdog-timeout` 时，只要执行端还有存活/冻结会话，serve **不会**
  退出让 systemd 重启——重启会连带杀掉整个 cgroup，把本可续传的会话一起埋掉。
  它会继续重连，直到会话被 TTL 回收；无会话时才允许看门狗重启。
- 执行端暂时离线时先等 `affinity.wait_s`（默认 15s），仍不可用则回默认选路并记一条
  `FALLBACK` 事件；`affinity.strict=true` 改为明确失败。自动回落本地不删除记录，
  下次执行端恢复仍优先回去。

运维命令：`bridge sched affinity` 看持久落点；`bridge sched clear <sid|cwd>` 清租约+亲和；
`bridge sched forget <key>` 只清亲和；`bridge sched gc` 回收已死租约与过期亲和。
回归脚本统一用 `BRIDGE_SCHED=off` 隔离线上策略。

### 执行端资源前提

调度器读执行端的 `bridge-runner` cgroup，而不是宿主 `free`。unit 只保留 CPU/任务数硬限，
内存不再写死 `MemoryHigh/MemoryMax`：

```ini
MemoryAccounting=yes
```

不再预置 `CPUQuota`/`TasksMax` 自设硬限；需要真实资源边界时由宿主/部署显式配置。

执行端先给宿主 `MemAvailable` 扣掉 reserve，再与自身 cgroup 余量取小，然后按**实测**
每会话占用（`/proc/<pid>/statm` 按进程组求和，含子孙）计算：

```text
上限 = 采样时会话数 + 可用预算 / 实测单会话占用 - 1
```

实测单会话占用 = 成熟会话占用内存 / 成熟会话数，**不乘 safety**；`safety` 只在
一个成熟样本都没有时放大 `BRIDGE_SESSION_MEM_MB` 声明值。`-1` 是 OOM 安全余量。
刚启动、还没到 `BRIDGE_SESSION_MEM_WARMUP` 的会话不纳入均值；`BRIDGE_SESSION_MAX_CEILING`
默认 0=不额外封顶。动态模式不再用 `-max-sessions` 当硬顶（写正数才是显式上限）；
默认不预设任何固定/动态会话帽，只有显式配置 `BRIDGE_SESSION_MEM_MB` 正数才启用按实测
内存折算。内存紧张时先收紧到在用会话数（不杀已有会话），余量恢复后再放行；真实 OOM/
连续失败由退避/降级处理。

```ini
BRIDGE_MAX_SESSIONS=0           # 0=不限，不设固定会话帽
BRIDGE_SESSION_MEM_MB=0         # 0=关闭动态容量；显式正数才用声明值作冷启动预算
BRIDGE_SESSION_MEM_RESERVE_MB=0
BRIDGE_SESSION_MEM_SAFETY=1.0
BRIDGE_SESSION_MEM_WARMUP=30s
BRIDGE_SESSION_MAX_CEILING=0    # 0=不额外封顶
BRIDGE_SESSION_MIN=0            # 0=不设下限
BRIDGE_SESSION_CAPACITY_REFRESH=5s
```

执行端 health 会带 `max_sessions`（当前有效上限）、`max_sessions_cap`（固定配置值）、
`max_sessions_ceiling`（动态绝对上限）、`session_mem_measured_mb` / `session_mem_samples`
（实测均值与样本数）、`capacity_mode / capacity_reason / mem_headroom_mb / mem_budget_mb /
session_mem_mb`，以及 `mem_working_mb / mem_high_mb / mem_max_mb / pressure_full10 /
free_sessions`。旧执行端不报这些字段时，路由自动退回槽位口径。

---

## 3. 关键设计决策

**argv 直传，永不拼 shell。** 请求体是 `{"argv":["python3","backtest.py"]}`，服务端 `exec.Command(argv[0], argv[1:]...)`。没有 `sh -c`，注入面为零。

**WSS 而非 SSH。** 很多网络只放行 HTTP/HTTPS 出站。用 WebSocket 承载 stdio，同一个二进制在执行端（反向隧道）与 shim 之间工作，不挑网络环境。

**tar 而非 rsync。** rsync 需要远端 shell，且全目录扫描在小机器上会打满 IO。tar 是单次流式，配 `--exclude` 等价逻辑（跳过 node_modules/.git/dist 等），代价是牺牲增量性。

**空载即不生效。** 没有挂载进来的执行端时，分流整体关闭、会话回落本地 agent；系统里不存在"启停云主机"这类逻辑，服务能力完全由"谁挂载了"决定。

**健康检查带 TTL，但失败与饱和都强制重探。** 缓存的 `active` 会过期；显示饱和时重新探测一次，避免把请求推给空闲实例；探测失败不缓存，保证断联后下一次选路立即生效。

**会话与任务分开计槽。** 长驻 pi 会话和一次性 exec 走两个独立信号量（`-max-sessions` / `-max-jobs`），避免空闲会话占满任务槽把新会话赶回本机。槽位**跟进程走**：断线保活期间不释放（不会超卖），进程退出立刻归还；满了按 FIFO 排队（`-session-queue-wait`），释放时直接移交队首，排队期间的输入不丢。

**会话有活性探测。** `-session-idle 45m` 时服务端按空闲上限的 1/3 发 ping（夹在 10–30s），pong 或任意入站帧续命；进程组里还有活跃子进程时只摘除附件、绝不杀进程（静默长管道命令不会被误杀）。

**连接是附件，进程才是会话。** `-session-detach-grace 90s`（默认）打开可恢复会话：客户端断开后进程保活，输出进**按字节封顶**的环，重连按 seq 续传、按 stdin 字节偏移补发输入——不丢、不重。协议 2 的客户端显式确认输出，环只淘汰已确认的帧，环满就暂停读管道（背压回子进程），所以"无损"和"有界"同时成立。shim 被终止时主动通知执行端立即回收，不等宽限期。宽限期过完进程还活着就**冻结**（SIGSTOP）而不是杀掉，再保活 `-session-suspend-ttl`（默认 2h）等重连：冻结期间不占会话槽位，新会话照样能开；超过 TTL 才 TERM→KILL。客户端重连预算（`BRIDGE_RESUME_MAX_WAIT_S`）默认直接取执行端上报的 `grace + suspend_ttl`（当前 90s + 2h），可在不超过该窗口的前提下显式调小；不会在注定失败之后还傻等，也不会在执行端还冻着会话时先放弃。

**容量可以按实测内存折算，但默认不预设会话帽。** 默认 `-max-sessions 0`（不限）且 `-session-mem-mb 0`（关闭动态容量）。显式设 `-session-mem-mb <正数>`（或 `BRIDGE_SESSION_MEM_MB`）后，执行端按 `/proc` 实测每个会话进程组的 RSS（含子孙进程），结合宿主 MemAvailable 与自身 cgroup 余量算上限：`上限 = 在跑会话数 + 余量/(实测单会话占用) - 1`（实测均值不乘 safety；-1 是安全余量，最后一个会话一加载就顶满内存是 OOM 的典型触发点）。刚启动不足 `-session-mem-warmup`（默认 30s）的会话不纳入均值，一个成熟样本都没有时才退回 `声明值×safety`；`-session-max-ceiling` 默认 0=不额外封顶。`/v1/health` 的 `capacity_reason` 把整条算式写出来。

**放置是硬约束，不是偏好。** 面板里把会话卡片拖到某个后端（或"本地"），规则写进 `~/.config/bridge/placement.json`；shim 下次接续该会话时按规则选路：钉到 `local` 就绝不分流，钉到某个执行端就只去那里，它离线时**宁可失败也不悄悄换地方跑**。规则按 pi 会话 id 优先、工作目录兜底。边界很清楚：它决定"下一次在哪跑"，不迁移正在运行的进程（进程状态搬不走）。

**隧道心跳是 PONG，不是 echo。** 旧实现收到 ping 回 ping，两端无限回弹：生产环境空闲 relay 常年 6.7–8.3% CPU、约 1.5 万 TCP 段/秒，且随运行时长增长。v2 用 `PONG` 应答、带读/写 deadline、每流 256KB 接收窗口与授信流控、单帧 32KB 切片；版本在注册握手时协商（`mux=2`），**只要一端升级风暴即止**，新旧二进制可任意顺序滚动升级。

---

## 4. 目录

```
cmd/bridge/          单二进制入口
  main.go            子命令分发（含 drop-in 兼容）
  serve.go           执行端：仅反向模式，主动外连；握手协商 + 退避重连
  relay.go           控制面中继：参数/端口/信号（逻辑在 internal/relay）
  shim.go            控制面代理（PI_ACP_PI_COMMAND 的落点）
  sched.go           资源调度观察入口（status/leases/why）
  agentwrap.go       claude 启动前准入（CLAUDE_CODE_EXECUTABLE 的落点）
  exec.go / sync.go / session.go / dash.go
internal/
  proto/             1 字节类型 + 负载的帧协议（会话帧 0x01–0x0D）
  auth/              HMAC-SHA256 签名、恒定时间比较、nonce 防重放
  server/            HTTP + WS + tar；会话引擎（生命周期/FIFO 排队/replay/流控）
  client/            签名客户端；单文件端点优先、旧执行端自动退回 tar
  router/            优先级 + 资源 + 能力过滤；饱和后端交给执行端排队
  sched/             资源准入：本地 CLI/adapter 预算、cgroup 水位、leases.json（flock）
  relay/             注册握手、隧道协商、字节转发、空载 503、连接上限
  tunnel/            WS 多路复用：PONG 心跳、deadline、流控、版本协商
  sessionclient/     shim 侧会话泵：可重放 stdin 日志、无损续传、旧服务端降级
  session/           会话状态机（QUEUED/ACTIVE/SUSPENDED/EXITED/DESTROYED）+ 退避
  placement/         会话放置规则（面板拖拽写入，shim 读取）
  sessionlog/        会话事件 JSONL；失联会话识别（shim 进程存活校验）
  archive/           tar.gz 打包解包（穿越防护）
  docbundle/         executor 指南清单：只收 .md，logicalPath + sha256，可 staging
  pathmap/           本地路径 ↔ 远端路径映射
  v1ref/             v1 隧道实现的冻结副本，仅用于新旧互通回测
docs/executor-guides/ lane 在租约上可读的执行路径指南（模板 + 示例 + bundle 说明）
deploy/
  install-binary.sh   执行端二进制安装器（建用户/目录/systemd/自检）
  systemd/            bridge-relay / bridge-runner-connect / bridge-dash unit + env 模板
  mount-codeg.sh      接入 codeg（与容器无关）
  claude-sched        带资源调度的 claude wrapper（CLAUDE_CODE_EXECUTABLE）
  claude-bridge       透明 MCP relay 版 claude wrapper（无调度，保留作回退）
  codeg-mcp-relay*.py MCP stdio relay（控制面 server / 执行端 client）
  offload-keepalive.sh 维持 mcp-relay 常驻（cron；SSH -R 隧道已删除）
  sched.json.example  调度策略模板（默认 observe）
test/regress.sh      端到端回归（反向架构）
test/reverse_test.sh 反向挂载专项（空载/重连/断联）
test/lifecycle_regress.sh 会话全生命周期（续传/离线输入/信号/强杀/排队/销毁）
test/mixed_regress.sh     新旧二进制四种混跑 + 空闲流量对照
test/run_all.sh           全量流水线：构建→单元→接口→模拟→实机
test/api_contract.sh      接口契约：端点状态码/字段/鉴权/能力声明
test/placement_regress.sh 会话放置：本地/执行端/未知后端/会话优先/面板写入/离线
test/real_agent_test.sh   实机：真实 pi + 模型端点，验证执行与中断接续（需 MOX_KEY）
test/resource_probe.sh    空闲内存与 CPU 实测
```

---

## 5. 快速开始

### 工具链

唯一可信的 Go 工具链是 Go 1.27，见 go.mod（go 1.27）与 deploy/docker/Dockerfile（GO_VERSION=1.27，基础镜像 alpine:3.22）。
本机用 ~/.local/go/bin/go（go1.27.4）：

```bash
export PATH=$HOME/.local/go/bin:$PATH
go version   # go1.27.x
```

go 不在默认 PATH 里，每次开 shell 都要先 export 上面的 PATH。
不要用 ~/.local/goroot（go1.21.13，旧版）：go.mod 已要求 go 1.27，
旧工具链会触发工具链下载或直接报错；test/run_all.sh 仍引用它，
改完引用后才能删除。

### 构建

```bash
make build                    # 产出静态二进制 ./bridge（CGO_ENABLED=0）
make bundle VERSION=1.7.0     # 产出分发包 dist/bridge-1.7.0.tar.gz
make test                     # go test ./...
make e2e                      # 接口契约 + 全部模拟端到端，全绿才继续
MOX_KEY=... bash test/run_all.sh ./bridge   # 再加实机（真实 pi + 模型端点）
```

### Docker 部署（可选）

纯二进制 + systemd 仍是默认交付。需要容器化时，仓库提供分发端（relay）与
执行端（serve）两个镜像和 compose 模板：

```bash
make docker-build VERSION=1.7.0

# 分发端（控制面）
cd deploy/docker
cp relay.env.example relay.env && chmod 600 relay.env   # 填 RELAY_TOKEN
docker compose -f compose.relay.yml up -d --build

# 执行端（另一台机器）
cp executor.env.example executor.env && chmod 600 executor.env
mkdir -p workspace && sudo chown -R 10001:10001 workspace
docker compose -f compose.executor.yml up -d --build
```

细节（TLS/Caddy、多后端、资源限额、Token 轮换、冒烟测试）见
[`docs/docker-deploy.md`](docs/docker-deploy.md)。

### 控制面：启动 relay

分发包里带 `bridge-relay.service` 与 `relay.env.example`：

```bash
mkdir -p /etc/bridge
cp relay.env.example /etc/bridge/relay.env
chmod 600 /etc/bridge/relay.env
# 编辑 RELAY_TOKEN（≥24 字符）、RELAY_LISTEN、RELAY_BACKEND
cp bridge-relay.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now bridge-relay
curl -s http://127.0.0.1:18880/v1/agents   # {"agents":[],"count":0} 即空载正常
```

单进程多 group（推荐，18880/18881 一起托管）：

```bash
bridge executor relay -all -dir ~/.config/bridge/executors \
  -control ~/.local/state/bridge/relay-control.json \
  -status  ~/.local/state/bridge/relay-status.json
```

`bridge-relay.service` 已按这个模式改写；策略目录里每多一个 `listen.relay`
端口，就多一条注册入口，不需要多一个进程。见 [`docs/relay-groups.md`](docs/relay-groups.md)。

### 控制面升级（v1 → v2）

`sudo bash deploy/apply-v2.sh ./bridge`：备份 → 原子替换 → 重启 relay → 等执行端重挂 →
失败自动回滚。新旧二进制可任意顺序升级，单端升级即消除 ping 回弹。

relay 重启会断一次隧道，但**不再等于丢会话**：执行端 `-session-detach-grace` 默认 90s，
客户端在这段时间内重连就原地续传（输出按 seq 重放、输入按字节偏移补发）。

### 执行端升级

```bash
sudo bash deploy/apply-runner.sh /opt/bridge/data/dist/bridge-2.0.0-resilience
```

备份 → 原子替换 `/opt/bridge/bridge` → `systemctl restart bridge-runner` → 60s 内等到
`reverse: connected` → 失败自动回滚。**重启执行端会丢掉它内存里的会话**（会话表不在
磁盘上），所以升级挑空档做：先 `bridge session ls` 确认没有在跑的长任务。

### 执行端（任意 Linux，二进制 + systemd）

目标机 root 执行：

```bash
tar xzf bridge-1.7.0.tar.gz && cd bridge-1.7.0
sudo bash install.sh --token <至少24字符的HMAC密钥> \
  --relay wss://relay.example.com:18880/v1/tunnel/register --name agent
```

安装器做四件事：建非 root 用户 `runner`(uid 10001)、装二进制到 `/opt/bridge/bridge`、
写 600 权限的 env、装并启动 systemd 服务。资源限额（内存/CPU/pids）与沙箱加固
（能力裁剪/只读根/no-new-privileges）全部由 systemd 指令实现。

也可以不用 systemd、直接前台跑：

```bash
export BRIDGE_TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
./bridge serve -connect wss://relay.example.com:18880/v1/tunnel/register \
  -name agent -roots /work,/tmp -max-jobs 0 -timeout 20m -max-output 8388608
```

服务管理：`systemctl {status|restart|stop} bridge-runner`，日志 `journalctl -u bridge-runner -f`。

### 控制面配置 `~/.config/bridge/backends.json`

```json
{
  "backends": [
    { "name": "agent", "url": "http://127.0.0.1:19001", "token_file": "~/.config/bridge/agent.token",
      "priority": 90, "session": true, "exec": true, "max_concurrent": 0 },
    { "name": "agent2", "url": "http://127.0.0.1:19002", "token_file": "~/.config/bridge/agent2.token",
      "priority": 80, "session": true, "exec": true, "max_concurrent": 0 },
    { "name": "local", "local": true, "priority": 0, "session": true, "exec": true, "max_concurrent": 0 }
  ],
  "path_map": { "/home/collin": "/work" },
  "auto_push": true,
  "sync_pi_auth": true,
  "fallback_local": true,
  "local_bin": "/usr/local/bin/pi"
}
```

`priority` 高者优先；每条远端后端的 `url` 指向 relay 的本机后端端口，谁挂载谁在线；
`path_map` 把本地路径映射到执行端的 `/work`。没有任何远端在线时自动回落 `local`。

### 接入 codeg

```bash
export CODEG_TOKEN=...   # codeg API token
bash deploy/mount-codeg.sh     # 挂载
bash deploy/unmount-codeg.sh   # 一键回退
```

热更新，不重启 codeg，不影响在跑的会话。

---

## 5.1 控制面面板 `bridge dash`

```bash
bridge dash -listen 127.0.0.1:8765                  # 仅回环，无需认证
bridge dash -listen 0.0.0.0:8765 -auth-file ~/.local/state/bridge/dash.auth
                                                    # 绑公网必须带认证，否则拒绝启动；
                                                    # 文件内容 user:pass，权限必须 0600
                                                    # -auth user:pass 仍兼容但已废弃（口令会进 ps/argv）
bridge dash -procs 20 -history 90 -state ~/.local/state/bridge/dash-history.jsonl \
            -queue-state ~/memmon/queue_state.json  # 各参数默认值即如此
```

浏览器打开就是一屏运维视图：

| 区块 | 内容 |
| --- | --- |
| 后端卡片 | 任务/会话占用条（含并发上限、会话回收阈值）、内存/Swap/CPU/负载/磁盘/zram 进度条、网络上下行速率、内核与发行版、健康状态与延迟 |
| 趋势曲线 | 内存 % 与 1m 负载，90 点（5s 一点 ≈ 7.5 分钟），**落盘到 JSONL，重启后曲线接得上** |
| 进程表 | 每个后端 top-N（默认 12）进程：PID、CPU%、RSS、运行时长、命令行；Agent 进程带 ◆；每行一个 kill 按钮 |
| 串行闸门 | heavy-queue 的运行/排队数目、并发上限、每条命令已排队多久 |
| 会话放置 | 会话视图里把卡片**拖到后端**（或"本地/默认"）：决定它下一次接续/新建在哪运行；卡片显示当前规则。正在运行的进程不会被迁移 |

串行闸门是可选区块：`-queue-state` 为空、或状态文件不存在（本机没部署 heavy-queue）时，
该卡片与左侧导航自动隐藏；文件在但读不了或 JSON 解析失败仍会显示红色错误卡片，
避免把真正的配置故障静默吞掉。

数据来自执行端的 HMAC 端点（`/v1/health`、`/v1/sysinfo`、`/v1/procs`）、控制面的只读文件（趋势、会话事件、调度策略/租约、relay 控制/状态）以及配置的日志源。唯一的写操作是"停进程"。

设计取舍：

1. **采集在后台定时跑，页面只读内存快照**：浏览器开 10 个标签也不会把 N 个后端的健康检查打成风暴。
2. **绑非回环地址但没给 `-auth` 时直接拒绝启动**：面板暴露内存/进程信息，宁可起不来也不"默认无密"。
3. **认证用 `subtle.ConstantTimeCompare`**：避免按响应时间猜密码。
4. **路径按后缀匹配**：`/` 与 `/dash/` 都能用，反代剥不剥前缀都行。
5. **不引前端工具链**：页面内联在二进制里，构建不会因为 npm 从 20 秒变成十分钟。
6. **进程列表走独立端点而不是 `exec ps`**：避免 5s 轮询把并发槽变成监控代价。
7. **脱敏在产出侧做**：命令行里的密钥在离开执行端之前就被替换成 `***`。
8. **kill 有三道闸**：自定义头（CSRF 令牌）、basic auth、服务端信号白名单。
9. **趋势用 JSONL 而不是数据库**：追加 O(1)、崩溃最多丢一行、出问题能直接 `tail`。
10. **日志源 = 显式配置 + 有界自动发现**：`logsources.json` 里的路径是显式白名单；启动时再从 `-state` / `-events-file` / 配置目录等根目录发现普通 `*.log`（不跟软链）。旧机器带过来的 `/home/<olduser>/…` 路径若在当前 HOME 下存在同名文件会自动回退，容器里不会出现"日志页四个来源全缺失"。
11. **日志页标注来源与新鲜度**：下拉框和来源管理列表显示文件大小、最后写入时间与"自动发现"标记；缺失的来源仍保留，方便判断是路径配错还是对应组件没启动。

容器部署时，dash 需要 rw 挂载 `~/.config/bridge`（sched/placement/logsources/audit 与宿主共享），并把 `.unified-agent`、`bridge-deploy`、`bridge-dash-live` 等日志目录只读挂入。`local` 卡片要反映宿主数据，容器还需 `--pid=host --cgroupns=host` 与只读的 `/sys/fs/cgroup` 挂载（并挂入宿主 `/etc/os-release` 供 `BRIDGE_OS_RELEASE` 使用），否则进程表只剩容器内的 dash、sched 的 cgroup 水位恒为 0、发行版显示成镜像。`deploy/docker/run-control-docker.sh` 已按这个来源清单配置。

常驻用 `deploy/systemd/bridge-dash.service`（user unit）：

```bash
mkdir -p ~/.config/systemd/user
cp deploy/systemd/bridge-dash.service ~/.config/systemd/user/
systemctl --user daemon-reload && systemctl --user enable --now bridge-dash
sudo loginctl enable-linger $USER
```

---

## 6. 安全模型

| 层面 | 措施 |
|---|---|
| 传输 | 注册端点用 WSS；relay→执行端为同一隧道内的逻辑流，出站单连接 |
| 认证 | HMAC-SHA256 覆盖 `v｜ts｜nonce｜method｜path｜query｜bodyhash`，token 不进请求头；nonce 只能用一次，300s 窗口后的签名自动失效 |
| 密钥存放 | `token_file`（600 权限），不写 DB、不写环境变量、不进 git |
| 进程隔离 | 非 root（uid 10001）、systemd 能力裁剪（`CapabilityBoundingSet=`）、`NoNewPrivileges`、`ProtectSystem=strict` 只读根 |
| 资源 | 不预置 `CPUQuota`/`TasksMax` 自设硬限，内存按宿主/cgroup 真实余量动态准入；进程组整体回收，输出硬截断 |
| 路径 | `-roots` 白名单，非绝对路径与越界路径直接 403 |
| 文件 | tar 解包拒绝 `..`、绝对路径、软链、设备节点 |
| 失败姿态 | 无 token 拒绝启动（fail-closed）；签名不符一律 401；空载后端 503 |

---

## 7. 实测结果

全部端到端脚本（真实二进制、端口与线上错开）：

| 脚本 | 结果 | 覆盖 |
|---|---|---|
| `test/regress.sh` | 22/22 | 注册、exec、路径、鉴权、会话、同步、穿越、空载回落、静默保活 |
| `test/reverse_test.sh` | 10/10 | 空载 503、注册发现、exec/WS 经隧道、断线重连、断联归零 |
| `test/lifecycle_regress.sh` | 41/41 | 中断续传（不丢不重）、离线输入、信号终止、强杀后宽限回收、FIFO 排队、按 id 销毁、状态机零违例 |
| `test/mixed_regress.sh` | 33/33 | 新旧四种混跑 + 3MiB 校验 + 空闲流量对照 |
| `test/api_contract.sh` | 33/33 | 逐个端点核对状态码/字段/未签名 401/能力声明 |
| `test/placement_regress.sh` | 12/12 | 本地/执行端/未知后端/会话优先/面板写入/离线不回落 |
| `test/real_agent_test.sh` | 17/17 | 真实 pi + 模型端点：命令在执行端执行、relay 中断后 9s 接续、同一进程 |

| 指标 | 结果 |
|---|---|
| 空闲流量（25s 窗口） | 新↔新 69B；一端为新 27–164B；**旧↔旧 5.75MB**（ping 回弹基线） |
| 空闲资源 | relay 6.4MB / 0.00% CPU；执行端 5.9MB；shim（含 1 会话）4.4MB / 0.03% |
| 无损续传 | 连续掐线 15 次，731,034 字节双向逐字节一致 |
| 信号终止 | 远端 5ms 内回收（宽限期 6s） |
| 执行端能力集 | `CapEff: 0`，`ProtectSystem=strict` 根文件系统只读 |

---

## 8. 已知限制

1. **挂载才在线**：没有执行端挂载时远端能力不可用，会话回落本地；这是设计使然，不是故障。
2. **relay 是单点**：控制面 relay 需保持可用；它重启后执行端会自动重连（退避带抖动）。已在途的会话会断一次，可恢复会话在宽限期内自动接回。
3. **输出缺口不可补**：单会话 replay 环按字节封顶（默认 2MiB）。离线太久导致缺口时服务端回 `replay_gap`，客户端只能从现存最老的帧继续——中间那段输出永久丢失，协议流可能损坏。这是有界内存的代价，日志里会明确记录。
4. **文件回写是显式触发**：不做周期同步，需要时 `bridge sync pull <dir>`；会话文件除外（开始时推、结束时拉、重连后可选增量对齐）。
5. **单用户假设**：同一工作目录被多个会话并发写时没有冲突消解。
6. **非 systemd 环境需自带守护**：安装器面向 systemd；无 systemd 的目标机可用 `nohup`/supervisor 直接跑二进制。
7. **放置不迁移正在运行的进程**：拖拽只决定下一次接续/新建的位置。要让正在跑的会话换地方，需要先结束、再由客户端重新接续（pi 会话文件会随接续同步）。

---

## 9. 运维

```bash
bridge status                                  # 各后端健康/延迟/负载（JOBS 与 SESS 分开）
bridge status -v                               # 追加各后端主机画像（内存/Swap/负载/磁盘）
bridge session ps                              # 每条会话的生命周期（排队/连接/挂起/退出，远端 id）
bridge session kill <id或唯一前缀>             # 按会话销毁（先 TERM 后 KILL 整个进程组）
bridge session list|status                     # 各后端容量与韧性配置
cat ~/.config/bridge/placement.json            # 会话放置规则（面板拖拽写入）
BRIDGE_LOG=~/.local/state/bridge/shim.log      # shim 日志（DIAL-FAIL / SESSION-RESUMED ...）
bridge dash -listen 127.0.0.1:8765             # 控制面面板（容量/趋势/进程/闸门）
bridge exec -cwd /work -- nvidia-smi            # 远端执行（经 relay）
bridge exec -why -agent pi -est-mb 800 -cwd /home/collin -- go test ./...  # 预检解释，不执行
bridge exec -backend colab -fallback -wait 5m -cwd /home/collin -- go build ./...  # 换后端/排队
bridge tasks list -limit 20                     # 最近任务：trace/落点/耗时/远端 RSS
bridge queue list                              # exec/acp-remote -wait 的 FIFO 票据
bridge mcp-bridge -listen 127.0.0.1:18995      # Colab codeg-mcp WebSocket 桥（公网 /v1/mcp 已接）
bridge ui-proxy -listen 127.0.0.1:18771        # 本地 codeg UI ACP 视图补丁代理（替代 3080 访问）
deploy/dash-tasks-keepalive.sh status         # 127.0.0.1:8767 / https://bridge-dash.uglycat.cc（Basic Auth）
# codeg 补丁 UI：http://127.0.0.1:18771 或 https://codeg-acp.uglycat.cc（Basic Auth）
# 凭据：~/.local/state/bridge/ui-proxy.auth、dash-tasks.auth（0600）
# dash / dash-tasks 只把凭据文件路径传进 argv（-auth-file），口令值不进 ps/docker top。
# 轮换 dash-tasks 口令（重启面板后生效；值只落文件，不要贴到聊天/工单）：
#   umask 077
#   python3 -c 'import secrets; print("collin:" + secrets.token_urlsafe(24))' \
#     > ~/.local/state/bridge/dash-tasks.auth
#   chmod 0600 ~/.local/state/bridge/dash-tasks.auth
#   deploy/dash-tasks-keepalive.sh stop && deploy/dash-tasks-keepalive.sh
bridge artifacts ensure -backend colab -v       # 幂等安装/校验远端 adapter 与 CLI
bridge artifacts gc -backend colab -ttl 168h    # 清理未引用缓存与过期临时文件
bridge sync push /home/collin/one-agent        # 推目录
bridge sync pull /home/collin/one-agent        # 拉回
curl -s http://127.0.0.1:18880/v1/agents       # 当前挂载的执行端（含 mux/streams/rtt/字节数）
journalctl -u bridge-runner -f                 # 执行端日志（systemd；session start/end 含原因）
journalctl -u bridge-relay -f                  # relay 日志（systemd）
```

`status -v` 里远端那几列是从 `/v1/sysinfo` 现拉的：分流后真正吃内存的是挂载进来的执行端进程，
本机装什么监控面板都看不见它。把远端 mem/swap 拉回控制面，选路前就能判断这台机器还能不能接活。

排障顺序：`curl /v1/agents` 看谁挂载了 → `bridge dash` 面板 → `bridge status -v` → shim 日志看 `CANDIDATES/FORWARD/DIAL-FAIL` → 执行端 `journalctl -u bridge-runner` → relay `journalctl -u bridge-relay` → codeg 日志看 `Initialize responded`。
