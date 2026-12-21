# dash collect-dash owner lock 修复结算报告（2026-12-19）

- 分支：`fix/dash-collect-owner-lock-20261219`
- 基线：`origin/beta` @ `386e417df37fcc33963c5a8ef20610584a6f6cc7`（隔离 clone `/work/bridge-ownerlock-0433`）
- 实现提交：`5d30725`（报告提交随后）
- 标记：`DASH-COLLECT-OWNER-LOCK-DONE`

## 1. 根因（file:line）

基线状态下：

1. `bridge db serve`（state owner）以 owner 独占写锁打开统一 DB：
   - `internal/bridgedb/store.go:124-126`：`ExclusiveWriter` 专用于 owner；
   - `internal/bridgedb/store.go:214`：`abs, lock, err := fslock.SQLiteWriter(abs, opts.ExclusiveWriter)`，owner 进程启动即持有 `<db>.writer.lock` 独占锁。
2. `bridge db collect-dash` 无视 owner socket，直接以普通 writer 打开同一个统一 DB：
   - `internal/dashcollect/collect.go:129`（基线）：`store, err := bridgedb.Open(ctx, bridgedb.Options{Path: opts.DBPath, Role: opts.Role})`；
   - `internal/stateowner/owner.go:28-29`（基线）：owner 协议只有 `/v1/relay` 与 `/v1/deploy-canary`，没有 collect-dash 发布通道；
   - `cmd/bridge/db_dash_collect.go:17-34`（基线）：`collect-dash` 只有 DB 路径，不接受 socket。
3. 普通 writer 拿不到独占锁，报 `fslock.ErrSQLiteWriterBusy` 家族错误，`collect-dash/open` 失败：
   `sqlite writer ownership conflict`。这正是既有 beta 报告 §5 提到的 owner 排他锁阻塞问题。

修复原则：保持“owner 是唯一 SQLite writer”；collect-dash 不再本地打开 DB，而是把一轮采集结果作为有界、强类型快照发布给 owner，由 owner 在自身 writer 串行化与单事务中落库；直接 writer 继续被独占锁 fence。

## 2. 修复内容

- `internal/bridgedb/dash_sources.go`
  - 新增 `DashSnapshot` / `DashSyncResult` 协议类型与 `MaxDashSnapshotBytes = 16 << 20`（`:104-105`）。
  - 抽出 components/leases/sessions/events 的 prepare/write 逻辑；新增 `Store.SyncDashSnapshot`（`:737-739`）：先全量校验 present 域，再在一个 SQLite 事务内写入全部 present 域并更新 `source_observations`。
  - 事件仍按 `dedupe_key` 幂等追加；缺失/未 present 的域不伪造观测。
- `internal/stateowner/owner.go`
  - 新增 `POST /v1/dash-collect`（`dashCollectPath`，`:30`；路由 `:127-128`）。
  - `serveDashCollect`（`:279`）强制 JSON、空 query、`MaxBytesReader(MaxDashSnapshotBytes)`，3 秒上下文；`collectDash`（`:267`）通过 owner 的 writer channel 串行执行 `SyncDashSnapshot`。
  - `Client.CollectDash`（`:392`）通过 Unix socket 调用并校验返回 target/时间戳/present 域一致性；`call` 对请求体加 `MaxDashSnapshotBytes` 限制（`:440`）。
- `internal/dashcollect/collect.go`
  - `Options` 新增 `Socket`（`:25` 起）。
  - `CollectOnce` 在配置 socket 时只读取 legacy 采集源，随后调用 `stateowner.NewClient(socket).CollectDash(ctx, snap)`，完全不打开 SQLite（`:137` 起）。
  - 未配置 socket 时保持原有直接 writer 路径；配置 socket 后不再静默回退直连，避免绕过单写者。
- `cmd/bridge/db.go`、`cmd/bridge/db_dash_collect.go`
  - `collect-dash` 增加 `-socket`（默认沿用 `BRIDGE_DB_SOCKET` 环境值，`:40`）。
  - `BRIDGE_DB_MODE=service` 时必须有 socket，否则明确退出 2（`:34`）；有 socket 时走 owner 发布。
- `internal/stateowner/owner_test.go`
  - 新增 `TestOwnerDashCollectRoute`：验证 socket 发布、非法快照 `ErrInvalid`、owner 活跃期直接 writer 仍返回 `fslock.ErrSQLiteWriterBusy`，以及停 owner 后落库行数/观测正确。
- `scripts/acceptance-dash-collect-owner-lock-20261219.sh`
  - 生产形态验收入口（真实 `db serve` + 真实 socket + 真实 `collect-dash -once` + 真实 `dash` + `/api/state?full=1`）。

## 3. 基线复现（修复前 FAIL）

在基线实现上运行验收脚本（当时脚本已包含真实 owner/fixture/`collect-dash -once -json`）：owner 正常启动并监听 socket，随后 FAIL_TO_PASS 步骤失败。原始输出摘录（`/tmp/lane-ownerlock-0433/baseline-acceptance.out`）：

```text
== FAIL_TO_PASS: collect-dash through owner socket ==
+ BRIDGE_DB_SOCKET=/tmp/.pi/agent/sessions/tmp/lane-dash-ownerlock-smoke-xiwi8G/sock/owner.sock
+ .../bridge db collect-dash -once -json ... -db .../fixture/run.db ...
+ collect_rc=1
collect_rc=1
collect_stdout={
  "error": "collect-dash/open: bridgedb: /tmp/.pi/agent/sessions/tmp/lane-dash-ownerlock-smoke-xiwi8G/fixture/run.db: sqlite writer ownership conflict",
  "ok": false
}
FAIL: collect-dash failed under active owner
BASELINE_RC=1
```

## 4. 修复后验收（FAIL_TO_PASS / 不变量 / PASS_TO_PASS）

命令：

```sh
cd /work/bridge-ownerlock-0433
TMPDIR=/tmp/lane-ownerlock-0433 timeout 120 ./scripts/acceptance-dash-collect-owner-lock-20261219.sh
```

结果 `FIXED_ACCEPTANCE_RC=0`，脱敏逐字输出（完整文件 `/tmp/lane-ownerlock-0433/fixed-acceptance.out`）：

```text
== start owner ==
owner_socket=/tmp/lane-ownerlock-0433/lane-dash-ownerlock-smoke-svxQ5M/sock/owner.sock
== FAIL_TO_PASS: collect-dash through owner socket ==
collect_rc=0
collect_stdout={
  "ok": true,
  "target": "/tmp/lane-ownerlock-0433/lane-dash-ownerlock-smoke-svxQ5M/fixture/run.db",
  "observed_at_ms": 1797627419459,
  "components": {
    "present": true,
    "rows": 3,
    "observation": {
      "source": "components",
      "revision": 1,
      "observed_at_ms": 1797627419459,
      "row_count": 3,
      "fingerprint": "d39dcd55eac33dd6cbe511e0cd11ed9767ffbd2f671bfc925a72d23414e80cec"
    }
  },
  "leases": {
    "present": true,
    "rows": 3,
    "observation": {
      "source": "leases",
      "revision": 1,
      "observed_at_ms": 1797627419459,
      "row_count": 3,
      "fingerprint": "51f3db3b54bfd1a156b6bc76b71ac84683a8c4099968506d03272b80b90ce306"
    }
  },
  "sessions": {
    "present": true,
    "rows": 2,
    "observation": {
      "source": "sessions",
      "revision": 1,
      "observed_at_ms": 1797627419459,
      "row_count": 2,
      "fingerprint": "2d5e754aec131cc5e07dedbc9b45f808ff52f83397cc79aff3afd418fc48ca06"
    }
  },
  "events": {
    "present": true,
    "rows": 303,
    "observation": {
      "source": "events",
      "revision": 1,
      "observed_at_ms": 1797627419459,
      "row_count": 303,
      "fingerprint": "199fe4bfc7faf9833786110f40b404b50328bd6c042740ff52aef82a6562cb06"
    }
  },
  "skipped": []
}
PASS: collect-dash published 3/3/2/303 through socket
== invariant: direct writer still fenced ==
direct_writer_rc=1
direct_writer_stdout={
  "error": "bridgedb: /tmp/lane-ownerlock-0433/lane-dash-ownerlock-smoke-svxQ5M/fixture/run.db: sqlite writer ownership conflict",
  "ok": false,
  "path": "/tmp/lane-ownerlock-0433/lane-dash-ownerlock-smoke-svxQ5M/fixture/run.db"
}
PASS: single-writer lock still fences direct writers
== PASS_TO_PASS: dash startup + /api/state ==
PASS: /api/state rev=2 state_bytes=37846
data_sources[components]={"age_s": 3, "detail": "rows=3", "expected": true, "label": "组件清单", "observed": true, "scope": "bridge.db backends 表只读快照（legacy backends.json 仍为权威写入方）", "source": "components", "status": "ok", "updated_at": 1797627419}
data_sources[leases]={"age_s": 3, "detail": "rows=3", "expected": true, "label": "租约", "observed": true, "scope": "bridge.db leases 表只读快照；未观测=No Data，不按 0", "source": "leases", "status": "ok", "updated_at": 1797627419}
data_sources[sessions]={"age_s": 3, "detail": "rows=2", "expected": true, "label": "会话生命周期", "observed": true, "scope": "bridge.db sessions 表只读快照；未观测=No Data，不按 0", "source": "sessions", "status": "ok", "updated_at": 1797627419}
data_sources[events]={"age_s": 3, "detail": "rows=303", "expected": true, "label": "会话事件", "observed": true, "scope": "bridge.db events 表只读快照；未观测=No Data，不按 0", "source": "events", "status": "ok", "updated_at": 1797627419}
== DB row counts after owner stop ==
counts {'backends': 3, 'leases': 3, 'sessions': 2, 'events': 303, 'source_observations': 4}
PASS: unified DB contents match one real collection pass
ACCEPTANCE_PASS
```

## 5. 受影响包测试

命令：`go test ./internal/stateowner ./internal/bridgedb ./internal/dashcollect ./internal/dash ./cmd/bridge -count=1`

逐字结果（`TEST_RC=0`）：

```text
ok  	github.com/stickland1101/bridge/internal/stateowner	1.818s
ok  	github.com/stickland1101/bridge/internal/bridgedb	10.213s
ok  	github.com/stickland1101/bridge/internal/dashcollect	2.836s
ok  	github.com/stickland1101/bridge/internal/dash	25.663s
ok  	github.com/stickland1101/bridge/cmd/bridge	50.147s
```

## 6. Smoke（每个改动模块均真实运行一次）

| 模块 | 真实运行方式 | 命令/证据 | 结果 |
|---|---|---|---|
| `internal/stateowner` | 真实 `bridge db serve` 进程 + Unix socket，客户端通过 `Client.CollectDash` 发布 | 验收脚本 owner 启动 + `collect_rc=0` + `TestOwnerDashCollectRoute` | PASS；socket 发布成功，非法快照 `ErrInvalid`，活跃 owner 下直连 writer 仍 busy |
| `internal/dashcollect` | 真实 CLI `bridge db collect-dash -once -json` 读取真实 fixture 并通过 socket 发布 | `BRIDGE_DB_SOCKET=.../owner.sock bridge db collect-dash -once -json ...` | PASS `collect_rc=0`，components=3 leases=3 sessions=2 events=303，skipped=[] |
| `internal/bridgedb` | 由 owner 进程真实执行 `SyncDashSnapshot` 单事务落库；停 owner 后 sqlite3 只读核对 | 验收脚本 DB counts | PASS `backend=3 leases=3 sessions=2 events=303 source_observations=4` |
| `cmd/bridge` | 真实启动 `db serve`、`db collect-dash -once`、`db migrate`（fence 负例）、`dash` + 真实 HTTP `/api/state?full=1` | 验收脚本全流程 | PASS `ACCEPTANCE_PASS`；直接 writer fence `rc=1` 且错误含 `sqlite writer ownership conflict` |
| `scripts/acceptance-dash-collect-owner-lock-20261219.sh` | 直接执行 | `TMPDIR=/tmp/lane-ownerlock-0433 timeout 120 ./scripts/...` | PASS `FIXED_ACCEPTANCE_RC=0` |

## 7. 新问题

无。

说明：修复过程中发现验收脚本最初将 `dash` 的配置旗标写成了不存在的 `-backends`/`-sessions`，以及 `/api/state` 的 `data_sources` 是信封数组且首轮刷新前为空；已仅修正验收脚本为真实 CLI 旗标（`-config`、`-events-file`）并按 `source` 字段解析、等待首轮采集。此为验收脚本自身问题，不涉及产品代码，已随本分支修复，不构成遗留新问题。

## 8. 远程与状态自检

- 仅推送自有分支，未合并 beta、未直接推 main：
  - `git ls-remote origin refs/heads/fix/dash-collect-owner-lock-20261219` → `5d3072589ad4f0f442cc2b3062ecdc38477aec46`（实现提交；报告提交后分支头继续前进）。
- 验收脚本与报告随分支推送。
- 标记：`DASH-COLLECT-OWNER-LOCK-DONE`
