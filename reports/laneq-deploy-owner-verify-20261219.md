# laneq 路4 deploy-owner 核验与 shadow 切流前置（2026-12-19）

分支：`fix/laneq-deploy-owner-verify-20261219`
Marker：`LANEQ-DEPLOY-OWNER-VERIFY-DONE`
Repo：`bridge`
基线：`origin/beta` = `65737f2`（任务给定）；核验时远端 beta 已前进到 `432c671`，但
`65737f2..432c671` 只含报告/文档提交，`cmd/bridge/laneq*.go`、`internal/lanequeue`、
`internal/laneqsink`、`deploy/{docker,systemd}`、laneq 冒烟脚本均无 diff，故不重定基线。
本支 checkpoint：`95040d9`（已推送）。

## 1. 结论（先看）

| 事项 | 结论 |
|---|---|
| 常驻 `laneq serve` wiring（compose/systemd/entrypoint/Dockerfile） | **PASS**：代码与静态 wiring 齐全，owner 冒烟真跑通过 |
| 健康端点契约（serve/sink `/healthz` + healthcheck） | **PASS**：真跑通过，`healthcheck-laneq: OK` |
| 单实例（同一队列 DB） | **PASS**：第二个 serve 被 `.serve.lock` 拒绝，`rc=2` |
| pause / resume 回滚 | **PASS**：pause 后新票保持 queued、零新派发；resume 后恢复 |
| `c67b2d2` 缺库空态是否在 beta | **PASS**：是 `65737f2` 祖先；dash 缺库空态测试通过 |
| shadow 双跑切流前置（keeper 备票≥6 / 双派零 / 补位≤1min） | **NO-GO**：验收脚本已建，当前无真实运行数据，先失败 `rc=2` |
| 小缺口修复 | 已修：canary 文档/env 示例缺 shadow 隔离三路径；补回归测试 |

**总判定：常驻 wiring 可判 GO；shadow 双跑切流为 NO-GO。** 不部署、不启用 serve
生产、不推 main（本报告只写分支）。

## 2. 落点与隔离

- hostname：核验期间多次会话迁移，实际执行主机为 12 位 hex（如
  `d487938ae0ea`），按固定段要求同时正面核实 `/work` 存在且目标 checkout 为
  git worktree；不单以主机名判定沙箱。
- 隔离目录：`/work/bridge-laneq-verify-<唯一后缀>`；会话 tmp：
  `/tmp/lane-laneq-verify-<同一后缀>/`。磁盘 `df -Pk /work` 可用约
  `1.09e8 KB`（>20GiB）。
- clone 走 `/work/bridge` 已有 broker `insteadOf` rewrite + credential helper；
  未匿名直连 GitHub 私仓，凭据值未入日志。注意 broker URL 需带 `.git`
  后缀（不带时返回 400）。
- 迁移说明：两次网关/会话迁移导致隔离 checkout 被新沙箱重置，已推送的
  `95040d9` 从 broker 重新 checkout 后继续；无代码丢失。

## 3. 祖先与 beta 状态自核

```
c67b2d2 (missing-db empty state) is ancestor of 65737f2: YES
65737f2 is ancestor of origin/beta 432c671: YES
laneq-path diff 65737f2..432c671: (empty)
```

`git ls-remote` 自核（2026-12-19）：

```
432c671a2573a3d6371c01b816ec3f4eda33c918  refs/heads/beta
95040d9462f519a1e3aa0d536257c4de8043ab79  refs/heads/fix/laneq-deploy-owner-verify-20261219
7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a  refs/heads/main
```

## 4. 缺口表

| # | 项 | beta 现状 | 缺口 / 证据 | 处置 |
|---|---|---|---|---|
| 1 | systemd owner 常驻 | `bridge-laneq-owner.service`：`laneq serve`，`Restart=always`，`After/Wants` sink，`EnvironmentFile=/etc/bridge/laneq.env` | 无 | 通过 |
| 2 | compose owner | profile `laneq`，默认不随 `up -d` 启动；`restart: unless-stopped`，`network_mode: host`，loopback-only，`read_only`，`cap_drop ALL`，256m | 无 | 通过 |
| 3 | entrypoint fail-closed | 0600/0400 env 文件按 `KEY=VALUE` 解析（非 source）；real 需 allow flag + `CODEG_TOKEN`；shadow 强制隔离 | 无 | 通过 |
| 4 | 健康 | serve `/healthz`：`ok/role=laneq-serve/paused/loop_started/degraded/consecutive_errors`；sink：`detail/mode/paused`；healthcheck 校验 shadow JSON | 无 | 通过（真冒烟） |
| 5 | 单实例 | `<queue>.serve.lock` + `fslock.TryLock` | 无 | 通过（真冒烟） |
| 6 | pause 回滚 | pause 后只停新派发，sink 保持健康；resume 恢复 | 无 | 通过（真冒烟） |
| 7 | `c67b2d2` 缺库空态 | 在 beta | 无 | 通过 |
| 8 | shadow 切流验收 | 本支新增 `scripts/laneq-cutover-preflight.sh` | 无真实 keeper 备票/双派/补位数据 | **NO-GO** |
| 9 | canary 隔离文档 | 示例原先只写 token + mode，未写 guard 必需的三条隔离路径 | 照文档启动会被 guard 拒绝 | **本支已修** |
| 10 | `run-control-compose.sh` 自动启用 profile | 仅按 env 文件权限 0600/0400 判断 | 文件缺隔离键时容器会 crash-loop | 报告入账，不硬改 |
| 11 | pause 时 healthcheck | healthcheck 要求 serve `paused=false` | 人工 pause 演练期间容器显示 unhealthy（compose 不自动重启） | 报告入账，不硬改 |
| 12 | 真实运行环境 | 沙箱无 docker daemon、无 sqlite3 CLI、无生产 systemd/laneq.env/backends.json | 容器与生产路径只能静态验证 | 标 UNKNOWN |

## 5. 小缺口修复（本支）

问题：G1 shadow 隔离 guard 已合入后，`laneq serve` 在 shadow 模式下要求显式
`BRIDGE_LANE_QUEUE` / `BRIDGE_DISPATCH_LEDGER` / `BRIDGE_LANE_SINK_LEDGER`，但
canary 文档和两个 env 示例只让操作者写 token + mode。照文档启动会在 entrypoint
被 fail-closed 拒绝。

修复（提交 `95040d9`）：

- `deploy/docker/laneq.env.example`：补三条隔离路径（容器内 `/tmp/laneq-shadow/...`），
  并注明 `BRIDGE_DB` 如启用也须隔离。
- `deploy/systemd/laneq.env.example`：补宿主隔离路径
  `/home/collin/.local/state/laneq-shadow/...`。
- `deploy/docker/README.control-compose.md`：canary 命令补三条 export，并补切流闸门用法。
- `deploy/docker/control.env.example`：注明缺隔离键会被 guard 拒绝。
- `deploy/test_laneq_deploy_owner.py`：新增
  `test_env_examples_document_shadow_isolation`，锁定三个示例都含三条键。

## 6. shadow 切流前置闸门

脚本：`scripts/laneq-cutover-preflight.sh`（只读；不建 DB、不启动服务）。

输入：`BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER`；可选
`LANEQ_CUTOVER_MIN_BACKUP`（默认 6）、`LANEQ_CUTOVER_REFILL_LIMIT_MS`
（默认 60000）。

口径：

- `keeper_backup_tickets`：`备票` = state=queued、未过期、依赖就绪的票（`>=6`）。
- `double_dispatch_zero`：dispatch ledger 中同一 `dispatch_id` 在终结行前出现
  第二个 `started`，或 `accepted` 的 `external_id` 变化，均为违规（`=0`）。
- `refill_within_1min`：`last_refill_at_ms - refill_requested_at_ms <= 60000`，
  且 `refill_pending=1` 的等待不得超过 60000ms。

先失败（当前无运行数据）：

```
PASS    gate0                      host=d487938ae0ea root=/work/bridge-laneq-verify-... avail_work_kb=... (>=20971520)
UNKNOWN keeper_backup_tickets      BRIDGE_LANE_QUEUE is not set
UNKNOWN refill_within_1min         BRIDGE_LANE_QUEUE is not set
UNKNOWN double_dispatch_zero       BRIDGE_DISPATCH_LEDGER is not set

SUMMARY pass=1 fail=0 unknown=3
DECISION: NO-GO (fail=0 unknown=3)
rc=2
```

脚本自测（合成 fixture，仅验证脚本红/绿逻辑，**不是**生产证据）：

- 绿：6 张 ready queued 票 + 无重复 ledger + refill 30s →
  `SUMMARY pass=4 fail=0 unknown=0`，`DECISION: GO`，`rc=0`。
- 负向：备票阈值 7、refill 90s、ledger 两条连续 `started` →
  `SUMMARY pass=1 fail=3 unknown=0`，`DECISION: NO-GO`，`rc=1`，原文含
  `cutover-02 second started while seq=4 open (line 4)`。

**切流判定：NO-GO。** 需在真实 shadow 双跑环境填入 `BRIDGE_LANE_QUEUE` /
`BRIDGE_DISPATCH_LEDGER` 并取得三项 PASS 后再评审。

## 7. 冒烟

### 7.1 构建与回归

```
$ go build -o $TMP/bridge ./cmd/bridge
build rc=0

$ go test ./internal/lanequeue ./internal/laneqsink ./cmd/bridge ./internal/dispatch -count=1
ok  internal/lanequeue  17.471s
ok  internal/laneqsink  0.912s
ok  cmd/bridge         40.273s
ok  internal/dispatch  0.067s
rc=0

$ go test ./internal/dash -run 'TestUnifiedDashSourcesObservedAndMissingNoData|TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation' -count=1 -v
--- PASS: TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation (0.01s)
--- PASS: TestUnifiedDashSourcesObservedAndMissingNoData (0.07s)
PASS
```

### 7.2 模块：deploy owner 回归测试

命令：`python3 deploy/test_laneq_deploy_owner.py`

```
Ran 11 tests in 3.308s
OK
rc=0
```

### 7.3 模块：真 laneq sink/serve/pause（owner 冒烟）

命令：`TMPDIR=$TMP BRIDGE_BIN=$TMP/bridge bash scripts/laneq-deploy-owner-smoke.sh`

```
--- sink /healthz ---
{"detail":"ok mode=shadow","mode":"shadow","paused":false}
--- serve /healthz (initial) ---
{...,"loop_started":true,"ok":true,"paused":false,"role":"laneq-serve",...}
healthcheck-laneq: OK
--- pause owner ---
pause: paused=true reason=smoke pause rollback
paused: True ticks: 3 ok: True
--- enqueue smoke-2 while paused; expect no new shadow dispatch ---
paused: smoke-2 state=queued sink_records=0
--- resume rollback; expect smoke-2 shadow dispatch ---
resume: paused=false reason=-
--- SIGTERM entrypoint; expect clean exit and no surviving children ---
entrypoint rc=0 children_stopped=yes ports_closed=yes shutdown_markers=owner,serve,sink
{"seq": 1, "dispatch_id": "smoke-1", "mode": "shadow", "outcome": "shadow", "http_status": 200, "lock_result": "acquired"}
{"seq": 2, "dispatch_id": "smoke-2", "mode": "shadow", "outcome": "shadow", "http_status": 200, "lock_result": "acquired"}
SMOKE_OK
```

### 7.4 模块：serve 起停 / 单实例 / pause / 健康

命令：真 `$TMP/bridge laneq serve`（隔离 DB/ledger、假 backend、`-health-listen`），
另起第二个 serve，再 pause/enqueue/resume，最后 SIGTERM。

```
--- serve #1 health (pid=141034) ---
{"consecutive_errors":0,"degraded":false,"loop_started":true,"ok":true,"paused":false,"pid":141034,"role":"laneq-serve",...}
--- serve #2 same db: expect single-instance refusal ---
rc=2
bridge laneq serve: 已有进程持有单实例锁 .../serve-smoke2/queue.db.serve.lock
--- pause + enqueue: expect queued, no dispatch ---
pause: paused=true reason=serve smoke pause
health: {'ok': True, 'role': 'laneq-serve', 'paused': True, 'loop_started': True, 'ticks': 1}
tickets: [('serve-smoke-1', 'queued')]
--- resume ---
resume: paused=false reason=-
health: {'ok': True, 'role': 'laneq-serve', 'paused': False, 'loop_started': True, 'ticks': 5}
--- SIGTERM serve: expect rc=0 and closed port ---
serve rc=0
2026-12-19T01:21:53Z laneq serve: shutdown reason=shutdown
port closed
SERVE_SMOKE_OK
```

### 7.5 模块：shadow 只读 preflight

命令：`bash scripts/laneq-shadow-preflight-acceptance.sh`

```
SUMMARY pass=23 fail=0 unknown=6
rc=2
```

6 个 UNKNOWN 均为运行环境缺失（laneq.env、backends.json、state dir、部署管理器、
serve/sink 健康端点不可达）；无 FAIL。`source.deploy_owner_tests count=11`、
`source.missing_db_empty_state`、`source.shadow_queue_isolation_guard` 等均 PASS。

## 8. 新问题

1. **canary 文档/env 示例缺 shadow 隔离三路径**（已在本支修）：照原文启动会被
   G1 guard/entrypoint 拒绝。回归测试已锁定。
2. **`run-control-compose.sh` 只看 env 文件权限就自动带 `--profile laneq`**：
   文件缺 `BRIDGE_LANE_QUEUE` 等键时，全栈部署后 owner 会 crash-loop。建议在启用
   profile 前 grep 必需键并 fail-closed；本支未改（涉及部署脚本，需 docker 冒烟）。
3. **pause 时 healthcheck 必然 unhealthy**：healthcheck 要求 serve
   `paused=false`；compose 不会自动重启，但若外层编排器按 unhealthy 重启，
   pause 演练会被打断。建议区分“paused 是合法人工状态”或文档明确禁止 autoheal。
4. **本沙箱无法验证真实常驻服务**：无 docker daemon、无生产 systemd/laneq.env/
   backends.json；容器与生产路径只能静态验证，已标 UNKNOWN，不写成 PASS。
5. **会话迁移**：执行中两次因网关/租约迁移丢失隔离 checkout；均从已推送分支
   重建，无代码丢失。broker clone URL 需带 `.git`，否则 400。

LANEQ-DEPLOY-OWNER-VERIFY-DONE
