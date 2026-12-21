# bridge v2 重写设计（2026-11-21）

> 目标：**更稳定、更高效**。在 2C2G 的控制面上长期运行不劣化，
> 网络抖动不丢会话、不丢输入，新旧二进制可以任意顺序滚动升级。
>
> 本文三部分：①现状分析（含线上实测证据）②冻结的目的与关键接口 ③v2 设计与回测矩阵。

---

## 1. 项目目的（一句话）

把 agent 的重活从 2C2G 的控制面挪到**主动挂载进来的执行端**，且对上游（codeg / pi-acp）
完全透明：`bridge` 冒充 `pi` 可执行文件，stdio 原样透传；没有执行端在线时静默回落本地。

由此推出四条不可妥协的性质，v2 的每个设计决策都以它们为准绳：

| # | 性质 | 含义 |
|---|---|---|
| P1 | **透明** | shim 的 stdout 只有子进程的字节；stdin 一个字节不丢、不重、不乱序 |
| P2 | **空载即失效** | 无执行端 → 后端端口 503 → 回落本地；不等待、不唤醒 |
| P3 | **断线不等于死亡** | 连接是附件，进程才是会话；链路层故障不应杀进程、不应丢数据 |
| P4 | **控制面省资源** | relay/shim/dash 空闲时 CPU≈0，内存有硬上限，不随运行时长增长 |

---

## 2. 现状分析

### 2.1 组件与数据路径

```
codeg ─► pi-acp ─► bridge shim ──HTTP/WS(HMAC)──► relay :19001 ══ 隧道流 ══► 执行端 serve
                    (每会话一进程)                 relay :18880 ◄─ WSS 注册 ─┘ (经 nginx:443)
bridge dash ─ 每 5s 一轮：关键后端全采，慢档后端按档位回填 ──► 同一条隧道
```

约 1.7 万行 Go，唯一外部依赖 `gorilla/websocket`。外围模块（auth / archive / pathmap /
sessionfile / sessionlog / sysprobe / dash）结构清晰且有单测；**问题集中在数据面核心**：
`tunnel`（零测试）、`relay`、执行端会话引擎、shim 的会话泵。

> 探活分级（阶段 4）：dash 的采集轮次仍是 5s，但**只有到点的后端才真的打
> health/sysinfo/procs**。backends.json 的 `priority >= 20` 为 critical（5s）、
> `10..19` 为 normal（15s）、其余为 low（30s），colab 租约卡先命中 low；
> 到点规则、容差与权重见 `internal/dash/probe_tier.go`，可用 `-probe-tiers`
> JSON 覆盖（`off` 回滚成改动前的每轮全量采集）。与此同时 `/api/state` 改为
> 事件化推送：状态指纹（后端 ok/note/err、租约、relay 组、任务历史…）不变时
> 只回增量（`unchanged:true` + 曲线指标 + 队列/水位），指纹变化或首屏才回全量。
> 复测口径见 `BACKTEST-phase4.md`。

### 2.2 实测发现的问题

**A. 隧道层（`internal/tunnel`，改写前 0 个测试）**

| # | 问题 | 证据 / 后果 |
|---|---|---|
| A1 | **ping 风暴**：收到 ping 的应答也是 ping，两端互相回弹，且每 20s 再各添一个 | 线上 relay 空闲时 **6.7–8.3% CPU、约 1.5 万段/秒、≈120KB/s 上行 + 190KB/s 下行**（`ss -ti` 两次采样，段均 7.9 字节 = 2 字节 WS 头 + 5 字节 ping 帧）。对照测试里 v1↔v1 空闲 400ms 写了 **3.4 万帧**（应为 ≈20）。回弹量随运行时长线性增长 |
| A2 | 无读/写 deadline | 半开连接永不被发现；一次卡住的写持锁，所有流一起憋死 |
| A3 | 流永不从表里移除 | `Close()` 不 `drop`，长连接上 map 与残留缓冲只增不减 |
| A4 | 接收缓冲无上限、无流控 | 慢消费者（解包大 tar、卡住的子进程）时内存无界增长 |
| A5 | 未知 id 的数据帧会凭空建流 | 已关闭流的在途帧 → 幽灵连接被喂给 `http.Server` |
| A6 | 积压满时无声丢弃；`readLoop` 无锁读 map | 对端干等到超时；数据竞争 |

**B. 执行端会话引擎（`server/session.go` + `resumable.go` 两套并行实现）**

| # | 问题 | 后果 |
|---|---|---|
| B1 | 旧 handler 的 `defer ls.detach()` 不区分"是不是当前附件" | 重连成功后，旧连接的 goroutine 稍后退出时把**新附件踢掉并启动回收定时器** → 明明连着却在 grace 后被杀 |
| B2 | 会话槽按**连接**计而不是按**进程**计 | 断线期间进程还活着但槽已释放（超卖）；重连时又要重新抢槽，可能拿到 `busy` |
| B3 | 输出泵同步写 WS（10s deadline） | 慢客户端直接反压到子进程，输出停顿 |
| B4 | stdin 在读循环里同步写管道 | 子进程不读 stdin 时读循环卡死 → 不处理 ping/pong → 被判死 |
| B5 | replay 按帧数封顶（512×32KB） | 每会话最坏 16MB，执行端 `MemoryMax=1G` 下 60 个会话即可打穿 |
| B6 | 回收用 `SIGKILL` 整组 | 没有给 `tail`/python flush 的机会（旧路径已修，可恢复路径漏了） |
| B7 | exec：`cmd.Wait()` 先于输出读完 | **尾部输出丢失**（`-exec-linger` 是在给这个 bug 打补丁）；stdin 先写后读会与输出管道互锁 |

**C. shim 会话泵（`pump` + `resilientPump` 两套）**

| # | 问题 | 后果 |
|---|---|---|
| C1 | 重连后上一轮的 stdin goroutine 仍阻塞在 `stdinBuf.next()` | 它会**偷走下一块输入并写进已关闭的连接** → 用户输入静默丢失（违反 P1） |
| C2 | stdin 无确认机制 | 断线瞬间在途的输入丢失，RPC 流卡死 |
| C3 | 对未开启 grace 的执行端启用 resume | 握手永远等不到 Welcome → 重试 20 次，**每次都在执行端新起一个进程** |
| C4 | `GetFile` 靠"拉父目录 tar 再挑文件" | 每次开会话把整个 `/tmp/.pi/agent`（含全部历史会话）打包传两三遍 |
| C5 | `stdinBuffer.next()` 每次 memmove 整个余量 | 积压 8MB 时 O(n²) |

**D. relay**：逻辑正确但全在 `main` 包里无法单测；无连接数上限；`/v1/agents` 看不到隧道健康度。

外围模块的缺陷（dash 改密码降权、`--version` 不可达等）与数据面无关，列在 §8 待办，不在本期。

---

## 3. 冻结的关键接口（v2 不得破坏）

这些是别的系统或另一台机器上的旧二进制在依赖的东西，是回测的验收基线。

### 3.1 命令行与部署契约
- 子命令：`relay | serve | shim | exec | status | dash | sync | session | admin | version`；首参以 `-` 开头时整体交给 shim（`PI_ACP_PI_COMMAND` drop-in）。
- systemd unit 里用到的全部 flag 与环境变量保持原名原义（`RELAY_LISTEN/RELAY_BACKEND/RELAY_TOKEN`、`BRIDGE_TOKEN/BRIDGE_RELAY_URL/...`）。
- 被脚本 grep 的日志串：`reverse: connected name=`、`reverse: reconnecting in`、`断联`、`session end ... code=`。
- `GET /v1/agents` → `{"agents":[{"name","remote","since","uptime_s"}],"count":N}`（看门狗依赖；只增字段）。

### 3.2 执行端 HTTP 契约（HMAC v2 签名不变）
`/v1/health`（免签）· `/v1/exec`（NDJSON）· `/v1/session`（WS）· `/v1/fs/{put,get,stat}` ·
`/v1/sysinfo` · `/v1/procs` · `/v1/kill`。请求/响应形状、状态码、错误文案不变。
v2 **只新增**：`GET /v1/fs/file`（单文件读取）与 health 里的能力字段。

### 3.3 线协议
- 隧道帧：`type(1) | stream id(4,BE) | payload`，类型 `0x00–0x04` 语义不变。
- 会话帧：`type(1) | payload`，`0x01 stdin / 0x02 stdout / 0x03 stderr / 0x04 exit / 0x06 meta / 0x07 ctrl / 0x08–0x0C 可恢复握手`。
- 注册握手：文本帧 `{"name","ts","nonce","sig"}`，应答以 `OK` 开头。

### 3.4 文件契约
`backends.json`、`sessions.jsonl`、`dash-history.jsonl`、`admins.json` 等格式不变。

---

## 4. v2 设计

### 4.1 总原则

1. **核心重写、外围保留。** 重写 `tunnel`、`relay`、会话引擎、shim 会话泵四块；
   已有单测且无数据面缺陷的外围包原样保留——它们的测试就是回归基线。全部推倒
   只会把已经踩平的坑（会话文件修复、路径映射、脱敏）再踩一遍。
2. **一个概念一套实现。** 会话引擎与 shim 泵各自从两套并成一套；"旧行为"只是
   `grace=0` 的特例，不再是另一份代码。
3. **能力靠协商，不靠开关。** 新特性在握手里声明，对端不认识就自动退回旧语义。
4. **每层都有界。** 每个缓冲区有字节上限，每次阻塞有 deadline，每个 goroutine 有退出条件。

### 4.2 隧道 v2（`internal/tunnel`）✅ 已实现

| 机制 | 设计 |
|---|---|
| 保活 | `PING(0x04)` → `PONG(0x05)`；15s 一次，带时间戳顺便测 RTT |
| 失联检测 | 读 deadline 45s（任意帧续命）；写 deadline 15s；任一超时关闭整条隧道并唤醒所有流 |
| 流控 | 每流接收窗口 256KB；`WINDOW(0x06)` 在消费过半时授信；发送方无授信即阻塞（可被 deadline/关闭唤醒）；越界即 RST |
| 公平 | 单帧负载上限 32KB，大写入切片，交互会话不被大传输饿住 |
| 生命周期 | `Close` = FIN(0x07) 正常关闭 + 兼容旧端的 RST + 立即出表；`RST` = 异常复位；`CloseWrite` = EOF 半关闭；未知 id 的数据帧丢弃；积压满回 RST |
| 分配 | 帧缓冲走 `sync.Pool`；接收缓冲排空后复用，涨大过则归还 GC |

**版本协商**：注册 JSON 增加 `"mux":2`，relay 应答 `OK <name> mux=2`。旧 relay 忽略未知
字段、回 `OK <name>`；旧执行端只检查 `OK` 前缀。只有双方都声明才启用 v2 帧。

**v1 兼容模式的关键**：不发 PONG/WINDOW，且**不应答对端的 ping**。风暴需要两端都回弹，
只要一端升级风暴即止——所以先升 relay 还是先升执行端都立刻见效。

### 4.3 relay（`internal/relay`，可单测）

- 逻辑从 `main` 挪进包，`Server` 可在测试里用随机端口起停。
- **饱和不再等于不可用**：shim 的路由只返回"能立即着"的后端，执行端的排队因此
  在任何满负载场景都走不到（生命周期脚本 [7] 抓到的真实缺陷）。现在 shim 把
  `QueuedCandidates`（健康但饱和）追加在候选末尾，由执行端排队；排队超时它回
  `1013 Try Again Later`，shim 才换后端或回落。
- 转发：`io.CopyBuffer` + 32KB 池化缓冲；隧道流 RST → 关闭整条 TCP；流 EOF → `CloseWrite`。
- 保护：每后端并发连接上限（默认 256，超出回 503）；后端 TCP 开 keepalive。
- 同名重连：新隧道顶替旧隧道，旧隧道上的流全部 RST（行为不变）。
- `/v1/agents` 每项增加 `mux`、`streams`、`rtt_ms`、`bytes_in/out`，一眼看出隧道是否健康。

### 4.4 执行端会话引擎（`internal/server`，单一实现）

```
            attach(conn)                     detach(仅当 conn 是当前附件)
   ┌────────────────────────────┐   ┌──────────────────────────────────────┐
   ▼                            │   │                                      ▼
 ACTIVE ── 子进程输出 ──► replay ring(字节有界) ──► 附件发送队列(有界) ──► WS
   │                                                   └ 队列满 = 踢掉附件（客户端重连续传）
   └─ 子进程退出 ─► EXITED（保留 grace，供重连取退出码）─► 移除并释放槽位
 SUSPENDED ── grace 到期 ─► SIGTERM →(宽限)→ SIGKILL
```

- **进程与连接彻底解耦**：子进程输出只写 replay ring，永不因网络阻塞（修 B3）。
- **槽位跟进程走**：创建时占、进程退出才放；重连不再抢槽（修 B2）。
- **附件带身份**：`detach(att)` 仅当 `att` 仍是当前附件时生效（修 B1）。
- **生命周期是显式的**：`QUEUED → ACTIVE ⇄ SUSPENDED → EXITED → DESTROYED`，
  每次变化都过 `internal/session` 的转换表并校验；非法转换计入
  `illegalTransitions`，测试结束时断言为 0（包内所有会话测试共享这一断言）。
  `GET /v1/sessions` 与 `bridge session ps|kill` 直接读这份状态。
- **stdin 走有界队列 + 独立写 goroutine**（修 B4）；按**字节偏移**记账，握手时回告已收到的偏移。
- **replay 按字节封顶**（默认 2MB/会话，`-session-replay-bytes` 可调；旧的 `-session-replay-cap` 帧数参数继续接受）（修 B5）。
- **旧客户端 = `grace=0` 且不发 Seq 帧**：首帧 Meta，断开即 `SIGTERM→SIGKILL`，字节级兼容。
- 空闲回收保留现有判据：读侧静默超过 `-session-idle` **且**进程组内无活跃子进程才回收。
- exec：先起读 goroutine 再写 stdin，读完管道再 `Wait`（修 B7）。

**可恢复握手 v2**（`Hello.protocol=2`，旧服务端忽略新字段）：

| 字段 | 方向 | 作用 |
|---|---|---|
| `Welcome.protocol=2` | S→C | 声明支持 stdin 偏移 |
| `Welcome.stdin_off` | S→C | 服务端已收到的 stdin 总字节数；客户端从这里续传 |
| `Hello.last_seen` | C→S | 已输出的最大 seq（不变） |

### 4.5 shim 会话泵（`internal/sessionclient`，单一实现）

- **是否走可恢复路径由 health 决定**（`session_resume=true`），不再靠环境变量猜（修 C3）；
  `BRIDGE_SHIM_RESUME=0` 可强制关闭。握手后首帧若是 Meta（旧服务端）则自动降级为直通模式。
- **stdin 只有一个读者**：单 goroutine 从 `stdinBuf` 取数据放进"已发未确认"环（默认保留
  最近 4MB），连接只是这个环的消费者。重连后按 `Welcome.stdin_off` 续传——不丢、不重（修 C1/C2）。
  服务端不支持偏移（protocol<2）时，退化为"仅重发尚未写出的部分"。
- 输出按 seq 去重（不变）；重连 full-jitter 退避；彻底失败且**从未输出过**才回落本地。
- `stdinBuffer` 改为分块队列，`next()` O(1)（修 C5）。

### 4.6 会话放置（面板拖拽）

"这条会话在哪跑"是运维决策，不应该只由优先级和负载决定。

- **规则文件** `~/.config/bridge/placement.json`（0600，原子写）：`{"pins":{"sid:<pi-id>":{"backend":"agent"},"cwd:<path>":{"backend":"local"}}}`。
- **查找顺序**：先按 pi 会话 id，再按工作目录。shim 在启动/接续时查一次。
- **语义是硬约束**：`local` 表示绝不分流（连远端健康探测都不做）；指定后端时只保留它，
  不在线就按 `BRIDGE_PLACEMENT_WAIT`（默认 30s）等待，仍不可用则明确失败——
  宁可报错也不悄悄换到别处，否则"不能在这跑"的约定就失效了。
- **面板拖拽**：会话视图里卡片可拖到后端/本地/默认三个目标；`POST /api/placement`
  受 CSRF 头与（启用账号文件时的）管理员门禁，写入审计。
- **明确边界**：规则只影响下一次接续/新建。正在运行的进程不迁移（进程状态搬不走）；
  UI 上直接写明这一点。

#### 4.6.1 持久 affinity（自动落点记忆）

放置规则只表达**用户显式意图**；调度器还需要记住"这条会话上次实际在哪个执行端跑"。
codeg 重启会杀掉每个会话的 shim，`leases.json` 里的 PID 随之失效（`decide.go` 的
活租约入口要求 `pidAlive`，远端租约的 10 分钟 TTL 对 affinity 实际上不起作用）。
没有这层记忆时，resume 会按默认排序把会话拉回本地，执行端上的会话文件/transcript
就再也接不上了。

- **文件**：`affinity.json` 与 `leases.json` 同目录（受 `BRIDGE_LEASES` 影响；
  `BRIDGE_AFFINITY` 可覆盖），0600、原子写、独立 flock。默认路径
  `~/.local/state/bridge/affinity.json`。不与 leases 共用锁，**任何路径都不得嵌套持锁**。
- **记录**：`key`（仅 `sid:`）、agent、backend、cwd、时间戳；`session_id/resume_token`
  为将来的跨 shim 原地 attach 预留，v1 不写。TTL 默认 7 天，最多 2000 条。
- **优先级**：活租约（进程还在，不能迁移）> 显式 placement pin > 持久 affinity > 默认排序。
  用户 pin 到 `local`、后端从 `backends.json` 移除、或后端不再声明该 agent 时删除记录。
- **软约束**：affinity 指向的后端配置着但暂时离线/饱和时先排队 `affinity.wait_s`
  （默认 15s），仍不可用则回默认选路（通常是本地）并记一条 `FALLBACK` 事件。
  `affinity.strict=true` 时改为明确失败。自动回落本地**不删除**记录，下次执行端恢复
  仍优先回去；只有显式 pin 到本地或 `bridge sched forget <key>` 才遗忘。
- **只在 enforce 模式写**；observe 只读预测。`bridge sched affinity` 可查看，
  `bridge sched clear <key>` 同时清租约与亲和，`bridge sched gc` 清理过期/超量记录。
- **cwd 键不参与 affinity**：同一目录下多条会话共享 `cwd:<path>`，拿它恢复执行端
  身份会把 A 的会话喂给 B；只有拿到稳定 `sid:` 的会话才恢复落点。

**上下文恢复的边界**：执行端 `-session-detach-grace` 目前默认 0，shim 断开即回收
进程；因此 affinity 保证的是"回到同一个执行端、用执行端上的会话文件/transcript
续上"，不是"原地接回同一个进程"。跨 shim 原地 attach 需要同时持久化输入/输出游标、
调整关停时的 `Ctrl.Close` 语义并打开 grace，留待下一期。claude 的远端 resume 由
wrapper 在 `push-session` 把 transcript 推送到执行端成功后才放行，否则本地恢复；
该脚本目前只面向单个执行端，多执行端配置下 affinity 模式默认保持本地
（`BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE=1` 可显式放开）。

### 4.7 文件通道

- 新增 `GET /v1/fs/file?path=&offset=`：直接流式返回单个文件（上限 64MB），`offset` 支持增量拉取 JSONL。
- 客户端 `GetFile` 优先用新端点，旧服务端回 404 时退回 tar 方式（修 C4）。

### 4.8 资源预算（控制面 2C2G）

| 进程 | 空闲 CPU | 内存上限的来源 |
|---|---|---|
| relay | ≈0（每 15s 一个 ping/pong） | 每流 ≤256KB 接收缓冲 × 活跃流数；每后端 ≤256 连接 |
| shim（每会话一个） | ≈0 | stdin 积压 8MB + 未确认环 4MB，均为上限而非常驻 |
| dash | 5s 一次采集 | 不变 |

执行端：每会话 replay ≤2MB，stdin 队列 ≤1MB。

构建与回测同样受限：`GOFLAGS=-p=1`、`nice`、测试端口全部用随机端口或与线上错开的固定端口，
**不触碰线上的 18880 / 19001 / 8765 / 3080**。

---

## 5. 滚动升级与回滚

| 组合 | 行为 |
|---|---|
| 新 relay + 旧执行端 | v1 模式；风暴消失（新端不回弹）；其余同旧 |
| 旧 relay + 新执行端 | 同上 |
| 新 relay + 新执行端 | v2：流控、PONG、RTT |
| 新 shim + 旧执行端 | 旧会话路径；`GetFile` 退回 tar |
| 旧 shim + 新执行端 | 旧会话帧序列，字节级一致 |

回滚 = 换回旧二进制并重启对应服务，无状态迁移、无数据格式变化。

例外：`affinity.json` 是新增文件，旧二进制既不读也不写。降级后已记录的会话仍会按
旧逻辑选路，但 `bridge sched clear` 不会清掉亲和；需要时手工删除该文件，或在
`sched.json` 里设 `"affinity":{"enabled":false}`。升级方向不受影响（新二进制对旧
文件只读，文件不存在就按空表处理）。

---

## 6. 回测矩阵

每一层改完即测，测不过不进下一层。

| 层 | 用例 | 方式 |
|---|---|---|
| 隧道 | 双模式回显 1MiB、24 流并发完整性、半关闭、关闭前数据送达、流控封顶、阻塞写被 deadline/关闭唤醒、读 deadline 唤醒、**空闲无风暴**、失联检测、积压溢出 RST、无幽灵流、HTTP+WS 跑在隧道上 | `go test -race` |
| 隧道互通 | 新 Open↔旧 Accept、旧 Open↔新 Accept（冻结的 v1 副本）、v1↔v1 对照组确认风暴存在 | `go test -race` |
| relay | 空载 503、注册鉴权/重放/未知名、同名顶替、断联即 RST、连接上限、agents 字段、协商 | `go test` 进程内 |
| 会话引擎 | 旧客户端帧序列、断线保活、重连 seq 续传、stdin 偏移续传、**旧附件退出不踢新附件**、槽位不超卖、慢客户端不阻塞进程、grace 到期回收、exec 尾部不丢 | `go test -race` |
| shim 泵 | 断线期间输入不丢不重、输出不重、旧服务端自动降级、不可恢复时回落判定 | `go test -race` |
| 端到端 | `test/regress.sh`、`test/reverse_test.sh`（端口 18881/19012/18890/19011，与线上错开） | 新二进制 |
| 混跑 | 旧二进制 relay + 新 serve；新 relay + 旧 serve；跑同一套端到端 | `test/mixed_regress.sh` |
| 资源 | 空闲隧道帧率、relay 空闲 CPU、大文件推送时 RSS | `test/resource_probe.sh` |

---

## 7. 分期

| 期 | 内容 | 状态 |
|---|---|---|
| S1 | 隧道 v2 + 互通测试 | ✅ 15 个用例（含与旧实现的互通） |
| S2 | relay 包化 + 协商 + 测试 | ✅ 9 个用例（含注册拒绝、断联、上限、新旧混跑） |
| S3 | 会话引擎合一 + exec 修复 + `/v1/fs/file` | ✅ 28 个用例（含生命周期观察 8 个） |
| S4 | shim 泵合一 + stdin 可靠续传 | ✅ 13 个用例，含 15 次掐线的无损往返 |
| S5 | 接口契约 + 端到端 + 混跑 + 资源 + 实机 | ✅ api 33/33、regress 22/22、reverse 10/10、lifecycle 37/37、mixed 33/33、placement 12/12、real_agent 17/17 |

上线（替换 `/usr/local/bin/bridge`、重启 `bridge-relay`、升级执行端）不在本次范围内，
需人工确认时机——重启 relay 会让在线会话断开一次。

---

## 8. 实测结果（2026-11-21，2C/1.8G 控制面）

| 项目 | 结果 |
|---|---|
| 单元/集成测试 | `go test -race ./...` 全绿（server 19.6s、sessionclient 4.3s、tunnel 4.2s） |
| 接口契约 | api_contract 33/33：逐个端点核对状态码、字段、未签名 401、能力声明 |
| 端到端 | regress 22/22 · reverse 10/10 · lifecycle 37/37 · mixed 33/33 · placement 12/12 |
| 实机（真实 pi + 模型端点） | real_agent 17/17：命令在执行端执行、relay 中断后 9s 接续、同一 pi 进程、密钥不进日志 |
| 空闲流量（25s） | 新↔新 **69B**、旧 relay+新 serve **27B**、新 relay+旧 serve **164B**；旧↔旧 **5.75MB**（回弹基线） |
| 空闲资源 | relay 6.4MB / 0.00% CPU；执行端 5.9MB；shim（含 1 条空闲会话）4.4MB / 0.03% |
| 无损续传 | 连续掐线 15 次、续传 15 次，731,034 字节输入/输出逐字节一致 |
| 排队 | 槽位满时 QUEUED（显示位置、health 计数），释放后自动接上，排队期间的输入不丢 |
| 信号终止 | shim 收到 TERM 后远端 **5ms** 内回收（宽限期 6s） |
| 状态机 | 全部测试期间非法转换 0 次 |

## 9. 本期不做（已知待办）

- dash：改密码把管理员降为 viewer；`AdminStore` 只在启动时加载；`-trust-proxy-auth` 可被本机进程伪造；日志 tail 的二次方拷贝。
- CLI：`sync` 可能选中本地后端；本地 `exec` 不应用 `-timeout`。（`--version` 与 `session list` 列重复已修。）
- archive：解包会跟随目标目录内已有的软链；可执行位丢失。
- sessionlog：轮转非原子；无 END 的会话长期显示为运行中。
- 执行端：`/v1/kill` 不受 `-read-only` 约束；`/` 首页免签暴露主机画像。
- R2（宿主机迁移/CRIU）、执行端 SIGSTOP 排队：沿用 `session-lifecycle-design.md` 的结论，不做。
