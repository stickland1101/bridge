# DASH-COLLECT-OWNER-LOCK-DONE — collect-dash owner 锁残留修复

- 任务分支：`fix/dash-collect-owner-lock-20261221`
- 目标：`beta`（本支不直推 `beta`/`main`；合入由 merge 批处理）
- 基线：`origin/beta` @ `c4f502e`（`docs(report): settle cred delete backtest ...`）
- 隔离目录：`/work/bridge-dashlock-15480`
- 会话临时目录：`/tmp/dashlock-15480`
- 代码 checkpoint：`11c7a2e fix(dash): retry writer contention and take over stale owner socket`
- 结论：**DONE**。修复了 owner 独占锁 / 过期 owner socket 导致的 collect-dash 持续失败；双 collect 并发的 `SQLITE_BUSY` 竞态也一并收敛。

## Gate0（隔离、磁盘与 git 通道）

- `hostname` = `2211e8101c33`（12 位 hex）。12 位 hex **不作为**沙箱证明，另做正面核对：
  - `/work` 存在且可写；`/work/bridge` 是 git checkout（`git rev-parse --is-inside-work-tree` = `true`）。
  - `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非直连 github.com）。
  - 环境已注入 `url.*.insteadOf`（github.com / git@github.com: / cnb.cool）与 `credential.helper=!cred-git-helper`。
- `df -h /work /tmp`：108G 总量，约 107G 可用（> 20G），通过磁盘预检。
- 隔离 clone 带唯一后缀（`$RANDOM`），未改动共享 `/work/bridge` checkout；未创建或推送 `main`/`beta`。

## 复现与定位（beta 基线）

基线代码的失败链路（file:line 均指 `origin/beta` @ `c4f502e`）：

1. `internal/stateowner/owner.go:56`：owner `Serve` 强制 `opts.ExclusiveWriter = true`。
2. `internal/bridgedb/store.go:214`：`fslock.SQLiteWriter(abs, opts.ExclusiveWriter)`。
3. `internal/fslock/sqlite.go:38`：只调用一次非阻塞 `TryLock`；冲突时 `internal/fslock/sqlite.go:42` 返回 `ErrSQLiteWriterBusy`（`sqlite writer ownership conflict`），没有退避。
4. `internal/dashcollect/collect.go:168`：配置了 socket 时只走 owner；`:170` 直接把错误包装成 `collect-dash/owner` 返回，**不会再尝试已经空闲的 writer 锁**。

因此 owner 进程被 `kill -9` 后会留下 stale socket：锁其实已由内核释放，但 collect-dash 仍每分钟对着坏 socket 失败。基线真跑（owner 启动后 `kill -9`，再用同一 socket 采集）：

```text
stale_socket_exists=yes
baseline_stale_rc=1
{"error":"collect-dash/owner: Post \"http://state-owner/v1/dash-collect\": dial unix /tmp/.../owner.sock: connect: connection refused","ok":false}
```

同一状态下换成本支二进制：

```text
fixed_stale_rc=0
fixed_stale_takeover=1
fixed_rows=backends=2 leases=2 sessions=1 events=3
```

另外，两个 collect 并发打开同一新 DB 时，基线会在迁移阶段随机撞 `SQLITE_BUSY`：

```text
baseline_dual_failures=3/30
baseline_first_failure=... b={"error":"collect-dash/open: bridgedb: init migration table: database is locked (5) (SQLITE_BUSY)","ok":false}
fixed_dual_failures=0/30
```

## 最小修复

| 位置 | 修复 |
|---|---|
| `internal/fslock/sqlite.go` | 新增 `SQLiteWriterTimeout`：在界定时长内用已有的 `LockTimeout` 重试 writer 锁；超时仍报 `ErrSQLiteWriterBusy`。`SQLiteWriter` 保持原有快速失败语义。锁文件**从不 unlink/替换**；`flock` 由内核在持有者死亡后释放，因此重试就是安全接管过期锁，不会抢占仍存活的 owner。 |
| `internal/bridgedb/store.go` | `Options.WriterLockTimeout`：仅当调用方显式设置时使用带超时的取锁，默认行为不变。 |
| `internal/dashcollect/collect.go` | collect 统一构造 `DashSnapshot`：优先 owner socket；owner 不可达时，在截止时间内重试 owner，并尝试直接 writer。只有真正拿到 writer 锁才直写，成功时记录 `owner:stale-takeover`。并发迁移/提交的 `SQLITE_BUSY` 也按退避重试。直写改为单事务 `SyncDashSnapshot`，失败回滚，保留 last-known-good。 |
| `cmd/bridge/db.go`、`db_dash_collect.go` | 新增 `collect-dash -lock-timeout`（env `BRIDGE_DASH_COLLECT_LOCK_TIMEOUT`，默认 5s；`<=0` 快速失败）。 |
| `internal/bridgedb/dash_sources.go` | 仅 supply、无任何 dash 域时也记录 supply watermark（保持原直写路径语义）。 |

不采用的做法：不删除 `.writer.lock`、不放宽共享锁、不强制并发直写；live owner 的排他锁不会被抢占。

## 回归测试

新增/覆盖：

- `internal/fslock`：`TestSQLiteWriterTimeoutRetriesUntilRelease`、`TestSQLiteWriterTimeoutExpiresAsBusy`。
- `internal/dashcollect`：
  - `TestCollectOnceRetriesTransientWriterLock`（锁释放后接管，确有退避）
  - `TestCollectOnceBusyKeepsLastKnownGood`（持续冲突时有界失败，旧行数不变）
  - `TestCollectOnceStaleOwnerSocketTakesOver`（stale socket + 空闲锁 → 直写成功）
  - `TestCollectOnceConcurrentCollectsBothSucceed`（双 collect 并发；连跑 20 次通过）

目标包结果：

```text
$ go test ./internal/dashcollect ./internal/fslock ./internal/bridgedb
ok  github.com/stickland1101/bridge/internal/dashcollect
ok  github.com/stickland1101/bridge/internal/fslock
ok  github.com/stickland1101/bridge/internal/bridgedb

$ go test ./internal/dashcollect -run TestCollectOnceConcurrentCollectsBothSucceed -count=20
ok  github.com/stickland1101/bridge/internal/dashcollect  6.684s
```

## 冒烟（模块 + 确切命令 + 结果原文）

模块：`internal/dashcollect` / `internal/fslock` / `cmd/bridge`。不是只跑 unit：构建真实 `bridge` 二进制，真实启动 `db serve`、真实执行 `db collect-dash`，并读取落库行数。

冒烟脚本（会话临时目录 `/tmp/dashlock-15480/smoke/smoke.sh`）核心调用：

```bash
$ go build -o $SMOKE/bridge ./cmd/bridge
$ $SMOKE/bridge db collect-dash -once -json -backends ... -leases ... \
    -colab-lease ... -kaggle-lease ... -modelscope-lease ... -sessions ... -db $DUAL/run.db &  # 两次并发
$ $SMOKE/bridge db serve -db $STALE/run.db -socket $STALE/sock/owner.sock &
$ kill -9 <owner>
$ BRIDGE_DB_SOCKET=$STALE/sock/owner.sock $SMOKE/bridge db collect-dash ... -db $STALE/run.db
$ $SMOKE/bridge db serve -db $LIVE/run.db -socket $LIVE/sock/owner.sock &
$ BRIDGE_DB_SOCKET=$LIVE/sock/owner.sock $SMOKE/bridge db collect-dash ... -db $LIVE/run.db   # seed
$ $SMOKE/bridge db collect-dash ... -db $LIVE/run.db -lock-timeout 300ms   # 无 socket，owner 仍存活
```

关键输出原文：

```text
== dual collect concurrently (fresh DB) ==
dual_rc_a=0 dual_rc_b=0
dual_rows: backends=2 leases=2 sessions=1 events=3
dual_a_ok=True dual_b_ok=True

== stale owner socket takeover ==
stale_socket_exists=yes
stale_collect_rc=0
stale_takeover=1 stale_rows: backends=2 leases=2 sessions=1 events=3

== live owner: bounded backoff keeps last-known-good ==
live_seed_via_owner_rc=0 live_seed_rows: backends=2 leases=2 sessions=1 events=3
live_direct_rc=1 elapsed_ms=319 live_rows_after: backends=2 leases=2 sessions=1 events=3
live_direct_err={"error":"collect-dash/open: bridgedb: /tmp/.../run.db: sqlite writer ownership conflict","ok":false}
```

说明：live owner 场景仍按设计失败（不可抢占活锁），但会在约 300ms 的有界退避后失败，且行数保持 last-known-good；部署时应把 owner socket 传给 collect-dash。

## 新问题

本次未引入需要阻塞合入的新问题，但全量 `go test ./...` 在当前环境有两个与本支无关的失败（基线同样存在，未触碰相关模块）：

1. `scripts/acceptance/zombie-freeze-20261221 [setup failed]`：同一目录混有 `package server` 与 `package sessionclient`。
2. `cmd/acp-remote` 的 `TestEnvPairsForSessionTmpFallback`：测试期望 `TMPDIR=/tmp`，但当前 harness 设置为 `/tmp/.pi/agent/sessions/tmp` 并注入 `BRIDGE_SESSION_TMP`。

本支改动的 `internal/dashcollect`、`internal/fslock`、`internal/bridgedb`、`internal/stateowner` 均通过。

## 推送

- 代码 checkpoint：`11c7a2e` → `origin/fix/dash-collect-owner-lock-20261221`（只推本支）。
- 报告提交随后追加到同一分支。
- 未推送 `beta`/`main`。

DASH-COLLECT-OWNER-LOCK-DONE
