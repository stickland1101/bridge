# dash 校准日志刷屏修复（DASH-CALIBRATED-LOGSPAM）

- 任务：`dash-calibrated` / marker `DASH-CALIBRATED-LOGSPAM-DONE`
- 分支：`fix/dash-calibrated-logspam-20261218`（只推本分支，不部署、不删分支）
- 基线：`origin/main` @ `4c29f40`
- Gate0：PASS。hostname `f5d503d1d7cd`（≠ 禁用 `hcss-ecs-47d5`），`/work` 存在；`/work/bridge` 为空仓是已知情况，改用隔离 clone `/tmp/lane-dash-calibrated-$$/repo`。
- 通路：`insteadOf` 已由环境自动注入（`https://code.stickland.top/...github/` → `https://github.com/`）；保留原 HOME credential.helper，未读取/回显 token。

## 1. 根因与日志点

- 证据：2026-12-18 01:00 日志审查，dash calibrated 相关 378+346 行 / 4h 刷屏。
- 日志点：`internal/sched/plateau.go:456` `AdmissionLedger.logCalibrate`（修前 `:412`）。
- 调用链：`internal/dash/dash.go:1565 mgr.ObserveStatus()` → `internal/sched/decide.go:1777 admissionStatusFor(u, time.Now())` → `internal/sched/plateau.go:689 AdmissionLedger().Status` → `internal/sched/plateau.go:296 Refresh` → 每满 `calibrate_interval_s` 调 `logCalibrate`。
- 问题：15s 校准节流只限制“多久打一次”，不判断状态是否变化；同一状态每 15s 仍打一条，4h 约 960 条/实例。零时间戳还会让 `lastRefresh` 永远为零，节流完全失效。

## 2. 修复

- `internal/sched/plateau.go`
  - `Refresh` 对零 `now` 归一为 `l.now()`，避免 `lastRefresh` 永远为零。
  - 新增稳定状态键 `calibrateLogKey`：source status/error、mem status/error、scan filter、sample error、adapters、plateau、ledger MB、fallback、校准间隔；不含每轮都变的 `mem_available_mb`/`at`。
  - 同一键：首条完整日志照打，之后最多一条 `summary=true` 的计数汇总（`suppressed`），其余静默。
  - 键变化：立即恢复完整日志，并带出此前 `suppressed` 次数；错误/首次/恢复都不会被吞。
  - 汇总行保留 `source_status`、`source_err`、`sample_err`、`ledger_mb` 等原文，并按错误态使用 WARN。

## 3. FAIL_TO_PASS（修前失败，断言未削弱）

新增回归：

- `TestPlateauCalibrationLogSuppressesRepeatedState`
- `TestPlateauCalibrationErrorSummaryNotSwallowed`

修前原文：

```text
--- FAIL: TestPlateauCalibrationLogSuppressesRepeatedState
同状态重复 100 次应 ≤2 行校准日志，实际 100 行
--- FAIL: TestPlateauCalibrationErrorSummaryNotSwallowed
同错误重复 100 次应 ≤2 行，实际 100 行
```

修后：

```text
$ go test ./internal/sched -run 'TestPlateauCalibration' -count=1
ok  github.com/stickland1101/bridge/internal/sched
```

## 4. PASS_TO_PASS 既有测试

```text
$ go test ./internal/sched ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/sched  3.506s
ok  github.com/stickland1101/bridge/internal/dash   20.365s
```

既有 `TestPlateauCalibrationIntervalDedupAndNonZero`、`TestPlateauCalibrationFailLoudSourceStatus`、`TestCollectSchedReusesCalibrationAndNonZero` 均未改断言并保持通过。

## 5. 改动文件

- `internal/sched/plateau.go`
- `internal/sched/plateau_test.go`
- `reports/dash-calibrated-logspam-20261218.md`

## 6. 新问题

无。未部署、未改控制面配置、未删除分支。
