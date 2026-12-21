# DASH-SCHED-ADMISSION-ADAPTERS-DONE（2026-12-18）

- 任务：`dash-sched-admission-adapters` / marker `DASH-SCHED-ADMISSION-ADAPTERS-DONE`
- 分支：`fix/dash-sched-admission-adapters-20261218`（只推本支并合入 beta，不推 main）
- 基线：`origin/beta` @ `094f646`

## Gate0

PASS。

- hostname `fa2a629923d6`（≠ 禁用主机 `hcss-ecs-47d5`）。
- `df` 可用空间 107G（≥20G）。
- broker `insteadOf` 已存在；未匿名直连，未读取/回显 token。
- 隔离 clone：`/tmp/lane-dash-sched-adapters-20261218/repo`。
- clone 成功，`git ls-remote origin beta` 有 head；随后 `lane_notify start`（seq 1）。

## 基线核对

- `git merge-base --is-ancestor 1f6ab18 origin/beta` → rc=0，旧支 `fix/dash-sched-admission-ledger-20261216@1f6ab18` 已合入 beta。
- 上一轮 `0485a87`（`DASH-SCHED-ADMISSION-DONE`）也已是 beta 祖先。
- 因此本轮不重做/不拣选旧修复，只核剩余缺口。

## 剩余缺口与修复

1. **shim 只进 AdapterMB，不进账本明细**
   - `isShimArgv` 命中的 shim 只做 `AdapterMB += rss`，没有写入 `Adapters`。
   - colab 等远端会话活跃时，控制面常驻的是 shim；账本因此 `adapters=0 / plateau=0 / ledger_mb=0`，而 `ScanFilter` 非空又让数据源显示 `ok`。
   - 修复：shim 也生成逐进程明细（`AdapterProc.Shim=true`），账本按实测 RSS 记账；shim 不占 node adapter 名额，也不套启动期平台期成本。

2. **只有聚合 AdapterMB、没有明细时仍伪装 ok/0**
   - 原检查只覆盖 `AdapterCount>0 && len(Adapters)==0`；仅有 shim 聚合内存时仍返回 `ok`。
   - 修复：`AdapterMB>0 && len(Adapters)==0` 显式 `no_data`（`adapter/shim process detail not attached`）；`AdapterCount>0` 但没有非 shim 明细同样 `no_data`。

3. **解释器带 flag 时漏识别 adapter**
   - 原 `isAdapterArgv` 只看前两个 argv，`node --flag /work/pi-acp-pkg.cjs` 会漏。
   - 修复：解释器（node/bun/deno/python）入口放开整条 argv；其它可执行文件仍只看前两个。顺带剥掉 `env VAR=val` 前缀。

4. **校准行重复刷屏**
   - 15s 节流只限制“多久打一次”，同一状态仍每 15s 打一条；零 `now` 还会让 `lastRefresh` 永远为零。
   - 修复：`Refresh` 归一零时间戳；校准日志按稳定状态键去重，同状态最多首条 + 一条计数汇总，状态变化恢复完整日志并带 `suppressed`。
   - 备注：`origin/fix/dash-calibrated-logspam-20261218` @ `7d61e07` 有同向未合修复；本支独立实现等价抑制，避免依赖未合分支。

## 验收

- `go test -count=1 ./internal/sched ./internal/dash` → ok
- `go test -count=1 ./cmd/bridge` → ok
- 新增回归：
  - 真实 `bridge shim` 形状进程必须出现在 `Adapters`（`Shim=true`、RSS>0），且不膨胀 `AdapterCount`。
  - shim-only 的 dash admission 必须 `ok` 且 `ledger_mb/shim_mb` 非零。
  - 仅有聚合 `AdapterMB` 必须 `no_data`。
  - `node --flag adapter.js`、`python -u adapter.par`、`env VAR=1 node ...` 必须识别。
  - 同状态 100 次校准 ≤2 行；错误汇总不吞原文；状态变化必须重新打。

## 冒烟

模块：`internal/sched` + `internal/dash`（真实 `/proc`、真实子进程、真实 `collectSched` 路径）。

```text
$ go test ./internal/sched -run TestScanCountsBridgeShimDetail -v
=== RUN   TestScanCountsBridgeShimDetail
    plateau_source_regression_test.go:207: bridge shim pid=22787 rss_mb=3 adapter_mb=467 adapter_count=6 non_shim_detail=6
--- PASS: TestScanCountsBridgeShimDetail (0.02s)
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.035s
rc=0
```

```text
$ go test ./internal/dash -run 'TestCollectSchedDefaultSourceIsHostWide|TestCollectSchedShimOnlyIsNotZero' -v
=== RUN   TestCollectSchedDefaultSourceIsHostWide
    sched_admission_test.go:102: real host smoke: local_adapters=6 shims=0 plateau=2 ledger_mb=465 shim_mb=0 scope="全机（面板宿主口径）" status="ok" mem_avail_mb=11341
--- PASS: TestCollectSchedDefaultSourceIsHostWide (0.01s)
=== RUN   TestCollectSchedShimOnlyIsNotZero
    sched_admission_test.go:219: shim-only smoke: node_adapters=0 shims=1 plateau=0 ledger_mb=80 shim_mb=80 status="ok"
--- PASS: TestCollectSchedShimOnlyIsNotZero (0.01s)
PASS
ok  	github.com/stickland1101/bridge/internal/dash	0.035s
rc=0
```

PID/RSS/adapter 数随宿主负载变化；关键是非零真实值或显式状态，而不是缺失当 0。未输出 token、凭据或完整会话 id。

## 新问题

无。

DASH-SCHED-ADMISSION-ADAPTERS-DONE
