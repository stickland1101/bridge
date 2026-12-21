# DASH-COLLECT-OWNER-LOCK-DONE — owner 锁下 collect-dash 验收与缺源 no_data 复核（2026-12-19）

- 分支：`fix/dash-collect-owner-lock-20261219`
- 基线：`origin/beta` @ `a0b3d4c0e29ee9743375ac705f71052037fa6f1f`（独立 clone `/work/bridge-dash-collect-owner-lock-20261219-20c045d3`）
- 会话隔离目录：`/tmp/dsp-20261219-20c045d3`
- 本支实现/验证提交：`576d9b82db057e4f177e912be8400be054b3b4a5`
- 标记：`DASH-COLLECT-OWNER-LOCK-DONE`

## 1. 基线核对与既有修复定位

- `git ls-remote origin refs/heads/beta` → `a0b3d4c0e29ee9743375ac705f71052037fa6f1f`；`refs/heads/main` → `9351369...`（未推 main）。
- owner 锁提交 `3e531483fa63494d577eff5582d96fa44cc6f18e` 与实现提交 `5d3072589ad4f0f442cc2b3062ecdc38477aec46` 均为 `origin/beta@a0b3d4c` 祖先（`git merge-base --is-ancestor` → YES）。
- 说明：dispatch 中 `6311`/`6322` 在仓库内不是 git 修订对象，对应 owner 锁修复已在 beta 通过 `5d30725`/`3e53148` 落地；本支不再重复改产品锁代码，补强双进程/锁占用与缺源 no_data/聚合信封回归验收。

## 2. 假设表与证据（独占锁为何挡 collect-dash）

| 假设 | 代码/运行证据 | 判定 |
|---|---|---|
| owner 持有 DB 独占写锁 | `internal/stateowner/owner.go:56` `opts.ExclusiveWriter = true`；`internal/bridgedb/store.go:214` 调 `fslock.SQLiteWriter(abs, opts.ExclusiveWriter)`；锁文件 `<db>.writer.lock` 由 `flock(LOCK_EX)` 持有 | 成立 |
| `collect-dash` 未走 owner socket 时直连 SQLite 写者 | `internal/dashcollect/collect.go:165` `bridgedb.Open(ctx, Options{Path: opts.DBPath, Role: opts.Role})` 未设独占锁，取 `LOCK_SH`，被 owner `LOCK_EX` 挡为 `fslock.ErrSQLiteWriterBusy` | 成立 |
| 既有修复通过 owner 让渡单写者，而非放宽为双写 | `internal/stateowner/owner.go:30,127,392` 增加 `POST /v1/dash-collect` / `Client.CollectDash`；`internal/dashcollect/collect.go:137-145` 配置 socket 时只提交有界快照，不打开 SQLite；owner 内 `internal/bridgedb/dash_sources.go:739` `SyncDashSnapshot` 单事务串行落库 | 成立；WAL 单写者不放宽 |
| 缺源必须保持未观测/no_data，不伪造 0 或观测 | 新单测与验收脚本验证缺源 `present=false`、`rows=0` 但 `observation=nil`、`source_observations=0`；`/api/state` 四域 `status=no_data, observed=false, detail=未观测` 且无伪 `age_s`；`overview.data_source_missing=true`，聚合信封四域同为 `no_data` | 成立 |

## 3. 先失败验收与转绿（真实双进程/锁占用）

基线复现（临时 worktree `/tmp/dsp-20261219-20c045d3/baseline-repo` @ `5d30725^`，执行同一验收脚本）原文摘录：

```text
baseline_rc=1
== start owner ==
owner_socket=.../lane-dash-ownerlock-smoke-D09nW1/sock/owner.sock
== FAIL_TO_PASS: collect-dash through owner socket ==
collect_rc=1
collect_stdout={
  "error": "collect-dash/open: bridgedb: .../fixture/run.db: sqlite writer ownership conflict",
  "ok": false
}
FAIL: collect-dash failed under active owner
```

当前基线 + 本支验收命令：

```sh
cd /work/bridge-dash-collect-owner-lock-20261219-20c045d3
TMPDIR=/tmp/dsp-20261219-20c045d3 timeout 180 ./scripts/acceptance-dash-collect-owner-lock-20261219.sh
```

结果 `rc=0`，原文脱敏摘录：

```text
== FAIL_TO_PASS: collect-dash through owner socket ==
collect_rc=0
PASS: collect-dash published 3/3/2/303 through socket
== invariant: direct writer still fenced ==
direct_writer_rc=1
direct_writer_stdout={
  "error": "bridgedb: .../fixture/run.db: sqlite writer ownership conflict",
  "ok": false,
  "path": ".../fixture/run.db"
}
PASS: single-writer lock still fences direct writers
== PASS_TO_PASS: dash startup + /api/state ==
PASS: /api/state rev=3 state_bytes=37967
data_sources[components]=... "detail":"rows=3" ... "status":"ok"
data_sources[leases]=... "detail":"rows=3" ... "status":"ok"
data_sources[sessions]=... "detail":"rows=2" ... "status":"ok"
data_sources[events]=... "detail":"rows=303" ... "status":"ok"
== DB row counts after owner stop ==
counts {'backends': 3, 'leases': 3, 'sessions': 2, 'events': 303, 'source_observations': 4}
PASS: unified DB contents match one real collection pass
== PASS_TO_PASS: missing sources stay no_data (not 0) + aggregate envelope ==
PASS: missing-source collect kept all domains unobserved (no fake 0/observation)
missing_counts {'backends': 0, 'leases': 0, 'sessions': 0, 'events': 0, 'source_observations': 0}
PASS: missing sources wrote zero rows and zero observations
PASS: missing /api/state data_sources no_data + aggregate envelope rev=1 state_bytes=24409
missing_data_sources[components]=... "detail":"未观测" ... "observed":false ... "status":"no_data"
missing_data_sources[leases]=... "detail":"未观测" ... "observed":false ... "status":"no_data"
missing_data_sources[sessions]=... "detail":"未观测" ... "observed":false ... "status":"no_data"
missing_data_sources[events]=... "detail":"未观测" ... "observed":false ... "status":"no_data"
ACCEPTANCE_PASS
```

## 4. 本支改动

- `internal/stateowner/owner_test.go`：新增 `TestOwnerDashCollectAbsentDomainsStayUnobserved`，验证 owner socket 收到全缺域快照时不返回伪造 observation，停 owner 后四域 `source_observations` 均 `ErrNotFound`。
- `internal/dashcollect/collect_test.go`：新增 `TestCollectOnceSocketMissingSourcesStayNoData`，真实启动 owner socket，`CollectOnce` 走 socket 采集全缺源 fixture，结果 `present=false`、`observation=nil`、skipped 齐全，DB 不写行/不写观测。
- `scripts/acceptance-dash-collect-owner-lock-20261219.sh`：在原有 owner+collect 锁验收后追加缺源 PASS_TO_PASS：true owner/collect 进程跑一轮 → DB 0 行 0 观测 → 真启动 `dash` + 真 `curl /api/state?full=1`，校验四域 `no_data`、不报 0、无伪年龄、`overview.data_source_missing=true` 与聚合 `data_sources` 信封。

## 5. 受影响包测试（真实执行）

命令：

```sh
go test ./internal/stateowner ./internal/dashcollect ./internal/dash ./internal/bridgedb -count=1
go test ./cmd/bridge -count=1
```

结果原文（`rc=0`）：

```text
ok  	github.com/stickland1101/bridge/internal/stateowner	1.767s
ok  	github.com/stickland1101/bridge/internal/dashcollect	2.750s
ok  	github.com/stickland1101/bridge/internal/dash	29.775s
ok  	github.com/stickland1101/bridge/internal/bridgedb	8.901s
ok  	github.com/stickland1101/bridge/cmd/bridge	63.205s
```

## 6. 冒烟（模块 + 命令 + 结果原文脱敏 rc）

| 模块 | 真实运行命令/路径 | 结果原文脱敏 |
|---|---|---|
| `cmd/bridge`（owner + collect） | `BRIDGE_DB_SOCKET=.../owner.sock bridge db collect-dash -once -json -db .../run.db ...`（owner 真 `db serve` 存活） | `collect_rc=0`；`PASS: collect-dash published 3/3/2/303 through socket` |
| `internal/stateowner` | 同次真 `bridge db serve -db ... -socket ...` + `Client.CollectDash` | `owner_socket=.../owner.sock`；`PASS: single-writer lock still fences direct writers`（`direct_writer_rc=1` 含 `sqlite writer ownership conflict`） |
| `internal/bridgedb` | owner 真执行单事务落库，停 owner 后只读 sqlite 核对 | `counts {'backends': 3, 'leases': 3, 'sessions': 2, 'events': 303, 'source_observations': 4}`；缺源 `missing_counts` 全 0 |
| `cmd/bridge`（dash + API） | 真启动 `bridge dash -listen 127.0.0.1:<port> ... -legacy-sqlite-reads` + 真 `curl /api/state?full=1` | `PASS: /api/state rev=3 state_bytes=37967`；`PASS: missing /api/state data_sources no_data + aggregate envelope rev=1 state_bytes=24409` |
| 验收脚本 | `TMPDIR=/tmp/dsp-20261219-20c045d3 ./scripts/acceptance-dash-collect-owner-lock-20261219.sh` | `ACCEPTANCE_PASS`（`rc=0`）；基线同脚本 `rc=1` FAIL，转绿成立 |

## 7. 新问题

无。

## 8. 推送与交付

- 仅推送本分支 `fix/dash-collect-owner-lock-20261219`，不合并 beta、不推 main、不部署、不改现网配置；合 beta 交 merge 批处理。
- 最终远端头以推送后 `git ls-remote origin refs/heads/fix/dash-collect-owner-lock-20261219` 复核为准。

DASH-COLLECT-OWNER-LOCK-DONE
