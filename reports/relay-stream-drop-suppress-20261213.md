# RELAY-STREAM-DROP-20261213-DONE

分支：`fix/relay-stream-drop-suppress-20261213`（从 bridge `beta` `096e779` 切出）
目标：bridge `beta`（本任务只推修复分支；不合 main、不部署、不重启任何容器/控制器）

## 问题（#48，2026-12-13 21:00 扫描）

`RELAY-STREAM-DROP` ~145 条/分钟（12h 85912 条），其中 `err=<nil>`（执行端正常
处理完请求后流被作废）被逐条记录。分布：kaggle 五后端各 ~23/分钟（kaggle-2 约
44.6/分钟）、colab-h/d ~6/分钟——与健康探活频率同形。`FENCE-REJECT` 已有
`rateLog` 60s 抑制（8.9/分钟），本任务把同一模式用到 STREAM-DROP 的 `err=nil` 分类。

## 1. 抑制实现（`internal/relay/relay.go`）

- 新增 `Server.streamDropLog sync.Map`（键 = backend 名）与
  `streamDropLogWindow = 60s`（变量，测试可缩短）。
- 新增 `(*Server).streamDrop(name, remote, err)`，`handleConn` 的杀流路径统一走它：
  - **`err != nil`（隧道断开/流被复位）：逐条记录，不进任何限频状态，绝不抑制。**
  - `err == nil`：复用既有 `rateLog` 语义——首条立即记；窗口内只累加 `skipped`；
    窗口末/下一条放行时带出“（此前 N 次未记录）”。并发下每窗口最多一条，
    计数不丢（CAS + atomic）。
- `streamDrops` 计数器语义不变（所有 drop 仍计数，只是日志抑制），
  健康隧道顶替必须 drain 的既有测试不受影响。
- 日志行仍保留 `err=%v`，`err=nil` 时序列化为 `err=<nil>`，门禁可直接按
  `err=<nil>` / `err=<非 nil>` 分桶统计。

## 2. 探活叠加核查结论

代码里确实存在**同一后端同一轮被探两次**的路径（`internal/dash` 面板进程；
派发路径 `router.Healthy` 有 HealthTTLS=30s 缓存，不是来源）：

1. `Collector.Refresh` 先 `probeRows` → `Router.AllDue`，对 **backends.json 里
   每个后端**发 `GET /v1/health`；
2. 随后 `collectServerCards` 把 relay members/executors.json 合成 server 卡，
   对**同一后端同一 URL 再发一次** `GET /v1/health`（`probeHealthTargets`）。
   而该后端的 backends.json 旧卡此时已被 `suppressed()` 隐藏——这次旧卡探活
   纯属浪费，正是 kaggle 每后端 ~23 次/分（5s critical 档 ×2）的形状。

已修（低风险、仅面板采集侧，未动任何路由/派发判定）：

- `Refresh` 把“本轮真的探过”的旧后端结果整理成 `legacyProbed`；
  `collectServerCards` 在卡片 URL 与该后端 backends.json URL 相同时**直接复用**
  结果（并照常 `cardObserved` 推进分档闸门），不再重复发请求。
  本轮未到点（没真探）的后端仍走卡片自己的探活节奏，语义不变。
- `probeHealthTargets` 对同一轮内 **同名同 URL** 目标去重（relay members /
  executors.json 把同一后端登记两遍时不再重复打）。这解释了 kaggle-2 约为
  其它 kaggle 后端两倍的形态之一：登记重复 → 每轮多探一次。
- 预期效果：kaggle 每后端探活请求约减半（~23 → ~12/分钟），STREAM-DROP 噪音
  随之下调；路由行为零变化（dash 的 Router 仅服务面板）。

未做/只报告：`sampleSys`/`sampleProcs` 在 keep-alive 下复用同一条隧道流，
不是逐请求开流，未改；`provider_status` 仅读文件、不探活，无叠加。

## 3. 回归测试

`internal/relay/relay_stream_drop_test.go`：
- `TestStreamDropNilErrRateLimited`：`err=nil` 首条立即记、窗口内抑制、
  窗口到期带出“此前 100 次未记录”。
- `TestStreamDropRealErrNeverSuppressed`：7 条真异常逐条可见、不带抑制后缀，
  且不污染 `err=nil` 的抑制计数（want 49）。
- `TestStreamDropPerBackendIndependent`：kaggle-1/kaggle-2/colab-h 各自独立计数，
  窗口到期各带各的 39 次，不串号。
- `TestStreamDropConcurrentNoLostCount`：16×25 并发下每窗口 1 条、计数不丢。

`internal/dash/probe_dedupe_test.go`：
- `TestServerCardReusesLegacyProbe`：旧后端本轮已探过 → server 卡 0 次 HTTP，
  卡片仍 Fresh/OK；无 legacy 结果时卡片自己探 1 次。
- `TestProbeHealthTargetsDedupesSameTarget`：同名同 URL 只探 1 次。

## 验证

- `go test ./... -count=1`（Go 1.27.5）全绿；重点包
  `internal/relay` `internal/dash` `internal/tunnel` `internal/router` 单独复跑全绿。
- `gofmt -l` 无输出；`go vet ./internal/relay/` 无输出。

## 门禁（部署后由主会话验）

10 分钟窗口内 `RELAY-STREAM-DROP` < 50 条，且 `err!=<nil>` 的真异常仍逐条可见。
