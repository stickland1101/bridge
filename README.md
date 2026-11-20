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
systemd unit（执行端 + 控制面 relay）、env 模板与安装器。纯二进制，无需 Docker、
无需镜像仓库、无需容器运行时、无需云厂商 API。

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
RELAY_TOKEN=... ./bridge relay -listen :18880 \
  -backend agent=127.0.0.1:19001 -backend agent2=127.0.0.1:19002

# 2) 执行端：主动外连注册（无 -listen / 无证书 / 无公网端口）
BRIDGE_TOKEN=... ./bridge serve -connect wss://relay.example.com:18880/v1/tunnel/register \
  -name agent -roots /work,/tmp

# 3) backends.json 里把 url 指向 relay 的后端端口，其余字段不变
{ "name": "agent", "url": "http://127.0.0.1:19001", "token_file": "...",
  "priority": 90, "session": true, "exec": true, "max_concurrent": 4 }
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

---

## 3. 关键设计决策

**argv 直传，永不拼 shell。** 请求体是 `{"argv":["python3","backtest.py"]}`，服务端 `exec.Command(argv[0], argv[1:]...)`。没有 `sh -c`，注入面为零。

**WSS 而非 SSH。** 很多网络只放行 HTTP/HTTPS 出站。用 WebSocket 承载 stdio，同一个二进制在执行端（反向隧道）与 shim 之间工作，不挑网络环境。

**tar 而非 rsync。** rsync 需要远端 shell，且全目录扫描在小机器上会打满 IO。tar 是单次流式，配 `--exclude` 等价逻辑（跳过 node_modules/.git/dist 等），代价是牺牲增量性。

**空载即不生效。** 没有挂载进来的执行端时，分流整体关闭、会话回落本地 agent；系统里不存在"启停云主机"这类逻辑，服务能力完全由"谁挂载了"决定。

**健康检查带 TTL，但失败与饱和都强制重探。** 缓存的 `active` 会过期；显示饱和时重新探测一次，避免把请求推给空闲实例；探测失败不缓存，保证断联后下一次选路立即生效。

**会话与任务分开计槽。** 长驻 pi 会话和一次性 exec 走两个独立信号量（`-max-sessions` / `-max-jobs`），避免空闲会话占满任务槽把新会话赶回本机。

**会话有活性探测。** `-session-idle 45m` 时服务端按空闲上限的 1/3 发 ping（夹在 10–30s），pong 或任意入站帧续命，超时就杀进程组并释放槽位，避免客户端静默消失导致槽位与子进程泄漏。

---

## 4. 目录

```
cmd/bridge/          单二进制入口
  main.go            子命令分发（含 drop-in 兼容）
  serve.go           执行端：仅反向模式，主动外连
  relay.go           控制面中继：注册发现 + 后端端口 + 空载/断联处理
  shim.go            控制面代理（PI_ACP_PI_COMMAND 的落点）
  exec.go / sync.go / status.go / dash.go
internal/
  proto/             1 字节类型 + 负载的帧协议
  auth/              HMAC-SHA256 签名、恒定时间比较、nonce 防重放
  server/            HTTP + WS + tar，进程组回收、输出截断
  client/            签名客户端（relay 后端为本地明文，无需 TLS 钉扎）
  router/            优先级 + 容量 + 能力三段过滤；失败即失效缓存
  archive/           tar.gz 打包解包（穿越防护）
  pathmap/           本地路径 ↔ 远端路径映射
  tunnel/            WS 多路复用（反向隧道）
deploy/
  install-binary.sh   执行端二进制安装器（建用户/目录/systemd/自检）
  systemd/            bridge-relay / bridge-runner-connect / bridge-dash unit + env 模板
  mount-codeg.sh      接入 codeg（与容器无关）
test/regress.sh      端到端回归（反向架构）
test/reverse_test.sh 反向挂载专项（空载/重连/断联）
```

---

## 5. 快速开始

### 构建

```bash
make build                    # 产出静态二进制 ./bridge（CGO_ENABLED=0）
make bundle VERSION=1.7.0     # 产出分发包 dist/bridge-1.7.0.tar.gz
bash test/regress.sh ./bridge # 端到端回归，全绿才继续
```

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
  -name agent -roots /work,/tmp -max-jobs 4 -timeout 20m -max-output 8388608
```

服务管理：`systemctl {status|restart|stop} bridge-runner`，日志 `journalctl -u bridge-runner -f`。

### 控制面配置 `~/.config/bridge/backends.json`

```json
{
  "backends": [
    { "name": "agent", "url": "http://127.0.0.1:19001", "token_file": "~/.config/bridge/agent.token",
      "priority": 90, "session": true, "exec": true, "max_concurrent": 4 },
    { "name": "agent2", "url": "http://127.0.0.1:19002", "token_file": "~/.config/bridge/agent2.token",
      "priority": 80, "session": true, "exec": true, "max_concurrent": 4 },
    { "name": "local", "local": true, "priority": 0, "session": true, "exec": true, "max_concurrent": 8 }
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
bridge dash -listen 0.0.0.0:8765 -auth u:p          # 绑公网必须带认证，否则拒绝启动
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

数据全部来自执行端的 HMAC 端点（`/v1/health`、`/v1/sysinfo`、`/v1/procs`）与两个只读本地文件。唯一的写操作是"停进程"。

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
| 资源 | systemd `MemoryMax`/`CPUQuota`/`TasksMax` 限额，进程组整体回收，输出硬截断 |
| 路径 | `-roots` 白名单，非绝对路径与越界路径直接 403 |
| 文件 | tar 解包拒绝 `..`、绝对路径、软链、设备节点 |
| 失败姿态 | 无 token 拒绝启动（fail-closed）；签名不符一律 401；空载后端 503 |

---

## 7. 实测结果

`test/regress.sh` 22/22 通过，`test/reverse_test.sh` 10/10 通过：

| 项目 | 结果 |
|---|---|
| 空载 | relay 无挂载时后端返回 503，`agents=0`，会话回落本地 |
| 注册发现 | 执行端主动外连后出现在 `/v1/agents` |
| exec / cwd / 文件同步 / 安全边界 / tar 穿越 | 经反向隧道全部通过 |
| WS 会话双工（含静默保活） | 经反向隧道通过 |
| 断线重连 | 杀掉 relay 再起，执行端指数退避重连后自动恢复服务 |
| 断联归零 | 杀掉执行端后 `agents=0`、后端回到 503 |
| 空闲内存占用 | **2.86 MiB** |
| 执行端能力集 | `CapEff: 0`，`ProtectSystem=strict` 根文件系统只读 |

---

## 8. 已知限制

1. **挂载才在线**：没有执行端挂载时远端能力不可用，会话回落本地；这是设计使然，不是故障。
2. **relay 是单点**：控制面 relay 需保持可用；它重启后执行端会自动重连恢复。
3. **文件回写是显式触发**：不做周期同步，需要时 `bridge sync pull <dir>`。
4. **单用户假设**：同一工作目录被多个会话并发写时没有冲突消解。
5. **非 systemd 环境需自带守护**：安装器面向 systemd；无 systemd 的目标机可用 `nohup`/supervisor 直接跑二进制。

---

## 9. 运维

```bash
bridge status                                  # 各后端健康/延迟/负载（JOBS 与 SESS 分开）
bridge status -v                               # 追加各后端主机画像（内存/Swap/负载/磁盘）
bridge dash -listen 127.0.0.1:8765             # 控制面面板（容量/趋势/进程/闸门）
bridge exec -cwd /work -- nvidia-smi            # 远端执行（经 relay）
bridge sync push /home/collin/one-agent        # 推目录
bridge sync pull /home/collin/one-agent        # 拉回
curl -s http://127.0.0.1:18880/v1/agents       # 当前挂载的执行端
BRIDGE_LOG=~/.local/state/bridge/shim.log      # shim 日志
journalctl -u bridge-runner -f                 # 执行端日志（systemd）
journalctl -u bridge-relay -f                  # relay 日志（systemd）
```

`status -v` 里远端那几列是从 `/v1/sysinfo` 现拉的：分流后真正吃内存的是挂载进来的执行端进程，
本机装什么监控面板都看不见它。把远端 mem/swap 拉回控制面，选路前就能判断这台机器还能不能接活。

排障顺序：`curl /v1/agents` 看谁挂载了 → `bridge dash` 面板 → `bridge status -v` → shim 日志看 `CANDIDATES/FORWARD/DIAL-FAIL` → 执行端 `journalctl -u bridge-runner` → relay `journalctl -u bridge-relay` → codeg 日志看 `Initialize responded`。
