# laneq shadow 流量切换只读前置核验（先失败验收）

- 分支：`fix/laneq-shadow-preflight-20261219`（基于 `origin/beta` `4ae72f727e115fff59851bcf926a9890d3ada18a`）
- 工作树：`/work/bridge-laneq0718`；会话临时目录：`/tmp/lane-0718-laneq-shadow`
- 远端自核：`origin/beta=4ae72f727e115fff59851bcf926a9890d3ada18a`，`origin/main=7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`；`origin/beta..origin/main` 为空，`origin/main..origin/beta` 含既有 beta 提交；本次**未**直推 main、未改生产配置、未启动常驻服务。
- 结论：**NOT_READY（先失败验收 rc=1；PASS=19 / FAIL=4 / UNKNOWN=6）**。以下是只读前置核验、双跑验收清单、ready 票格式、pause/回滚判定、缺口证据与冒烟记录。

## 1. Gate0 与环境事实

- `hostname`=`8e1c23f3785d`（非保留生产主机名 `hcss-ecs-47d5`）；`pwd`=`/work/bridge-laneq0718`。
- 正面核实：`git -C /work/bridge-laneq0718 rev-parse --show-toplevel` → `/work/bridge-laneq0718`，`--is-inside-work-tree` → `true`；不是仅凭 12 位 hex 断定沙箱。
- 磁盘：`/work` 与 `/tmp` 可用均为 `108948808 KB`（约 103.9 GiB，≥20 GiB）。
- Gate0 负向实测：在 `/tmp` 执行脚本输出 `BLOCKED: cwd is not under /work (/tmp)`，exit `3`，零写。
- 当前环境缺少现网验证条件：`/home/collin/.config/bridge`、`/home/collin/.local/state/bridge`、`/home/bridge` 均不存在；`docker` 未安装；无 `sqlite3`；`127.0.0.1:8790/healthz` 与 `127.0.0.1:8791/healthz` 探测 `curl_rc=7 http=000`；无 `bridge laneq serve/sink` 进程。以上均如实标 **UNKNOWN 或 FAIL**，未写成 PASS。

## 2. 先失败验收脚本

路径：`scripts/laneq-shadow-preflight-acceptance.sh`（只读；Gate0 不通过时 exit 3；有 FAIL exit 1；仅 UNKNOWN exit 2；全 PASS exit 0）。

执行命令与结果：

```text
cd /work/bridge-laneq0718 && bash -n scripts/laneq-shadow-preflight-acceptance.sh   # rc=0
cd /work/bridge-laneq0718 && bash scripts/laneq-shadow-preflight-acceptance.sh     # rc=1
SUMMARY pass=19 fail=4 unknown=6
```

当前 FAIL / UNKNOWN 原样（均未降级为 PASS）：

```text
FAIL    source.shadow_queue_isolation_guard        no guard: shadow 2xx can mark/auto-settle production queue/ledger unless operator isolates env
FAIL    source.shutdown_marker                     no reason=shutdown marker at owner/serve/sink shutdown boundary
FAIL    source.sink_health_paused_observable       sink /healthz exposes only detail=ok mode=...; paused cannot be verified from health
FAIL    source.healthcheck_mode_guard              healthcheck only curl -f; a misconfigured real sink still passes
UNKNOWN runtime.env_file                           no laneq.env at collin/bridge/systemd paths
UNKNOWN runtime.backends_json                      backends.json absent from collin/bridge/systemd paths
UNKNOWN runtime.state_dir                          no state directory yet (empty state when service starts)
UNKNOWN runtime.deployment_manager                 no active systemd laneq unit or compose bridge-laneq-owner container
UNKNOWN runtime.serve_health                       health endpoint unreachable (curl_rc=7 http=000)
UNKNOWN runtime.sink_health                        health endpoint unreachable (curl_rc=7 http=000)
```

当前 PASS 项（19）：`gate0`、`source.sink_default_shadow`、`source.shadow_defaults_all_modes`、`source.real_fail_closed`、`source.loopback_only`、`source.serve_fail_closed_pre_db`、`source.token_not_in_argv`、`source.shadow_no_codeg`、`source.inflight_release_contract`、`source.ledger_reap_settled`、`source.auto_settle_tick_order`、`source.pause_settle_tests`、`source.deploy_owner_wiring`、`source.deploy_owner_tests`、`source.missing_db_empty_state`、`source.smoke_no_orphan_check`、`source.docs_evidence_present`、`runtime.listeners_loopback`（默认 `127.0.0.1:8790/8791`）、`runtime.process_no_orphan`（无 laneq 进程且端点拒绝）。

## 3. 只读静态核对结果（逐项证据）

| 核验项 | 静态结论 | 证据（文件:行 / 测试） |
|---|---|---|
| sink 默认 shadow、不调 codeg、鉴权/大小/幂等/P2P 防护 | PASS（静态） | `cmd/bridge/laneq.go:116-134`（默认 shadow、loopback、paused、model/lock）；`internal/laneqsink/sink.go:215-232,274-294,446-474`（health、replay、paused 429、shadow 只记账不调 `s.codeg`）；`sink_test.go:347,457,522,567,652,688,734,767,820` |
| real 模式 fail-closed | PASS（静态） | `deploy/docker/entrypoint-laneq-owner.sh:73,99-108`（需 `BRIDGE_LANE_ALLOW_REAL=1` + `CODEG_TOKEN`）；`internal/laneqsink/sink.go:76-79`（非 shadow/real 拒绝）；token 仅以 env 名传入，argv 由 `deploy/test_laneq_deploy_owner.py:160-200` 断言不含 token 值 |
| inflight 释放 | PASS（静态） | `internal/lanequeue/dispatcher.go:943-955,1013-1046`（确定失败/终结仅释放；unknown 保留到 TTL）；`internal/sched/colab_pool.go:299-399`（v1/v2 双读双写）；测试 `internal/lanequeue/lanequeue_test.go:778`、`inflight_ledger_repro_test.go:175,209,241`、`internal/sched/inflight_for_test.go:16,72,89,118` |
| ledger reap / 终结记录 | PASS（静态） | `internal/dispatch/ledger.go:56-65,620-664`（`KindSettled` 幂等补终态、不按旧 PID 判活）；`internal/lanequeue/store.go:1837-1846`（Complete 后写 `dispatch.Settle`，失败上报）；`store_settle_test.go:35,70`；`dispatch/accepted_owner_test.go:16,59,76`（accepted owner 不误 reap） |
| 自动结算默认开关与 pause 语义 | PASS（静态） | `cmd/bridge/laneq.go:137-144,561-564`（`BRIDGE_LANE_SETTLE` 默认 true，Settler 注入）；`internal/lanequeue/dispatcher.go:689-716`（先 Settler/Recover/releaseTerminalInflight，后检查 Paused，pause 不阻断结算回收，只阻断新派发）；`internal/lanequeue/settle.go:162-200,352-397`；测试 `settle_test.go:556`、`control_test.go:243` |
| 部署 owner wiring | PASS（静态） | `deploy/docker/compose.control.yml:395-422`（`profiles: ["laneq"]`、只显式启用）；`deploy/docker/entrypoint-laneq-owner.sh:121-188`（清理子进程、sink 就绪后再起 serve、任一子进程退出则非零）；`deploy/docker/Dockerfile` 安装 entrypoint/healthcheck；`deploy/systemd/bridge-laneq-owner.service:8-15`、`bridge-laneq-sink.service:8-16`；`deploy/test_laneq_deploy_owner.py` 6 项回归 |
| 缺库空态与 dash 注解 | PASS（静态） | `internal/lanequeue/store.go:2219-2258`（missing → canonical empty `Missing=true`，不创建文件；损坏仍报错）；`internal/lanequeue/unified.go:113-138`；`internal/dash/dash_test.go:901,924,982,1003`、`internal/lanequeue/unified_test.go:236`、`internal/dash/provider_status_envelope_test.go:47` |
| 文档/前序报告 marker | PASS（静态） | `reports/laneq-dispatch-sink-20261219.md`（`LANEQ-DISPATCH-SINK-DONE`）、`laneq-inflight-ledger-20261219.md`（`LANEQ-INFLIGHT-LEDGER-DONE`）、`laneq-auto-settle-20261219.md`（`LANEQ-AUTO-SETTLE-DONE`）、`laneq-deploy-owner-20261219.md`（`LANEQ-DEPLOY-OWNER-DONE`）、`lane-queue-db-missing-20261218.md` 均存在且非空 |

## 4. 缺口逐条证据（当前阻塞 ready 的项）

### G1（高）shadow 2xx 结果没有队列/账本隔离护栏
- 现状：`dispatchShadow` 对新 dispatch 返回 HTTP 200、`external_id=""`（`internal/laneqsink/sink.go:446-474`）；serve 的 HTTP dispatcher 将所有 2xx 视为 accepted（`internal/lanequeue/dispatcher.go:256-274`），随后票据进入 `dispatched` 并写 accepted 账本（`internal/lanequeue/dispatcher.go:994-997`）。
- serve 默认开启自动结算（`cmd/bridge/laneq.go:137-144,561-564`）；自动结算会在 spawn grace 后把空壳 `dispatched` 转 `failed spawn` 并永久 Requeue（`internal/lanequeue/settle.go:352-358,381-395`），或超 TTL 转 unknown（`internal/lanequeue/dispatcher.go:689-716`、`store.go:2084-2117`）。
- 默认 DB/ledger 指向生产 state：`cmd/bridge/laneq.go:67-69`、`internal/lanequeue/store.go:125` 附近 `DefaultPath`、`internal/dispatch/ledger.go:90-95`；entrypoint 启动 serve 未固定隔离 `-db/-ledger`（`deploy/docker/entrypoint-laneq-owner.sh:171-176`），systemd 也未传隔离参数（`deploy/systemd/bridge-laneq-owner.service:13`）。
- `internal/lanequeue` 无 shadow 模式感知/隔离 guard（脚本 `source.shadow_queue_isolation_guard` = FAIL）。**仅设置 shadow 模式不能防止污染生产队列/ledger**。
- 要求：双跑必须显式设置隔离的 `BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER`、`BRIDGE_LANE_SINK_LEDGER`，且统一 DB 写入关闭或 `BRIDGE_DB` 也隔离；否则 NO-GO。

### G2（中）shutdown 边界缺 `reason=shutdown` marker
- entrypoint 收到信号清理子进程（`deploy/docker/entrypoint-laneq-owner.sh:121-148`），serve 退出路径为 `laneq.go:598-612`，sink 退出为 `laneq.go:835-862`，health server 关闭为 `cmd/bridge/laneq_health.go:218-223`；全路径没有 `reason=shutdown` marker（脚本 `source.shutdown_marker` = FAIL）。
- 现有 owner smoke 只断言 `children_stopped=yes ports_closed=yes`（`scripts/laneq-deploy-owner-smoke.sh:249-255`），不能证明“shutdown marker 与健康状态同一边界”；因此当前 `runtime.shutdown_transition` = UNKNOWN，且静态 FAIL 阻断 ready。

### G3（中）sink `/healthz` 不暴露 mode/paused 的可校验字段，暂停状态不可从健康端点确认
- `/healthz` 只返回 `{"detail":"ok mode="+mode}`（`internal/laneqsink/sink.go:215-218`）；paused 只影响 `/dispatch` 返回 429+`Retry-After: 30`（`:274-283`），且 paused 为启动配置，运行时改需重启。`paused=true` 不能从 `/healthz` 读出（脚本 `source.sink_health_paused_observable` = FAIL）。
- 影响：pause 演练只能靠请求 429 或重启后日志确认，不能把“健康端点显示 paused 且未派发”作为验收证据。

### G4（中）deploy healthcheck 只做 curl -f，不校验 JSON/mode
- `deploy/docker/healthcheck-laneq.sh:6-10` 仅对 serve 与 sink `/healthz` 做 `curl -fsS`，不解析 JSON，也不确认 `mode=shadow`/`paused=false`；若配置意外变成 real，sink `/healthz` 仍返回 200，容器健康检查不会拦截（脚本 `source.healthcheck_mode_guard` = FAIL）。
- 与 G3 叠加后，容器“healthy”不能证明 shadow 且未暂停。

### G5（环境限制，非代码缺陷）当前无现网可验证面
- 本机无 `docker`/`sqlite3`，`laneq.env`/`backends.json`/state 目录/queue DB 均未 provisioning，8790/8791 连接拒绝；脚本对应 runtime 项如实为 UNKNOWN/FAIL（见 §2）。这些不能当作 PASS，需在具备服务/配置的独立 canary 环境补齐。

### 既有残余风险（前序报告已记，未在本支修改）
- real 模式参数不对称：serve 默认 `-dispatch-timeout=15s`（`cmd/bridge/laneq.go:105`）小于 sink 默认 `-sink-spawn-timeout=30s`（`:126`），切 real 前须显式调大 serve timeout（前序 `laneq-deploy-owner` 报告已记）。
- unknown 票据 inflight 预留保留到 60s TTL、共享 `colab-inflight.json` 保守计入（前序 `laneq-inflight-ledger` 报告）；30s refill 节流未改。
- systemd 单元假定 `User=collin`、`/usr/local/bin/bridge`、`/etc/bridge/laneq.env`、`/home/collin/.config/bridge/backends.json`（`bridge-laneq-owner.service:8-13`、`bridge-laneq-sink.service:8-15`），与主机实际路径需在 canary 机上核对。

## 5. shadow 双跑验收清单（ready 前逐项打勾）

- [ ] Gate0：`pwd` 在 `/work` 下且为 git worktree；磁盘 ≥20GiB；无生产写入。
- [ ] 先失败验收：`bash scripts/laneq-shadow-preflight-acceptance.sh` → **fail=0 且 unknown=0**（当前 fail=4/unknown=6，不能勾）。
- [ ] 隔离状态（修复 G1）：`laneq.env` 权限 `0600/0400`；显式设置 `BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER`、`BRIDGE_LANE_SINK_LEDGER` 到专用路径（不在 `/home/collin/.local/state/bridge`、`/home/bridge/.local/state/bridge` 默认文件）；`BRIDGE_DB*` 不同时打开生产统一库（若打开则 `BRIDGE_DB` 也必须隔离）；记录生产 queue/ledger 的预检大小/哈希，验收后复核未变化。
- [ ] 安全开关：`BRIDGE_LANE_SINK_MODE=shadow`（compose/systemd/flag 均 shadow）；`BRIDGE_LANE_ALLOW_REAL` 未设/0；`CODEG_TOKEN` 非本次启用项；`BRIDGE_LANE_SINK_PAUSED` 未设/0；`BRIDGE_LANE_DISPATCH_TOKEN` 仅在环境文件（非占位值，不输出值、不进 argv）。
- [ ] 配置与网络：`backends.json` 存在且可 JSON 解析；state 目录可写；`BRIDGE_LANE_HEALTH_LISTEN` 与 `BRIDGE_LANE_SINK_LISTEN` 均为 loopback（默认 `127.0.0.1:8790`/`127.0.0.1:8791`）；sink 与 serve 同一隔离队列/账本环境。
- [ ] 启动方式：canary 显式启用 `sudo docker compose -f deploy/docker/compose.control.yml --profile laneq up -d laneq-owner` 或等价 systemd 两单元；不随默认 `up -d` 启动；只启动一个 owner，serve 单实例锁成功（`cmd/bridge/laneq.go:528-545`）。
- [ ] 健康契约（启动后）：
  - serve `/healthz` HTTP 200，JSON 含 `ok=true`、`role="laneq-serve"`、`paused=false`、`loop_started=true`、`degraded=false`、`consecutive_errors=0`、`ticks>=1`（`cmd/bridge/laneq_health.go:131-147` 返回；脚本逐字段断言）。
  - sink `/healthz` HTTP 200 且 `detail="ok mode=shadow"`（脚本断言；当前实现无 paused 字段，见 G3）。
  - 期间 `codeg` 调用数必须为 0，settings/session 无新增；sink ledger 追加行 `mode=shadow`、`outcome=shadow`、`http_status=200`、`lock_result=acquired`，不写真实 codeg 结果（`internal/laneqsink/sink.go:463-474`；测试 `TestReal...`、`TestShadow...`）。
- [ ] 双跑票据演练（仅隔离 DB）：入队 2 个低风险测试票，等待 serve tick 派发到 sink；确认两次 shadow ledger 行、队列状态与证据一致；不得在默认生产队列上做。
- [ ] pause 演练：执行 `bridge laneq pause -db <隔离DB> -reason "canary pause"`（输出 `paused=true`），等待 serve `/healthz` `paused=true`；再入队一票应保持 `queued`、sink ledger 无新增；`resume` 后恢复派发且 `/healthz` `paused=false`（`dispatcher.go:709-716`；前序 deploy-owner 报告 smoke 有 `smoke-1/smoke-2`、pause 后 `queued`/`sink_records=0` 记录）。注意：serve 下 pause **不停止结算/回收**；若需完全停止证据收集，直接停 owner。
- [ ] 逃生开关演练（若使用）：`-sink-paused`/`BRIDGE_LANE_SINK_PAUSED` 需重启才生效；新 dispatch 返回 `429` + `Retry-After: 30`、不记账、不 memoize；已记录 dispatch replay 仍返回旧结果（`sink.go:278-284`）。
- [ ] shutdown/停机边界：SIGTERM 停 owner；退出码 0、子进程全部消失、8790/8791 拒绝连接；日志出现 shutdown marker 且与健康状态同一边界（G2 未修复前不能勾；现有 smoke 仅证明前两项）。
- [ ] rollback 演练：停 `laneq-owner`（或停两个 systemd 单元），确认无 `bridge laneq serve/sink` 进程、端口关闭、无孤儿；生产 queue/ledger 未变化；保留隔离账本与报告供审计。
- [ ] 记录：分支 head 以 `git ls-remote` 自核；报告写清实测命令/rc/脱敏结果；不输出 token。

## 6. ready 票格式与 pause / 回滚判定

### ready 票格式（当前不签发；只有 §5 全部通过后填）

```text
LANEQ-SHADOW-READY-<YYYYMMDD>
branch=fix/laneq-shadow-preflight-20261219
base_beta=4ae72f727e115fff59851bcf926a9890d3ada18a
head=<git ls-remote 自核得到的本支 head sha>
preflight_cmd=cd /work/<isolated-worktree> && bash scripts/laneq-shadow-preflight-acceptance.sh
preflight_rc=0 pass=<N> fail=0 unknown=0
isolated=queue=<key set> dispatch_ledger=<key set> sink_ledger=<key set> db_write=<off|isolated>
mode=shadow allow_real=off sink_paused=off env_mode=0600 token_in_argv=no
sink_health=200 detail="ok mode=shadow" serve_health=200 ok=true role=laneq-serve paused=false loop_started=true ticks>=1
shadow_ledger_rows=<n> codeg_calls=0 prod_queue_unchanged=yes prod_ledger_unchanged=yes
pause_drill=PASS (queued_after_pause=1 sink_rows_delta=0 resumed=yes)
rollback_drill=PASS (children=0 ports_closed=yes)
shutdown=rc0 children_stopped=yes ports_closed=yes reason_shutdown_marker=yes
evidence=reports/laneq-shadow-preflight-20261219.md
```

### pause / 回滚判定

| 情形 | 判定 | 动作 |
|---|---|---|
| 预检脚本 fail>0 或关键 runtime UNKNOWN（配置/DB/健康/隔离不可证） | **NO-GO（当前状态）** | 不启动/不切 shadow；先修 G1-G4 并补齐环境再重跑 |
| 需要临时停止新派发 | **PAUSE** | serve：`bridge laneq pause -db <隔离DB>`，health `paused=true`，新票停留 queued；注意 Settler/回收仍运行，不能当停服；sink：`-sink-paused` 需重启，对新请求 429+Retry-After 30（已记录 replay 仍返回旧结果） |
| shadow 但出现 codeg 调用、settings/session 变化、mode=real、生产 queue/ledger 变化、孤儿进程、端口异常、health 503/字段不符 | **立即 ROLLBACK** | 停 owner（compose profile 或 systemd 两单元）+ 复查进程/端口/生产 state；保留隔离证据；不删除生产队列/ledger；不启用 real |
| 需完全停止结算与派发 | **STOP owner** | pause 不阻断 Settler，须停 owner 进程/容器；确认 8790/8791 拒绝且子进程为 0 |
| 想恢复 | **RESUME** | 仅修复根因、重跑 preflight 通过后执行 `bridge laneq resume`；恢复后重新核对 `/healthz` 与 ledger |

## 7. 新问题

本支只读核验发现 4 项此前报告未覆盖的缺口（全部使 `scripts/laneq-shadow-preflight-acceptance.sh` FAIL，均未改代码）：
1. **G1** shadow 2xx 无隔离护栏：可被 dispatcher 当 accepted、由默认开启的自动结算转 failed/spawn 并写生产队列/ledger，除非显式隔离；entrypoint/systemd 未固定隔离参数（`sink.go:446-474`、`dispatcher.go:256-274,689-716`、`settle.go:352-395`、`entrypoint-laneq-owner.sh:171-176`）。
2. **G2** shutdown 未发 `reason=shutdown` marker，无法证明停机日志与健康状态同一边界（`entrypoint:121-148`、`laneq.go:598-612,835-862`、`laneq_health.go:218-223`）。
3. **G3** sink `/healthz` 不暴露 paused/mode 结构字段，pause 不可由健康端点验证（`sink.go:215-218` 对比 `:274-283`）。
4. **G4** healthcheck 仅 `curl -fsS`，不校验 shadow JSON；误切 real 仍 healthy（`healthcheck-laneq.sh:6-10`）。

## 8. 冒烟

- 本支只新增报告与只读验收脚本，未修改任何运行模块；**无模块冒烟**（不适用“改模块必须真跑模块启动/关键路径”的要求）。
- 已真跑脚本本身：
  - `bash -n scripts/laneq-shadow-preflight-acceptance.sh` → rc=0。
  - `cd /work/bridge-laneq0718 && bash scripts/laneq-shadow-preflight-acceptance.sh` → rc=1，`SUMMARY pass=19 fail=4 unknown=6`（完整 FAIL/UNKNOWN 见 §2；未启动服务、未写生产配置）。
  - 隔离 Gate0 负向：`cd /tmp && bash /work/bridge-laneq0718/scripts/laneq-shadow-preflight-acceptance.sh` → `BLOCKED: cwd is not under /work (/tmp)`，rc=3。
- 未重跑需要真实服务/前序模块的 smoke（当前无 docker/laneq.env/backends/DB/监听）：前序 `scripts/laneq-deploy-owner-smoke.sh` 的 `entrypoint rc=0 children_stopped=yes ports_closed=yes`/`SMOKE_OK` 记录仅作为既有静态证据引用，不是本次实测；本次不将其写成 PASS。

LANEQ-SHADOW-PREFLIGHT-DONE
