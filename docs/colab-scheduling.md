# Colab 临时执行端调度（`internal/sched/colab.go`）

把 bridge 执行端常驻在 Google Colab 的 **CPU runtime** 上以后，`colab` 不再是一台
普通执行端：它挂在一个有 TTL、会被回收、每账号只有一个槽位的 runtime 上。
通用调度规则（内存/负载/槽位）看不到这些约束，容易出现三种真实事故：

1. 租约还有 2 分钟到期，调度器仍把新会话送上去，几分钟后进程直接消失；
2. runtime 已经被回收/换代，affinity 仍按 backend 名把 `--resume` 送回去，
   agent 拿到空上下文或直接失败；
3. 两个会话槽位被占满，正在跑的会话断线后无法接续，只能回退本地。

Colab 调度模块只做一件事：**在通用准入之上增加租约生命周期约束**。
它不迁移正在运行的进程，也不杀会话；只决定"现在能不能把**新**会话放上去"。

生产 TTL 为 **11h（39600s）**：Colab runtime 硬上限 12h，留 1h 余量。
租约不会自动续期；到期/被回收后需要重建（`POST /api/leases`，
`ttl_s=39600`）。`reserve_slots=-1` 表示**不保留**槽位（2026-11-22 修复：
normalize 不再把 -1 改写成 0）。

## 1. 数据流

```
colab-lab admin ──(state_file, 0600)──► ~/.config/bridge/colab-lease.json
       │                                        │
       └── lease bootstrap ──► Colab /v1/health ─┤
              BRIDGE_RUNTIME_KIND=colab          │
              BRIDGE_RUNTIME_ID=<lease id>       ▼
              BRIDGE_LEASE_EXPIRES_AT=<unix>   internal/sched
              BRIDGE_ACCELERATOR=CPU             │
                                                 ├─ colab-control.json  （运维排空）
shim ── 连不上 ──► NoteRemoteFailure ──────────── ├─ colab-health.json   （失败冷却）
shim ── 连上 ────► NoteRemoteSuccess ────────────┘
```

两个来源：

- **admin 发布的租约文件**是权威视图：`status`、`expires_at`、租约 id 以它为准；
- **执行端自报的 health** 是兜底：没有文件（或文件丢失）时仍能识别 colab
  runtime 和到期时间。

执行端环境变量由 colab-lab 的 `harness/executor_lease.py` bootstrap 注入，只有
元数据，**没有 token**。

## 2. 准入规则

`Manager.ColabAdmission()` 依次检查：

| 检查 | 默认 | 拒绝原因示例 | 是否 fatal |
|---|---|---|---|
| `enabled` | true | `colab disabled` | 否 |
| 租约状态 | `active` | `colab lease starting` | 是（未知也 fatal） |
| 剩余时间 | `min_remaining_s=900` | `colab lease expiring: 12m0s left < 15m0s` | 否 |
| 排空窗口 | `drain_before_s=600` | `colab draining: 8m0s left < 10m0s` | 否 |
| 手动排空 | 无 | `colab drain: maintenance（25m0s left）` | 否 |
| 连续失败冷却 | 2 次 / 300s 起 | `colab cooldown: 4m0s left` | 否 |
| 保留槽位 | `reserve_slots=0`（不预留） | `colab reserve: 0/2 sessions, 0 reserved` | 否 |
| 内存/负载 | 默认 0=不设自设阈值（显式正数生效） | `colab memory 91% > 85%` | 否 |

**fatal** 表示连接续也没有意义（租约过期/停止/丢失/未知），调度器会同时作废
该会话的持久 affinity。非 fatal 只阻止新会话，已有会话仍可继续跑或接续。

排序上还有一层 `prefer_stable=true`：只要还有常驻执行端（如 `agent`）能接，
Colab 就排在它后面。Colab 只有 2 vCPU 且随时可能被回收，不应仅因为
`MemAvailable` 数字更大就压过稳定后端；它的定位是溢出/保底。

## 3. 配置

`~/.config/bridge/sched.json` 增加 `colab` 段（缺省值如下，全部可省略）：

```json
{
  "colab": {
    "enabled": true,
    "require_lease": true,
    "drain_before_s": 600,
    "min_remaining_s": 900,
    "reserve_slots": 0,
    "max_load_per_cpu": 0,
    "max_mem_used_pct": 0,
    "failure_threshold": 2,
    "failure_cooldown_s": 300,
    "affinity_scope": "lease",
    "prefer_stable": true
  }
}
```

- `reserve_slots`: 默认 `0` 表示不预留；负值 normalize 为 `0`（不再保留 -1），
  显式正数才预留指定槽位。`max_load_per_cpu`/`max_mem_used_pct` 默认 `0` 不限，
  显式正数才启用对应准入闸门。
- `affinity_scope`: `lease`（默认）表示 Colab runtime 换代即忘掉 affinity；
  `backend` 退回旧的"只看后端名"语义。
- `prefer_stable`: 默认 true。常驻执行端（如 `agent`）能接时优先用它，Colab
  只作为溢出/保底层；关掉后按内存/负载得分与常驻执行端一起排序。
- `require_lease`: 默认 true。没有 admin 文件且执行端没自报时宁可不接新活，
  避免把会话送到身份不明的临时机器上。

`backends.json` 里给 Colab 后端加 `"kind": "colab"`：

```json
{
  "name": "colab",
  "url": "http://127.0.0.1:19002",
  "kind": "colab",
  "priority": 50,
  "session": true,
  "exec": true,
  "max_concurrent": 0,
  "agents": []
}
```

`kind` 是显式声明；即使漏配，执行端 health 里的 `runtime_kind=colab` 也会被识别。

## 4. 命令

```bash
bridge sched colab                  # 租约 / 准入 / 排空 / 冷却的总览
bridge sched why <sid|cwd>          # 解释单条会话；含每个后端的 rejected 原因
bridge sched status                 # 策略与状态文件路径
bridge sched drain colab -for 30m -reason maintenance
bridge sched resume colab
```

`drain` 只影响**新**会话：正在跑的会话继续跑完，affinity 接续也不受影响；
适合在租约到期前、维护 relay/runtime、或准备升级 bridge 二进制时使用。

## 5. 失败冷却

shim 在真实连接结果上记录：

- 会话**从未连上**（`NeverConnected`）→ `NoteRemoteFailure`；
- 至少成功建立过会话 → `NoteRemoteSuccess`，清零连续失败。

第 `n` 次连续失败（`n >= failure_threshold`）冷却
`failure_cooldown_s × 2^(n-threshold)`，上限 1 小时。冷却期内 `bridge sched why`
会显示 `colab cooldown: …`，不会再把新会话送上去白等。

## 6. 状态文件

| 文件 | 写入方 | 内容 |
|---|---|---|
| `~/.config/bridge/colab-lease.json` | colab-lab admin | 租约 id/status/expires_at/endpoint；`backend` 与 backends.json 的 name 对齐 |
| `~/.local/state/bridge/colab-control.json` | `bridge sched drain/resume` | 手动排空截止时间与原因 |
| `~/.local/state/bridge/colab-health.json` | shim | 连续失败次数、冷却截止、最后错误 |

全部 0600，flock + 原子替换；路径可用 `BRIDGE_COLAB_LEASE` /
`BRIDGE_COLAB_CONTROL` / `BRIDGE_COLAB_HEALTH` 覆盖。缺失或损坏按空状态处理，
不会阻塞会话启动。

## 7. 部署步骤

1. 安装包含本模块的 bridge 二进制到控制面 `/usr/local/bin/bridge`；
2. colab-lab admin 用 `--lease-state-file ~/.config/bridge/colab-lease.json`
   启动（默认值就是它），并确保 `--bridge-bin` 指向新二进制；
3. 重建租约（stop + create）。bootstrap 会：创建 `/work` 等 roots、注入
   `BRIDGE_RUNTIME_*` / `BRIDGE_LEASE_*` 环境变量；
4. `backends.json` 加 `kind: colab`，`sched.json` 加 `colab` 段；
5. 验证：

```bash
bridge exec -backend colab -cwd /work -- nproc          # 期望 2
bridge sched colab                                      # lease=active, admit=true
bridge sched why /work -agent pi                        # remote order 第一是 colab
```

## 8. 边界与回滚

- **只影响新会话**：不迁移、不驱逐、不杀进程；租约到期时在跑的会话仍会被
  Colab 回收，这是平台限制，调度器只能避免"明知要到期还往上送"。
- **不处理多账号**：一个 backend 名对应一条租约；多账号需要多个 backend/relay
  和不同的 `lease.name`（admin 的 `state_backend`），并让 backends.json 的
  `name` 与之一致。
- 回滚：删掉 `sched.json` 的 `colab` 段并把 `kind` 去掉即可退回通用调度；状态
  文件可以保留，不会影响普通执行端。

## 9. 运维补充（2026-11-22 实战）

### 9.1 `reserve_slots` 在两槽 runtime 上等于「只准用一个」

判定式是 `free <= reserved` 即拒绝。历史上 `max_sessions=2` + `reserve_slots=1`
时只有 **0 个会话在跑**才准入，看起来像"容量永远不够"；现在默认
`reserve_slots=0`（负值也 normalize 为 0）且不预设固定 `max_sessions` 帽。
detach grace（默认 90s）结束后槽位立刻释放，断线重连不需要预留位。需要按
实测内存折算时显式设置执行端 `BRIDGE_SESSION_MEM_MB` 正数（默认 0 关闭动态
容量/不预设成本帽）：上限按 `当前会话数 + 空余内存/(实测会话占用) - 1`
实时折算，不必手工抬 `-max-sessions`。

### 9.2 `:18881` 的所有权：systemd 与 cron 抢端口

`/etc/systemd/system/bridge-colab-relay.service` 用 `/etc/bridge/relay.env`
里**冻结的旧 `RELAY_TOKEN`**，而执行端每次重建租约都会换 token（
`~/.config/bridge/colab.token`）。开机时 `multi-user.target` 早于 cron，于是：

1. 端口被一个"能监听但认证不过"的 relay 占住；
2. cron 里的 `keepalive.sh` 看到 `pgrep` 有进程，判定"relay 活着"不再拉起；
3. 执行端注册被拒，表现为 `relay 空载 → 拒绝连接` / `server busy`。

`colab-lab/harness/keepalive.sh` 曾加过一个**令牌漂移守卫**：读
`/proc/<pid>/cmdline` 的 `-token-env` 名，再比对
`/proc/<pid>/environ` 的 token 与 `colab.token`，不一致就 `TERM/KILL` 并
立刻重绑。**2026-11-22 02:34 起这段补丁已删除**——根因从机制上消掉了：
relay 改用 `-token-file`（每轮验签前重读文件，见
[`runtime-policy.md`](runtime-policy.md) §4），令牌漂移不再可能发生，也就不需要
拿 `/proc` 去追。

2026-11-22 02:0x 已在控制面执行（root）：`systemctl disable --now
bridge-colab-relay.service` → `inactive` + `disabled`，`:18881` 改为 cron
`keepalive.sh` 单管家（`systemctl is-enabled` 应为 `disabled`）。如需恢复旧布局：

```bash
sudo systemctl disable --now bridge-colab-relay.service   # 单管家（推荐，token 随租约轮换）
sudo systemctl enable  --now bridge-colab-relay.service   # 反向：交回 systemd（必须先同步 relay.env 的 RELAY_TOKEN）
```

或者反过来把 systemd 当唯一管家：把 `colab.token` 同步进
`/etc/bridge/relay.env` 的 `RELAY_TOKEN`，再注释掉 `keepalive.sh` 里的 relay
段 —— 但每次租约轮换 token 都要再动一次 root 文件，不推荐。

### 9.3 快速自检

```bash
bridge executor ls                                       # 执行端清单 + 配置是否漂移
bridge executor check                                    # 策略 vs 配置，漂移则退出码 1
ss -ltnp | grep 18881                                    # 持有者应为 executor relay
pgrep -af "executor relay -name colab"                    # 参数全部来自策略，无端口/密钥
bridge sched colab                                       # admit=true
BRIDGE_FORCE_BACKEND=colab bridge shim -- pi -p --no-session -ns "运行 hostname"
```

预期：relay 的 `cmdline` 里出现 `-token-file ~/.config/bridge/colab.token`，
不再有 `-token-env`；`bridge executor show colab` 的「启动」一行就是 keepalive
实际执行的命令。

### 9.3.1 `:18881` 现在的唯一管家

```
cron → colab-lab/harness/keepalive.sh
     → install harness/executor-colab.json → ~/.config/bridge/executors/colab.json
     → bridge executor apply -name colab      # 幂等，同步 backends.json / sched.json
```

relay 本身已迁到控制面容器 `bridge-relay`：一个 `bridge executor relay -all`
进程同时托管 18880（agent）和 18881（colab）两个 group，容器的 `--restart`
负责保活。端口、backend 名、密钥路径全部由策略推导，脚本里不再出现
`18881`/`19002`。面板的“Relay 域”页可以通过
`~/.local/state/bridge/relay-control.json` 单独停用/启用 colab group，不需要
重启进程，也不影响 agent group。详见 [`relay-groups.md`](relay-groups.md)。

### 9.4 面板「在线 + http 401: unauthorized」= 控制面缓存了旧 token

症状：`/api/state` 里某个后端 `ok=true, latency≈170ms`，同时
`err="http 401: unauthorized"`、`sys.ok=false`。

原因：`/v1/health` 是**免签名**接口（探针用），而 `/v1/sysinfo`、`/v1/procs`
走 HMAC 签名。dash 是长驻进程，`router.Load` 在启动时把 `token_file` 的内容
读进内存；租约 `stop + create` 会轮换 `colab.token`，之后 dash 一直拿旧密钥
签名 → 执行端 `auth.Verify` 失败 → 401 `unauthorized`。因为免签名那条是通的，
面板才同时显示"在线"和 401。

已修（`internal/client`）：`Client.token()` 在签名时按 `token_file` 的
mtime/size 缓存重读，文件一变立刻跟随，长驻进程不再需要重启；文件读不到时
回落到配置里的 `token`。回归用例 `internal/client/token_test.go`。

历史现场：dash 20:02 启动、`colab.token` 00:52 轮换 → 02:00 起面板一直 401，
`systemctl --user restart bridge-dash.service` 也能临时消掉，但那只是把旧 token
换成新的，下次轮换还会复发。

### 9.5 与执行端接入契约的关系

Colab 这一侧现在只写一份策略文件，`backends.json` / `sched.json` / relay 参数
全部由 `bridge executor` 推导；契约、字段含义与接入步骤见
[`runtime-policy.md`](runtime-policy.md)。本文件的 §2–§6 仍描述调度规则本身，
但配置落点请以策略文件为准。
