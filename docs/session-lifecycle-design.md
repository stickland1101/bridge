# bridge 会话/文件生命周期管理设计（2026-11-20）

> **状态（2026-11-21）**：本设计的 R1（挂起/重连）、超容量排队、文件 cursor 增量同步
> 已在 v2 重写中落地，实现细节与实测见 [`rewrite-v2-design.md`](rewrite-v2-design.md)。
> 本文保留为设计依据与取舍记录；其中 R2（CRIU/迁移）仍不在范围内。

> 目标：把「会话」从一次性的 `dial → pump → exit`，升级为有身份、能挂起、可恢复、
> 断联可回退的一等公民；同时让执行端资源不够时**挂起排队**而不是直接拒绝/回落，
> 且全程与现有反向隧道、wss/443、basic auth 架构兼容。

---

## 0. 现状与痛点（基于现有代码）

| 维度 | 现状 | 痛点 |
|---|---|---|
| 会话生命周期 | `shim.go`: `Candidates → dial → pump → os.Exit`；断线靠上层整条重来 | 网络抖动 = 会话丢失；无身份、无恢复点 |
| 断联处理 | `session.go`: 客户端断开 `SIGKILL` 进程组；idle 超时也杀 | 「挂起重试」缺位；连通后无法续传 |
| 文件同步 | `prepareSession`/`finishSession`：开头推、结尾拉，按行数比较 | 网络与会话强耦合；断在中间文件不一致 |
| 零执行器 | `Candidates` 无 remote → `NO-BACKEND → execLocal` | ✅ 已满足「不分流」，但需明确定义 |
| 超容量 | `saturated` → `CloseTryAgainLater: busy` / 回落本地 | 会话被直接拒绝，不挂起、不排队 |

**一句话**：现在是「连接即会话、断线即销毁、满了即拒绝」。要改成「连接只是附件、
会话是持久身份、断线先挂起、连通再同步、满了排队」。

---

## 1. 理论基础：把问题分成三个 Regime（来自执行状态连续性研究）

调研中 CMDOP 的 *Execution State Continuity* 系列给出了一个关键的分层，直接决定了
技术选型——**不要把所有"断线"都当成同一个问题**：

| Regime | 场景 | 本项目对应 | 策略 |
|---|---|---|---|
| **R1: client 断开、host 存活** | 隧道抖动、shim 重连、网络切换 | ✅ 绝大多数场景 | 保持进程树 live，只**解绑 client↔runtime**，重连 attach 回同一会话。**不需要 CRIU** |
| **R2: host 死亡/迁移** | 执行端机器重启、被回收 | 少数场景 | 分两级：近端只恢复「身份+持久化会话文件」；远端才用 CRIU/microVM 快照（有代价，stop-the-world、内核/ISA 绑定） |
| **R3: 外部 live 连接迁移** | 交易所/DB 的 in-flight TCP 跨机 | 本项目不涉及 | 交给应用协议的 reconnect/resync（QUIC/MPTCP 才可能透明迁移） |

**结论**：用户描述的「网络波动时挂起、连通后同步、未连通转回本地」本质是 **R1 + 回退**。
核心手段是**解绑附件 + 状态机 + 文件作为真相源**，而不是上 CRIU。CRIU/saferun 这类
方案（Podman+CRIU 会话快照）留作 R2 的远期可选项，本期不引入。

---

## 2. 开源项目与资料（按可借鉴点分类）

### 2.1 会话挂起 / 恢复 / 连续性
| 项目/资料 | 借鉴点 | 适用性 |
|---|---|---|
| **tmux** / **tmux-resurrect** | PTY 与父 shell 解耦，断线后 `attach` 回到同一会话；scrollback 保留 | ⭐⭐⭐⭐⭐ R1 的直接范本 |
| **saferun**（Podman+CRIU） | 断连时 live-checkpoint 容器，之后 `attach` 精确恢复内存/进程 | ⭐⭐ R2 参考，本期不引入（太重） |
| **CRIU** / **podman container checkpoint** | ptrace+TCP_REPAIR 快照进程树/FD/TCP 状态 | ⭐⭐ R2 远端方案储备 |
| **E2B / Daytona / Firecracker** | microVM 级快照，规避 CRIU 的外部引用约束 | ⭐ R2 远期 |
| **CMDOP Execution State Continuity** | R1/R2/R3 分层；ownerless / heterogeneous attach / per-actor authority | ⭐⭐⭐⭐⭐ 理论骨架 |

### 2.2 断联管理 / 重连协议
| 项目/资料 | 借鉴点 | 适用性 |
|---|---|---|
| **Mosh (Mobile Shell)** | SSH 建连后转 UDP，支持 IP 漫游、间歇连接、本地预测回显 | ⭐⭐⭐ 传输层思路（我们仍是 WSS，借鉴"解绑传输"） |
| **websocket.org / ilukes 重连协议** | 分离 connection 与 session；sequence number + replay buffer + idempotency key + snapshot fallback；full-jitter backoff；hello/welcome resume_token | ⭐⭐⭐⭐⭐ 直接指导 proto 扩展 |
| **Socket.IO / Yjs awareness** | session 续活、心跳、presence TTL、断线缓冲 | ⭐⭐⭐⭐ |

> 关键模式（来自重连协议资料）：
> 1. 每条可恢复消息带**单调 sequence**；客户端记住 `last_seen`，重连带 `since`。
> 2. 服务端保留**有界 replay buffer**（TTL/容量）；缺口太大则返回 **snapshot** 兜底。
> 3. 副作用命令带 **idempotency key / command_id**，at-least-once + 幂等，避免重放重复执行。
> 4. 重连用 **full-jitter 指数退避**；心跳间隔低于代理 idle timeout。

### 2.3 文件同步 / 离线优先
| 项目/资料 | 借鉴点 | 适用性 |
|---|---|---|
| **CouchDB / PouchDB replication** | 对称 push/pull、增量、冲突检测 | ⭐⭐⭐⭐ 会话文件同步范本 |
| **local-first / Automerge / Yjs (CRDT)** | 本地优先、mutation queue、replay 幂等、版本向量 | ⭐⭐⭐ 会话 JSONL 是 append-only，可简化 |
| **Ink & Switch local-first paper** | 网络不在关键路径、数据持久化在本地 | ⭐⭐⭐⭐ 设计哲学 |

> 会话文件是 **JSONL append-only**（见 `sessionfile.go`），天然适合「追加日志 + 游标」模型，
> 不需要完整 CRDT——用 **行序号 + 内容 hash** 做增量同步即可（见 §5）。

### 2.4 容量 / 挂起排队
| 项目/资料 | 借鉴点 | 适用性 |
|---|---|---|
| **Slurm** `scontrol suspend/resume` | SIGSTOP/SIGCONT 挂起作业；suspend 释放 CPU 供他人；挂起时间不计入时限；held/requeue | ⭐⭐⭐⭐⭐ 超容量挂起排队的范本 |
| **K8s QoS / 驱逐 / HPA** | 优先级、抢占、backpressure | ⭐⭐⭐ |

> Slurm 的关键经验：`suspend` 用 SIGSTOP/SIGCONT，但会释放 CPU；若要保留资源用 `scancel` 发信号。
> 对应到我们：挂起的会话应**释放会话槽位**，让新会话能被接受（这正是用户要的"超最大运行数挂起排队"）。

---

## 3. 总体设计：会话 = 一等公民 + 状态机

### 3.1 核心概念（解耦 connection 与 session）

```
┌─────────────┐       attach (可断开/重连)        ┌──────────────────────────┐
│  codeg/shim │  ◄────── WSS + seq/resume ──────► │  control-plane 会话注册表 │
│  (client)   │                                    │  SessionRegistry         │
└─────────────┘                                    └────────────┬─────────────┘
                                                                │ 反向隧道
                                                   ┌────────────▼─────────────┐
                                                   │  执行端 runner            │
                                                   │  process tree / PTY 存活  │
                                                   └──────────────────────────┘
```

- **Session（会话）**：有稳定 `session_id`，是持久身份。存活于执行端进程树 + 会话文件。
- **Attachment（附件）**：client 到 session 的一条连接，可断开、可重连、可换设备。
- **真相源**：会话文件（JSONL）+ 注册表元数据；连接只是"当前视图"。

### 3.2 会话状态机

```
                 ┌──────────────────────────────────────────┐
                 │                                          │
   new ──create──► ACTIVE ──client detach──► SUSPENDED       │
                 │  ▲                          │  │         │
                 │  │                    requeue │  │ grace  │
                 │  │resume(连通)                │  │expire  │
                 │  └──────── QUEUED ◄───────────┘  │         │
                 │         (槽位满时挂起排队)        │         │
                 │                                ▼         │
                 └────attach from LOCAL ◄────── FALLBACK     │
                            (未连通转本地)           │         │
                                                   └─────────┘
                                                  destroy (exit/TTL/手动)
```

| 状态 | 含义 | 进程 | 槽位 | 文件 |
|---|---|---|---|---|
| `ACTIVE` | 有 client 附件、进程在跑 | 运行 | 占用 | 实时追加 |
| `SUSPENDED` | client 断开，进程保活等待重连（R1） | 运行（可 SIGSTOP 省资源） | 可释放 | 落盘 |
| `QUEUED` | 超容量挂起，排队等槽位 | SIGSTOP | 不占 | 落盘 |
| `FALLBACK` | 宽限期未连通，本地起一个会话 | 本地进程 | 本地 | 本地文件 |
| `DESTROYED` | 正常退出/TTL/手动清理 | 回收进程组 | 释放 | 归档/删除 |

---

## 4. 创建 / 同步 / 销毁

### 4.1 创建（Create）
1. shim 解析 `sessionfile.Resolve`（已有），得到 `session_id` / 本地路径 / 期望 header ID。
2. Router 选路（已有）。**零 remote 候选 → 直接 `execLocal`，即"不分流"**（保持不变，明确语义）。
3. 有 remote：向执行端发 `SessionOpen{ id, cwd, argv, file_cursor }`；
   执行端按 `id` 建会话，**若注册表已有同 id 且状态 SUSPENDED/ACTIVE 则走 attach 而非新建**。
4. 文件准备复用 `prepareSession`，但改为**基于 cursor 的增量对齐**（见 §5）。

### 4.2 同步（Sync）—— 文件与事件双通道
- **事件通道**（stdout/stderr/exit）：加 sequence，replay buffer，重连续传（见 §6.2）。
- **文件通道**（会话 JSONL）：append-only 增量同步（见 §5）。

### 4.3 销毁（Destroy）
- 正常 exit：发 `ExitFrame` 后归档会话文件到 `sessions-archive/`，删注册表项。
- 宽限期到期仍无附件：`SUSPENDED → DESTROYED`，优雅 `SIGTERM`→`SIGKILL` 进程组。
- 手动 `bridge session kill <id>`：立即销毁。
- **清理规则可配置**：保留 N 天 / 归档压缩，避免磁盘膨胀。

---

## 5. 文件同步设计（append-only JSONL → 增量 cursor）

借鉴 CouchDB 对称复制 + local-first mutation queue，但针对 JSONL 简化：

```
SessionFileState {
  session_id:     string
  local_path:     string
  remote_path:    string
  local_lines:    int64   // 已同步到的行游标
  remote_lines:   int64
  local_hash:     string  // 前 local_lines 行的内容 hash（防错位）
  remote_hash:    string
  dirty:          bool    // 有未同步追加
  last_sync:      time.Time
}
```

同步算法（每次会话开始/结束/定时）：
1. 比较 `lines + hash`：一致 → 跳过；
2. 本地多 → `push` 新增行（从 `local_lines` 起）；远端多 → `pull` 新增行；
3. 两边都多（真并发）→ 用 session id + 行序号做**三方合并**；同追加日志几乎不会冲突，
   冲突时保留双侧到 `.conflict` 文件并告警，不静默丢数据。
4. **原子写**：复用 `sessionfile.WriteLocal`（临时文件 + rename）。

关键点：**文件同步与网络连接解耦**——断开时文件仍在本地写，重连后按 cursor 补同步，
而不是像现在只有开头/结尾两个同步点。

---

## 6. 断联管理（用户重点）

### 6.1 分层超时（借鉴 presence TTL / Slurm grace）
```
client detach
   │
   ├─ grace_period (默认 90s，可配): 进程保活，等待重连 → SUSPENDED
   │     ├─ 重连成功 → attach 回同一会话，续传事件/文件
   │     └─ 超时未连通 → 进入 FALLBACK
   │
   └─ FALLBACK: 在控制面本地起 pi 会话
         ├─ 本地会话用同一 session_id，会话文件 merge
         └─ 执行端原会话延迟销毁（可配，便于网络恢复后再切回）
```

### 6.2 重连协议（proto 扩展，向后兼容）
现有帧：`0x01 stdin / 0x02 stdout / 0x03 stderr / 0x04 exit / 0x06 meta / 0x07 ctrl`。
新增（不碰热路径）：

| 类型 | 名称 | 方向 | 载荷 |
|---|---|---|---|
| `0x08` | `TypeHello` | 双向 | JSON `{session_id, resume_token, last_seen, protocol}` |
| `0x09` | `TypeWelcome` | server→client | JSON `{session_id, resumed, head, resync}` |
| `0x0A` | `TypeSeq` | server→client | 8 字节大端 seq（标记后续帧序号） |
| `0x0B` | `TypeSnapshot` | server→client | JSON/二进制 全量状态兜底 |
| `0x0C` | `TypeHeartbeat` | 双向 | JSON `{ts, rtt}` |

重连流程：
1. client 重连发 `Hello{last_seen, resume_token}`（token 短时、防篡改、绑定身份）。
2. server 查 replay buffer：
   - `last_seen` 在窗口内 → `Welcome{resumed:true}` + 重放 `seq > last_seen` 的帧；
   - 缺口太大 → `Welcome{resync:true}` + `Snapshot`，client 装载后从 `head+1` 续。
3. 副作用命令（如 ctrl/signal）带 `command_id`，服务端去重，保证幂等。
4. 心跳间隔 < nginx `proxy_read_timeout` 与代理 idle timeout，full-jitter 退避。

> 这直接复用了调研中 websocket.org / ilukes 的成熟模式，且与现有 1 字节帧格式兼容。

### 6.3 执行端进程策略（R1）
- client detach ≠ kill 进程。进程树继续跑，输出进 replay buffer + 会话文件。
- 可选的 `SIGSTOP` 省资源（需评估 pi 是否容忍；默认不冻结，仅超容量排队时用）。
- 网络恢复 → 新 client attach，续传缓冲输出，用户看到"从断点继续"。

---

## 7. 零执行器 & 超容量挂起排队（用户重点）

### 7.1 零执行器 = 不分流（明确化）
- `Candidates` 返回 0 个 remote → `NO-BACKEND → execLocal`，**完全本地、不等待、不唤醒**。
- 这是既有行为，保持不变；文档与监控中明确标注为"未分流（no-executor）"而非故障。

### 7.2 超最大运行数 → 挂起排队（新增）
现状 `saturated` 直接拒绝。改为：

```
新会话请求
   │
   ├─ 有空闲槽位 → ACTIVE（正常运转）
   │
   └─ 槽位满 (max_sessions/max_jobs)
         ├─ 按优先级/到达时间入 QUEUE（持久化队列）
         ├─ 给 client 返回 "queued" 状态 + 队列位置 + 预计等待
         └─ 有槽位释放时 → 队首 resume（SIGCONT + attach）
```

> 注：执行端的 `max_sessions` 现在可能是按宿主/cgroup 空余内存动态折算的**有效上限**，
> 配置的 `-max-sessions` 只在内存水位未知时作为回退（动态模式不再拿它当硬顶）。
> 内存紧张时新会话会先排队，余量恢复后队首自动放行。

### 7.1 动态会话容量：按实测占用折算（2026-11-22）

配置 `-session-mem-mb`（>0）后启用，否则保持固定上限（`capacity_mode=fixed`）。每次
采样（默认 5s TTL）：

```
余量   = min(宿主 MemAvailable, cgroup high/max - working)
预算   = 余量 - session-mem-reserve-mb            # 给系统留的底
每会话 = 实测均值 = 成熟会话占用内存 / 成熟会话数
         测不到实测时才退回 ceil(session-mem-mb * session-mem-safety)
上限   = clamp(采样时会话数 + 预算/每会话 - 1, session-min, session-max-ceiling)
```

三个刻意的选择：

- **实测均值就是每会话占用，不再乘 safety**：这正是
  `当前会话数 + 空余内存/(会话占用内存/会话数) - 1`。实际占用更瘦时上限就该更高，
  否则空余内存充裕的执行端会被无谓地压住。新起的会话 RSS 只有几十 MB（agent 还没
  加载完），拿它当稳态会估高，所以不足 warmup 的会话不纳入均值；实测值来自
  `/proc/<pid>/statm` 按会话进程组求和（子孙进程也算），一个成熟样本都没有时才退回
  `声明值×safety`，不会把容量算成 0。
- **`-1` 是安全余量**：余量恰好够 N 个会话时只放 N-1 个。最后一个会话一加载就把
  内存顶满是 OOM 的典型触发点。
- **用采样时的会话数**：MemAvailable 是快照，TTL 内新起的会话还没反映到余量里，
  加当前值会重复计分。

`GET /v1/health` 的 `capacity_reason` 会把整条算式写出来，例如：

```
2 在用 + 2488MB/400MB（实测=400MB 声明=300MB（实测均值，不乘 safety））− 1 余量 = 7，动态上限=256，固定配置=12；
宿主余量=3000MB cgroup余量=-1MB reserve=512MB
```

冻结（§9.5）与动态容量是互补的：冻结释放槽位，容量上限按"真实吃内存的人"算，
两者都不需要人工调 `-max-sessions`。

设计要点（借鉴 Slurm）：
- **挂起释放槽位**：被挂起的会话不占 `max_sessions`，让新会话能被接受。
- **优先级**：交互式会话 > 后台任务；可 `--nice` 调整。
- **公平性**：防止单个用户/会话独占队列（配额）。
- **队列持久化**：写入本地队列文件（JSONL），执行端重启后能恢复排队状态。
- **可观察**：`bridge session queue` 列出 QUEUED/SUSPENDED 会话、等待时长、槽位占用。

**两种实现深度**（分期）：
- **V1（推荐先做）**：在 **shim 侧**做排队——会话未拿到槽位时不退出，而是进入带退避的等待，
  定期重试 `Candidates`；同时把"排队中"状态通过 RPC 反馈给 codeg UI。简单、不动执行端。
- **V2**：在**执行端**注册表做真正的 `QUEUED/SUSPENDED` + SIGSTOP/SIGCONT，
  支持会话切换和抢占，配合 `sessiond` 守护进程。

---

## 8. 数据结构：SessionRegistry（控制面 + 执行端）

```go
type Session struct {
    ID            string        `json:"id"`
    State         State         `json:"state"` // ACTIVE/SUSPENDED/QUEUED/FALLBACK/DESTROYED
    Backend       string        `json:"backend"`
    Cwd           string        `json:"cwd"`
    Argv          []string      `json:"argv"`
    PID           int           `json:"pid"`
    Priority      int           `json:"priority"`
    Attachments   []Attachment  `json:"attachments"` // 可多附件（异构重连）
    File          SessionFileState `json:"file"`
    ReplayBuf     []SeqFrame    `json:"-"`          // 内存，有界
    CreatedAt     time.Time     `json:"created_at"`
    LastActiveAt  time.Time     `json:"last_active_at"`
    DetachAt      *time.Time    `json:"detach_at,omitempty"`
    ResumeToken   string        `json:"resume_token"` // 短时、防篡改
}

type State string
const (
    StateActive    State = "ACTIVE"
    StateSuspended State = "SUSPENDED"
    StateQueued    State = "QUEUED"
    StateFallback  State = "FALLBACK"
    StateDestroyed State = "DESTROYED"
)
```

存储：控制面用本地 JSONL 状态日志（追加 O(1)、崩溃最多丢一行，与 dash history 一致），
执行端用内存注册表 + 定期快照。**不引入数据库**，保持单二进制、零依赖的调性。

---

## 9. 分阶段落地路线（risk-first）

| 阶段 | 内容 | 价值 | 风险 |
|---|---|---|---|
| **P0 可观测** | 会话状态机埋点、`bridge session list/status/queue`、断开原因日志 | 先能看见，再谈管理 | 低 |
| **P1 断联韧性** | proto Hello/Welcome/Seq/Heartbeat + replay buffer + full-jitter 重连 + 文件 cursor 增量同步 | 网络抖动不再丢会话（**用户重点**） | 中 |
| **P2 挂起排队** | shim 侧 V1 排队 + grace→FALLBACK；零执行器语义固化 | 超容量不再拒绝（**用户重点**） | 中 |
| **P3 一等会话** | 执行端 SessionRegistry + V2 SIGSTOP/SIGCONT + 多附件 + 迁移 | ownerless、异构重连 | 高 |
| **P4（可选）** | R2：CRIU/microVM 快照、跨机恢复 | host 迁移存活 | 很高，暂不做 |

---

## 9.5 落地补丁（2026-11-22）：把"会话丢了"堵死

线上症状：会话签发后执行端那一侧网络抖一下，用户回来发现会话没了。逐层查下来是
三处默认值/判断叠在一起：

| # | 问题 | 修法 |
|---|---|---|
| 1 | `-session-detach-grace` 默认 0 → `resumable := resume=1 && grace>0` 恒假，断线即 `destroy()` 杀进程组 | 默认 **90s**；`-session-detach-grace=0` 仍可显式关闭（`BRIDGE_SESSION_DETACH_GRACE` 仍生效，但显式旗标优先） |
| 2 | 宽限期一到就销毁：客户端重连预算 5 分钟、执行端 90 秒就杀，两边对不上 | 宽限期后不再直接杀：进程活着就 **SIGSTOP 冻结**，再保活 `-session-suspend-ttl`（默认 **2h**），期间重连 SIGCONT 续传，超时才 TERM→KILL |
| 3 | 冻结的会话还占着会话槽位，等于"掉线的人把位子锁死" | 冻结即归还槽位（`releaseSlot`，幂等），重连时尽力再要回；要不到也让它回来（挡住原主比多占一点内存更糟） |
| 4 | 客户端重连预算 5m < 执行端保活窗口 | `BRIDGE_RESUME_MAX_WAIT_S` 默认 **600s**，且不超过执行端上报的 `session_grace_s + session_suspend_ttl_s`；`MaxAttempts` 20→40 |

状态机不用改：`SUSPENDED` 本来就是"附件断了但进程在跑"，冻结只是给它加了一个
"先停住、让位、等重连"的后半段。`GET /v1/sessions` 的 `frozen` 与
`grace_left_s`（冻结时它是 TTL 剩余）能直接看出会话处于哪一段。

```console
$ bridge session ls
BACKEND  ID      STATE      PID    AGE   ATTACH  DETAIL
colab    6f0c1a  SUSPENDED  41213  2m1s  2       断线 1m32s，已冻结保活，28m28s 后回收
```

覆盖范围与边界：

- **R1（隧道抖动 / 客户端断网 / shim 重连）**：进程不重启，输出环按 seq 重放，
  会话文件按 cursor 增量同步 —— 已覆盖。
- **R2（执行端机器重启/被回收）**：不在范围内（需要 CRIU/microVM）。
- **R3（执行端 `bridge serve` 进程重启）**：会话表在进程内存里，重启即丢。
  部署/升级执行端仍会掐断会话，所以**升级执行端要按"会断"来安排**；
  要根治得把会话放进独立守护进程（`sessiond`），本期不做。

---

## 10. 与现有架构的兼容性约束

- **传输层不变**：仍是反向隧道 + wss/443；新帧走同一条 WSS，不新增端口。
- **不碰 18880 / code 80 入口**：与上次部署的自愈体系一致。
- **不引入 Docker/CF/数据库**：保持单二进制、systemd、纯文件状态。
- **basic auth 无关**：会话管理在应用层，不影响 nginx 层。
- **向后兼容**：新帧类型新增、不改 0x01/0x02/0x03；旧 client 不认识新帧时忽略即可。

---

## 11. 关键取舍（Why not ...）

- **不上 CRIU（本期）**：R1 场景不需要；CRIU stop-the-world、内核/ISA 绑定、外部连接无法快照，性价比低。
- **不上完整 CRDT**：会话 JSONL 是 append-only，行号+hash 增量同步足够；CRDT 是为多方并发编辑设计，这里过度。
- **不用 Mosh 的 UDP**：云安全组只开 80/443，UDP 不可用；借鉴其"传输与会话解绑"思想即可。
- **排队先做 shim 侧 V1**：不动执行端、风险低，能先解决"满了即拒绝"的痛点；V2 视需求再做。

---

## 12. 参考资料

- CMDOP — *Execution State Continuity* 系列（Regime 1/2/3 分层、ownerless live execution）：https://docs.cmdop.com/blog/execution-state-continuity-06-the-boundary
- saferun — Podman+CRIU 可挂起恢复终端会话：https://baltig.o.pfzone.net/pfzone/common/saferun
- websocket.org — Reconnection & State Sync Guide（seq/replay/idempotency/backoff）：https://websocket.org/guides/reconnection
- ilukes — WebSocket Reconnect Is a Protocol（resume_token/cursor/snapshot）：https://ilukes.com/blog/2026/websocket-reconnect-resume-contract-en
- Slurm — `scontrol suspend/resume`（SIGSTOP/SIGCONT、suspend 释放资源、requeue）：https://slurm.schedmd.com/scontrol.html
- Mosh — 间歇连接/漫游的远程终端：https://mosh.org
- CouchDB/PouchDB replication、Ink & Switch *Local-First Software*、Automerge/Yjs（文件同步/CRDT 思想）
- 本项目现有代码：`internal/server/session.go`、`internal/sessionfile/sessionfile.go`、`cmd/bridge/shim.go`、`internal/proto/frame.go`、`internal/router/router.go`
