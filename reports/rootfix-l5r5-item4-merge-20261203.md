# ROOTFIX L5R5 项4 — 合并刀（含 expire 双应答修复）

- 日期：2026-12-03
- 仓库：`stickland1101/bridge`（folderId 153）
- 基线：`origin/main` @ **f694072**（开工 `ls-remote` 与 push 前各核对一次，均为该值）
- 修复分支：`fix/l5r5-item4-coldstart-20261203`
  - 开工远端头：**6e11c79**（2563 轮次的双应答修复未 push，已确认丢失，本轮重做）
  - 本轮新头：**2b2b64e**
- 合并分支（本轮工作树）：`merge/l5r5-item4-01a23a72` → merge commit **4784932**
- 部署：**未部署**（按要求，部署归 rootfix 序列统一车；未拉镜像、未动线上）
- 检查点 2563 系租约 churn 取消，不计任务失败；本报告为全新会话续跑结果。

## 0. 结论

| 段 | 内容 | 状态 |
| --- | --- | --- |
| 段1 | 分支核验：6e11c79 项4 冷启动修复在位 + 定向测试 | 通过（自证见 §1） |
| 段2 | expire 路径 teardown 双应答修复 + 回归 + 红绿 | 通过（§2） |
| 段3 | 合并 main、全量测试、push main、报告 | 通过（§3，含 1 项环境性存量 FAIL 定性） |

新增 FAIL = 0：全量失败集与基线 f694072 **完全一致**（仅
`cmd/bridge/TestNewRelayGroupErrors`，宿主机 18993 端口被仓外进程占用，基线同红）。

## 1. 段1：6e11c79 项4 冷启动修复在位自证

`git fetch --filter=tree:0 origin main fix/l5r5-item4-coldstart-20261203` 后：

- 分支与 main 的 merge-base = `514724f`；分支领先 5 个提交（`2644758 fb1d93d…6e11c79`），
  与 main 改动面 = `cmd/acp-remote/coldstart.go`（新增 454 行）、
  `cmd/acp-remote/coldstart_test.go`（354 行）、`cmd/acp-remote/main.go`（+49 行接线）、
  报告与探针脚本。
- 项 4 冷启动分级预算实现确在分支上：
  - `coldstart.go`：`coldStartBudget`/`coldStartConfigFromEnv`、阶段 A
    `answerInitializeLocally`（本地应答 initialize）、阶段 B `teardown`（就绪 deadline
    收场）、`writeProgress` 心跳、`coldStartWriter` 重复 initialize 应答抑制。
  - `main.go`：`newAcpRunner` 建可取消根 ctx（`coldStartContext`）、
    `setupIO` 接 `observeClientLine` 与 downstream `coldStartWriter`、
    `runAcp` 在无 deferQueue 路径 `enableColdStart()`、`runTargets` 按
    `timedOut()` 归因 `coldstart_timeout`。
- 定向测试（HEAD=6e11c79，未改代码）：

```
go test ./cmd/acp-remote/ -run 'TestColdStart' -count=1 -v
--- PASS: TestColdStartSlowAdapterAnsweredLocallyOnce (1.89s)
--- PASS: TestColdStartDeadAdapterRecycledFast (0.30s)
--- PASS: TestColdStartDisabledIsPassThrough (0.02s)
--- PASS: TestColdStartWriterDropsOnlyDuplicateInitialize (0.00s)
--- PASS: TestColdStartConfigFromEnv (0.00s)
ok  github.com/stickland1101/bridge/cmd/acp-remote  2.222s
```

段1 无代码改动，故分支远端头保持不变（6e11c79）。

## 2. 段2：expire 路径 teardown 双应答修复（复验发现，非致命）

### 2.1 缺陷

`answerInitializeLocally` 用缓存 profile 本地应答 initialize 后，**没有把该请求 id
从 `pending` 表摘除**。就绪 deadline 到点时 `teardown()` 遍历 `pending/order`
逐条回 `-32001`，于是同一个 initialize id 先收到 `result`、再收到 `error`：

- 复验抓到的实际帧（红侧日志）：
  `{"jsonrpc":"2.0","id":1,"result":{...}}` 之后同一 id 又出现
  `{"jsonrpc":"2.0","id":1,"error":{"code":-32001,...}}`；
- 定性：**非致命**（codeg 实际容忍，会话仍按 `coldstart_timeout` 收场），
  但违反 JSON-RPC「一个请求 id 只能有一条应答」，严格客户端会判协议错误；
- 同类第二处：teardown 已对某个未应答 id 回过 error 后，adapter 在 ctx 回收前
  迟到的同名 result 仍会被 `coldStartWriter` 透传，形成 `error+result` 双应答。

### 2.2 修法（`cmd/acp-remote/coldstart.go`，最小改动）

1. `answerInitializeLocally`：本地应答后立即 `delete(pending, id)`，并同步从
   `order` 剔除 → 收场时不再把它当未应答请求；
2. `teardown`：只对「真正未应答」的 id 回 `-32001`（跳过 `localInitIDs` /
   已收场 id），并把本次回错误的 id 记入新字段 `closedIDs`；
3. `observeAdapterLine`：`closedIDs` 命中的 adapter 应答直接丢弃，记
   `DISPATCH-COLDSTART-EXPIRE-DUP-DROP`。

锁语义不变：`closedIDs` 与 `pending/order` 都在 `coldStart.mu` 下读写
（teardown 在 watch goroutine、adapter 行观察在 pump goroutine）。

### 2.3 回归测试

- 新增 `TestColdStartExpireSingleReplyForLocallyAnsweredInit`（端到端）：
  死 adapter → 本地应答 initialize → 就绪 deadline 收场，断言 id=1 恰好 1 条、
  无 `-32001`、非 0 退出且任务记录 `coldstart_timeout`。
- 新增 `TestColdStartExpireErrorsOnlyUnansweredAndDropsLateReply`（单元）：
  initialize 已本地应答 + session/new 未应答 → teardown 后 id=1 仍 1 条、
  id=2 有 1 条 `-32001`；随后 adapter 迟到应答 id=2 必须被丢弃（仍 1 条）。
- 存量 `TestColdStartDeadAdapterRecycledFast` 断言同步校正：
  原来断言「必须有 `-32001`」正是把双应答缺陷写成了期望；现改为断言
  「id=1 恰好 1 条、无错误帧」，显式失败仍由非 0 退出 + `coldstart_timeout`
  任务记录承载（未削弱失败面）。

### 2.4 红/绿证明（同一棵树，仅临时回退 coldstart.go）

回退方式：`git show 6e11c79:cmd/acp-remote/coldstart.go > coldstart.go`（红）→
`git checkout HEAD -- coldstart.go`（绿）。

红（`/tmp/item4-red.log`，`EXIT=1`）：

```
--- FAIL: TestColdStartDeadAdapterRecycledFast (0.30s)
    coldstart_test.go:243: id=1 应只有本地应答一条（收场不得重复应答），实际 2 条: {"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}
--- FAIL: TestColdStartExpireSingleReplyForLocallyAnsweredInit (0.30s)
    coldstart_test.go:288: 同一请求 id 必须恰好一条应答（result+error 双应答是缺陷），实际 2 条: ...
--- FAIL: TestColdStartExpireErrorsOnlyUnansweredAndDropsLateReply (0.00s)
    coldstart_test.go:324: 已本地应答的 initialize 不得被收场重复应答，实际 2 条: ...
FAIL github.com/stickland1101/bridge/cmd/acp-remote 0.615s
```

绿（`/tmp/item4-green.log`，`EXIT=0`）：`ok  .../cmd/acp-remote  2.481s`（5 项全 PASS）。

补充证据：`go test ./cmd/acp-remote/ -count=1` → `ok 61.608s`；
`go test -race ./cmd/acp-remote/ -run TestColdStart -count=1` → `ok 3.588s`，
无 DATA RACE；`gofmt -l cmd/acp-remote/` 空；`go vet ./...` EXIT=0。

## 3. 段3：合并 main 与全量测试

### 3.1 合并

- push 前复核：`git ls-remote origin refs/heads/main` = **f694072**（与开工一致，
  期间无人推进 main）。
- `git merge --no-ff fix/l5r5-item4-coldstart-20261203`（基于 origin/main f694072）
  → merge commit **4784932**，无冲突；合并带入 5 个分支提交 + 段2 修复提交
  **2b2b64e**，改动 5 文件 +1182/−1（coldstart.go / coldstart_test.go / main.go /
  报告 / 探针脚本）。

### 3.2 全量 `go test ./... -count=1`（Go 1.27.4，租约内自备工具链）

包口径：`go list ./... | wc -l` = **51**。

| 树 | 结果 |
| --- | --- |
| 基线 main @ f694072（独立工作树，未改任何代码） | EXIT=1；46 ok + 4 no test files + 1 FAIL |
| 合并树 @ 4784932 | EXIT=1；46 ok + 4 no test files + 1 FAIL |

两棵树失败集**完全一致**，只有：

```
--- FAIL: TestNewRelayGroupErrors (0.00s)
    misc_cover_test.go:444: group 18993 listen 127.0.0.1:18993:
      listen tcp 127.0.0.1:18993: bind: address already in use
FAIL github.com/stickland1101/bridge/cmd/bridge 24.6s
```

### 3.3 失败定性（存量/环境，非本项回归）

- `TestNewRelayGroupErrors`：用例需要在 127.0.0.1:18993 起监听；
  `/proc/net/tcp` 显示 18993（0x4A31）已有 LISTEN 套接字，持有进程在本
  PID 命名空间不可见（仓外/宿主侧），无法回收；**基线 f694072 同红同文案**，
  与本项零交集（本项只改 `cmd/acp-remote`）。
- 排除该方法后整包绿：`go test ./cmd/bridge/ -skip TestNewRelayGroupErrors -count=1`
  → `ok 24.596s`（EXIT=0）。
- `internal/server/TestLifecycleObservableEndToEnd` 在**第一次**全量（该次因采集
  管道 SIGPIPE 被提前杀死，留下残留 server/进程与端口）中出现一次
  `会话 life 未进入 EXITED，当前 (absent)`；残留清理后，合并树与基线树
  各自单独 `-count=1` 连跑 **5/5 全绿**（0.01–0.03s），第二次、第三次全量也
  全绿 → 定性为**被上次被中断运行污染的时序 flake**，非回归。
- 本项相关包：`go test ./cmd/acp-remote/ -count=1` → `ok 61.6s`（含新增 2 项）。
- `go build ./...` EXIT=0；`go vet ./...` EXIT=0；`gofmt -l cmd/acp-remote/` 空。

### 3.4 push 与远端核对

- `git push origin HEAD:refs/heads/main`（即 4784932 + 本报告提交）；
- push 后 `ls-remote` 复核 `refs/heads/main` 指向本报告提交、
  `refs/heads/fix/l5r5-item4-coldstart-20261203` 指向 2b2b64e。

## 4. 工具链与租约

- Go：`/home/collin/.local/go/bin/go`（`go version go1.27.4 linux/amd64`），
  `GOTOOLCHAIN=local`，复用已有 module cache；**未拉任何镜像**。
- 工作树：`/home/collin/worktrees/l5r5-item4-01a23a72`（本会话标识后缀），
  基线对照树 `/home/collin/worktrees/l5r5-item4-baseline-f694072`（detached @ f694072）。
  `/work` 在本机不可写（Permission denied），故按任务给出的 workdir 约定在
  `/home/collin/worktrees/` 下自建含会话标识目录。
- Gate0 凭据：开工一次 `git fetch` 即成功（未循环探针）。

## 5. 未做/出界声明

- **未部署**：未动 `deploy/`、未重启服务、未拉镜像、未改线上配置。
- 未修改 codeg 侧 60s 硬截止（在本仓外）；本项只在 bridge 进程内做分级预算。
- 真机 qoder 冷启动分段耗时与线上空壳会话复跑需部署权限，本轮不做
  （沿用项4 原报告的受限登记）。

## 6. 回滚

- 代码回滚：`git revert -m 1 4784932`（单个 merge commit，等价回到 f694072 树）。
- 运行期关闭（无需回滚代码）：`BRIDGE_COLDSTART=0/off`，或
  `BRIDGE_COLDSTART_INIT_BUDGET=0` / `BRIDGE_COLDSTART_READY_BUDGET=0`
  → 行为与修复前完全一致（纯透传）。

## 7. r2 复核（独立克隆，2026-12-03）

### 7.1 开工事实：main 头已不是 f694072

- 任务给出的前提是「main @ f694072」；本刀开工 `git ls-remote origin` 实测
  `refs/heads/main` = **4e8cb88**，比 f694072 多两个提交：
  - `4784932`（merge commit，parents = `f694072` + `2b2b64e`）：上一刀的合并本身
    **已经落地**；
  - `4e8cb88`：本报告文件（即上一刀的 §1–§6）。
- 因此本刀**没有重做 rebase / merge**：`2b2b64e`、`4784932` 均已是 main 祖先，
  再做一次只会产生空合并。判定不靠「commit 在不在」一句话，而是逐条核对内容（7.2）。
- 检查点分支 `merge/hib-item4-r2-20261203` 在复核前先推到远端（自证绑定），
  起点 = `4e8cb88`。

工作树：`/work/bridge-item4merge-e234bc4e`（`--filter=tree:0 --no-checkout`，
sparse = `cmd internal reports scripts deploy docs test`）；`go list ./...` = 51 包。

### 7.2 双应答修复在 main 的内容核对（不是只看 commit）

| 检查点 | 证据 |
| --- | --- |
| 合并面一致 | `git diff --stat f694072 4e8cb88` = 6 文件 +1375/−1（coldstart.go 485、coldstart_test.go 437、main.go 49、两份报告、探针脚本）；`git diff --stat 4784932^1 4784932` = 5 文件 +1182/−1 |
| teardown 跳过已本地应答/已收场 id | `coldstart.go:343-348`：`if c.localInitIDs[key] \|\| c.closedIDs[key] { continue }`，回错误的 id 记入 `closedIDs` |
| 本地应答即摘除 pending | `coldstart.go:285` `localInitIDs[id]=true` 后 `delete(pending,id)`，并同步剔除 `order` |
| 迟到 adapter 应答丢弃 | `coldstart.go:388-397`：`closedIDs` 命中 → `DISPATCH-COLDSTART-EXPIRE-DUP-DROP`，不透传 |
| 两个 exactly-one 回归测试 | `TestColdStartExpireSingleReplyForLocallyAnsweredInit`（端到端）、`TestColdStartExpireErrorsOnlyUnansweredAndDropsLateReply`（单元），均在 `coldstart_test.go` |
| 存量用例已校正 | `TestColdStartDeadAdapterRecycledFast` 断言「id=1 恰好 1 条、无 `-32001`」，不再把双应答写成期望 |

定向复跑（HEAD = 4e8cb88，未改任何代码）：

```
go test ./cmd/acp-remote/ -run 'TestColdStart' -count=1 -v   → EXIT=0
test cmd/acp-remote  2.605s  — 7/7 PASS
  TestColdStartSlowAdapterAnsweredLocallyOnce
  TestColdStartDeadAdapterRecycledFast
  TestColdStartExpireSingleReplyForLocallyAnsweredInit
  TestColdStartExpireErrorsOnlyUnansweredAndDropsLateReply
  TestColdStartDisabledIsPassThrough
  TestColdStartWriterDropsOnlyDuplicateInitialize
  TestColdStartConfigFromEnv
go test -race ./cmd/acp-remote/ -run 'TestColdStart' -count=1 → ok 3.764s（无 DATA RACE）
```

### 7.3 全量 `go test ./... -count=1`（两次连跑，均全绿）

Go 1.27.4（本租约内自装于 `/tmp/goroot`，`GOTOOLCHAIN=local`）。

| 轮次 | 结果 | 耗时 |
| --- | --- | --- |
| 第 1 次 | EXIT=0；**47 ok** + 4 no test files + **0 FAIL** | 2m14s |
| 第 2 次 | EXIT=0；**47 ok** + 4 no test files + **0 FAIL** | 1m49s |

包口径：`go list ./...` = 51，其中 4 个无测试文件（`test/a2a/stubserver` 等），
**有测试的 47 包全绿**，与本刀「47 包绿」要求一致。

`go build ./...` EXIT=0；`go vet ./...` EXIT=0（输出为空）；
`gofmt -l cmd/ internal/` 空。

### 7.4 flake 定性（同法复现，红↔绿闭环）

上一刀 §3.2 全量里的唯一 FAIL 是 `cmd/bridge/TestNewRelayGroupErrors`
（`listen 127.0.0.1:18993: bind: address already in use`）。本刀用**主动占位**复现：

- 红：先在本租约 `127.0.0.1:18993` 起一个 python3 监听（backlog 5），再跑
  `go test ./cmd/bridge/ -run TestNewRelayGroupErrors -count=1` → EXIT=1，
  报错文案与上一刀**逐字一致**：

```
--- FAIL: TestNewRelayGroupErrors (0.01s)
    misc_cover_test.go:444: group 18993 listen 127.0.0.1:18993: listen tcp 127.0.0.1:18993: bind: address already in use
FAIL	github.com/stickland1101/bridge/cmd/bridge	0.019s
```

- 绿：杀掉占位进程、确认 `ss -ltn` 无 18993 → 同一命令 `ok 0.014s`；
  两次全量（7.3）中该包亦 ok。
- 上一刀另一处「时序 flake」候选 `internal/server/TestLifecycleObservableEndToEnd`：
  本刀 `-count=5` 连跑 → `ok 0.158s`，无失败。
- 结论：`TestNewRelayGroupErrors` 的 FAIL 完全由**宿主侧 18993 端口占用**决定，
  与代码无关（本项只改 `cmd/acp-remote`）；本刀两轮全量为 **0 FAIL**，
  无新增 flake，也无需再挂「存量失败」豁免。

### 7.5 合 main 与远端复核

- push 前 `git ls-remote origin refs/heads/main` 复核 = **4e8cb88**（与开工一致，
  期间无人推进 main）。
- 本刀对 main 的唯一新增提交 = 本节（§7）落盘；不产生新的 merge commit，
  不改 `cmd/` 下任何代码（HEAD 树与 4e8cb88 代码部分逐字节相同）。
- 报告随该提交进 main：`reports/rootfix-l5r5-item4-merge-20261203.md`。

### 7.6 未做/出界

- **未部署**：未动 `deploy/`、未重启服务、未拉任何镜像、未改线上配置。
- 未改 codeg 侧 60s 硬截止（仓外）；真机冷启动分段耗时仍需部署权限，沿用受限登记。
- 回滚不变：`git revert -m 1 4784932`（等价回 f694072 树），或运行期
  `BRIDGE_COLDSTART=0` 纯透传。

ROOTFIX-L5-ITEM4-MERGE-DONE