# Bridge beta 合批 P

- Lane：`fix/merge-bridge-batch-p-20261218`
- Marker：`MERGE-BRIDGE-BATCH-P-DONE`
- 目标：基于 `beta=c46b0ce` 顺序语义合入三个指定分支；仅对远端 `beta` 做普通 push（不 force、不推 `main`）。合入完成后先验证 `beta` 新头，再删除三支源分支；删除遇 403 则如实回报，不扩大权限。未部署、未做回测声明。

## Gate0 与隔离克隆

- 当前主机 `hostname=25617ab8bd82`（12 位 hex 不单独作为沙箱证据）；已正面核实 `/work/bridge` 存在且为 git checkout，`/work` 存在；`df -h /work /tmp` 可用 `107G`（>=20G）：Gate0 PASS。
- 远端 `origin` 使用 broker 重写（未回显凭据值）；已核实 GitHub -> broker 的 `url.*.insteadOf` 与 `credential.helper` 配置存在。未使用共享 checkout。
- 隔离克隆：`/work/bridge-lane-p-7f3c9a21`；会话临时目录：`/tmp/lane-p-7f3c9a21`。未打印或落盘任何凭据值。
- 合前 `git ls-remote`：`beta=c46b0ce75927663b4f2e11351170de2f578a732d`；三支源头与任务给定一致：`52f48a7`、`a25dd64`、`6a42546`。

## 会话迁移、并发 beta 推进与恢复说明

- 上一 turn 在完成三次 merge、旧隔离环境测试/冒烟并写出本地报告提交 `4f7aaa8` 后遇到网关错误并发生会话迁移。新主机上旧隔离目录 `/work/bridge-lane-p-d31d8a83` 与 `/tmp/lane-p-d31d8a83` 已不存在，本地未推送报告提交丢失；远端 `beta` 未被推进，三支源分支也未被删除。
- 远端 checkpoint 分支 `fix/merge-bridge-batch-p-20261218` 保留完整合入结果 `bd6131adb3fe356ddccee22f5499beeeaf42188f`。已从该远端点在新隔离目录 `/work/bridge-lane-p-7f3c9a21` 恢复，并在当前主机重新实跑全部相关测试与冒烟。
- 更新远端 checkpoint 报告提交后、推送 `beta` 前再次 `git ls-remote`，发现 `beta` 已被其他 lane 并发推进到 `323f2f5a304ccfc91c70dc0b4339f05b50538ba4`（包含 `fix/pi-provider-cred-ref-20261218` 5 个提交）。普通 push 被 non-fast-forward 拒绝，未 force/覆盖远端。随后在隔离克隆 `git fetch origin beta` 并 `git merge --no-ff refs/remotes/origin/beta`，自动合入无文本冲突；对重叠的 `cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go` 做语义核对，确认同时保留本批 dispatch observability 与上游 cred:// env-only 注入/fail-closed 路径。整合 commit：`cbcd84cca4f2653331017c10b0444ba1c95d2a77`。
- 本报告记录的是最终整合 commit `cbcd84c` 之上复跑的结果，未假设旧临时目录内容仍存在；报告提交后再按 fast-forward 推 `beta`。

## 逐支合入结果

三支均使用 `git merge --no-ff` 顺序合入；无跳过支。合入期间已把 checkpoint 分支推送到 `fix/merge-bridge-batch-p-20261218`。

| 源支 | 源 SHA | 合入结果（merge commit） | 冲突与语义处理 |
|---|---|---|---|
| `fix/silent-length-end-turn-20261218` | `52f48a7396f44f800e7e127d0809660bf98a06e5` | `ddd09db5938adf759db62c463ce6b6447269d730` | 无内容冲突。首次 merge 因隔离克隆未设 git 身份返回 rc=128；仅在该克隆内设置 `user.name=pi-lane` / `user.email=pi-lane@local` 后重试成功，保留全部 P0 改动（sessionclient/sessionfile/laneinbox 与 patched pi-acp dist） |
| `fix/dash-unified-db-sources-20261218` | `a25dd64d3f46b295d153615cb7b170df9a4c2bb0` | `45f754b13e5205d98e7597657a22b5c0bc95816a` | `internal/dash/data_envelope.go` 冲突：保留 beta 既有 `lane_queue` no-data/空态注释与既有视图逻辑，同时接入源支统一源分支 `if unifiedLane { domainEnvelope(...) } else { ...既有 beta 视图逻辑... }`；gofmt 后提交。同步带入 `6c12d88`（bridgedb 快照/watermark/unified lane view） |
| `fix/dispatch-observability-e-20261218` | `6a425469d991a51b031a757e499f9e139cb0af2b` | `bd6131adb3fe356ddccee22f5499beeeaf42188f` | 自动合入成功，无冲突。包含 `cmd/acp-remote/main.go`、结构化 decision log、报告与 acceptance 脚本，并带入前置提交 `ecea61d`、`1ce8d17` |
| 并发前进后的远端 `beta`（整合基线） | `323f2f5a304ccfc91c70dc0b4339f05b50538ba4` | `cbcd84cca4f2653331017c10b0444ba1c95d2a77` | 自动合入成功，无冲突；重叠文件为 `cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go`，语义核对确认双方功能并存；包含 `fix/pi-provider-cred-ref-20261218`（新增 `internal/piauth/credref.go` 等） |

相对合前 `beta=c46b0ce` 的最终代码差：`40 files changed, 4858 insertions(+), 98 deletions(-)`（包含并发合入的 cred-ref lane）。三支本批源支自身合入代码差为 `24 files changed, 3672 insertions(+), 46 deletions(-)`。最终整合代码头（报告更新提交之前）为 `cbcd84cca4f2653331017c10b0444ba1c95d2a77`。

## 相关测试

在最终整合 commit `cbcd84c`（合并 `origin/beta=323f2f5` 后）于当前隔离克隆实跑，全部 PASS、`go_test_post_sync_rc=0`：

```
$ go test ./cmd/acp-remote ./cmd/bridge ./internal/dash ./internal/piauth ./internal/agents ./internal/credbroker ./internal/bridgedb ./internal/lanequeue ./internal/sessionclient ./internal/sessionfile ./internal/laneinbox ./internal/a2aacp ./internal/tasklog
ok  	github.com/stickland1101/bridge/cmd/acp-remote	84.231s
ok  	github.com/stickland1101/bridge/cmd/bridge	37.144s
ok  	github.com/stickland1101/bridge/internal/dash	13.606s
ok  	github.com/stickland1101/bridge/internal/piauth	0.087s
ok  	github.com/stickland1101/bridge/internal/agents	0.054s
ok  	github.com/stickland1101/bridge/internal/credbroker	45.057s
ok  	github.com/stickland1101/bridge/internal/bridgedb	(cached)
ok  	github.com/stickland1101/bridge/internal/lanequeue	(cached)
ok  	github.com/stickland1101/bridge/internal/sessionclient	(cached)
ok  	github.com/stickland1101/bridge/internal/sessionfile	(cached)
ok  	github.com/stickland1101/bridge/internal/laneinbox	(cached)
ok  	github.com/stickland1101/bridge/internal/a2aacp	(cached)
ok  	github.com/stickland1101/bridge/internal/tasklog	(cached)
```

同步前在恢复出的 checkpoint 上也已实跑通过全部相关包（首轮合并命令在工具 300s 外层超时前返回前 8 包 PASS，`cmd/acp-remote` 83.680s 与 `cmd/bridge` 35.978s 随后分别重跑通过）；以上为合并并发 `beta` 后的最终复跑。

## 冒烟

以下均为最终整合 commit `cbcd84c` 之上、当前主机隔离目录 `/tmp/lane-p-7f3c9a21/` 中复跑的结果；未触碰共享状态，未打印凭据。

### P0：`internal/sessionclient` + `internal/sessionfile` + `internal/laneinbox`

- 方式：在隔离克隆临时创建 `.smoke-p0/main.go`，实际调用 `sessionfile.ReadTailAssistantFile`、`sessionclient.NewTurnRetrier`、`SetLocalCwd`、`SetOnSilentLengthBlocked` 与 `laneinbox.NotifyBlocked`；读取真实 `silent-length-a.jsonl` fixture，走两次静默 `length` end_turn 的检测、一次自愈注入、第二次阻断与 inbox 落盘。临时 harness 运行后删除，不进入提交。
- 命令（`$ISO=/work/bridge-lane-p-7f3c9a21`、`$TMP=/tmp/lane-p-7f3c9a21`）：
  `PI_CODING_AGENT_SESSION_DIR=$TMP/smoke2-p0/sessions BRIDGE_STATE_DIR=$TMP/smoke2-p0/state FIXTURE=$ISO/internal/sessionfile/testdata/silent-length-a.jsonl go run ./.smoke-p0`
- 结果（脱敏）：`smoke2_p0_rc=0`；`tail-found=true stopReason=length output_tokens=1`；`injected id=bridge-turn-retry-1 method=session/prompt has-checkpoint=true has-no-whole-read=true`；`inbox-event path=/tmp/lane-p-7f3c9a21/smoke2-p0/state/lane-inbox/lane-p0-smoke/1-blocked-20261218T054222Z.json kind=blocked seq=1 marker=SILENT-LENGTH-END-TURN-BLOCKED`；`second-exposed error_code=silent_length_end_turn id_restored=true`；`blocked-detail=session=sess-1 streak=2 output_tokens=1 stopReason=length trace=smoke-p0`；`inbox-blocked-files=1 log_silent_length=true`。

### Dash / 统一 DB：`cmd/bridge` + `internal/bridgedb` + `internal/dash` + `internal/lanequeue`

- 构建与 CLI 命令：
  - `go build -o /tmp/lane-p-7f3c9a21/bridge ./cmd/bridge` -> `rc=0`
  - `bridge db migrate -db /tmp/lane-p-7f3c9a21/smoke2-dash/bridge.db -json` -> `migrate_rc=0`
  - `bridge db import-dash -db /tmp/lane-p-7f3c9a21/smoke2-dash/bridge.db -backends /tmp/lane-p-7f3c9a21/smoke2-dash/backends.json -sessions /tmp/lane-p-7f3c9a21/smoke2-dash/sessions.jsonl -leases /tmp/lane-p-7f3c9a21/smoke2-dash/missing/leases.json -colab-lease /tmp/lane-p-7f3c9a21/smoke2-dash/missing/colab-lease.json -laneq /tmp/lane-p-7f3c9a21/smoke2-dash/missing/lane-queue.db -json` -> `import_rc=0`，`components=1 sessions=1 events=2`
  - `bridge db health -db /tmp/lane-p-7f3c9a21/smoke2-dash/bridge.db -json` -> `health_rc=0`，`ok=True status=ok`
  - `BRIDGE_DB_ENABLE=lane_queue BRIDGE_DB_WRITE=lane_queue bridge laneq enqueue -db /tmp/lane-p-7f3c9a21/smoke2-dash/lane-queue.db -unified-db /tmp/lane-p-7f3c9a21/smoke2-dash/bridge.db -dispatch-id smoke-ticket-2 -prompt-ref smoke-ref-2 -prompt 'smoke prompt 2' -dir /tmp -agent pi -json` -> `rc=0`，`ok=True state=queued`
  - `BRIDGE_DB_READ=lane_queue bridge laneq list -db /tmp/lane-p-7f3c9a21/smoke2-dash/missing/legacy-none.db -unified-db /tmp/lane-p-7f3c9a21/smoke2-dash/bridge.db -limit 10 -json` -> `rc=0`，unified view `ticket_count=1 dispatch_ids=['smoke-ticket-2']`
- 真启动命令（loopback 随机端口、`interval=1`、`BRIDGE_DB_READ=components,leases,sessions,events,lane_queue`、`-legacy-sqlite-reads -bridge-db-socket ''`，其余路径指向隔离缺失文件，`-config backends.json` 中 1 个 `leased-smoke` 后端）：
  `HOME=/tmp/lane-p-7f3c9a21/smoke2-dash/home BRIDGE_STATE_DIR=/tmp/lane-p-7f3c9a21/smoke2-dash/state BRIDGE_DB_READ=components,leases,sessions,events,lane_queue /tmp/lane-p-7f3c9a21/bridge dash -listen 127.0.0.1:<ephemeral-port> -interval 1 -history 10 -state '' -config /tmp/lane-p-7f3c9a21/smoke2-dash/backends.json -events-file /tmp/lane-p-7f3c9a21/smoke2-dash/sessions.jsonl -lane-queue /tmp/lane-p-7f3c9a21/smoke2-dash/lane-queue.db -bridge-db /tmp/lane-p-7f3c9a21/smoke2-dash/bridge.db -legacy-sqlite-reads -bridge-db-socket '' -agents=false ...`
- 真接口结果（脱敏）：启动日志原文 `bridge dash 已启动: http://127.0.0.1:56431/  采集 1s · 历史 10 点 · 认证 关闭（仅回环）`；`GET / http=200`；`GET /api/state http=200`；`snapshot_ts_nonzero=True backends=['leased-smoke']`；`data_source components: status=ok observed=True detail=rows=1`；`leases: status=ok observed=True detail=rows=0`；`sessions: status=ok observed=True detail=rows=1`；`events: status=ok observed=True detail=rows=2`；`lane_queue: status=ok observed=True detail=tickets=1`。停止后 `dash_exit_rc=0`，无残留进程。

### 派发可观测性：`cmd/acp-remote`

- 构建：`go build -o /tmp/lane-p-7f3c9a21/acp-remote ./cmd/acp-remote` -> `rc=0`。
- 真启动/失败路径命令（空 backend 配置、`/bin/true` 占位 adapter、不启本地回退、显式 `-wait 0` 避免默认 10 分钟连接期排队，所有状态在隔离目录）：
  `HOME=/tmp/lane-p-7f3c9a21/smoke2-dispatch/home BRIDGE_STATE_DIR=/tmp/lane-p-7f3c9a21/smoke2-dispatch/state timeout 30 /tmp/lane-p-7f3c9a21/acp-remote -config /tmp/lane-p-7f3c9a21/smoke2-dispatch/empty-backends.json -adapter /bin/true -cwd /tmp -tasks /tmp/lane-p-7f3c9a21/smoke2-dispatch/tasks.jsonl -trace smoke-dispatch-fail -env-from '' -settings '' -no-local-fallback -local-adapter '' -wait 0 -sync none -ensure=false -mcp-tunnel=false`
- 结果（脱敏）：进程按预期失败退出 `acp_remote_rc=1`；`tasks.jsonl` 含 start/end 两条，end 记录 `exit_code=1 error_code=no_available_backend`；同目录 `dispatch-decision.log` 实际落盘结构化行 `[dispatch-decision] 2026-12-18T05:43:05Z trace=smoke-dispatch-fail stage=spawn outcome=fail error_code=no_available_backend reason=`；校验脚本 `verify_rc=0`。

### 补丁分发 JS：`deploy/docker/pi-acp-mcp-patched-dist.js`

- 语法检查：`node --check deploy/docker/pi-acp-mcp-patched-dist.js` -> `node_check_rc=0`。
- 真实启动/protocol 调用：因本机无 `@agentclientprotocol/sdk`/`cross-spawn` 依赖，在 `/tmp/lane-p-7f3c9a21/smoke2-js` 复制该 dist 文件并以最小外部依赖 stub 启动真实 `PiAcpAgent`，调用 `initialize({protocolVersion:1})`；输出 `js_initialize_ok=true name=pi-acp protocolVersion=1`，`js_smoke_rc=0`。依赖 stub 仅用于离线启动冒烟，不改仓库文件。

## 新问题

- 新增并发问题：远端 `beta` 在本批推送前被其他 lane 推进至 `323f2f5a`，导致首次普通 push 被 non-fast-forward 拒绝；未 force、未覆盖，已通过 merge `origin/beta` 整合并对重叠文件做语义核对，整合后测试与冒烟全部重跑通过。
- 无新增产品缺陷。观察到操作特性：隔离克隆首次 merge 需显式 git 身份（已仅在本克隆设置）；`acp-remote` 未显式传 `-wait 0` 时无可用后端会按 `BRIDGE_DISPATCH_WAIT` 默认排队 10 分钟，冒烟中已用显式 `-wait 0` 覆盖失败路径；上一 turn 网关迁移导致旧隔离目录与未推送报告提交丢失，已从远端 checkpoint 分支恢复并重测，未影响远端 `beta` 或源分支状态。

## 源分支删除状态

- 本报告提交并推送到远端 `beta` 前，三支源分支尚未删除；计划在 `beta` fast-forward push 成功且 `git ls-remote` 核实新 `beta` 头后删除 `fix/silent-length-end-turn-20261218`、`fix/dash-unified-db-sources-20261218`、`fix/dispatch-observability-e-20261218`。若 broker 返回 403，只在最终结算回报如实记录，不扩大权限；分支删除结果不伪报为已完成。
