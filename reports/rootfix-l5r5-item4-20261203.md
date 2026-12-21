# ROOTFIX · L5R5 项4：qoder 冷启动 vs codeg 60s Initialize 硬截止

- 分支：`fix/l5r5-item4-coldstart-20261203`（自 `main` @ `514724f`）
- 范围：**分支-only**。未合 main、未部署、未改 `sched.json` 线上值、未改 spec 分发、无本地 docker build。
- 仓库：`/work/l5r5-item4/repo`（`--filter=tree:0 --no-checkout --sparse` 独占取树，未用 `blob:none`）。

## 1. 现象与判定

L5R5 复验 r2（`reports/rootfix-l5r5-20261203.md` §4 / conv 2390）窗口内 4 次：

```
Initialize TIMED OUT after 60.000904412s
→ 会话 cancelled，external_id=NULL（conv 2396–2399 空壳）
```

机制裁决 **(b)：qoder adapter 冷启动耗时跨越 codeg `/acp_connect` 的 60s 硬截止**。
同 agent 在同一窗口有 37.5s `Initialize responded` 的成功样本，说明不是协议错误、
不是租约不可用，而是冷启动耗时落在 60s 边界附近的两档分布。

### 1.1 60s 截止的归属（本仓内可控面 = 0）

| 位置 | 值 | 性质 |
| --- | --- | --- |
| codeg `/acp_connect` Initialize 等待 | 固定 60s | **本仓外，不可改**（唯一裁判） |
| `internal/a2aacp/acp.go:195` | 默认 5m | 与本次无关 |
| `internal/sched.InflightTTL` | 60s | 池内在途预留 TTL，只在途回收 |
| `deferred.go:56 deferBindLoadBudgetDefault` | 60s | 仅「无租约→延迟绑定」路径的绑定预算 |

→ 桥侧唯一变量不是「改短/改长超时」，而是**让握手在 60s 内被应答**，
并把「adapter 迟迟不就绪」变成桥侧可见、可归因、可快速回收的事件。

### 1.2 缺陷位置（为什么冷启动会顶满 60s）

`cmd/acp-remote/main.go` 的 `dispatchPlan` 之后：

```go
if deferQueue {          // 预检后没有可准入租约
    r.enableDeferredHandshake()   // ← 只有这条路径才「本地替远端应答握手」
}
```

延迟绑定机制本身是完备的（排队期 `initialize`/`session/new` 秒级本地应答、
prompt 原样重放、预算耗尽回 `dispatch_queue_exhausted`），但它**只在无租约时启用**。
本次故障是**有租约、adapter 冷启动慢**：走普通 `runSession`，codeg 的 `initialize`
被原样转发给远端 adapter，codeg 只能干等 qoder 冷启动 → 越过 60s 就是空壳
（`external_id=NULL`，且会话占槽直到对方超时）。

## 2. 修法：冷启动分级预算（最小侵入，新增文件 + 4 处接线）

> 取舍理由：三条候选路线里
> - **改 60s**：不可能（截止在 codeg，本仓外）；
> - **预热 adapter**（提前拉起 qoder 预热）：需要改派发/预检时序与 spec 分发，跨进程、跨仓，风险与工作量都远超本项，且「预热是否命中」不可观测；
> - **重试**：冷启动慢是确定性耗时，重试只会把 60s 乘上次数，加剧空壳；
> - **分级 deadline（采用）**：纯 acp-remote 进程内，复用已有 `initializeProfile` 缓存机制，
>   不改协议、不改 spec、不改调度值，可用环境变量整体关闭（关闭后逐字节等同修复前）。

新文件 `cmd/acp-remote/coldstart.go`（约 450 行，含注释）：

| 阶段 | 触发 | 行为 |
| --- | --- | --- |
| A 冷启动预算 | `BRIDGE_COLDSTART_INIT_BUDGET`，默认 **20s**，adapter 仍未回 `initialize` | 用缓存 profile（无缓存则最小静态 profile）**本地应答 `initialize`**，codeg 立刻拿到 `agentCapabilities`，60s 硬截止不再暴露给 qoder 冷启动 |
| B 就绪 deadline | `BRIDGE_COLDSTART_READY_BUDGET`，默认 **45s**（< 60s） | 主动收场：每个未应答请求逐条回 JSON-RPC 错误 `-32001`（带原因）+ 会话级错误通知 + 取消 ctx（`sessionclient` 立即回收远端会话）、交还在途预留、`error_code=coldstart_timeout` 非 0 退出 |
| 心跳 | `BRIDGE_COLDSTART_PROGRESS_EVERY`，默认 **10s** | 冷启动窗口内发 `$/progress` 通知，超时前始终有字节流动，不是「沉默 60s」 |

关键正确性细节：

1. **重复 `initialize` 应答按 id 丢弃**。本地应答后，adapter 稍后真正的 `initialize`
   `result` 必须被丢弃——否则 codeg 会收到同一请求 id 的两条 result（严格客户端报协议错误）。
   丢弃在 `coldStartWriter`（downstream 侧、`lineTap` 之下）按行判定，且**只丢
   `initialize` 且 id 已在 `localInitIDs` 里的那一行**；非 initialize 应答照常透传。
2. **profile 缓存仍然只收真帧**。`lineTap` 在冷启动过滤器之前观察 adapter 原帧，
   所以 `rememberInitializeProfile` 写入的仍是 adapter 真实应答，不会被本地合成 profile 污染。
3. **adapter 真就绪即退场**：看到 adapter 自己的 `initialize` 应答就 `initSeen`，
   看门狗停止、不再本地应答（避免第二次误应答）。
4. **关闭开关**：`BRIDGE_COLDSTART=0/off`，或任一 budget 设为 0 → `r.cold=nil`，
   代码路径与修复前逐字节一致（单测 `TestColdStartDisabledIsPassThrough` 守护）。

接线（`cmd/acp-remote/main.go`，4 处，均为新增分支，不改既有语义）：

- `newAcpRunner`：`context.WithCancel` 建可取消根 ctx（存 `cancelRun`，阶段 B 快速回收用）；
- `runAcp`：`deferQueue` 的 else 分支 `r.enableColdStart()`；
- `setupIO`：`coldStartWriter` 插在 `inner`（真实 stdout/文件）与 `lineTap` 之间，`flushOut` 串联 `Flush`；
- `OnRawLine`：`r.cold.observeClientLine(line)` 只读观测 codeg 请求（不改写、不丢弃原始字节）；
- `runTargets`：`defer r.stopColdStart()`；`runSession` 返回后若 `cold.timedOut()` →
  交还在途预留、`flushOut`、`endAttempt(1, msg, "coldstart_timeout")`、直接返回（不再换端/本地回退）。

## 3. 测试与证据

### 3.1 新增单测（`cmd/acp-remote/coldstart_test.go`，5 项，全绿）

| 用例 | 验收内容 |
| --- | --- |
| `TestColdStartSlowAdapterAnsweredLocallyOnce` | 注入 1.5s 冷启动延迟：`initialize` 在 100ms 预算处**本地应答**（实测远早于 adapter 的 1.5s），`session/new` 之后由 adapter 正常应答，`id=1` 的应答**恰好一条**（迟到应答被丢弃），prompt 正常落到租约、turn 正常结束、**不判冷启动超时** |
| `TestColdStartDeadAdapterRecycledFast` | adapter 永不回 `initialize`：60ms 本地应答 → 300ms 就绪 deadline 主动收场，全程 **< 5s**（对照 60s），输出含 `-32001` 与「冷启动预算耗尽」，任务记录 `error_code=coldstart_timeout`、非 0 退出、`phase=end` |
| `TestColdStartDisabledIsPassThrough` | `BRIDGE_COLDSTART=0`：`r.cold==nil`、无本地应答、无 `$/progress`、`id=1` 只有 adapter 一条应答 → 与修复前逐字节等价 |
| `TestColdStartWriterDropsOnlyDuplicateInitialize` | 只丢「已本地应答过的 initialize id」；非 initialize 应答透传；就绪后不再本地应答 |
| `TestColdStartConfigFromEnv` | 默认 20s/45s 且 **ready < 60s**；显式 0/off 关闭；budget 写反自动纠正 |

### 3.2 探针（`scripts/probe-l5r5-item4-coldstart.sh`，红/绿对照）

```
== 1) 红：BRIDGE_COLDSTART=0（等价修复前）
--- FAIL: TestColdStartSlowAdapterAnsweredLocallyOnce (1.08s)
    coldstart_test.go:172: 冷启动窗口内应本地应答 initialize:  | []
   期望：FAIL（只能等 adapter 冷启动，慢冷启动即顶满 codeg 60s）

== 2) 绿：开启分级预算
--- PASS: TestColdStartSlowAdapterAnsweredLocallyOnce (2.11s)
--- PASS: TestColdStartDeadAdapterRecycledFast (0.34s)
--- PASS: TestColdStartWriterDropsOnlyDuplicateInitialize (0.00s)
ok  github.com/stickland1101/bridge/cmd/acp-remote 2.724s

== 3) 带宽守卫
--- PASS: TestColdStartConfigFromEnv (0.00s)
```

红/绿两侧都是同一条用例、同一条断言（「冷启动窗口内本地应答 initialize」），
差别只有分级预算开关，因此该对照直接证明修复有效而非测试迁就实现。

### 3.3 全量 `go test ./... -count=1`（同法对账，两棵干净的树，各自独立 GOCACHE）

| 树 | 结果 |
| --- | --- |
| 基线 `main` @ `514724f`（`/tmp/l5r5-base`） | `EXIT=0`，**46 ok**（+1 包 no test files，共 47 包口径）/ **0 FAIL** |
| 本分支 `fb1d93d` | `EXIT=0`，**46 ok**（同上 47 包口径）/ **0 FAIL** |

- 本分支连跑 **2 遍**全量、基线连跑 2 遍，四遍均 `EXIT=0 / 46 ok / 0 FAIL`；
  **新增 FAIL = 0**，失败集为空（与基线一致）。
- 中途一次全量出现 `internal/relay.TestRelayDisconnectLogsLiveStreams` FAIL
  （`RELAY-STREAM-DROP=0`）：该用例是**存量并行负载时序 flaky**，已被
  `reports/hibernate-gomemlimit-merge-20261202.md` §1.1、
  `reports/rootfix-l5fix-merge-20261202.md`（基线隔离 `-count=5` 5/5 红）反复登记；
  本次复现于**基线树与分支树两侧各一次**，隔离 `-count=5/6` 与整包复跑均绿，
  与本项（`cmd/acp-remote` 新增文件 + 4 处接线，与 `internal/relay/**` 交集 = 0）无关。
- 相关包专项：`go test ./cmd/acp-remote/` → `ok 76.4s`（含新增 5 项）。
- `gofmt -l cmd/acp-remote/` 空；`go build ./cmd/acp-remote/` / `go vet ./cmd/acp-remote/` 均 EXIT=0。

### 3.4 未能取得的证据（受限登记）

本项**无控制面注入权限（禁部署）**，因此无法在真实 qoder 上分段测量
「进程拉起 / 载模型 / 首个 token」的精确耗时，也无法线上复跑 4 个空壳会话。
设计不依赖该分段数据：修复只依赖一个可证伪的性质——**握手应答可以先于 adapter 就绪**
（延迟绑定机制已在线上验证过这一点），且 45s 就绪 deadline 严格小于 60s 硬截止。
复验建议（需部署权限，本轮不做）：把 `BRIDGE_COLDSTART_READY_BUDGET` 保持默认，
在 qoder 冷启动窗口观察 `DISPATCH-COLDSTART-INIT-LOCAL` / `-ADAPTER-READY` /
`-EXPIRE` 三类日志与 `coldstart_timeout` 任务记录是否出现。

## 4. 与项7 的因果登记

项7 统计的 8 条 `infra-cancelled` 中，**4 条正是本项的 conv 2396–2399**
（同窗口、同 `Initialize TIMED OUT after 60s`、同 `external_id=NULL`）。
故两者**同根因**：项4 的 60s 空壳在项7 口径下被计入 `infra-cancelled`。
本项修复后：

- 该 4 条的成因（等 adapter 冷启动顶满 60s）消失——握手在 20s 内本地应答，
  最长 45s 主动收场，不再有「沉默到 60s」的路径；
- 若仍出现慢启动，归因为显式 `coldstart_timeout`（`-32001` + 任务记录 `error_code`），
  不再落进 `infra-cancelled` 这个不可归因桶。

因此**项7 的该 4 条应在项4 修复生效后一并关闭口径**，不重复立项；
项7 其余 4 条与本项无交集，仍需按项7 自身口径单独处置。

## 5. 线上影响面与回滚

- 默认**开启**（冷启动是线上常见路径），但只作用于「有租约的普通派发 + adapter 未应答
  `initialize`」这一窗口；adapter 一旦就绪即完全退场，稳态字节流零改写（唯一例外是
  被本地应答过的同一 `initialize` id 的迟到重复应答，属协议要求）。
- 关闭：`BRIDGE_COLDSTART=0`（或任一 budget=0）→ 与修复前逐字节一致，无需回滚构建。
- 不改任何配置分发文件、`sched.json`、spec、部署物；回滚 = 不使用该分支。

## 6. 提交

| commit | 内容 |
| --- | --- |
| `2644758` | 分支骨架 |
| `54c3f40` | 检查点1：60s 截止侧定位 + 冷启动路径实证 + 分级预算设计 |
| `e6400a6` | 冷启动分级预算实现 + 5 项单测 |
| `fb1d93d` | 冷启动探针脚本（红/绿对照）+ 全量对账留痕 |

ROOTFIX-L5R5-ITEM4-DONE
