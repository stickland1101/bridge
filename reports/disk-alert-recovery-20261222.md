# 磁盘告警 recovery/close 事件与 status-file 回退消费（2026-12-22）

- Lane：`fix/disk-alert-recovery-20261222`
- Marker：`DISK-ALERT-RECOVERY-DONE`
- 仓库：`bridge`
- 基线（本 lane 父提交）：`fix/disk-watermark-alert-consumer-20261222 @ 9d76a0f`
  （7724 已结算 B-；本 lane 在其上补齐遗留问题，不改写其历史）
- 本 lane checkpoint：`8a4d2e4c`（writer recovery + fallback reader + 红夹具）；
  报告提交后的最终 head 以 `origin/fix/disk-alert-recovery-20261222` 的
  `ls-remote` 为准，并在 `lane_notify done` 事件中带出。
- 范围：**只推本分支；未合并 beta/main；未部署；未在生产执行 apply/写告警。**
  冒烟只写 `/tmp` 隔离目录。

## 0. Gate0（positive）

- `hostname` = `b5f229559cba`，不是控制面 `hcss-ecs-47d5`；12 位 hex 名本身不作为
  沙箱证明，继续核验落点。
- `/work` 存在；`/work/bridge` 是 git 仓（会话迁移后由 broker 重新取得）。
- `origin` 经 `url.*.insteadOf` 指向 `code.stickland.top` broker；
  未匿名直连 `github.com` 私仓。
- `df -h /work`：`overlay 108G 1.6G 107G 2%`，充足。
- 凭据只经 capability broker/`cred-git-helper` 使用；本报告、日志、提交不含任何
  凭据值。
- 会话迁移后原 worktree 丢失：按任务书先核 insteadOf（已存在），再从 broker
  fetch 本 lane checkpoint `8a4d2e4c` 并在 `/work/bridge-disk-alert-recovery-20261222`
  重建隔离 worktree；checkpoint 之后未提交的对账增强与夹具按磁盘现状重放，
  未触碰共享 checkout 的未跟踪内容。

## 1. 根因（证据，不是猜）

1. **writer 只写 blocked，不写 recovery/close**：`deploy/disk-watermark-governor.py`
   与 `deploy/disk-retention.py` 都复用 `write_lane_alert()`，但 kind 固定为
   `blocked`。磁盘恢复后 lane 里没有 `done` 事件，consumer 只能把旧 critical 标
   `stale`，无法自动判定 episode 已结束。
2. **status-file 回退无人读**：lane 写失败时 governor 把告警留在
   `disk-watermark-governor.json`（`alert_fallback=true`），而 `internal/diskalert`
   只读 lane，回退通道等于静默丢失。
3. **单看最新文件会误关告警**：governor 与 retention 共用
   `disk-watermark-alerts` lane；一个 writer 的 `done` 若是最新文件，会把另一个
   writer 尚未关闭的 `blocked` 掩盖掉。

## 2. 先失败夹具（red-first）

### 2.1 Go consumer（新 API 未实现）

`internal/diskalert/diskalert_test.go` 先写：status-file fallback critical、
status-file recovery 清 stale blocked、更新的 lane blocked 压过旧 status recovery、
多 writer 未闭合、同 writer done 关闭。

在 checkpoint 基线（实现前）：

```text
$ go test ./internal/diskalert
# github.com/stickland1101/bridge/internal/diskalert [github.com/stickland1101/bridge/internal/diskalert.test]
internal/diskalert/diskalert_test.go:175:8: undefined: ReadConfig
internal/diskalert/diskalert_test.go:175:19: undefined: Config
internal/diskalert/diskalert_test.go:204:8: undefined: ReadConfig
internal/diskalert/diskalert_test.go:204:19: undefined: Config
internal/diskalert/diskalert_test.go:225:8: undefined: ReadConfig
internal/diskalert/diskalert_test.go:225:19: undefined: Config
FAIL	github.com/stickland1101/bridge/internal/diskalert [build failed]
rc=1
```

### 2.2 Governor writer（stale critical 不解除 / 回退状态字段缺失）

```text
$ python3 deploy/test_disk_watermark_governor.py \
    GovernorTest.test_recovery_done_event_closes_critical \
    GovernorTest.test_status_file_records_recovery_when_lane_unwritable
FAIL: test_recovery_done_event_closes_critical
AssertionError: 'recovery written=true' not found in
  'disk-watermark free_gib=9.000 ... alert triggered=false written=false
   skipped=above-alert-threshold ...'
ERROR: test_status_file_records_recovery_when_lane_unwritable
KeyError: 'alert_event_kind'
rc=1
```

### 2.3 Retention writer（恢复事件缺失）

```text
$ python3 deploy/test_disk_retention.py \
    DiskRetentionTest.test_watermark_recovery_written_after_normal
FAIL: test_watermark_recovery_written_after_normal
AssertionError: None is not true :
  {'alert_triggered': False, 'alert_written': False, ...}
rc=1
```

实现后同一批命令全部 `rc=0`（见第 4 节）。

## 3. 修复（复用既有模块，不复制）

| 文件 | 改动 |
|---|---|
| `deploy/disk-watermark-governor.py` | `write_lane_alert()` 增加 `kind`（默认 `blocked`，文件名/事件 kind 同源）；新增 `_lane_entries/latest_lane_event/lane_open_external_ids` 只读聚合；磁盘回到 alert 水位以上且本 writer episode 仍开放时写 `done`（`marker=DISK-WATERMARK-RECOVERED`）；state 持久化 `alert_open/alert_channel/alert_event_kind/alert_event_at`；status 增加 `alert_state/alert_event_kind/alert_event_at/alert_fallback/alert_recovery_*`，lane 写失败时回退记录可跨轮保留。 |
| `deploy/disk-retention.py` | `_maybe_alert()` 在 tier 恢复且本 writer 仍 open 时复用 `WM.write_lane_alert(kind="done")` 写恢复事件；`_last_alert_mtime()` 改为“最新事件仍是 blocked 才算冷却”，done 不延长冷却。 |
| `internal/laneinbox/laneinbox.go` | `Event`/`eventPayload` 暴露 `external_id`（共享格式解析，不另写一套）。 |
| `internal/diskalert/diskalert.go` | 保留 `Read` 兼容入口，新增 `ReadConfig{InboxRoot,StatusPath,Now}`：lane 侧按 `external_id` 聚合每个 writer 的最新事件（任一 open 即 critical）；status-file 侧读取 governor `last_status`（也兼容直接 summary），只在显式 `alert_fallback` critical 或显式 recovery fallback 时与 lane 对账；lane 更新的观测优先。新增 `source/fallback/reconciled`，UNKNOWN 语义不变。 |
| `internal/keepersnap/keepersnap.go` | `Config.DiskAlertStatusPath`（默认 `<state>/disk-watermark-governor.json`），`Collect` 改调 `diskalert.ReadConfig`。 |
| `cmd/bridge/snapshot.go` | 新增 `-disk-alert-status`；文本输出带 `source/fallback`。 |
| `docs/disk-retention.md`、`docs/session-archive-retention.md` | 记录 recovery/close、per-writer 聚合、status-file 对账与 UNKNOWN 契约。 |

对账优先级：

| 证据 | 结果 |
|---|---|
| lane 中任一 writer 最新事件 `blocked` | `critical`（即使别的 writer 更新的是 `done`） |
| 同一 writer 的 `done` 且无其它 open | `ok` |
| status `alert_fallback=true` 且比 lane 更新/ lane 无事件 | `critical`，`source=status-file-fallback` |
| status `done` 且比 lane blocked 更新 | `ok`，`source=status-file-recovery` |
| lane 无事件、status 仅普通 `done`（无 recovery fallback） | 仍 `no_data`，不凭空造恢复 |
| lane/status 缺失、不可读、时间在未来 | 保持 `unknown`/`stale` 语义，数值省略，不报 0 |

## 4. 验证命令与 rc

```text
$ go build ./...
rc=0
$ go vet ./...
rc=0
$ go test -count=1 ./internal/diskalert ./internal/keepersnap ./internal/laneinbox ./internal/dash
ok  github.com/stickland1101/bridge/internal/diskalert
ok  github.com/stickland1101/bridge/internal/keepersnap
ok  github.com/stickland1101/bridge/internal/laneinbox
ok  github.com/stickland1101/bridge/internal/dash
rc=0
$ python3 deploy/test_disk_watermark_governor.py
Ran 10 tests ... OK
rc=0
$ python3 deploy/test_disk_retention.py
Ran 13 tests ... OK
rc=0
$ python3 deploy/test_disk_retention_wiring.py
Ran 3 tests ... OK
rc=0
$ python3 deploy/test_disk_retention_cron_install.py
Ran 12 tests ... OK
rc=0
```

整树测试：

```text
$ env -u BRIDGE_SESSION_TMP go test ./...
89 个包 ok
rc=0
```

不加 `env -u` 时唯一失败是既存环境假设（harness 注入
`BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp`）：

```text
--- FAIL: TestEnvPairsForSessionTmpFallback
    sessiontmp_test.go:18: 回退环境 = [..., "TMPDIR=/tmp/.pi/agent/sessions/tmp",
      "BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp"], want [..., "TMPDIR=/tmp"]
$ env -u BRIDGE_SESSION_TMP go test -count=1 ./cmd/acp-remote -run TestEnvPairsForSessionTmpFallback
ok  github.com/stickland1101/bridge/cmd/acp-remote
rc=0
```

与本 lane 改动无关（7724 报告已记录同类 TMPDIR 假设）。

## 5. 冷启真写 / 真读冒烟

全部在 `/tmp` 隔离树；没有生产写入。`SMOKE=/tmp/disk-alert-recovery-smoke.NmvOlU`。

```sh
$ go build -o "$SMOKE/bridge" ./cmd/bridge
build_rc=0
$ SNAP() { "$SMOKE/bridge" snapshot -inbox "$1" -disk-alert-status "$2" \
    -state-dir "$SMOKE" -disk-path / -meminfo /proc/meminfo \
    -transcripts "$SMOKE/transcripts" -bridge-db "$SMOKE/no-such.db"; }
$ GOV() { python3 deploy/disk-watermark-governor.py --disk-free-gib "$1" \
    --state "$2" --lane-inbox-root "$3" --transcripts-root "$SMOKE/transcripts" \
    --pi-root "$SMOKE/pi" --archive-index "$SMOKE/archive-index.json"; }
```

### 5.1 critical 真写 → consumer 真读

```text
$ GOV 8.0 "$SMOKE/governor.json" "$SMOKE/lane-inbox"
alert triggered=true written=true skipped=- channel=lane-inbox
  path=$SMOKE/lane-inbox/disk-watermark-alerts/1-blocked-20261221T222806Z.json
recovery written=false attempted=false skipped=- path=-
gov_rc=0
$ SNAP "$SMOKE/lane-inbox" "$SMOKE/governor.json" > "$SMOKE/s1.json"
snap_rc=0
{'state': 'critical', 'source': 'lane-inbox',
 'marker': 'DISK-WATERMARK-CRITICAL-ALERT', 'free_gib': 8}
assert_rc=0
```

### 5.2 磁盘恢复 → done 事件 → consumer 自动解除

```text
$ GOV 99 "$SMOKE/governor.json" "$SMOKE/lane-inbox"
alert triggered=false written=false skipped=above-alert-threshold channel=- path=-
recovery written=true attempted=true skipped=-
  path=$SMOKE/lane-inbox/disk-watermark-alerts/2-done-20261221T222806Z.json
gov_rc=0
$ SNAP "$SMOKE/lane-inbox" "$SMOKE/governor.json" > "$SMOKE/s2.json"
snap_rc=0
{'state': 'ok', 'source': 'lane-inbox',
 'marker': 'DISK-WATERMARK-RECOVERED', 'latest_seq': 2}
assert_rc=0
```

### 5.3 lane 不可写 → status-file 回退 → consumer 真读

```text
$ BLOCK="$SMOKE/not-a-dir"; echo x > "$BLOCK"
$ GOV 8.0 "$SMOKE/fb.json" "$BLOCK"
alert triggered=true written=false
  skipped=lane-inbox-failed-status-file-fallback channel=status-file path=-
recovery written=false attempted=false skipped=- path=-
gov_rc=0
$ SNAP "$SMOKE/empty-lane-inbox" "$SMOKE/fb.json" > "$SMOKE/s3.json"
snap_rc=0
{'state': 'critical', 'source': 'status-file-fallback',
 'fallback': True, 'free_gib': 8}
assert_rc=0
```

### 5.4 lane 仍不可写但磁盘恢复 → status recovery fallback

```text
$ GOV 99 "$SMOKE/fb.json" "$BLOCK"
alert triggered=false written=false skipped=above-alert-threshold
  channel=status-file path=-
recovery written=false attempted=true skipped=- path=-
gov_rc=0
$ SNAP "$SMOKE/empty-lane-inbox" "$SMOKE/fb.json" > "$SMOKE/s4.json"
snap_rc=0
{'state': 'ok', 'source': 'status-file-recovery'}
assert_rc=0
```

## 6. 全流程节（touched resources / missing 时 / 欠账）

- **触到的资源**：只读 lane `disk-watermark-alerts/*` 与
  `lane-inbox-wake.json`；读 writer status JSON；冒烟写 `/tmp` 下的 governor
  state、索引和隔离 lane-inbox。`bridge snapshot` 对 DB 只读（传入不存在的 DB，
  得到 `supply.status=no_data`）。没有写生产 lane-inbox、没有推进 watermark、
  没有写 `bridge.db`、没有部署/重启任何单元。
- **缺失时行为**：inbox 不存在 → `no_data/unknown`，数值字段省略；status 文件
  不存在 → 只看 lane（正常）；status 损坏 → 追加 error 但仍保留 lane 结果；
  watermark 缺失/损坏 → `baseline=true`，`unacked` UNKNOWN；payload 损坏 →
  文件名 kind 仍是权威信号；时间在未来 → `freshness=unknown`，`age_s` 省略。
  任何情况下都不把缺失报成 0，也不把 UNKNOWN 当 PASS。
- **恢复/清理**：事件与 `/tmp` 冒烟树可随时删除；consumer 无状态；driver 的
  `.lock` 是既有 lane_notify 机制。done 写出后 episode 关闭；写失败则保持 open
  并在下一轮重试，status 文件保留 fallback 证据。
- **欠账入 PLAN**（仓库内无集中 PLAN 文件，按 lane 报告约定在此登记）：
  1. dash 只有 API，没有 `disk_alert` UI tile；
  2. 通用 per-lane 摘要/聚合仍值得做（本次只覆盖磁盘告警 lane）；
  3. `disk-retention.py` 的 lane 写失败目前只在 summary/heartbeat 留 `alert_error`，
     没有像 governor 那样的持久 status-file 回退读者（低）；
  4. 整树测试的 `BRIDGE_SESSION_TMP`/`TMPDIR` 环境假设仍会挡住“原样
     `go test ./...` 全绿”的陈述（低，非本 lane）。

## 7. 新问题

1. **dash 只有 API，没有 UI tile**：`/api/keeper/snapshot` 已返回含
   `source/fallback` 的 `disk_alert`，页面渲染未改。（severity: low）
2. **通用 per-lane 聚合**：`internal/diskalert` 已按 writer 聚合磁盘 lane；
   通用 `Inbox.MaxSeq` 仍会掩盖其它 lane 的事件。（severity: low）
3. **retention 的 status-file 回退**：governor 的回退通道已有读者；retention
   在 lane 写失败时仍只有 summary/heartbeat 的 `alert_error`，没有同等的持久
   回退读者。（severity: low）
4. **整树测试环境假设**：harness 注入的 `BRIDGE_SESSION_TMP` 使
   `TestEnvPairsForSessionTmpFallback` 失败；去掉该变量后整树 rc=0。属环境/
   测试假设，不是本 lane 引入。（severity: low）

## 8. 分支自检与 marker

基线 `9d76a0f`；checkpoint head `8a4d2e4c`。报告提交后的最终 head 在推送后用
`git ls-remote` 自核：head ≠ 基线且 `git rev-list --count 9d76a0f..origin/...` > 0。

```text
$ git ls-remote --heads origin refs/heads/fix/disk-alert-recovery-20261222
<final head>  refs/heads/fix/disk-alert-recovery-20261222
rc=0
```

`DISK-ALERT-RECOVERY-DONE`
