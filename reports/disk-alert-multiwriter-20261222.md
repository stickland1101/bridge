# disk-alert multiwriter status reconciliation（2026-12-22）

- lane：`disk-alert-multiwriter-20261222`
- 基线：`fix/disk-recovery-20261222@70ed8827`（7734 载荷）
- 分支：`fix/disk-alert-multiwriter-20261222`
- marker：`DISK-ALERT-MULTIWRITER-DONE`
- 范围：只修 7747 审计退回的 P1；不合并 beta/main，不部署。

## 1. 缺陷与验收先行（red-first）

缺陷：`internal/diskalert` 的 status-file `done` 在 `out.State == critical` 时无条件生效。
lane 已按 writer 聚合，但 status 对账丢掉了 writer 归属，于是 governor 的旧 `done`
可以把 disk-retention 仍未关闭的 `blocked` 清成 `ok`。

先加两条现网形态回归夹具（未改任何既有验收口径）：

- `TestReadStatusDoneDoesNotClearOtherWriterOpenAlert`
  - lane：governor blocked、retention blocked、governor done
  - status：更新的 governor done
  - 期望：`critical` / `source=lane-inbox`
- `TestReadStatusRecoveryFallbackDoesNotClearOtherWriterOpenAlert`
  - lane：governor blocked、retention blocked
  - status：更新的 governor `done` + `alert_recovery_fallback=true` + `external_id`
  - 期望：`critical`

修复前原文（`go test ./internal/diskalert -run 'TestReadStatus(Done|RecoveryFallback)DoesNotClearOtherWriterOpenAlert' -count=1`）：

```text
--- FAIL: TestReadStatusDoneDoesNotClearOtherWriterOpenAlert (0.00s)
    diskalert_test.go:277: state = ok, want critical: disk-retention alert is still open: {LaneID:disk-watermark-alerts ... State:ok ... Source:status-file-recovery ...}
--- FAIL: TestReadStatusRecoveryFallbackDoesNotClearOtherWriterOpenAlert (0.00s)
    diskalert_test.go:303: state = ok, want critical: recovery fallback must not clear another writer: {... State:ok ... Source:status-file-recovery ...}
FAIL
FAIL	github.com/stickland1101/bridge/internal/diskalert	0.008s
rc=1
```

修复后同命令 rc=0（完整目标包见 §3）。

## 2. 修复

| 文件 | 变更 |
|---|---|
| `internal/diskalert/diskalert.go` | `laneVerdict` 同时返回仍 open 的 writer 集合；status evidence 解析 `external_id`；`done` 分支仅在“没有其它 writer 仍 open”时生效。status 缺 `external_id` 时按该回退通道的既有 owner（governor）归属，其它 writer 必须显式携带自己的 id。 |
| `internal/diskalert/diskalert_test.go` | 上述两条 red-first 回归夹具。 |
| `deploy/disk-watermark-governor.py` | status 文档显式写 `external_id=disk-watermark-governor`，并复用同一常量。 |
| `deploy/test_disk_watermark_governor.py` | 断言 status 携带该 `external_id`。 |
| `scripts/acceptance/disk-alert-multiwriter-20261222/smoke.sh` | 冷启真 CLI 冒烟（新增，见 §4）。 |

语义：status `done` 只关闭它自己的 writer；同一 writer 的恢复回退仍可清自己的 lane 告警，
但任一其它 writer 仍 open 时保持 `critical`。lane 仍是主真源，status 仍是回退通道。

## 3. 验证

在隔离 worktree（本分支 `538d733b`）执行：

| 命令 | rc |
|---|---|
| `go build ./...` | 0 |
| `go vet ./...` | 0 |
| `go test -count=1 ./internal/diskalert ./internal/keepersnap ./internal/laneinbox ./internal/dash` | 0 |
| `python3 deploy/test_disk_watermark_governor.py` | 0 |
| `python3 deploy/test_disk_retention.py` | 0 |
| `python3 deploy/test_disk_retention_wiring.py` | 0 |
| `python3 deploy/test_disk_retention_cron_install.py` | 0 |

Go 目标包原文尾：

```text
ok  	github.com/stickland1101/bridge/internal/diskalert	0.064s
ok  	github.com/stickland1101/bridge/internal/keepersnap	0.317s
ok  	github.com/stickland1101/bridge/internal/laneinbox	0.032s
ok  	github.com/stickland1101/bridge/internal/dash	17.279s
go_target_rc=0
```

## 4. 冷启冒烟（真 CLI / 关键路径 / 真调用）

模块：`bridge snapshot` → `keepersnap.Collect` → `diskalert.ReadConfig`。
确切命令：

```bash
bash scripts/acceptance/disk-alert-multiwriter-20261222/smoke.sh
```

每次都用全新 `mktemp -d` state，不写生产 lane-inbox、不推进 watermark：

```text
build_rc=0
case=multiwriter-status-done snapshot_rc=0
case=multiwriter-status-done state=critical source=lane-inbox fallback=None reconciled=None latest_seq=2 marker=DISK-WATERMARK-CRITICAL-ALERT
assert_rc=0
case=multiwriter-status-done assert_rc=0
case=same-writer-recovery-fallback snapshot_rc=0
case=same-writer-recovery-fallback state=ok source=status-file-recovery fallback=None reconciled=True latest_seq=1 marker=DISK-WATERMARK-RECOVERED
assert_rc=0
case=same-writer-recovery-fallback assert_rc=0
SMOKE_RC=0
smoke_script_rc=0
```

## 5. 全流程节（资源 / 缺失怎么处理 / 欠账）

| 资源 | 本轮动作 | 不存在/不可读时 |
|---|---|---|
| `/work/bridge` | 只读检查；快照 HEAD 是 main `2fc3e39` 且带其它 lane 的未跟踪文件 | 不回滚、不覆盖；从 broker 取回本分支后在 `/tmp/bridge-mw` 隔离 worktree 继续 |
| 本分支远端 `origin/fix/disk-alert-multiwriter-20261222` | `git fetch`（checkpoint `538d733b`） | 缺失则先查 `insteadOf`，仍不通则 blocked、零写停 |
| lane-inbox `disk-watermark-alerts` | 只读（consumer） | 缺失 → `no_data/unknown`，不合成 0 |
| governor status file | 只读；测试里生成临时文件 | 缺失 → 只看 lane；损坏 → error 但保留 lane 结果 |
| status `external_id` | 新字段，旧文档缺失时归 governor | 其它 writer 必须显式写自己的 id |
| 生产 beta/main/部署 | 未触碰 | 本任务不合并、不部署 |

PLAN：本仓没有独立 PLAN 文件；本轮没有新增欠账。7747 的 P1 已由本修复关闭，
残余契约（status 回退通道默认属于 governor）已写入代码注释和本文档。

## 6. 新问题

无阻塞性新问题。过程提示：会话迁移时本地快照曾回滚到 main，已按“以磁盘现状为准”
保留其它 lane 的未跟踪文件，并用远端本分支 worktree 完成验证；没有修改或提交其它 lane 的内容。
