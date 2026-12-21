# DASH-SCHED-ADMISSION-DONE（2026-12-18）

- 分支：`fix/dash-sched-admission-20261218`
- 基线：`main` @ `4c29f40`
- Gate0：在 lease `/work` 内执行；hostname `676c7cdd4b62` ≠ 控制面 `hcss-ecs-47d5`；/tmp 隔离目录剩余空间 > 20G。
- 工作目录：`/tmp/lane-dash-sched-admission-20261218-1042`

## 已确认的基线状态

`main` 已合入前一轮 `DASH-SCHED-ADMISSION-1300` 修复（dash 复用同一 `sched.Manager`、校准日志按 `interval_s=15` 节流、dash 默认全机 `/proc` 口径、admission 数据源信封）。本轮继续检查校准入口与 adapter 来源，发现仍有两个会导致“缺数据时仍显示 ok/0”的实际缺口。

## 根因与修复

1. **adapter 扫描来源漏掉实际部署形态**
   - 现网 adapter 常由 node 启动：`node /work/pi-acp-pkg.cjs`、`node /work/codexacp/.../@agentclientprotocol/codex-acp/dist/index.js`；也有原生包入口 `codebuddy`、`command-code`、`agy_acp_server.par`。
   - 原 `isAdapterArgv` 只匹配裸 `claude-agent-acp` / `pi-acp` / `acp-remote`，导致进程扫描漏计，账本 `adapters=0`、`plateau_adapters=0`、`ledger_mb=0`。
   - 修复：补全上述 adapter 可执行名；codex 的 `index.js` 仅在 `@agentclientprotocol/codex-acp/` 包路径下识别，避免误收任意 node 脚本；claude CLI 路径仍不会误判为 adapter。

2. **只有聚合数量、没有逐进程明细时伪装成 ok/0**
   - `adapterSourceStatus` 在 `ScanFilter` 非空时直接返回 `ok`，即使 `AdapterCount>0` 且 `Adapters` 为空；`AdmissionStatus` 因此呈现 `adapters_status=ok` + 全 0。
   - 修复：该情形显式返回 `no_data`（`adapter process detail not attached`），账本保留已观测点在途成本并继续按 `interval_s=15` 节流；数据源信封保持 `no_data` 并在 detail 带出原因，不再伪装真实 0。

## 验收（先失败后修复）

新增 FAIL_TO_PASS 用例（修复前在 `main` 上失败，失败输出保存在 `/tmp/dash-sched-fail-to-pass.log`）：

- `internal/sched`: `TestAdapterArgvRecognizesPackagedPiAndNativeAdapters`
- `internal/sched`: `TestAdmissionMissingAdapterDetailIsNoDataAndPreservesLedger`
- `internal/dash`: `TestCollectSchedMissingAdapterDetailFailsLoud`

修复前关键失败：`isAdapterArgv(["node" "/work/pi-acp-pkg.cjs"]) = false`；缺明细场景 `AdaptersStatus:ok` 且 `Adapters:0 LedgerMB:0`。

修复后：

```text
go test ./internal/sched ./internal/dash -run '<上述用例>' -count=1
ok github.com/stickland1101/bridge/internal/sched
ok github.com/stickland1101/bridge/internal/dash

go test ./internal/sched ./internal/dash -count=1
ok github.com/stickland1101/bridge/internal/sched  2.761s
ok github.com/stickland1101/bridge/internal/dash  11.699s

go test ./internal/preflight -count=1
ok github.com/stickland1101/bridge/internal/preflight 18.158s
```

校准日志断言：3 轮 `Refresh` 仅 1 条 `sched_admission_calibrate`（`interval_s=15`）；缺明细时显式 `source_status=no_data`、`fallback=no_data`。

## 新问题

无
