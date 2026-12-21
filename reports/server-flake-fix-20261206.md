# server-flake-fix-20261206：internal/server 两个时序 flake 测试根治

- 分支：`fix/server-flake-tests-20261206`（branch-only，不合 main、不部署）
- 基线：main `87f21e581b4745e5c82e2e170d02419c9220309c`（Gate0 时 ls-remote 回读值）
- 分支头：本提交；推送后 ls-remote 回读值见本 lane 终稿
- 实际后端 / hostname：pi-remote 执行端（本会话），hostname `bfc9cc765b0e`；
  构建只走执行端租约（Go 1.27.4，租约内 `/tmp/goroot`，`GOTOOLCHAIN=local`，
  go.mod 为 `go 1.27`），未在控制面（`hcss-ecs-47d5`）构建
- Gate0：`mkdir -p ~/.config/git` 后从 `/work/credstage/.git-credentials`
  复制凭据（397B，0600），显式远端 `https://github.com/stickland1101/bridge.git`
  `git ls-remote` rc=0；骨架检查点先推分支（87f21e5）再写代码
- 背景证据：2026-12-06 mcp-broker-gate R1 run 47598845786，base（main 3d0fe1a）
  挂 TestQueueIsFIFOWithLivePositions、head（59ea592）挂
  TestLifecycleObservableEndToEnd，两侧不同测试各挂 1 个 = 时序 flake；
  R2（47599162167）双侧全绿。Queue 测试 2026-12-03 已 flake 过一次，系复发

## 结论（一句话）

两处都是测试等待条件与被观测事件真实顺序脱节，外加一处产品侧
`onQueued` 位置反馈被吞没；没有放宽/删除任何断言、没有加长 sleep、
没有 Skip/环境跳过，全部改为条件等待或确定性同步后复现归零。

## 时序敏感点清单（静态分析）

### TestQueueIsFIFOWithLivePositions（lifecycle_test.go）

被测：`waitSessionSlotFor`（server.go）、`releaseSession`/`leaveQueue`/
`tryTakeQueuedSlot`（server.go/capacity.go）、`sessionsSnapshot`。

| # | 敏感点 | 判定 |
|---|---|---|
| Q1 | c 的位置序列断言 `[3 2 1]`：位置 1 的反馈依赖 waiter 在 `moved` 就绪后先回到循环顶调用 `onQueued(pos)`，但测试侧不等这一记就立即第二次 `releaseSession()` 关掉 c 的 `ready`。`ready` 与缓冲的 `moved`（cap 1）同时就绪时 select 随机二选一；走 `ready` 直接返回、走 `moved` 后 `queuePos` 已是 0 被 `pos>0` 守卫吞掉——两种走法都可能丢位置 1 | **已复现的根因**（产品+测试双侧） |
| Q2 | 顺序断言 `b:context canceled,a,c`：`waitFor(queued==2)` 只证明 b 已被 `leaveQueue` 移出队列（锁内），b 的 goroutine 还要醒来走完 `abandon` 才 append 到 `order`。紧接着 release 放行 a，a 的 goroutine 可能抢先 append，`order` 变 `[a b:...]`，且原 `waitFor(len(order)==2 && order[1]=="a")` 会超时/误判 | **已复现的同族根因**（测试侧；代码注释已说明此窗口） |
| Q3 | 入队位置 a=`[1]`、c 首记 3：入队后循环顶无条件先报入队时捕获的 `pos`，两记均在任何放行之前由测试的多轮 waitFor 步进保证次序，不构成失败路径 | 稳定 |
| Q4 | 各步 `waitFor(..., time.Second, queued(n)/pos 前移)` 为条件等待带 deadline，观测的是 `qmu` 保护下的队列长度/回调记录，本身正确；问题在 Q1/Q2 的等待对象不完整，不是超时太短 | 稳定（不加长超时） |

### TestLifecycleObservableEndToEnd（lifecycle_test.go）

被测：会话状态机（`stateLocked`/`noteLocked`/`info`）、`run()` 退出收尾
（先 `releaseSlot` 再置 `exited`、`delivered` 后销毁出表）、
`writeLoop` 的 exit 帧投递、附件 detach、`pushStdin`/Ack 记账。

| # | 敏感点 | 判定 |
|---|---|---|
| L1 | `c2.stdin("quit\n"); c2.ws.Close()` 后 `waitState(EXITED)`：客户端一步内既送 quit 又断开。服务端两个 goroutine 赛跑——读循环的 detach vs stdinLoop→进程退出→`run`/`writeLoop` 先置 `delivered=true`。后者赢时 exit 帧在断开被处理前就投给 c2（客户端已关、不读），`run()` 随即置 `destroyed` 并从注册表出表；EXITED 只存在毫秒级窗口，`waitState` 每 10ms 一次 HTTP 轮询直接跨过窗口，超时报 `当前 (absent)`。detach 赢时 EXITED 无人认领、持续到 c3 接回，轮询必见——靠调度决定成败正是 flake 本体。失败日志里 `attaches=2 reason="exit delivered"` 可直接佐证走了前者 | **已复现的根因**（测试脚本时序） |
| L2 | `got x` 后立刻 `findSession` 断言 `StdinOff==2 && OutAcked>0`：读到回显只证明帧到达客户端，Ack 帧的服务端处理与本次 HTTP 记账查询之间没有同步。`StdinOff` 因果上在回显之前已落账；`OutAcked` 在本路径有 resume 时 `LastSeen` 兜底抬升（>=1），窗口极窄但形式上无同步 | 潜在竞态，条件等待根治（断言不变） |
| L3 | `waitState` 之后立即的 health 断言（ACTIVE/SUSPENDED/EXITED）：核对源码后均有 happens-before——槽位计数在会话注册前递增（tryAcquire 先于 startSession）；`run()` 在置 `exited=true` 之前先归还槽位；SUSPENDED 与 detachedAt 在同一把 `sess.mu` 下由 `detach` 原子置位后 `info()` 才可见；ACTIVE 记账用 waitState 返回的快照副本断言（非二次查询） | 稳定，不改 |
| L4 | 其余为带 deadline 的条件等待（waitState 4s、读 2s、尾段 waitFor 出表），且本测试的失败形态全部收敛在 L1 | 稳定，不改 |

## 修复前复现量化（执行端，main 87f21e5，Go 1.27.4）

命令：`go test ./internal/server/ -run 'TestLifecycleObservableEndToEnd|TestQueueIsFIFOWithLivePositions'`

| 口径 | TestLifecycleObservableEndToEnd | TestQueueIsFIFOWithLivePositions |
|---|---|---|
| `-count=50` | 48 pass / **2 fail**：`会话 life 未进入 EXITED，当前 (absent)`（日志 `attaches=2 reason="exit delivered"`） | 48 pass / **2 fail**：`位置反馈不对：a=[1] c=[3 2]` |
| `-race -count=50` | 44 pass / **6 fail**：同一 EXITED absent | 50 pass / 0 fail（本轮未触发） |

两口径均无 `DATA RACE` 报告：是逻辑时序竞态（观测窗口/回调吞没），
不是内存数据竞态。GitHub R1 中 Queue 侧失败即 `c=[3 2]` 族、Lifecycle
侧失败即 EXITED 窗口族，与本地复现一致。

## 根治改法

### 1. 产品代码：waitSessionSlotFor 不再吞最后的位置反馈（server.go）

`waitSessionSlotFor` 新增 `reported` 记录最近已反馈位置；
`tryTakeQueuedSlot` 自取与 `ready` 移交两条返回路径，在返回前若
最后位置 1 未反馈过，先补 `onQueued(1)`。这恢复了该函数文档承诺的
"每次位置变化时调用 onQueued"，真实客户端不会再跳过 `queued:1`
直接收到 Welcome/Meta；正常经 `moved` 路径已报 1 的情形不重复发送。
改动不持有 `qmu` 调用回调（与原循环顶调用点一致），不改锁序。

### 2. 测试侧确定性同步：TestQueueIsFIFOWithLivePositions（lifecycle_test.go）

- b cancel 后、release a 之前，新增条件等待 b 的取消记账真的落到
  `order[0]=="b:context canceled"`（1s deadline，与同测试其他步一致）；
- a 出队、c 仍排队的快照断言之后，新增条件等待 c 的位置前移到 1，
  再 release 给 c（与产品侧补报双保险，单独任一侧均可确定性通过）。
原顺序/位置断言逐字保留。

### 3. 测试侧确定性同步：TestLifecycleObservableEndToEnd（lifecycle_test.go）

- 子进程脚本改为收到 quit 后等待工作目录出现 `quit-trigger` 文件才
  `exit 9`；测试在送出 quit 并断开后先 `waitState(SUSPENDED)`——服务端
  同一读循环先 `pushStdin` 入队、后处理断开，观察到 SUSPENDED 即证明
  detach 已落且 quit 已进 stdin 队列——之后才创建触发文件。进程必然
  在离线（无附件）时退出，EXITED 持续到 c3 接回，4s 轮询窗口从
  "毫秒级瞬态"变为"测试控制的稳态"；原 EXITED/退出码 9/health 断言不变，
  并新增了中间 SUSPENDED 阶段的观测（加强而非放宽）。
- stdin/ack 记账断言前新增条件等待（2s）：`StdinOff==2 && OutAcked>0`
  落地后再做同一条原断言。
- 未新增任何 sleep（被测进程内 0.02s 文件轮询是进程自身等触发文件，
  非测试同步手段；测试侧等待全部为带 deadline 的状态条件等待）。

### 改动文件（仅 3 个）

- `internal/server/server.go`（产品侧补报，+12 行）
- `internal/server/lifecycle_test.go`（测试同步，脚本门控+3 处条件等待）
- `reports/server-flake-fix-20261206.md`（本报告）
未动任何其他逻辑面；未改 waitState/waitFor 的超时与轮询间隔。

## 修复后验证（同口径，执行端）

| 口径 | 结果 |
|---|---|
| 两测试 `-count=100` | Lifecycle **100/100 pass**，Queue **100/100 pass** |
| 两测试 `-race -count=100` | 全过，0 fail，0 `DATA RACE` |
| `go test ./internal/server/ -count=1` | ok（38.1s） |
| `go test -json ./...` 候选侧 | rc=0；47 包 ok；唯一测试名通过 1832、失败 0 |
| `go test -json ./...` 基线侧（main 87f21e5 同法、同机） | rc=0；47 包 ok；唯一测试名通过 1832、失败 0 |

双侧对账：失败集（候选 ∅ \ 基线 ∅）对称差 = **0**。基线单跑 `./...`
（每测 count=1）未触发目标 flake，符合 ~4% 的单轮触发概率；flakiness
的量化以定向 `-count=50`/`-race count=50` 为准，见修复前表格。

修复前后失败率对照：

- Lifecycle：修复前 2/50（普通）+ 6/50（race）→ 修复后 0/100 + 0/100（race）
- Queue：修复前 2/50（普通）+ 0/50（race）→ 修复后 0/100 + 0/100（race）

## 并发与漂移登记

- 本 lane 分支-only，未合 main、未部署，未触碰并行 lane（MEM 合入刀
  3782、plug-runtime 3757、FI 复验 3748）的任何文件面。
- main 漂移：Gate0 时 main=`87f21e5`；执行期间并行 MEM lane 将 main
  推进至 `3034f0738a0a76bacf5b0dc7d16c18d42f030ae2`（8 文件：
  `cmd/bridge/{exec,shim}.go`、sched 两文件、三份 mem 报告），与本分支
  改动的 2 个代码文件零重叠。本分支仍基于修复前基线 `87f21e5`
  开发与对账（与"修复前 main 基线双侧同法对账"口径一致）；第 6 步
  独立复验 lane 如需可无冲突 rebase 到新 main。
