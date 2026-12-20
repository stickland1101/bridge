# SPAWN-VERDICT-TABLE-DONE：spawn 判定落表

- **marker**: `SPAWN-VERDICT-TABLE-DONE`
- **status**: settled-pending-merge（report 分支不合并）
- **branch**: `fix/spawn-verdict-table-20261220`
- **code head**: `430d03d`（report 提交在此之后）
- **baseline**: `origin/beta` = `a560ccf5c390724e9f40a2e642711389aedfffec`
- **merge target**: `beta`（不是 `main`）
- **scope**: 只做判定持久化；未改 45s spawn budget 逻辑，未改 `cmd/acp-remote/spawn_breaker.go`（该文件属于 `fix/spawn-45s-budget-20261220` 的冲突面）。

## 做了什么

### 1. conversation_id 贯穿 trace

- `cmd/acp-remote/main.go`：`noteSessionID` 在 `dispatchMu` 解锁后写入无锁只读副本 `conversationIDValue`，并冻结外部会话出现时间。
- `cmd/acp-remote/dispatch_decision_log.go`：`decisionf` 在已知 external_id 后给每条决策行追加 `conversation_id=...`。这里**不能**回读 `dispatchExternalID`：`refuseDispatch` 持有 `dispatchMu` 时也会调 `decisionf`，回读会死锁。
- `internal/tasklog/tasklog.go`：`Record` 新增 `conversation_id`（omitempty），`endAttempt` 在写 end 记录时填入。

### 2. verdict 表（bridgedb V9）

`internal/bridgedb/schema.go` 新增 `spawn_verdicts`，`CurrentSchemaVersion = 9`：

| 列 | 含义 |
|---|---|
| `verdict_id` PK | 幂等键：`trace:wave:attempt`（超长 trace 用哈希收敛到 200 字节内） |
| `trace_id`, `conversation_id`, `dispatch_id` | 关联 trace / codeg external_id / dispatch |
| `wave`, `attempt` | 第几波、波内第几次候选尝试，均 `>= 1` |
| `outcome` | `spawned` / `failed` / `unknown` |
| `external_present`, `external_id` | 外部会话是否真的出现；两者必须一致 |
| `dur_ms` | 到出现 external_id 为止（没有则到 attempt 结束），不是整段会话时长 |
| `candidate_backends_json` | 当次尝试的候选后端列表 |
| `selected_backend` | 当次落点后端 |
| `failure_type`, `detail` | 失败型与有界说明（不存 prompt / 凭据 / 上游原文） |
| `observed_at`, `created_at` | 观测与写入时间 |

约束：`outcome='spawned'` 必须 `external_present=1`；非 spawned 必须有 `failure_type`；所有文本有长度 CHECK。按 `trace`、`conversation_id`、`outcome`、`observed_at` 建索引。

`internal/bridgedb/spawn_verdict.go`：`RecordSpawnVerdict`（同 id 同内容幂等，同 id 不同内容 `ErrConflict`）、`GetSpawnVerdict`、`ListSpawnVerdicts`（默认 20，最多 200，newest-first）。

### 3. 写入路径：不在 spawn 进程里开 SQLite

`cmd/acp-remote` 和 `internal/laneqsink` 本来就不依赖 bridgedb。新链路：

```
acp-remote endAttempt
  -> internal/spawnverdict.Client (unix socket, 无 SQLite)
  -> cmd/bridge db serve / stateowner (单写者)
  -> bridgedb.RecordSpawnVerdict
```

- `internal/stateowner/owner.go` 新增 `/v1/spawn-verdict`：GET 列表、POST 记录；复用 owner 的 `writer` 串行化和 2s/3s 有界超时。
- `internal/spawnverdict` 只含 wire 类型、校验和最小 HTTP-over-unix 客户端，跨平台可编译（Windows cross-build 通过）。
- `cmd/bridge/db_spawn_verdict.go`：`bridge db spawn-verdict-record -spawn-file`、`bridge db spawn-verdict-list [-spawn-trace] [-spawn-limit]`；配 socket 走 owner，否则直连只读/单写。
- `cmd/acp-remote/spawn_verdict.go`：`endAttempt` 是每次 attempt 的唯一收口，写入是 best-effort：没配 `BRIDGE_DB_SOCKET` 直接 no-op；写失败只记 `SPAWN-VERDICT-ERR`，绝不让 spawn 失败。本地 adapter 回退不记远端 spawn verdict。

### 4. 四波全灭 fixture replay

`cmd/acp-remote/spawn_verdict_test.go` 启动真实 `stateowner.Serve` + 真实 SQLite，四波每波两个候选都进短熔断窗口，逐个 `endAttempt`：

- 断言 8 行、每波 2 行、attempt 不复用；
- 每行 `external_present=false`、`failure_type=backend_dead`、候选来自 spawn target 列表；
- 之后注入真实 external_id，再断言 `outcome=spawned`、`external_present=true`、`conversation_id` 一致；
- tasklog end 记录带 `conversation_id`。

### 5. provider-status active 假阳性

`provider_status` 的 `UnifiedState` 把 `healthy/active/ready/onboarded/registered/running` 全部归为 `active`，不能作为 spawn 存活证据。本改动不从 provider-status 取候选：候选只来自 `preflight.Target`，四波测试同时把候选全部置入 spawn breaker 并断言 `filterSpawnBreakerTargets` 返回 0 个可尝试项。relay agent 存活仍由既有 preflight/relay death 信号判定（未改 preflight）。

## 验证

### 测试（实际运行）

```
go test ./internal/spawnverdict ./internal/bridgedb ./internal/stateowner ./internal/tasklog -count=1
ok  .../internal/spawnverdict
ok  .../internal/bridgedb
ok  .../internal/stateowner
ok  .../internal/tasklog

go test ./cmd/bridge -count=1
ok  .../cmd/bridge

go test ./cmd/acp-remote -run 'TestSpawnVerdict|TestRunnerEndAttempt|TestHandleStepError|TestEarlySpawnFailure|TestRunnerDecisionLogs' -count=1 -v
PASS
```

`go test ./cmd/acp-remote -count=1` 全量还有一个**既有环境相关失败**：

```
--- FAIL: TestEnvPairsForSessionTmpFallback (0.00s)
    sessiontmp_test.go:18: 回退环境 = [... "TMPDIR=/tmp/.pi/agent/sessions/tmp" ...], want [...] "TMPDIR=/tmp"
```

本 session 的 `TMPDIR` 指向可写的 session 目录，`mkdir` 不失败，测试拿不到回退分支；与本次改动无关（该测试不碰 spawn verdict）。

spawn 验收脚本：

```
bash scripts/acceptance-spawn-fatal-failover-all-20261220.sh /work/bridge-spawnverdict-6c67ee0a
=== SUMMARY pass=6 fail=0 ===
=== RESULT c_old_artifact_acceptance PASS ===
=== SUMMARY pass=5 fail=0 ===
```

第一次跑时 case B 出现 `t.TempDir` 清理竞态（`unlinkat .../.git: directory not empty`），逻辑用例本身已输出 exit 0；重跑全绿。

### smoke（真实进程/接口调用，非单测）

命令（`$tmp` 为 0700 临时目录）：

```
go build -o $tmp/bridge ./cmd/bridge
go build -o $tmp/acp-remote ./cmd/acp-remote
$tmp/bridge db serve -socket $tmp/owner.sock -db $tmp/state.db &
$tmp/bridge db health -db $tmp/state.db -json
$tmp/bridge db spawn-verdict-record -socket $tmp/owner.sock -spawn-file $tmp/verdict.json
$tmp/bridge db spawn-verdict-record -socket $tmp/owner.sock -spawn-file $tmp/verdict.json
$tmp/bridge db spawn-verdict-list -socket $tmp/owner.sock -spawn-trace trace-smoke
$tmp/bridge db spawn-verdict-list -db $tmp/state.db -spawn-trace trace-smoke -spawn-limit 5
BRIDGE_DB_SOCKET=$tmp/owner.sock BRIDGE_TASKS=$tmp/tasks.jsonl \
  $tmp/acp-remote -config $tmp/backends.json -backend nope -adapter /bin/true \
  -cwd $tmp -local-adapter /bin/true -sync none -settings "" -mcp-tunnel=false -wait 0
$tmp/bridge db spawn-verdict-list -socket $tmp/owner.sock -spawn-limit 10
```

原始输出（已去掉凭据；只有临时路径/trace）：

```
== db health (schema version)
{
  "health": {
    "status": "ok",
    "schema_version": 9,
    "binary_schema_version": 9,
    "path": "/tmp/.pi/agent/sessions/tmp/tmp.0oaAoTEHte/state.db",
    "instance_id": "bf73612e-a3a7-4067-a625-b87447efe1c6",
    "role": "db-cli",
    "source": "bridge"
  },
  "ok": true,
  "stats": {
    "lane_queue": {
      "total": 0,
      "queued": 0,
      "granted": 0,
      "dispatched": 0,
      "completed": 0,
      "cancelled": 0,
      "expired": 0,
      "failed": 0,
      "unknown": 0,
      "depth": 0
    },
    "provider_status": 0,
    "relay_groups": 0
  }
}
== record via owner socket
recorded spawn verdict trace-smoke:1:1 trace=trace-smoke outcome=failed external=true dur_ms=12 candidates=agent,colab
== record same again (idempotent)
recorded spawn verdict trace-smoke:1:1 trace=trace-smoke outcome=failed external=true dur_ms=12 candidates=agent,colab
== list via owner socket
2026-12-20T12:00:00Z trace-smoke:1:1 trace=trace-smoke outcome=failed external=true dur_ms=12 backend=colab failure=spawn_timeout candidates=agent,colab
== list direct read-only DB
2026-12-20T12:00:00Z trace-smoke:1:1 trace=trace-smoke outcome=failed external=true dur_ms=12 backend=colab failure=spawn_timeout candidates=agent,colab
== real acp-remote spawn path (no available backend -> local fallback -> endAttempt)
[acp-remote] trace=e9654ba4 dispatch 过期清理: 1 行
[turn-retry] 2026-12-20T12:13:03Z trace=e9654ba4 TURN-RETRY-CONFIG attempts=3 base=2m0s max=8m0s
[dispatch-decision] 2026-12-20T12:13:03Z trace=e9654ba4 stage=spawn outcome=local_fallback error_code=no_available_backend reason=未找到后端 "nope" adapter=/bin/true
[acp-remote] trace=e9654ba4 SESSION-END error_code=remote_fallback exit=1 stderr=
== verdicts after acp-remote (all traces)
2026-12-20T12:13:03Z e9654ba4:1:1 trace=e9654ba4 outcome=failed external=false dur_ms=0 backend= failure=remote_fallback candidates=
2026-12-20T12:00:00Z trace-smoke:1:1 trace=trace-smoke outcome=failed external=true dur_ms=12 backend=colab failure=spawn_timeout candidates=agent,colab
== tasklog end record
{"phase":"end","trace":"e9654ba4","kind":"acp","agent":"pi","cwd":"/tmp/.pi/agent/sessions/tmp/tmp.0oaAoTEHte","adapter":"true","started_at":1797768783863,"ended_at":1797768783864,"exit_code":1,"error":"remote unavailable","error_code":"remote_fallback"}
```

这证明：真实二进制 `acp-remote` 走 `endAttempt` 后，verdict 经 owner socket 落到 SQLite；同一条记录重复写幂等；socket 与只读 DB 两条读路径一致。

## 新问题

1. `spawn_verdicts` 暂无自动保留/清理命令。行很小且已按 `observed_at` 建索引，但长期运行需要像 `prune-events` 一样的保留策略，建议后续加 `bridge db prune-spawn-verdicts`。
2. `TestEnvPairsForSessionTmpFallback` 依赖宿主 `TMPDIR` 是否可写，在本 session 环境必失败；这是既有环境脆弱性，不是本分支引入。
3. 验收脚本第一次跑命中 `t.TempDir` 清理竞态（`.git` 目录非空），重跑通过；属既有测试 flake。
4. 45s budget 分支的冲突面已避开：本分支没有改 `spawn_breaker.go`、`spawn_45s_budget_acceptance_test.go` 或预算计算。

## 合并

- 只推了自己的分支：`origin/fix/spawn-verdict-table-20261220`。
- 合并目标 `beta`；report 分支不合并，未推 `main`。
