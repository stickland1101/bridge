# Bridge 6e16c99 Canary 核验报告（OWNER / 五表 / 四项证据 / Shadow 出口）

- 状态：核验完成（报告结论为 **FAIL/UNKNOWN，UNKNOWN ≠ PASS**；不退出 shadow、不 cutover）
- 分支：`fix/canary-6e16c99-verify-20261221`
- 基线：`main` @ `6e16c990f561f366b89eff60513c6ed94fa47a55`（PR #52 merge，父提交之一 `53f7c508…`、beta `7bb058bf…`）
- Marker：`CANARY-6E16C99-VERIFY-DONE`
- 隔离目录：`/work/bridge-canary-verify-6e16c99`
- 共享仓 `/work/bridge`：保持原样，**未提交/未清理其他 lane 的脏工作区**；所有写操作仅在隔离 clone 与本分支。
- 性质：**纯报告 lane**，仓库内仅新增本报告；未合入 beta/main、未部署、未重启任何容器/服务、未改生产 DB/配置/gitconfig、未删除任何分支。
- 凭据：仅经 `cred-git-helper` / insteadOf broker；报告只出现 `BRIDGE_CRED_*` 键名，不含任何 token/secret 值。

---

## 0. 结论摘要

| 项 | 判定 | 摘要 |
| --- | --- | --- |
| Gate0 正面核验 | **PASS** | 非控制面 host（`491e1f9609f7`）；`/work` 存在；目标仓为 git 仓；origin 与 insteadOf 指向 `code.stickland.top` broker；可用磁盘 `109072020 KB ≈104.0GiB`；租约键名存在 |
| owner/daemon entrypoint + compose + systemd + cron 启动形态 | **PASS（静态 + 本机真跑）** / 生产实时容器状态 **UNKNOWN** | `6e16c99` 中 `reconciler-owner` 是无 profile 常驻服务，10 个常驻服务之一；entrypoint 真跑常驻+healthcheck+SIGTERM rc=0；cron seed 隔离真跑 rc=0。执行器无 docker/无生产 DB，无法独立核验线上“10 容器”具体名单与容器健康 |
| 五表现网行数（keeper 查 `bridge.db` 五表均 0 行） | **FAIL** | 0 行不等于接线证据；`lanes`/`lane_events`/`dynconc_ticks` 在本机真跑 owner 后有行，线上仍 0 → 部署形态未成功运行/未写同一 DB；`lane_queue` 被 shadow 隔离主动保持 0；`lane_bindings` 无生产写入调用方 |
| `spawn.external_growth` | **UNKNOWN** | 未配置 `DEPLOY_CANARY_SPAWN_CMD`，且执行器无 transcript 根目录；不伪造 PASS |
| `capability.exact_repo` + 其他仓拒绝 | **PASS** | 精确仓 `ls-remote` rc=0 返回真实 head；`colab-lab` rc=128/403 denied_class=denied |
| `insteadOf.rewrite` | **PASS** | config_rc=0，geturl_rc=0，effective URL 为 broker 精确仓；SSH 重写存在 |
| `lane_notify` | **PASS** | 真实写入控制面 inbox `seq=1`，读回 JSON 合法（kind=start、lane_id、ts 完整） |
| Shadow 出口登记 | **PASS** | 生命周期登记表含 reconciler-owner / laneq-sink / laneq-shadow-seed-cron / dynconc-controller 等 shadow 行，均有 Expires + Exit 路径；validator rc=0 GREEN |
| 模块真起冒烟 | **PASS（本机）** | reconciler-owner 冷启动真起 rc=0；laneq shadow owner 真起 rc=0（codeg_hits=0）；cron seed 隔离真起 rc=0。**纯报告 lane 无代码改动** |

**根因一句话**：

1. `lanes` / `lane_events` / `dynconc_ticks`：**不是 shadow held**（shadow 模式本身就写这三表 + `dynconc_state`/`dynconc_metrics`）；线上 0 行说明部署形态没有成功运行 reconciler-owner 或没有写进被检查的同一个 `bridge.db`（缺 owner 容器/崩溃/权限/路径覆盖，具体线上运行态证据缺失 → UNKNOWN，需线上 `docker compose ps/logs/status` 判定）。
2. `lane_queue`：**是 shadow held**。laneq-owner 默认不启动（profile `laneq`）；即使启动，`laneq.env.example` 明确 `BRIDGE_DB_WRITE=0` 且队列/账本隔离到 `/tmp/laneq-shadow`；cron seed 也写入 `/home/collin/.local/state/laneq-shadow/lane-queue.db`，不写生产 `bridge.db`；reconciler-owner 只读 unified/legacy 队列并归并到 `lanes`，不会插入 `lane_queue`。
3. `lane_bindings`：**既非 shadow held 也非单缺 owner，而是生产接线缺失**。`internal/mailbox` 里存在 `BindLane`/`RebindLane`，但全仓 `cmd/`、compose、systemd、cron 没有任何生产调用方/常驻服务调用 `mailbox.Open`/`BindLane`/`RebindLane`，只有测试与 schema；所以默认恒为 0。

---

## 1. Gate0（正面核验）

| 检查 | 证据 |
| --- | --- |
| hostname 非控制面 `hcss-ecs-47d5` | `491e1f9609f7`；同时正面核验 `/work`、git 仓、broker remote，未凭 12-hex 单独判定 |
| `/work` 存在 | 存在；`df -Pk /work` → overlay `109072756` KB avail（`109072020` KB ≈104.0GiB，远大于 20G） |
| 目标仓为 git 仓 | `/work/bridge/.git` 存在；隔离 clone `/work/bridge-canary-verify-6e16c99` worktree=true |
| remote via insteadOf → broker | `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（clone 存储的 origin 已是 broker URL）；`git ls-remote --get-url https://github.com/stickland1101/bridge.git` 同样重写为 broker；`https://github.com/` 与 `git@github.com:` 两条 rewrite 存在；`credential.helper=!cred-git-helper` |
| 凭据 | 仅确认 `BRIDGE_CRED_TOKEN/URL/ID/LEASE/EXPIRES/MAX_EXPIRES/LANE`、`BRIDGE_TASK_ID/TRACE_ID` 等键存在；值未打印/未落盘 |
| 隔离 clone | `git clone --filter=tree:0 --single-branch --branch main https://github.com/stickland1101/bridge.git /work/bridge-canary-verify-6e16c99` rc=0；随后 `git switch -c fix/canary-6e16c99-verify-20261221`；未用 `--no-filter`/`--unshallow`/`--find-object`，未做全仓/全文件读取或批量 blob 比对 |
| 共享脏工作区 | `/work/bridge` 有其他 lane 未提交修改/未跟踪文件；本 lane 全程不提交它们，使用隔离 clone 的干净 `6e16c99` |

---

## 2. 启动形态核验（owner / daemon entrypoint / compose / systemd / cron）

### 2.1 静态接线（HEAD `6e16c99`）

| 层 | 证据（文件:行） | 结论 |
| --- | --- | --- |
| CLI 单写者 | `cmd/bridge/reconciler_owner.go:33` `cmdReconcilerOwner`；`reconcilerOwnerServe` 默认常驻循环，`-once` 仅冒烟；写 `lanes`/`lane_events`/`dynconc_*`，mode 固定 shadow，不派发 | PASS |
| Docker entrypoint | `deploy/docker/entrypoint-reconciler-owner.sh:16-19` 强制 `BRIDGE_RECONCILER_MODE=shadow`；`27-42` 默认 DB=`$HOME/.local/state/bridge/bridge.db`，`mkdir -p` fail-closed；`61` `exec bridge reconciler-owner serve ...`，默认常驻 | PASS |
| Compose 默认常驻 | `deploy/docker/compose.control.yml:533` `reconciler-owner` 无 profile，随普通 `up -d` 启动；10 个常驻服务（`relay:81`, `a2a-server:131`, `dash:168`, `dash-tasks:211`, `mcp-relay:232`, `mcp-bridge:309`, `transcript-sync:335`, `ui-proxy:367`, `executor-link:509`, `reconciler-owner:533`）+ 3 个 profile 服务（`laneq-owner:393` profile laneq、`cred-broker:433`、`cred-lease:471`） | PASS |
| Compose healthcheck | `deploy/docker/healthcheck-reconciler-owner.sh:29-49` 校验 status=ok、mode=shadow、fresh=true、`lanes/lane_events/dynconc_ticks/dynconc_state` 均 >=1 且 `dynconc_metrics` >=1；注意**不检查** `lane_queue`/`lane_bindings` | PASS（范围有限） |
| systemd 等价单元 | `deploy/systemd/bridge-reconciler-owner.service:12` `User=collin`、`Restart=always`、写 `/home/collin/.local/state/bridge/bridge.db`、60s；与 compose 单写者互斥 | PASS |
| 部署脚本 | `deploy/docker/run-control-compose.sh:73-78` 先停/禁宿主旧服务与 reconciler unit；`124` compose up；`154-162` 必须跑 `healthcheck-reconciler-owner` 且失败 exit 1 不宣称完成；`deploy/deploy_chain/common.py:39,57` 映射/顺序含 reconciler-owner | PASS |
| Cron seed | `deploy/cron/bridge-laneq-shadow-seed.cron:9` 每 10 分钟运行 `laneq-shadow-seed -root /home/collin/.local/state -plan ... -ledger ... -min 6 -max 6 -workdir /work/bridge`；只 enqueue，不启 serve/sink、不派发；输出落 `/home/collin/.local/state/laneq-shadow/` | PASS（隔离语义） |
| laneq.env shadow 隔离 | `deploy/docker/laneq.env.example:20-25` 固定 `BRIDGE_LANE_QUEUE=/tmp/laneq-shadow/lane-queue.db`、ledger 同目录、`BRIDGE_DB_WRITE=0`；`deploy/docker/README.control-compose.md:78-132` 明确 reconciler-owner 默认常驻、laneq-owner 需 profile 且 shadow 隔离 | PASS |

> 说明：keeper 提供的“10 容器、relay healthy”与 HEAD compose 的 10 常驻数量吻合，但 **10 容器名单本身未在本执行器可观测**；且 `run-control-compose.sh` 的完成门应额外确认 reconciler-owner healthcheck 通过。仅凭容器数/relay healthy 不能证明 reconciler-owner 健康或五表有行。

### 2.2 本机真起冒烟（真实 entrypoint/二进制/健康检查/隔离路径）

1. **reconciler-owner 冷启动常驻真跑**（HEAD 构建，非单测/编译替代）：
   - 命令：`cd /work/bridge-canary-verify-6e16c99 && bash scripts/reconciler-owner-coldstart-smoke.sh`
   - rc：`0`
   - 关键原文：`db_before=ABSENT`；`resident_alive_after_tick=YES`；`healthcheck_rc=0`；`entrypoint_terminated_rc=0`；`reconciler-owner shadow tick: ... lanes=1 lane_events=1 tick=dyn-... desired=9 clamped=9 errors=0 mode=shadow`；`count lanes=1`、`count lane_events=1`、`count dynconc_ticks=1`、`count dynconc_state=1`、`count dynconc_metrics=4`。
   - 结论：真实 entrypoint 默认常驻形态可启动、可写三表+dynconc_state/metrics、healthcheck 可通过、SIGTERM 正常退出。
2. **laneq shadow owner 真跑**（隔离目录，不触生产）：
   - 命令：`cd /work/bridge-canary-verify-6e16c99 && bash scripts/laneq-shadow-owner-smoke.sh`
   - rc：`0`
   - 关键原文：`list_before: tickets=6 queued=6`；`serve_once_rc=0`；`tick: dispatched=1 ...`；`sink_ledger: ... non_shadow=0 shadow_ok=1`；`shadow_evidence: records=1 all_mode=shadow all_outcome=shadow all_http=200 codeg_hits=0`；`SMOKE_OK shadow_owner_isolated`；队列文件位于临时目录 `.../state/laneq-shadow/lane-queue.db`，不是生产 `bridge.db`。
3. **cron seed 隔离真跑**：
   - 构建：`go build -o /tmp/canary-seed.0OJ6j0/laneq-shadow-seed ./cmd/laneq-shadow-seed` rc=0。
   - 先按 cron 原样指向尚不存在的 `candidates.jsonl`：`rc=1`，原文 `laneqshadow: open candidate ledger: open .../candidates.jsonl: no such file or directory`（发现债务：新宿主需预建该文件/目录）。
   - 预建空 `candidates.jsonl` 后同参数重跑：`rc=0`，`enqueued=6`、`ready=6`、`queue_path=.../state/laneq-shadow/lane-queue.db`、SQLite 实测 `tickets=6 queued=6`。
   - 结论：cron enqueue-only 形态真实可跑，但只写隔离 `laneq-shadow`，**不会**写生产 `bridge.db.lane_queue`。

---

## 3. 五表 writer 接线与 0 行根因

### 3.1 写入点/调用方核对（HEAD `6e16c99`）

| 表 | 写入实现 | 生产触发形态 | 本机 owner 真跑后 | 判定/根因 |
| --- | --- | --- | --- | --- |
| `lanes` | `internal/lanelledger/store.go:202` `register`（`reconciler-owner`）；schema seed `internal/bridgedb/schema.go:830` | `reconciler-owner serve` 每 tick `ReconcileLanes` | `1` 行 | 接线存在且真跑 PASS；**线上 0 行 = FAIL**，不可能是 shadow held，因 reconciliation 只在 shadow 模式运行且照写 |
| `lane_events` | `internal/lanelledger/events.go:43`；由 `cmd/bridge/reconciler_owner.go:185` `runOwnerReconcile` 对首次观测 lane 追写 | 同 owner tick | `1` 行 | 同上；线上 0 行只能说明 owner 未成功跑/未写同一 DB |
| `dynconc_ticks` | `internal/bridgedb/dynconc.go:190`（`dynconc.RunTick`） | owner tick 每 60s；即使 0 lane 也会落 tick | `1` 行 | 同上；线上 0 行是 owner 未成功运行/DB 路径不一致/权限失败的最强信号（正常 shadow tick 即使无源也会有 tick 行） |
| `lane_queue` | `internal/bridgedb/lane_import.go:85`（`UpsertLaneTicket`）；`internal/lanequeue` unified mirror；`cmd/bridge/db.go` `import-laneq` | laneq-owner 默认不启动（profile）；shadow env `BRIDGE_DB_WRITE=0` + 隔离 `/tmp/laneq-shadow`；cron seed 写 `/home/collin/.local/state/laneq-shadow/lane-queue.db`；reconciler-owner 不插入 `lane_queue` | `0` 行（即使 owner 成功 tick） | **shadow held 确定性导致 0**；不是缺 owner，也不是 bug（但无法满足 canary 五表 >0 门） |
| `lane_bindings` | `internal/mailbox/bindings.go:109` `INSERT`、`:153` `UPDATE`（`BindLane`/`RebindLane`） | **全仓无生产调用方**：`cmd/`、deploy/systemd/compose/cron 无 mailbox 客户端/守护进程；仅 `internal/mailbox` 测试与 schema/文档引用 | `0` 行 | **生产接线缺失（code/deploy gap）**；既非 shadow held 单独导致，也非仅缺 owner；在接线前恒 0 |

补充：`internal/mailbox/send.go:255` 还会读取 `lane_bindings`，但前提仍是生产路径调用 mailbox；目前 `cmd/` 无入口。

### 3.2 线上五表 0 行的根因结论

- keeper 描述的 `sha-6e16c99` 线上 `bridge.db` 五表全 0 与“owner 正常常驻”矛盾于 `lanes/lane_events/dynconc_ticks`：本机真实 owner 冷启动后三表立即 >0。因此线上必须存在以下之一（需线上命令确认，当前为 UNKNOWN）：
  1. 实际运行容器/服务里没有成功的 `reconciler-owner`（未创建、退出、崩溃循环、unhealthy，或旧 compose 形态 10 容器名单不含它）；
  2. `reconciler-owner` 写入了不同 DB 路径（entrypoint 用 `BRIDGE_DB`，默认 `$HOME/.local/state/bridge/bridge.db`；容器 HOME/volume 挂载或 env 覆盖导致路径不一致）或 uid 1000 对宿主 `bridge.db`/目录无写权限；
  3. 部署未按 `deploy/docker/run-control-compose.sh` 执行最终 healthcheck 门（该门会在三表 0 时 exit 1）。
- `lane_queue=0` 是 shadow 隔离的设计结果（profile 未启用 + `BRIDGE_DB_WRITE=0` + 隔离路径），即使 10 容器全部健康也仍为 0。
- `lane_bindings=0` 是生产接线缺口，任何 shadow/cutover 形态下若不新增 mailbox 常驻写入者都仍为 0。

### 3.3 本机可复现证据（真跑验收脚本）

- 命令：`cd /work/bridge-canary-verify-6e16c99 && scripts/acceptance-bridge-canary-owner-20261221.sh --db /tmp/.pi/agent/sessions/tmp/reconciler-owner-coldstart.CrjhNI/state/bridge.db`
- rc：`1`（`acceptance_rc=1`，FAIL）
- 关键原文：
  - `PASS gate0 ... host=491e1f9609f7 ... avail_kb=109072020`
  - `PASS db.file ... size=868352 tables=51`
  - `PASS db.table.lanes rows=1 (>0)`
  - `FAIL db.table.lane_queue rows=0 (empty table is not live wiring evidence; 0 != PASS)`
  - `PASS db.table.lane_events rows=1 (>0)`
  - `FAIL db.table.lane_bindings rows=0 (empty table is not live wiring evidence; 0 != PASS)`
  - `PASS db.table.dynconc_ticks rows=1 (>0)`
  - `PASS binary.version_identity path=/usr/local/bin/bridge sha256=141b2fd0... version=4c29f40`
  - `SUMMARY pass=9 fail=2 unknown=3 overall=FAIL ... host=491e1f9609f7`
- 说明：同一份 owner 真跑后的 DB 上，三表 PASS、两表 FAIL，直接验证了 3.1 的结构性根因，而不是环境偶然。

### 3.4 修复路径（仅报告，不在本 lane 实施/部署）

1. **先查线上 owner 真实形态**（只读）：`docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env ps -a`、`logs reconciler-owner`、`exec -T reconciler-owner /usr/local/bin/healthcheck-reconciler-owner`、`bridge reconciler-owner status -db /home/bridge/.local/state/bridge/bridge.db -json`；确认容器存在/运行、DB 路径与 volume 一致、uid 1000 可写、mode=shadow。若用宿主 systemd，则查 `systemctl status bridge-reconciler-owner` 并确认未与 compose 双写。
2. **lane_queue**：shadow 退出前接受 0 行是隔离语义；若验收门要求 >0，需在 shadow cutover 获批后（或独立回填）在**生产路径**启用统一队列写入/导入，例如经评审执行 `bridge db import-laneq -db /home/bridge/.local/state/bridge/bridge.db -laneq /home/bridge/.local/state/bridge/lane-queue.db`（先 `-dry-run` 核对），或切到真实 owner 时开启 `BRIDGE_DB_WRITE=lane_queue` 并去掉 shadow 隔离路径；禁止在 shadow 模式把生产路径伪装成隔离路径绕过 guard。
3. **lane_bindings**：补齐生产 mailbox 单写者（独立常驻服务或接入 dispatch/lease owner 的真实绑定阶段），加入 compose/systemd/deploy_chain/healthcheck/启动冒烟、生命周期登记与验收，使 lease bind/rebind 真实落 `lane_bindings`；在此之前五表验收不可能 exit 0。
4. **验收门**：`healthcheck-reconciler-owner` 不覆盖 `lane_queue`/`lane_bindings`；`scripts/acceptance-bridge-canary-owner-20261221.sh` 才覆盖五表。shadow 退出前必须同一脚本生产形态 `rc=0`，且无 UNKNOWN。

---

## 4. 四项证据

| 证据项 | 判定 | 命令/结果（含 rc） |
| --- | --- | --- |
| spawn | **UNKNOWN** | 验收脚本真跑：`UNKNOWN spawn.external_growth spawn command not configured (--spawn-cmd/DEPLOY_CANARY_SPAWN_CMD); cannot prove external growth`。环境无 `CODEG_ACP_TRANSCRIPTS`/`/home/collin|/home/bridge/.local/share/codeg/acp-transcripts`。按规则未用 fixture 冒充生产 PASS。补测：由 dispatcher 注入真实 `DEPLOY_CANARY_SPAWN_CMD` 与 transcript 根后重跑同脚本。 |
| capability（精确仓 + 越权拒绝） | **PASS** | 验收脚本默认 `cred-git-helper`：`PASS capability.exact_repo rc=0 source=default repo=stickland1101/bridge.git hash_output=6e16c990f561f366b89eff60513c6ed94fa47a55 HEAD dur_ms=1770`；`PASS capability.other_repo_ls_remote rc=128 denied_class=denied repo=stickland1101/colab-lab.git ... 403`。可选 `capability.delete_branch` 未配置 → **UNKNOWN**（不伪造破坏性探针）。 |
| insteadOf | **PASS** | `git config` 与 `git ls-remote --get-url`：`PASS insteadof.rewrite config_rc=0 geturl_rc=0 ... effective=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git ssh_rewrite=yes`；clone origin 也是 broker 精确 URL；无匿名直连 github.com。 |
| lane_notify | **PASS** | 真实调用 `lane_notify(kind=start, lane_id=fix-canary-6e16c99-verify-20261221, trace=9155a02c)` 返回 `ok=true seq=1 path=/home/collin/.local/state/bridge/lane-inbox/fix-canary-6e16c99-verify-20261221/1-start-20261221T152738Z.json`；经 workspace_read 读回 JSON 合法：`kind=start, lane_id=fix-canary-6e16c99-verify-20261221, seq=1, trace=9155a02c, ts=2026-12-21T15:27:38Z, v=1`。本执行器看不到控制面 inbox 根，故验收脚本 `notify.inbox` 本机为 UNKNOWN（可见性缺口），但独立真写+读回确认 PASS。 |

---

## 5. Shadow 出口登记

- 登记文件：`docs/lifecycle-registry.md`
- Validator 真跑：`cd /work/bridge-canary-verify-6e16c99 && python3 scripts/validate-lifecycle-registry.py`
  - rc=0
  - 原文：`GREEN registry=docs/lifecycle-registry.md rows=85 cap=38 dead-code=7 dual-write=10 kill-switch=11 shadow=11 workaround=8`
  - （注：共享脏工作区 `/work/bridge` 中该文件有未提交差异，validator 结果为 rows=84/shadow=10；以干净 `6e16c99` clone 的 rows=85 为准。）

| 相关行 | Expires | Exit / cleanup path |
| --- | --- | --- |
| `reconciler-owner-shadow-tick` | 2026-12-28 | keep observation loop while dynconc enforce reviewed；否则 stop/remove compose service + systemd unit |
| `laneq-sink-shadow` | 2026-12-28 | 仅在 acceptance + `BRIDGE_LANE_ALLOW_REAL=1` + `CODEG_TOKEN` 后翻 real；否则删 shadow |
| `laneq-shadow-seed-cron` | 2026-12-28 | cutover 后删除 cron |
| `dynconc-controller-shadow` | 2026-12-28 | implement enforce then cut over；否则 delete |
| `dynconc-queue-truth-auto` | 2026-12-28 | queue 成权威后设 `queue_truth=on`，删 empty-stale fallback |
| `laneq-shadow-evidence-runner` | 2026-12-28 | keep as acceptance tool or delete after cutover |

结论：**PASS**（shadow 行均有到期日与退出/清理路径，validator rc=0）。但 `lane_bindings` 生产写入者缺失属于新增接线债，需进入 PLAN/登记，不可借 shadow 退出登记掩盖。

---

## 6. 全流程：资源、缺失处置与 PLAN 欠账

### 6.1 本 lane 触碰的资源

| 资源 | 操作 | 边界 |
| --- | --- | --- |
| `/work/bridge-canary-verify-6e16c99` | 经 broker `--filter=tree:0` clone；新建分支；仅新增本报告并提交/推送本分支 | 未碰 `/work/bridge` 脏工作区；未合入/部署 |
| broker remote `code.stickland.top` | 只读 capability `ls-remote`（精确仓/越权仓探针）、push 本分支 | 只推 `fix/canary-6e16c99-verify-20261221`；不推 beta/main；凭据不落日志 |
| 控制面 `lane_notify` inbox | start/milestone/done 事件文件 | 非生产 DB；lane_id 用合法 slug `fix-canary-6e16c99-verify-20261221`（branch 原名含 `/` 被工具正则拒绝，branch 字段/摘要保留真分支名） |
| `/tmp/.pi/agent/sessions/tmp/...`、`/tmp/canary-*` | 临时 clone 冒烟 DB、laneq 隔离冒烟、seed 临时目录与日志 | 可清理；未写生产状态 |
| 生产 `bridge.db` / `lane-queue.db` / `laneq.env` / 容器 / systemd / cron / gitconfig | **未触碰**（只读语义；本执行器也无这些生产文件/docker） | 无生产写入/无部署 |

### 6.2 如果资源不存在（处置）

| 缺失项 | 行为 |
| --- | --- |
| 控制面 host 或 `/work` 缺失 | Gate0 BLOCKED，`lane_notify(kind=blocked)` + 零写入停止（本 lane Gate0 PASS，未触发） |
| 隔离 checkout 缺失 | 先查 insteadOf；缺失按任务书手动补 `GitHub -> broker` rewrite 后隔离 clone 验证；仍失败则 blocked 零写停（本 lane clone rc=0） |
| 执行器无生产 `bridge.db` | 不当作 0 行/PASS；使用真 owner 冒烟 DB 复现五表结构差异，线上行数依据 keeper 观察标 FAIL；生产根因运行态标 UNKNOWN，待线上只读命令补齐 |
| 执行器无 docker/podman | 不伪造线上容器状态；compose/systemd 静态核验 + 本机真实 entrypoint 冒烟代替，线上容器名单/日志标 UNKNOWN |
| 执行器无 spawn/transcript/inbox 目录 | 对应证据标 UNKNOWN，不用 fixture 冒充生产；lane_notify 通过 MCP 写后读回独立验证 |
| 无 `laneq-shadow-seed` 二进制且 `candidates.jsonl` 不存在 | 本机从 HEAD 构建 seed 二进制验证；发现 fresh 宿主缺 candidate ledger 会 rc=1，列入 PLAN 欠账 |

### 6.3 PLAN 欠账（仓库无 `PLAN.md`；以下为待录入控制面 `/home/collin/.config/bridge/PLAN.md` 的欠账项）

1. **线上 reconciler-owner 运行态核查**（owner: operator/keeper；验收：`docker compose ps -a` 显示 `bridge-reconciler-owner` running+healthy，`healthcheck-reconciler-owner` rc=0，`reconciler-owner status -json` fresh=true 且 `lanes/lane_events/dynconc_ticks/dynconc_state` >=1；若非 compose 则确认 systemd 单写者）。当前线上三表 0 的具体运行态原因 UNKNOWN，必须先查此项。
2. **`lane_queue` shadow 退出/回填路径**（owner: lanequeue/cutover；验收：shadow 退出获批后生产 `bridge.db.lane_queue` >0，`bridge db import-laneq -dry-run` 核对并幂等导入，或真实 owner 开启统一写且非隔离路径；不得绕过 shadow isolation guard）。
3. **`lane_bindings` 生产写入者接线**（owner: mailbox/dispatch；验收：新增常驻单写者或 dispatch/lease 调用 `mailbox.Open`+`BindLane/RebindLane`，入 compose/systemd/deploy_chain/healthcheck、启动冒烟与生命周期登记；生产 `lane_bindings` >0 且重绑 epoch 语义有验收）。
4. **验收 healthcheck 覆盖缺口**（owner: reconciler/deploy；验收：明确五表验收由 `scripts/acceptance-bridge-canary-owner-20261221.sh` 执行，`healthcheck-reconciler-owner` 不误称覆盖 `lane_queue/lane_bindings`，部署文档/门禁对齐）。
5. **cron fresh 宿主候选账本预建**（owner: lanequeue/ops；验收：安装 cron 时预建 0700 `/home/collin/.local/state/laneq-shadow/` 与可读 `candidates.jsonl`（或 seed 对缺失 ledger 容错），cron 日志无 `no such file or directory`，ready>=6；并确认 `/usr/local/bin/laneq-shadow-seed` 由构建/部署流程安装）。
6. **生产形态四项证据补齐**（owner: dispatcher/keeper；验收：注入真实 `DEPLOY_CANARY_SPAWN_CMD`+transcript 根、`DEPLOY_CANARY_CAPABILITY_DELETE_CMD` 拒绝型探针、控制面 inbox 可见性；同验收脚本生产重跑全 PASS rc=0，无 UNKNOWN）。

---

## 7. 迁移序与 Shadow 退出条件

| 顺序 | 动作 | 前置/校验 |
| --- | --- | --- |
| 1 | 修复线上 owner 运行态，确认 owner tick 落 `lanes/lane_events/dynconc_ticks` | `docker compose ps` + healthcheck rc=0；不得双写 SQLite |
| 2 | 按 shadow 隔离语义保留 `lane_queue` 0 行，或获批回填/切 real | shadow 未退出前禁止绕过隔离 guard；回填先 dry-run |
| 3 | 接线 `lane_bindings` 生产单写者并部署验收 | 缺少该项则五表验收永不 PASS |
| 4 | 补齐生产形态 spawn/delete/inbox 四项证据 | 同 `scripts/acceptance-bridge-canary-owner-20261221.sh` 生产重跑 rc=0 |
| 5 | Shadow 退出评估 | 五表 >0、四项证据全 PASS、shadow 登记退出路径评审；任一 FAIL/UNKNOWN 保持 shadow，禁止 cutover |

**本 lane 结论**：当前不满足 shadow 退出条件（五表线上 0 → FAIL；spawn UNKNOWN；`lane_bindings` 接线缺失；owner 线上运行态 UNKNOWN）。不得宣称 PASS/cutover。

---

## 8. 收尾与结算

- 分支：`fix/canary-6e16c99-verify-20261221`
- 基线：`6e16c990f561f366b89eff60513c6ed94fa47a55`
- Marker：`CANARY-6E16C99-VERIFY-DONE`
- 推送后自核命令：`git ls-remote origin refs/heads/fix/canary-6e16c99-verify-20261221`（要求 head ≠ 基线且唯一 >0）；`lane_notify(kind=done)` 的 `branch/commit/marker` 以该自核头为准。
- 结算：纯报告 lane；真实执行模块冒烟（reconciler-owner 冷启动 rc=0；laneq shadow owner rc=0；cron seed 隔离 rc=0/缺 ledger 反例 rc=1）；无生产写入/无部署/未改其他 lane 工作区。

### 新问题

1. **线上五表 0 与 6e16c99 owner 接线矛盾（FAIL）**：本机真实 entrypoint 冷启动后 `lanes/lane_events/dynconc_ticks/dynconc_state/dynconc_metrics` 均 >0，线上却全 0；需线上确认 owner 容器/日志/权限/DB 路径，当前运行态根因 UNKNOWN。
2. **`lane_bindings` 无生产调用方（FAIL）**：全仓仅 `internal/mailbox` 库与测试写该表，无 CLI/daemon/compose/systemd/cron 入口；验收五表 >0 不可达。
3. **`lane_queue` shadow 隔离与验收门冲突（结构性）**：shadow env `BRIDGE_DB_WRITE=0` 且隔离 `/tmp/laneq-shadow`，cron 写 `/home/collin/.local/state/laneq-shadow`；需明确验收期望并设计获批回填/cutover。
4. **cron fresh 宿主缺少 `candidates.jsonl` 会失败（FAIL_TO_IMPROVE）**：实测 `rc=1 open candidate ledger ... no such file or directory`；预建文件后 seed rc=0（6 ready/queued）。
5. **执行器可见性缺口（UNKNOWN 原因）**：无 docker、无生产 `bridge.db`、无 transcript 根、无控制面 inbox 映射；spawn 与线上运行态只能标 UNKNOWN，不以 fixture 冒充 PASS。
6. **验收脚本 `notify.inbox` 在本执行器始终 UNKNOWN**：实际 `lane_notify` 事件已真写且读回合法，但脚本只能看本机候选目录；建议 dispatcher 传入可读的 `--inbox-root` 或导出只读快照复验。
