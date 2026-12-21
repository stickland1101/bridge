# Bridge 集成批 E（20261218）

- 分支：`fix/integrate-bridge-batch-e-20261218`（仅推本集成支；不推 `beta`/`main`，未 force）
- Marker：`INTEGRATE-BRIDGE-BATCH-E-DONE`
- Trace：`1495ece5`
- 基线 beta：`b09767e2309cac6c74210869fffbfe82ae2aa28d`
- 合入源支：
  - infra1 `fix/integrate-infra1-20261217` = `3accdd6974e7c89886ba085742fa0d8ceeb4ffb7`
  - infra2 `fix/integrate-infra2-20261217` = `8d6a560ec437db5c64a6b041b33876691cac4ab0`
- 合并提交：infra1 `2ca4ac64de26808d2186ce12972a3af3b4819cc8`；infra2 `5666b921129c300b9729c9a940085122f50c90e9`

## Gate0

- `hostname=0ebbb0e15dc0`；`/work` 存在且可写。
- `df -h /work`：`overlay 108G 3.9G 104G 4% /`（>20G）。
- 通过既有全局 git rewrite 隔离克隆到 `/work/bridge-integrate-bridge-batch-e-20261218`，临时文件置于 `/tmp/lane-integrate-bridge-batch-e-20261218/`。
- 未读取或回显任何真实 token/凭据；`lane_notify start` 已发。

## 逐支合入与语义解冲突

### infra1 `3accdd6`

- 唯一冲突 `internal/relay/relay.go`（两处）：`agent` 结构体 `lease` vs `closeFIN`，以及 `&agent{}` 复合字面量。
- 语义解：两者均保留，`lease: msg.Lease` 与 `closeFIN: msg.CloseFIN` 同时写入；未丢弃任一支语义。
- `gofmt` 后无冲突标记，`git diff --check` 干净；合并提交 `2ca4ac64de26808d2186ce12972a3af3b4819cc8`。
- 相关测试：`go test ./internal/relay ./internal/dash ./internal/credbroker -count=1` 全 PASS（relay 3.208s / dash 30.441s / credbroker 189.357s）。

### infra2 `8d6a560`

- 冲突文件：`docs/bridge-unified-db-design.md`、`internal/bridgedb/schema.go`（schemaV5 段及 migrations 列表）、`internal/bridgedb/store.go`（`CurrentSchemaVersion`）。
- V5 migration 编号冲突按“不改已发布 V1–V4/V5”处理，重编号 infra2 新迁移：
  - V5 保留 beta 的 `deploy_canary_results`（原样）
  - V6 = `executor_memory_telemetry`（infra2 原 schemaV5 改名）
  - V7 = `lane_ledger_evaluations`（infra2 原 schemaV6 改名）
  - V8 = `lane_queue_authority`（infra2 原 schemaV7 改名；`laneAuthoritySchemaVersion = 8`、`CurrentSchemaVersion = 8`）
  - migrations 连续为 5/6/7/8，`schemaV8` 引用同步到 `lane_authority_test.go`
- 文档同步：`docs/bridge-unified-db-design.md`、`docs/attempt-epoch-fencing-gpt62sol-20261216.md`、`docs/attempt-epoch-fencing-20261216.md`、`docs/lane-ledger.md`。
- 合并提交 `5666b921129c300b9729c9a940085122f50c90e9`。
- 相关测试全 PASS：`bridgedb 15.990s`、`infra2accept 0.427s`、`lanelledger 1.847s`、`lanequeue 30.529s`、`telemetry 0.023s`、`sysprobe 0.137s`、`client 6.243s`、`server 35.267s`、`dash 19.569s`；另 `infra2_acceptance_test.go` 断言 migrations 连续、max=`CurrentSchemaVersion` 及必需表齐全。

## FAIL_TO_PASS（修前失败原文脱敏留报告 → 修后同脚本转绿）

统一验证脚本：`/tmp/lane-integrate-bridge-batch-e-20261218/verify-batch-e.sh <repo>`，执行：

```bash
go test ./internal/relay ./internal/bridgedb ./internal/infra2accept ./internal/lanelledger \
  ./internal/lanequeue ./internal/dash ./internal/telemetry ./internal/sysprobe ./internal/client ./internal/server -count=1
```

### 修前：infra1 冲突态（临时 worktree `b09767e` + merge `3accdd6 --no-commit`）

```text
Auto-merging internal/relay/relay.go
CONFLICT (content): Merge conflict in internal/relay/relay.go
Automatic merge failed; fix conflicts and then commit the result.
MERGE_RC=1
# github.com/stickland1101/bridge/internal/relay [github.com/stickland1101/bridge/internal/relay.test]
internal/relay/relay.go:378:1: syntax error: unexpected <<, expected field name or embedded type
internal/relay/relay.go:382:1: syntax error: unexpected ==, expected field name or embedded type
internal/relay/relay.go:386:1: syntax error: unexpected >>, expected field name or embedded type
internal/relay/relay.go:1632:1: syntax error: unexpected <<, expected expression
FAIL github.com/stickland1101/bridge/internal/relay [build failed]
FAIL github.com/stickland1101/bridge/internal/dash [build failed]
VERIFY_RC=1
```

### 修前：infra2 冲突态（临时 worktree `2ca4ac6` + merge `8d6a560 --no-commit`）

```text
CONFLICT (content): Merge conflict in docs/bridge-unified-db-design.md
CONFLICT (content): Merge conflict in internal/bridgedb/schema.go
CONFLICT (content): Merge conflict in internal/bridgedb/store.go
Automatic merge failed; fix conflicts and then commit the result.
MERGE_RC=1
internal/bridgedb/schema.go:697:1: syntax error: non-declaration statement outside function body
internal/bridgedb/schema.go:729:1: syntax error: non-declaration statement outside function body
FAIL github.com/stickland1101/bridge/internal/bridgedb [build failed]
FAIL github.com/stickland1101/bridge/internal/infra2accept [build failed]
FAIL github.com/stickland1101/bridge/internal/lanelledger [build failed]
FAIL github.com/stickland1101/bridge/internal/lanequeue [build failed]
FAIL github.com/stickland1101/bridge/internal/dash [build failed]
VERIFY_RC=1
```

### 修后：同一脚本在当前集成树（`5666b92`）转绿

```text
VERIFY_RC=0
ok github.com/stickland1101/bridge/internal/relay 2.447s
ok github.com/stickland1101/bridge/internal/bridgedb 5.382s
ok github.com/stickland1101/bridge/internal/infra2accept 0.228s
ok github.com/stickland1101/bridge/internal/lanelledger 1.421s
ok github.com/stickland1101/bridge/internal/lanequeue 19.281s
ok github.com/stickland1101/bridge/internal/dash 16.591s
ok github.com/stickland1101/bridge/internal/telemetry 0.009s
ok github.com/stickland1101/bridge/internal/sysprobe 0.029s
ok github.com/stickland1101/bridge/internal/client 3.923s
ok github.com/stickland1101/bridge/internal/server 29.928s
```

补充 PASS_TO_PASS：`go test ./internal/credbroker ./internal/relay -count=1` → `credbroker 135.871s`、`relay 2.554s` 全 ok。

## 冒烟（2026-12-18 用户令，真实构建/启动/接口调用）

所有临时端口、临时 DB、临时 HOME 均在 `/tmp/lane-integrate-bridge-batch-e-20261218/smoke/`，不触碰生产配置/真实凭据。

### 1. 构建 & CLI 真执行（bridge 二进制）

```bash
$ go build -o $SM/bridge ./cmd/bridge                  # BUILD_BRIDGE_RC=0
$ go build -o $SM/cred-broker ./cmd/cred-broker        # BUILD_CRED_BROKER_RC=0
$ $SM/bridge --version                                 # "bridge dev", VERSION_RC=0
$ $SM/bridge --help                                    # HELP_RC=0
$ $SM/bridge db migrate -db $SM/bridge.db -json        # DB_MIGRATE_RC=0
  {"health":{"status":"ok","schema_version":8,"binary_schema_version":8,...},"ok":true}
$ $SM/bridge db health -db $SM/bridge.db -json         # DB_HEALTH_RC=0
  schema_version=8, status=ok
$ $SM/bridge lane-ledger register -db $SM/bridge.db -lane-id smoke-lane -state running \
  -external-id smoke-ext -branch smoke/branch -marker SMOKE-DONE -model smoke-model \
  -task-class smoke -ticket-id smoke-ticket -json      # LL_REGISTER_RC=0
$ $SM/bridge lane-ledger show smoke-lane -db $SM/bridge.db -json   # LL_SHOW_RC=0
$ $SM/bridge lane-ledger list -db $SM/bridge.db -lane-id smoke-lane -json  # LL_LIST_RC=0
$ $SM/bridge laneq enqueue -db $SM/laneq.db -ledger $SM/dispatch-ledger.jsonl \
  -dispatch-id smoke-d-1 -agent pi -dir $SM -prompt 'smoke task' -lane-id smoke-lane -json
  # LQ_ENQUEUE_RC=0, depth=1, ticket lq-20261217-ed7453f482dcedfc
$ $SM/bridge laneq list -db $SM/laneq.db -json         # LQ_LIST_RC=0, queued=1
```

### 2. cred-broker 真启动（含 infra1 lease-bootstrap）

临时配置 `lease_bootstrap:true, entries:[]`，数据面 loopback 临时端口、admin unix socket：

```bash
$ $SM/cred-broker -config $SM/conf/cred-broker.json &   # 日志: lease-bootstrap issuance enabled (admin socket only)
$ curl http://127.0.0.1:<CRED_PORT>/healthz             # HTTP=200 {"ok":true}
$ curl --unix-socket $SM/cred-admin.sock http://localhost/healthz   # HTTP=200 {"ok":true}
$ curl --unix-socket $SM/cred-admin2.sock -X POST -H 'Content-Type: application/json' \
  -d '{}' http://localhost/v1/lease/bootstrap           # HTTP=400
  {"code":"bad-request","entry":"","hint":"cred-lease: lease binding is required",...}
kill -TERM <pid>; wait                                  # CRED_STOP_RC=0
```

### 3. relay 真启动探活与空载语义

```bash
$ RELAY_TOKEN=smoke-secret-0123456789abcdef $SM/bridge relay \
  -listen 127.0.0.1:<RELAY_PORT> -backend smoke=127.0.0.1:<BACKEND_PORT> -token-env RELAY_TOKEN &
  # 日志: relay backend smoke -> ... / relay register listening on ...
$ curl http://127.0.0.1:<RELAY_PORT>/v1/health
  # HTTP=200 {"agents":0,"enabled":true,"ok":true,"role":"relay"}
$ curl http://127.0.0.1:<RELAY_PORT>/v1/stats
  # HTTP=200 {"ok":true,...,"backends":["smoke"],"stream_drops":{"total":0},...}
$ curl http://127.0.0.1:<BACKEND_PORT>/
  # HTTP=503（空载即拒绝；日志: BACKEND smoke 空载，拒绝连接）
kill -TERM <pid>; wait                                  # RELAY_STOP_RC=0
```

### 4. dash 真启动 + 关键页/API handler 真调用

```bash
$ HOME=$SM/home $SM/bridge dash -listen 127.0.0.1:<DASH_PORT> \
  -config $SM/conf/backends.json -interval 1 -procs 0 \
  -state $SM/state/dash-state.json -queue-state $SM/state/queue.json \
  -events-file $SM/state/events.jsonl -tasks $SM/state/tasks.jsonl \
  -lane-queue $SM/laneq.db -bridge-db $SM/bridge.db -lane-ledger-db $SM/bridge.db \
  -executor-telemetry-db $SM/bridge.db -admin-file "" -audit-file $SM/state/audit.jsonl \
  -logs-file "" -placement "" -sched "" -leases "" -colab-lease "" -kaggle-lease "" \
  -modelscope-lease "" -modelscope-cn-lease "" -colab-control "" -colab-health "" \
  -relay-control "" -relay-status "" -executors "" -executor-dead "" -proxy-status "" \
  -agents=false -enroll-store "" -device-state "" -snapshot-state-dir $SM/state \
  -provider-status-dir $SM/state/provider-status &
$ curl http://127.0.0.1:<DASH_PORT>/
  # HTTP=200 bytes=247289, <title>bridge · 后端面板</title>
$ curl 'http://127.0.0.1:<DASH_PORT>/api/state?full=1'        # HTTP=200 bytes=19503 {"ts":...,"rev":1,...}
$ curl http://127.0.0.1:<DASH_PORT>/api/lane-ledger           # HTTP=200 bytes=656, contains smoke-lane
$ curl 'http://127.0.0.1:<DASH_PORT>/api/lane-ledger/lanes?state=running'  # HTTP=200 bytes=475
$ curl http://127.0.0.1:<DASH_PORT>/api/dash/health-ledger    # HTTP=200 {"backends":{},"fresh_s":90,...,"ok":true}
$ curl http://127.0.0.1:<DASH_PORT>/api/dash/probe-stats      # HTTP=200 {"enabled":true,"round":1,...}
kill -TERM <pid>; wait                                        # DASH_STOP_RC=0
```

- 日志关键行：`bridge dash 已启动: http://127.0.0.1:<DASH_PORT>/ ... 认证 关闭（仅回环）`；`Lane 队列: $SM/laneq.db`；`日志源: 8 配置 · 0 自动发现`。

## 推送与结算

- 已 push 仅本集成支：`fix/integrate-bridge-batch-e-20261218`（首次 checkpoint `5666b92`；本报告提交后再推一次最终头）。
- 未推 `beta`/`main`，未 force，未删源支，未部署/重启生产。
- 最终结算行见 lane 结算回执。

## 新问题

- 首次跑全量组合验证时，`internal/relay` 的 `TestStreamDropTunnelClosedPerStream` 出现 1 次等待 `class=tunnel-closed` 2 条日志超时（3.3s）；该测试随后单测重跑 5/5 PASS，全量验证同脚本重跑 RC=0。属既有时间敏感测试在并行编译/测试负载下的偶发 flake，非确定性集成回归。
- 无其他新增阻断性集成问题；infra1/infra2 冲突与 V5 migration 编号冲突已按上述语义解决并留证。
