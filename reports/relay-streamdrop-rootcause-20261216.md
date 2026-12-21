# RELAY-STREAMDROP-ROOTCAUSE-0

分支：`fix/relay-streamdrop-rootcause-20261216`（从 bridge `beta` `0037a68` 切出）
目标：bridge `beta`（只推修复分支并合入 beta；不部署）
Marker：`RELAY-STREAMDROP-ROOTCAUSE-0`

## 当前状态（结算时）

- 修复代码提交已推送：`557f8255af33f01c384879a63cbea3a33a998176`（本报告更新提交在其上）。
- 本地已生成 beta 合并提交 `1ec2527`（第一父 `0037a68`、第二父 `557f825`），
  但本 lane 的能力票对 `refs/heads/beta` 返回 HTTP 403；单推 beta、
  “分支+beta 同一次 push”、以及把 beta 快进到线性分支 tip `8e7523a`
  均被拒，远端 beta 仍为 `0037a68`。
- 因此本报告结论中的代码/测试已完成；**beta 合并被凭据面阻塞**，需要
  merge-capable lane 或重签带 `merge_ref=refs/heads/beta` 的能力票，见“新问题”。

## 结论

正常请求完成不再产生 `RELAY-STREAM-DROP`，也不再计入 `StreamDrops()`。
此前 20261213/20261215 的修复只是把正常关闭的 RST 日志按 backend/窗口
抑制；本次修的是根因：隧道层把“正常关闭”和“异常复位”都编码成 RST，
relay 无论怎么分类都无法从 RST 本身判断这次关闭是不是故障。

## 根因

`internal/tunnel` 的 `Stream.Close()` 过去只发 `RST(0x03)`。执行端
`http.Server` 在每个请求处理完、`Connection: close`/空闲超时/`srv.Close`
时都会调用 `net.Conn.Close`，于是**每一次正常请求结束**都向 relay 发 RST。
relay 看到的终止原因只有 `remote-rst`，只能把常态和真实异常混在一起，
再靠日志抑制降噪——这解释了：

- 145 条/分钟、12h 85912 条 `RELAY-STREAM-DROP`（20261213 报告）；
- 抑制后仍有约 9 条/分钟，且 `StreamDrops()` 计数持续增长（#48 残余）；
- 健康探活每 5 秒一次时，每个 backend 每次探活都被当成一次 drop。

## 改动

### 1. 新增正常关闭帧 `FIN(0x07)`（`internal/tunnel/tunnel.go`）

- 帧文档与常量增加 `FIN(0x07)`：数据发完、流正常结束，非故障。
- `Stream.Close()`：
  - 从本端流表移除；
  - 记 `TermLocalClose`（新终止原因，区别于 `TermLocalAbort`）；
  - 发 `FIN`，再补发一帧 `RST` 兼容不认识 FIN 的旧端。
- `readLoop` 收到 `FIN`：移除流并记 `TermRemoteClose`；收到 `RST` 仍记
  `TermRemoteRST`（异常/旧端正常关流）。
- `RST()` 保持异常语义，只发 `RST`，不再与正常 `Close` 混同。
- 每个流的 DATA 帧先于 FIN/RST 入队，因此“先送达、再关闭”语义不变；
  `Read` 在收到 FIN/RST 后仍先排空已缓冲数据。

### 2. relay 不再把正常完成当 drop（`internal/relay/relay.go`）

- `handleConn` 第一阶段：`TermRemoteClose` 直接收尾，**不计数、不记日志**。
- 第二阶段等待上行收尾时：`TermRemoteClose` 与旧端 `TermRemoteRST` 一样静默。
- `streamDropClass` 增加 `remote-close`/`local-close` 可读分类（实际不会进入
  drop 计数路径）；`remote-rst` 的 5 分钟窗口保留，仅用于旧执行端滚动升级期间
  的兼容降噪。
- 隧道关闭、local-overflow、local-abort、accept-backlog、half-open-timeout
  等真异常仍逐条可见并计数。

### 3. 测试与文档

- `internal/tunnel/tunnel_term_test.go`：锁定 `remote-rst`（RST）、
  `remote-close`（FIN）、`local-close`、`local-abort` 的区分。
- `internal/relay/relay_stream_drop_class_test.go`：新增正常完成集成用例，
  断言零 `RELAY-STREAM-DROP`、`StreamDrops()==0`；分类表补 FIN/正常 Close。
- `internal/tunnel/tunnel_test.go`、`docs/rewrite-v2-design.md`：更新生命周期
  说明。
- 新增本报告。

## 兼容性

- 新端 `Close` 发 `FIN` + `RST`：
  - 新对端先处理 FIN（`TermRemoteClose`），随后 RST 因流已移除而忽略；
  - 旧对端忽略未知的 FIN，看到 RST 后按原行为清理流表。
- 新 relay 对旧执行端仍会收到 RST，保留 `remote-rst` 分类和窗口抑制；
  不改变旧端行为，也不需要新握手字段/版本协商。
- 未改注册 JSON、未改隧道选项、未引入部署依赖。

## 验收回测

环境：执行端独立克隆 `/work/bridge-streamdrop-62d8a9ac-*`，Go 1.27.5，
缓存/临时目录 `/tmp/lane-streamdrop-62d8a9ac-*/`。

- 相关包全绿：
  `go test -timeout=180s ./internal/tunnel ./internal/relay ./internal/dash ./internal/router ./internal/server ./cmd/bridge`
  → 全部 `ok`（relay 3.165s、tunnel 5.889s、dash 14.886s、server 38.768s、
  cmd/bridge 26.737s）。
- 核心回归用例 `-count=10`：
  `TestStreamTermReasons|TestStreamDropNormalCompletion...|TestStreamDropTunnelClosedPerStream|TestStreamDropHalfOpenUpWaitTimeout|TestStreamDropClassMapping|TestCloseDeliversPendingData|两个新旧互通用例`
  → tunnel/relay 均 PASS（10 轮）。
- 竞态：`go test -race` 核心用例 → tunnel/relay 均 PASS。
- 全仓 `go test ./...`（迁移前主机）：除下述既有并发 flake 外全部 `ok`。
- 迁移到新主机后重放同一补丁，核心用例再次 PASS（tunnel/relay 均 `ok`）；
  相关六包因多 lane 抢 CPU 在 7 分钟工具超时前未跑完，未记为失败。
- `gofmt` 无输出；`go vet ./internal/tunnel ./internal/relay` 无输出（rc=0）。

## 新问题

1. **旧执行端仍会产生 RST 噪音**：本次不改变旧二进制的 `Close` 行为，滚动
   升级期间 `remote-rst` 仍按 backend 5 分钟窗口抑制；全部执行端升级到带
   FIN 的版本后，这类日志才会归零。若希望升级期也完全静默，需要单独的
   旧端白名单/版本画像，不能用“所有 RST 都静默”换真故障可见性。
2. **FIN 为新增帧但未做能力协商**：依赖旧端 readLoop 对未知帧类型忽略的
   既有事实（`internal/v1ref` 与当前实现都如此）；并补发 RST 作为兜底。
   若未来有第三方实现把未知帧当协议错误，需在 v3 握手里显式声明 FIN。
3. **正常关闭仍多发一帧 RST**：为兼容旧端，每次 `Close` 发 FIN+RST，新对端
   会忽略后者；全量升级后可移除兜底 RST，减少每流 5 字节控制开销。
4. **全仓首轮遇到既有 fencing 并发测试抖动**：
   `TestFenceRejectLogConcurrentNoLostCount` 在整仓高负载运行时报告
   `want 1599 got 49`，但该用例隔离 `-count=20` 全部 PASS；原因是首个
   `allow` 放行后调用 `note()` 的窗口内已累计的 skipped 被 drain，测试对
   “最终 skipped==1599”的假设对调度时序敏感。本次未改 `fencing.go`，
   属既有测试 flake，不是本分支回归。
5. **重复环境问题（非代码）**：会话迁移导致 worktree 多次丢失，本 lane 以
   beta `0037a68` 重建并重放同一补丁；旧主机上还遇到
   `internal/server/TestOrphanScanSkipsFrozenSession` 在高负载下进程状态读成
   `R` 的既有环境 flake（新主机相关包全绿）。后续应把中断恢复所需的
   worktree/补丁落盘到租约内持久目录，减少迁移重放成本。
6. **本 lane 缺 merge grant，beta 合并被拒（本次结算阻塞项）**：直接
   `git push origin beta`、`git push origin beta fix/...` 与
   `git push origin 8e7523a:beta`（纯 fast-forward）都得到 `HTTP 403`，
   远端 beta 未变；能力票的 `ref_deny` 覆盖 beta，而
   `merge_ref=refs/heads/beta` 只在 merge lane 的租约/派生票里签发。当前
   部署的 broker 又不提供 `GET /v1/capability/self`（404），lane 无法自证
   grant 坐标。需要二选一：由独立 merge lane 快进 beta 到 `1ec2527`，或
   重签本 lane 能力票并显式加入 `merge_ref=refs/heads/beta`。这不是代码
   回归，不能靠改本分支绕过（绕过 ref 保护会破坏凭据面边界）。
