# MERGE-BRIDGE-EX-DONE

- Lane: `fix/merge-bridge-batch-ex-20261221`
- Marker: `MERGE-BRIDGE-EX-DONE`
- Date: 2026-12-21 (UTC)
- Repo: `bridge` (`stickland1101/bridge.git`)

## 1. Gate 0 / 环境

| Item | Evidence | Result |
|---|---|---|
| hostname | `84f52a99a893`（12 位 hex；不是 `hcss-ecs-47d5`，12hex 本身不作为沙箱证据） | 继续核对 /work |
| `/work` | 存在；目标仓 checkout `/work/bridge` 存在 | PASS |
| disk | `df -h /work` → `108G size / 106G avail` | PASS (>20G) |
| 隔离 worktree | source `/tmp/<suffix>/src`；merge `/tmp/<suffix>/bridge`（唯一后缀 `merge-bridge-batch-ex-20261221-20261220-235511-11780`） | PASS |
| 会话临时目录 | `/tmp/merge-bridge-batch-ex-20261221-20261220-235511-11780` | PASS |
| broker rewrite | `url.https://code.stickland.top/.../github/.insteadOf https://github.com/` 与 `git@github.com:` 已存在；origin 即 broker URL；未匿名克隆私仓，未打印凭据 | PASS |

## 2. Pre-merge 核对（ls-remote + ancestry + head/smoke/conflict）

合并前 `git ls-remote --heads origin`：

| 分支 | 远端 head | 任务给定 | ancestry | 动作 |
|---|---|---|---|---|
| `beta` | `b9643e27af09` | - | - | 合并基线 |
| `fix/dash-relay-pool-measure-20261221` | `19a78f1655d9` | lane7352 settled | merge-base `f71f9ec`；beta...dash = 2297 behind / 2 ahead（beta 不是祖先） | 合并 |
| `fix/merge-bridge-batch-ew-20261221` | `9eeacd0de227` | report branch attached | beta...ew = 0 behind / 1 ahead（纯报告 +122） | 合并 |
| `fix/spawn-probe-transient-main-20261221` | -（当前 ls-remote 无此 head） | **禁止合并**（lane7361，main-target） | - | **未合并** |
| 7362 colab403 | - | in flight，**禁止合并** | - | **未合并** |

- conflict dry-run：`git merge-tree --write-tree --name-only origin/beta origin/fix/dash-relay-pool-measure-20261221`
  → rc=1，冲突 `internal/dash/session_reconcile_test.go`、`internal/dashcollect/collect.go`；
  `... origin/fix/merge-bridge-batch-ew-20261221` → rc=0，无冲突。
- pre-merge smoke check：source 分支 head `19a78f1` 在隔离 worktree 中
  `env -u BRIDGE_SESSION_TMP go test ./internal/dash ./internal/dashcollect ./internal/sched -count=1` → `rc=0`
  （`ok` ×3）。source 报告含真实进程冒烟节，并记录全量套件在 `BRIDGE_SESSION_TMP` 已设置时有一个环境敏感
  既有失败 `cmd/acp-remote TestEnvPairsForSessionTmpFallback`（unset 后 rc=0）；本批未重跑全量套件。
  EW 为纯报告分支，无代码修改故无冒烟。

## 3. 合并（隔离 worktree 内，`--no-ff`）

基线 `beta` = `b9643e2`：

```text
2529fb8 Merge branch 'fix/dash-relay-pool-measure-20261221' into beta
15904f6 Merge branch 'fix/merge-bridge-batch-ew-20261221' into beta
```

冲突处理（保留 beta 的新结构，移植 source 的语义改动）：

- `internal/dashcollect/collect.go`：保留 beta 的 `publishDashSnapshot` / owner-socket 重试 / 直写锁结构；
  移植 source 的 `DomainResult.LiveRows`、`liveLeaseRows()`、`leaseDomainResult()`，在 `applyDashSync`
  中用 `snap.Leases` 计算 live 子集，生命周期历史行不再当作 live。
- `internal/dash/session_reconcile_test.go`：两个新增测试都保留
  （`TestSessionReconciliationAggregateAgeUsesOldestSource` + `TestSessionReconciliationRelayByPool`）。

冲突解决后 `env -u BRIDGE_SESSION_TMP go test ./internal/dash ./internal/dashcollect ./internal/sched -count=1`
→ `rc=0`（`ok` ×3），无残留冲突标记，`gofmt -l` 无输出。

## 4. Push beta（一次）

推前 `ls-remote` beta 仍为 `b9643e27af09`：

```text
$ git push origin HEAD:beta
   b9643e2..15904f6  HEAD -> beta
push_rc=0
```

推后 `ls-remote` beta = `15904f6dd4b81cd323fbf654aa35b9c9cbd5ee8b`。未推 `main`，只推了这一次 beta。

## 5. Post-merge smoke（真实运行 `cmd/bridge`，rc）

- **修改模块**：`internal/dashcollect`（lease live/lifecycle 分离）、`internal/dash`（relay by_pool、lease reconcile live_rows）、`internal/sched`。
- **性质**：真实二进制 `go build -o $BIN ./cmd/bridge`（build_rc=0），真实 SQLite 写入/读取 + 真实 HTTP 监听；
  不是 unit/build-only。
- **附加编译**：`go build ./cmd/... ./internal/...` → `rc=0`。

`$SUF=merge-bridge-batch-ex-20261221-20261220-235511-11780`，`$W=/tmp/$SUF/smoke`，
`$BIN=/tmp/$SUF/bin/bridge`，全部命令 `env -u BRIDGE_SESSION_TMP HOME=$W/home`：

1) 真实 `collect-dash`（真实 unified SQLite）：

```bash
$BIN db collect-dash -once -json -db $W/bridge.db -backends $W/backends.json \
  -leases $W/leases.json -colab-lease $W/colab-lease.json -kaggle-lease $W/kaggle-lease.json \
  -modelscope-lease $W/modelscope-lease.json -modelscope-ai-lease $W/modelscope-ai-lease.json \
  -sessions $W/sessions.jsonl -relay-status $W/relay-status.json
# rc=0
# "leases": {"present": true, "rows": 1, "live_rows": 1, ...}
# "telemetry": {"present": true, "rows": 6}
```

2) 真实 `dash` 进程 + 真实 HTTP：

```bash
$BIN dash -listen 127.0.0.1:44124 -interval 1 -history 5 -procs 0 -agents=false \
  -config $W/backends.json -leases $W/leases.json -colab-lease $W/colab-lease.json \
  -kaggle-lease $W/kaggle-lease.json -modelscope-lease $W/modelscope-lease.json \
  -modelscope-ai-lease $W/modelscope-ai-lease.json -events-file $W/sessions.jsonl \
  -bridge-db $W/bridge.db -legacy-sqlite-reads -relay-status $W/relay-status.json \
  -relay-control $W/relay-control.json -sched $W/sched.json -state $W/state/history2.jsonl \
  -tasks "" -queue-state ""
curl -fsS "http://127.0.0.1:44124/api/state?full=1" -o $W/state2.json   # HTTP 200, curl_rc=0
```

断言（真实返回 JSON）：

```text
relay_agents: count=4 by_pool={"colab":2,"modelscope":0} unattributed=2   # 跨池组不猜拆
lease_reconcile[pools][colab]: legacy_rows=5 db_rows=1 live_rows=1      # live 与生命周期分离
```

`dash` 在 curl 后终止，退出码 0。注意：启动后 <1s 的首次请求可能拿到尚未填充
`session_reconcile` 的快照；等待 3s 后同一请求包含完整对账字段（观察，非失败）。

## 6. 删除 merged sources（列 403）

```text
git push origin --delete fix/dash-relay-pool-measure-20261221  -> - [deleted]  delete_rc=0
git push origin --delete fix/merge-bridge-batch-ew-20261221     -> - [deleted]  delete_rc=0
```

无 403；删后 `ls-remote` 已无这两个 ref。未删除/未触碰 `fix/spawn-probe-transient-main-20261221`（7361）
与 7362 colab403。

## 7. 新问题 / 观察（record only）

1. 起点 `lane_notify` 时 codeg-mcp 连接 502 Bad Gateway；稍后重试成功（milestone 已入 inbox）。
   属外部 MCP 瞬断，不是本批代码问题。
2. `go build ./...` 失败：`scripts/acceptance/zombie-freeze-20261221` 中
   `attach_revive_test.go` 是 `package server`、`pump_no_progress_test.go` 是 `package sessionclient`。
   该目录在 `origin/beta` 已存在，属既有问题，与本批无关；`go build ./cmd/... ./internal/...` rc=0。
3. 本批只跑了修改模块的 `go test`，未重跑全量 `go test ./...`（source 报告记录的
   `TestEnvPairsForSessionTmpFallback` 环境敏感失败为既有问题）。
4. smoke fixture 的 relay group 未带 `updated`，故 relay source 显示 `stale=true`；
   计数/by_pool 断言不受影响，属 fixture 现象。

## 8. Settlement

- branch@head：`fix/merge-bridge-batch-ex-20261221@本报告提交（远端 head 见推送输出）`（本报告提交，已推送）。
- beta head：`15904f6dd4b81cd323fbf654aa35b9c9cbd5ee8b`（`b9643e2..15904f6`，已推送一次）。
- merged sources：`fix/dash-relay-pool-measure-20261221`、`fix/merge-bridge-batch-ew-20261221`（已删除）。
- 未触碰 `fix/spawn-probe-transient-main-20261221`（lane7361）与 7362 colab403。

`MERGE-BRIDGE-EX-DONE`
