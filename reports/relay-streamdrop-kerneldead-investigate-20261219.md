# RELAY STREAM-DROP × kernel_dead 退休调查（2026-12-19）

- 分支：`fix/relay-streamdrop-kerneldead-investigate-20261219`
- 基线：`origin/main` @ `7d80b3e`（Merge PR #38）
- 结论标记：`RELAY-STREAMDROP-KERNELDEAD-INVESTIGATE-DONE`
- 性质：**纯调查报告**，未改生产代码；本文所有实验都在 `/tmp` 的临时 worktree 里做，未提交。

## 结论（先看这里）

**主判定：这波 DROP 更符合 kernel_dead 退休之后的“执行端/隧道死亡”症状，而不是 relay 租约处理缺陷。**
relay 在 HEAD 上的租约轮换、同名顶替、旧 lease 重试失效三条路径都已经改成 drain：旧隧道先摘牌，等在途流归零才关
（`internal/relay/relay.go:711`、`:1098`、`:1707`；`internal/relay/fencing.go:118`）。既有两个针对性回归测试在 HEAD 上通过。

但调查同时确认 relay 还有一个**独立的**直达杀流缺陷：动态后端被移除时，`SyncBackends → detachBackend → closeDetached`
会立即关闭旧隧道（`relay.go:502/:554/:573`、`:692-702`、`fencing.go:305-315`）。临时复现测试在 HEAD 上失败，日志为
`class=tunnel-closed err=tunnel: closed`。它是否能解释本次 67 条，取决于 04:09–04:30 期间后端表是否真的收缩过；
在没有生产日志的情况下不能把它归因到本次事件。

**一句话判别**（用现场日志即可定案）：
- `err=tunnel: closed` 且 `DISCONNECT-CLASS ... kind=planned ... relay closed tunnel (backend-removed)` → relay 缺陷（后端移除直杀）。
- `err=websocket: close 1006 (abnormal closure): unexpected EOF` 且 `kind=abnormal dead=true` → 执行端/隧道死亡，属退休症状，relay 不能凭自身阻止。

## 环境与 Gate0

- 沙箱：`hostname` 为 12 位十六进制 `8694f5a398ed`（这只是弱证据，不作“必定是沙箱”的结论）；workspace 控制面主机为 `hcss-ecs-47d5`。
- `/work/bridge` 是 git 仓；remote 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  git `insteadOf` 覆盖了 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:`（凭据由 broker 注入，未打印）。
- `/work` 为 105G 可用；隔离 clone 在 `/work/bridge-streamdrop-0533`（`git clone --no-hardlinks /work/bridge ...`，
  因为首次带 `--filter=blob:none --no-checkout` 的远端 clone 在 180s 超时）。
- Go `go1.27.5 linux/amd64`。
- 仓库是 shallow clone（单提交），因此**不做历史祖先关系判断**；只按 HEAD 内容取证。

## 任务与方法

背景：PLAN relay STREAM-DROP 在 `7d80b3e` 部署后，04:09–04:30 五分钟窗内爆发 67 条（11–17/窗），五个后端都有，
与租约 kernel_dead 退休同窗。任务是判定 DROP 是退休症状还是 relay 缺陷。

方法：
1. 在 bridge 仓内定位 relay 的流关闭/租约/后端热加载路径，逐行读；
2. 在 `/work/colab-lab`（只读）定位 kernel_dead 退休与 rotation 的后续动作；
3. 在 `/tmp` worktree 写临时测试复现两条路径（后端移除 vs 执行端关隧道），跑完即弃；
4. 在干净的隔离 clone 上跑 `go test ./internal/relay` 作为回归基线。

## 证据 A：kernel_dead 退休本身是执行端侧的租约状态变化

- `harness/executor_lease.py:6338-6395`（`_retire_kernel_dead`）：把租约置为 `LOST`、释放账号槽、置 `successor_needed`、
  停 keepalive；**它不直接关闭 relay 的 HTTP 流**。
- `harness/rotation.py:2259-2280`：active 变 LOST 后走 failover（warm/pool 接班），`:2335` 附近维护
  `successor_needed/successor_since`。
- bridge 侧能看到的是租约状态与死亡标记：`internal/sched/colab.go:1120-1148` 把非 active 租约视为准入致命原因；
  `:1164` 把 relay 的 `ExecutorDead` 当作后端不健康。两者都不会主动杀流。

也就是说，kernel_dead 退休若要变成 STREAM-DROP，中间必须发生一件事：**执行端服务/隧道真的断了，或后端表变了**。
退休逻辑本身不会让 relay 杀流。

## 证据 B：relay 的租约路径在 HEAD 上确实是 drain

- `relay.go:890-899`、`:914-941`：`lost` 等非 active 状态不再算活跃 lease。
- `relay.go:1098-1131`（`invalidateStaleLeaseRegistration`）：旧 lease 重试被拒时，先从 agents 表摘牌、标记
  `retiring`/`detached`，再 `retireAgent`；日志 `REGISTER lease invalidated ... action=drain`。
- `fencing.go:118-140`（`commitRegister`）：新 lease 提交时把旧 agent 置 `retiring` 并放入 `detached`。
- `relay.go:1707-1720`：租约轮换日志 `REGISTER-LEASE-ROTATE ... action=drain`，随后 `retireAgent(old)`。
- `relay.go:1721-1739`：同名顶替同样 `action=drain`。
- `relay.go:711-743`（`retireAgent`）：只有 `mux.Stats().Streams == 0` 才 `closeDetached`；否则只记
  `REGISTER-RETIRE ... streams=N（摘牌 drain，等在途流结束）`。

回归验证（HEAD，干净 clone）：

```
$ go test ./internal/relay -count=1 -timeout=240s
ok   github.com/stickland1101/bridge/internal/relay  2.920s

$ go test ./internal/relay -run 'TestLeaseRotationDrainsActiveOldTunnel|TestStaleLeaseRejectDrainsActiveTunnel' -count=1 -v
--- PASS: TestLeaseRotationDrainsActiveOldTunnel (0.21s)
--- PASS: TestStaleLeaseRejectDrainsActiveTunnel (0.21s)
```

因此，**单纯 kernel_dead → 租约轮换/旧 lease 失效，不会产生 STREAM-DROP**。要把 67 条归因于 relay 租约逻辑，需要
现场日志显示 `err=tunnel: closed` 且关闭原因是 relay 自己，而不是 1006/EOF。

## 证据 C：仍存在的 relay 直达杀流路径（独立缺陷）

- `relay.go:502` `SyncBackends`：后端从真相源消失时，先关监听，再 `detachBackend(name)`（`:554`、`:573`）。
- `relay.go:692-702` `detachBackend`：直接 `s.closeDetached(ag, "backend-removed")`，没有 drain。
- `fencing.go:305-315` `closeDetached`：`ag.mux.Close()`，在途流立即终止。
- `relay.go:2139-2223` `handleConn`：流终止后按 `TermTunnelClosed` 记 `class=tunnel-closed` 并调用 `streamDrop`。

临时复现（`/tmp` worktree，未提交）：注册一个执行端，发起一条先发 `part1`、挂起的流，然后从 `BackendsSource`
移除该后端并 `SyncBackends`。HEAD 上失败：

```
--- FAIL: TestInvestigateBackendRemovalKillsInFlight
    在飞流被后端移除杀掉，尾部缺失：""
    --- logs ---
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:36268 class=tunnel-closed err=tunnel: closed
```

这是**可复现的 relay 缺陷**，但它需要“后端表收缩”这一前提。就现有代码看，`keepalive.sh` 每分钟调的
`relay_policy.py` 只 upsert 策略文件、不删除；`bridge executor apply` 也只新增/更新；删除后端要走显式的
`bridge executor deregister`。所以不能仅凭“与退休同窗”就把它算到本次 67 条头上。

## 证据 D：两种原因的日志签名（可用于定案）

临时测试对比（同一挂起流）：

- relay 主动关（后端移除）：
  `RELAY-STREAM-DROP backend=agent remote=... class=tunnel-closed err=tunnel: closed`
  `DISCONNECT-CLASS ... kind=planned ... relay closed tunnel (backend-removed)`
- 执行端关隧道（模拟 serve 被杀/进程死亡）：
  `RELAY-STREAM-DROP backend=agent remote=... class=tunnel-closed err=websocket: close 1006 (abnormal closure): unexpected EOF`
  `DISCONNECT-CLASS ... kind=abnormal dead=true reason="abnormal: 1006 abnormal closure (unexpected EOF)"`

两类都是 `class=tunnel-closed`，**现有 STREAM-DROP 行本身不携带 cause**，只能靠 `err` 和并行的 DISCONNECT-CLASS 区分。
这是本次无法从日志一眼定案的原因，也是建议修的观测缺口。

## 假设表

| # | 假设 | 判定 | 依据 |
|---|---|---|---|
| H1 | kernel_dead 退休 → 执行端/serve 死亡 → 隧道断开 → relay 记 DROP（症状） | **最可能**（机制成立；本次无日志不能逐条证实） | 退休在执行端侧；隧道断开后 relay 只能终止流；签名应为 1006/EOF + `kind=abnormal` |
| H2 | kernel_dead → 租约轮换 → relay 直接关旧隧道（relay 缺陷） | **已排除**（HEAD） | `relay.go:711/1098/1707` drain；两个回归测试 PASS |
| H3 | 退休引发后端表收缩 → `detachBackend` 直杀（relay 缺陷） | **机制已证实，触发未证实** | 临时测试 FAIL；但 `relay_policy.py`/`executor apply` 不删除后端，需显式 deregister 或手改 |
| H4 | relay 把 lost 租约当失效并立即关闭 | **已排除**（HEAD） | 与 H2 同路径；`lost` 走 `action=drain` |
| H5 | 退休后 keepalive 停止 → relay PING/PONG 超时 → 隧道被 relay 判死 | **未决** | `internal/tunnel/tunnel.go:96-99`（PING 15s、PONG/读超时 45s）；需日志中的超时 err |
| H6 | 旧执行端/滚动升级的 remote-rst/remote-reset 噪声 | **未决，可能性较低** | 类别不同；除非旧端对正常关闭回 RST，否则不会产生 67 条 tunnel-closed |

## 可执行修复路径

1. **P0（relay，独立于本次归因）：后端移除改为 drain。**
   `SyncBackends` 仍立即停止监听（新连接不再进来），但把 `detachBackend` 改成“摘牌 + `retireAgent`”，
   等在途流归零再 `closeDetached`；同时保留一个上限/超时与 `backend-removed` 关闭原因，避免永久泄漏。
   这能消除 H3 这一类“热加载杀会话”。
2. **P1（relay 观测）：给 STREAM-DROP 加 cause。**
   在 `handleConn` 分类时同时带上 `ag.closed`（planned 原因）和 `mux.Err()`：
   `cause=relay-close|peer-close|local-overflow|local-abort|half-open-timeout`，并进 `StreamDropStats.ByCause`。
   这样以后同窗事件能直接从日志区分“relay 自己关”还是“执行端死了”，不必再靠 err 猜。
3. **P2（跨仓协调）：退休时不要先于 relay 流排空杀掉 serve。**
   若 H1 成立，真正的止血点在租约/执行端生命周期：rotation 停旧 serve 前应能看到 relay 的在途流数（例如 relay 暴露
   per-backend streams，或执行端在收到停止前排空），否则 relay 无论怎么 drain 都救不了被对端强杀的流。
4. **P3（证据优先）：** 先拿到 04:09–04:30 的 relay 日志，按 `err`/`DISCONNECT-CLASS` 分组。若是
   `tunnel: closed` + `backend-removed`，直接落 P0；若是 1006/EOF + `abnormal`，本次应归为症状，落 P2 与内核/租约稳定性，
   而不是继续改 relay 租约代码。

## 先失败验收草稿（未提交）

### 草稿 1：后端移除必须 drain（HEAD 上已确认失败）

```go
func TestBackendRemovalDrainsInFlight(t *testing.T) {
    // BackendsSource 先返回 [{agent, addr1}]；注册执行端并跑一条挂起的 /stream。
    // 流已在飞后把真相源改为 []，调用 rs.SyncBackends()，断言 removed=[agent]。
    // 然后 release，断言：
    //   - 客户端收到完整的 part1+part2（不被腰斩）；
    //   - rs.StreamDrops() == 0；
    //   - 日志中没有 class=tunnel-closed。
}
```

HEAD 实测失败信息：`在飞流被后端移除杀掉`，日志
`RELAY-STREAM-DROP ... class=tunnel-closed err=tunnel: closed`。

### 草稿 2：STREAM-DROP cause 归因（新增能力，HEAD 无字段故先失败）

```go
func TestStreamDropCauseAttribution(t *testing.T) {
    // 子用例 a：后端移除 -> 期望 cause=relay-close（同时仍应 drain，见草稿 1）。
    // 子用例 b：执行端 mux.Close() -> 期望 cause=peer-close 且 DISCONNECT-CLASS kind=abnormal。
    // 断言 StreamDropStats.ByCause 与日志字段；HEAD 无 cause 字段，编译/断言失败。
}
```

## 新问题（发现即报）

- **ISSUE-1（relay，P0）：** `detachBackend` 在后端移除时直接 `closeDetached`，在途流被腰斩。
  证据：`relay.go:692-702`、`fencing.go:305-315`；临时测试 HEAD FAIL。
- **ISSUE-2（relay，P1）：** STREAM-DROP 不记录 cause，`tunnel-closed` 同时覆盖 relay 主动关与对端死亡，事故无法从单行日志归因。
  证据：`relay.go:2191-2192`、`:2219-2220`、`:2319-2333`；两种原因的临时测试输出。
- **ISSUE-3（跨仓，P2/待证据）：** 租约退休与 relay 在途流排空之间没有共享的“可以停了”信号，存在“relay 在 drain、执行端已把 serve 杀掉”的窗口。
  证据：退休逻辑在 `colab-lab`，relay drain 在 `retireAgent`，两者没有流数交换；需现场 1006 日志确认。

## 验证与限制

- 已跑：`go test ./internal/relay`（HEAD 干净 clone，PASS）；两个租约 drain 回归（PASS）；两个临时复现（后端移除 FAIL、执行端关隧道用于取签名）。
- **纯报告支，无生产代码改动，因此没有冒烟（smoke）可跑**；临时测试不属于交付物，未提交。
- 未拿到 04:09–04:30 的真实 RELAY-STREAM-DROP 日志（`/work`、`/tmp` 只有测试/脚本样本与旧报告），所以无法对 67 条逐条归因；
  上述 H1/H3/H5/H6 的最终区分依赖现场日志。
- clone 为 shallow（单提交），未做历史 ancestor 判断；`29f9579` 的 drain 修复是否在祖先链上不作结论，只以 HEAD 内容为准。
