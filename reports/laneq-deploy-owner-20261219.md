# laneq deploy-owner wiring + missing-db empty-state 合入报告（20261219）

- 分支：`fix/laneq-deploy-owner-20261219`
- 基线：`origin/beta` @ `e9097ed`（含 `f096a22`/`6295`；`c67b2d2`、`0af4e01` 已在该祖先链上）
- 隔离 worktree：`/tmp/lane-laneq-deploy-owner-20261219/wt-20261218202353-27403`
- Marker：`LANEQ-DEPLOY-OWNER-DONE`
- 范围：仓内可控部署接线、健康检查、fail-closed 环境/模式守卫、回归测试与本地真实冒烟。**未部署生产、未重启生产 codeg、未执行生产 canary、未触碰生产 `~/.local/state/bridge/` 或真实凭据。**

## 1. 结果摘要

- 新增 `bridge laneq` 常驻 owner 接线：`laneq serve` 的 loopback `/healthz`、`Engine.OnTick` 活跃心跳、compose profile `laneq` 的 `laneq-owner`、systemd sink/owner 双单元、fail-closed entrypoint/healthcheck。
- shadow 为默认且是唯一默认行为：`entrypoint` 拒绝 `real`，除非同时有 `BRIDGE_LANE_SINK_MODE=real`、`BRIDGE_LANE_ALLOW_REAL=1`、非空 `CODEG_TOKEN`；systemd sink 显式固定 `-sink-mode shadow`。本支未启用真实派发。
- `c67b2d2` 的缺库空态修复已确认在 `origin/beta` 祖先链；本次回归验证 `TestUnifiedDashSourcesObservedAndMissingNoData` 通过，未重做/未回退该修复。
- 回归：`go build ./...` 通过；相关 Go 包测试通过；`python3 deploy/test_laneq_deploy_owner.py` 6/6 通过；全部 `deploy/test_*.py` 与 `deploy/check_mcp_relay_override.py` 通过；真实本地冒烟（entrypoint 启动 sink+serve、shadow 记账、pause/resume、SIGTERM 清理）`SMOKE_OK`。
- 本环境无 Docker daemon、无 codeg 可执行文件/真实 `~/.codeg`/`~/.claude/settings.json`、无 sqlite3；compose 容器启动与 real codeg 路径无法在本环境实跑，只能静态验证并留待 canary。systemd 新单元已用 `systemd-analyze verify` 离线验证。

## 2. 改动清单

| 路径 | 改动 |
|---|---|
| `cmd/bridge/laneq.go` | `serve` 增加 `-health-listen`（默认读 `BRIDGE_LANE_HEALTH_LISTEN`，空=关闭；`-once` 不监听）；启动前校验 loopback，信号上下文建立后挂载健康监听 |
| `cmd/bridge/laneq_health.go` | 新增 `laneqHealthState`（原子计数、loop_started/ticks/last_ok/paused）、仅 GET `/healthz` 的 loopback handler（404/405/503、`Cache-Control: no-store`、不泄露错误文本/路径/token）、`validateLaneqHealthListen`、`attachLaneqHealth`（包装 `engine.OnTick`） |
| `internal/lanequeue/dispatcher.go` | `Engine.OnTick func(res TickResult, err error)` 可选钩子；`Run` 的 tick 完成后调用，不改变 Tick 语义 |
| `cmd/bridge/laneq_health_test.go` | 健康监听 loopback 校验、生命周期/503/405/404/错误文本不泄露测试 |
| `internal/lanequeue/run_hook_test.go` | `Engine.Run` 调用 `OnTick` 回归测试 |
| `deploy/docker/entrypoint-laneq-owner.sh` | 新增（0755）：解析 0600/0400 env 文件（逐行 `KEY=VALUE`，不 `source`/不执行，进程环境优先）；校验 loopback 地址/端口、mode、token、`backends.json`；先起 `laneq sink` 并轮询 `/healthz` 就绪，再起 `laneq serve`；`wait -n` 任一子进程退出则非零，TERM/INT 干净清理子进程 |
| `deploy/docker/healthcheck-laneq.sh` | 新增（0755）：依次检查 serve `BRIDGE_LANE_HEALTH_LISTEN`（默认 8790）与 sink `BRIDGE_LANE_SINK_LISTEN`（默认 8791）的 `/healthz` |
| `deploy/docker/laneq.env.example`、`deploy/systemd/laneq.env.example` | 占位 token 示例；注明 0600/0400，`real` 需 `BRIDGE_LANE_ALLOW_REAL=1`+`CODEG_TOKEN`，token 不入 compose/argv |
| `deploy/docker/compose.control.yml` | 新增 profile `laneq` 的 `laneq-owner`（继承 control 镜像、loopback 默认端口、shadow 默认、只读 config/可写 state/`/tmp` 挂载、`pids_limit: 128`、`mem_limit: ${BRIDGE_LANE_OWNER_MEM_LIMIT:-256m}`、healthcheck `healthcheck-laneq`）；更新注释服务计数为 9 常驻 + 3 profile 服务 |
| `deploy/docker/Dockerfile` | control 阶段安装 `entrypoint-laneq-owner.sh` 与 `healthcheck-laneq` 并 `chmod 0755`；更新 control 镜像描述 |
| `deploy/docker/run-control-compose.sh` | 仅当 `/home/collin/.config/bridge/laneq.env` 存在且为可读普通文件且权限 0600/0400 时追加 `--profile laneq`；文件存在但权限/类型不安全则在停旧服务前 exit 2；启用时自检 8790/8791 `/healthz` |
| `deploy/systemd/bridge-laneq-sink.service`、`deploy/systemd/bridge-laneq-owner.service` | 新增：sink 固定 `-sink-mode shadow`/loopback 8791，owner 固定 `/dispatch`/8790；`EnvironmentFile=/etc/bridge/laneq.env`、`Restart=always`、`MemoryHigh=128M/MemoryMax=256M`、`NoNewPrivileges`、`UMask=0077`；宿主单元不启用 `ProtectSystem/ProtectHome/PrivateTmp` 以允许写 state 与共享 `/tmp` 锁探针 |
| `deploy/test_laneq_deploy_owner.py` | 新增 6 项回归：compose profile/服务契约、Dockerfile 安装、systemd 默认 shadow/loopback、entrypoint 0600 文件解析/real 拒绝/token 不入 argv/坏权限拒绝/子进程清理 |
| `scripts/laneq-deploy-owner-smoke.sh` | 新增真实进程级冒烟：0600 env 文件 + 合成 token + 本地 fake `/v1/health` 后端，启动真实 sink+serve，验证 shadow 记账、pause 阻止新派发、resume 恢复、SIGTERM 清理 |
| `deploy/test_container_memory_limits.py` | `_CONTROL_LIMITS` 增 `laneq-owner: BRIDGE_LANE_OWNER_MEM_LIMIT:-256m`；systemd 护栏覆盖两个 laneq 单元并纳入 `systemd-analyze verify` |
| `deploy/test_dockerfile_control_cred_image.py` | 受控更新：允许 `laneq-owner` 成为第三个 profile 服务，仍拒绝其他既有服务擅自加 profile |
| `deploy/docker/README.control-compose.md`、`deploy/docker/control.env.example`、`docs/container-memory-limits.md` | 同步 laneq-owner 服务/profile/canary 启用与回滚命令、内存限制与 env 示例 |

## 3. 失败验收（先红灯，再实现）

命令（在临时 archive 的 `origin/beta` 代码上放入最终测试文件后执行；完整输出留档 `/tmp/laneq-deploy-owner-acceptance-pre.txt`）：

```bash
# 基线 origin/beta @ e9097ed
python3 deploy/test_laneq_deploy_owner.py
go test ./cmd/bridge
go test ./internal/lanequeue
```

基线关键结果原文（节选）：

```text
FAIL: test_laneq_owner_is_profile_gated_resident_shadow_service
AssertionError: unexpectedly None : compose.control.yml must define laneq-owner

FileNotFoundError: [Errno 2] No such file or directory: '.../deploy/docker/entrypoint-laneq-owner.sh'

AssertionError: 'COPY deploy/docker/entrypoint-laneq-owner.sh /usr/local/bin/entrypoint-laneq-owner.sh' not found
Ran 6 tests ... FAILED (failures=2, errors=4)

cmd/bridge/laneq_health_test.go:22:13: undefined: validateLaneqHealthListen
internal/lanequeue/run_hook_test.go:15:3: unknown field OnTick in struct Engine
FAIL
```

说明：基线无 laneq 常驻部署、无健康端点/OnTick 钩子，因此失败验收红灯成立；实现后同一套测试转绿。

## 4. 缺失 DB 空态修复（c67b2d2）确认

```bash
git merge-base --is-ancestor c67b2d2 HEAD   # rc=0
git merge-base --is-ancestor 0af4e01 HEAD   # rc=0
go test ./internal/dash -run TestUnifiedDashSourcesObservedAndMissingNoData -count=1 -v
```

结果：`PASS`；缺库配置返回 `observed=false / status=no_data` 空态而不建库/不 fallback 到旧卡片。未修改 `internal/dash`。

## 5. 回归与单元测试

执行命令：

```bash
go build ./...
go vet ./cmd/bridge ./internal/lanequeue
go test -p 3 ./internal/stateowner ./internal/bridgedb ./internal/credbroker ./internal/credevents \
  ./internal/dash ./internal/enroll ./internal/fslock ./internal/lanequeue ./internal/relayctl \
  ./internal/sched ./internal/sessionlog ./internal/taskqueue ./cmd/bridge
# 全部 ok；cmd/bridge 约 44s，lanequeue 约 23s
```

关键用例结果：

```text
TestUnifiedDashSourcesObservedAndMissingNoData PASS
TestValidateLaneqHealthListenLoopbackOnly PASS
TestLaneqHealthHandlerLifecycle PASS
TestEngineRunInvokesOnTickHook PASS
TestDuplicateDoneDoesNotDoubleDispatch PASS
```

Python deploy 回归：

```bash
python3 deploy/test_laneq_deploy_owner.py        # Ran 6 tests ... OK
python3 deploy/test_container_memory_limits.py   # Ran 9 tests ... OK
python3 deploy/test_dockerfile_control_cred_image.py  # Ran 10 tests ... OK
python3 deploy/check_mcp_relay_override.py       # PASS static ... MCP-RELAY-OVERRIDE-CHECK-OK
for t in deploy/test_*.py; do python3 "$t" || exit 1; done  # 全部 32 个测试脚本通过
```

脚本语法/单元：

```bash
bash -n deploy/docker/entrypoint-laneq-owner.sh \
  deploy/docker/healthcheck-laneq.sh \
  deploy/docker/run-control-compose.sh \
  scripts/laneq-deploy-owner-smoke.sh
systemd-analyze verify <临时 /bin/true 替换 ExecStart 的 bridge-laneq-sink.service>  # rc=0
systemd-analyze verify <临时 /bin/true 替换 ExecStart 的 bridge-laneq-owner.service> # rc=0
```

## 6. 真实冒烟（非仅 unit）

脚本：`scripts/laneq-deploy-owner-smoke.sh`（真实启动编译出的 `bridge laneq sink` + `bridge laneq serve` 经 entrypoint；使用 0600 临时 env 文件、合成 token、本地 fake HTTP `/v1/health` 后端、独立临时 queue DB/ledger/锁根；未接触真实 codeg/生产状态）。

命令：

```bash
WT=$(cat /tmp/lane-laneq-deploy-owner-20261219/current-wt)
cd "$WT"
go build -o /tmp/laneq-deploy-owner-bridge ./cmd/bridge
BRIDGE_BIN=/tmp/laneq-deploy-owner-bridge bash scripts/laneq-deploy-owner-smoke.sh \
  | tee /tmp/laneq-deploy-owner-smoke-raw.txt
```

脱敏后的结果原文（动态端口、临时工作目录与 PID 已替换；未包含任何真实 token）：

```text
== laneq deploy-owner smoke ==
work=<SMOKE_WORK> bin=/tmp/laneq-deploy-owner-bridge sink=127.0.0.1:<SINK_PORT> health=127.0.0.1:<HEALTH_PORT> backend=127.0.0.1:<BACKEND_PORT>
--- sink /healthz ---
{"external_id":"","detail":"ok mode=shadow"}
--- serve /healthz (initial) ---
{"consecutive_errors":0,"degraded":false,"interval_ms":1000,"loop_started":true,"ok":true,"paused":false,"pid":<PID>,"role":"laneq-serve","ticks":1,"total_errors":0}
healthcheck-laneq: OK
--- enqueue smoke-1 and wait shadow dispatch ---
ticket: lq-20261218-081b330f12145a8b
dispatch_id: smoke-1
state: queued
--- sink-ledger smoke-1 record ---
{"seq": 1, "dispatch_id": "smoke-1", "ticket_id": "lq-20261218-081b330f12145a8b", "mode": "shadow", "outcome": "shadow", "http_status": 200, "project": "bridge", "lock_result": "acquired", "detail": "shadow validated: project=bridge folder=74 model=gptload/deepseek-v4.1-flash thinking=xhigh reserve=16384 lock=acquired; no settings/codeg dispatch"}
completed: lq-20261218-081b330f12145a8b state=completed dispatch_id=smoke-1
--- pause owner ---
pause: paused=true reason=smoke pause rollback
paused: True ticks: 3 ok: True
--- enqueue smoke-2 while paused; expect no new shadow dispatch ---
dispatch_id: smoke-2
state: queued
paused: smoke-2 state=queued sink_records=0
--- resume rollback; expect smoke-2 shadow dispatch ---
resume: paused=false reason=-
--- serve /healthz final ---
{"consecutive_errors":0,"degraded":false,"interval_ms":1000,"loop_started":true,"ok":true,"paused":false,"pid":<PID>,"role":"laneq-serve","ticks":7,"total_errors":0}
--- SIGTERM entrypoint; expect clean exit and no surviving children ---
entrypoint rc=0 children_stopped=yes ports_closed=yes
--- sink-ledger summary ---
{"seq": 1, "dispatch_id": "smoke-1", "mode": "shadow", "outcome": "shadow", "http_status": 200, "project": "bridge", "lock_result": "acquired"}
{"seq": 2, "dispatch_id": "smoke-2", "mode": "shadow", "outcome": "shadow", "http_status": 200, "project": "bridge", "lock_result": "acquired"}
SMOKE_OK
```

覆盖结论：真实进程启动、sink shadow 记账（无 settings/codeg 调用）、serve `/healthz` 活跃心跳、健康检查脚本、pause 阻止新派发、resume 回滚恢复、SIGTERM 干净退出且端口释放。

## 7. 部署 canary 清单（本环境未执行；交下一阶段执行）

### 前置

1. 确认目标宿主控制面有 Docker 与新的 `bridge-control:local` 镜像（由 `deploy/docker/Dockerfile` control 阶段构建）；确认 `/home/collin/.config/bridge/backends.json` 存在且现有 9 个常驻服务健康。
2. 仅在宿主创建 `laneq.env`（不写入 git/control.env/compose environment/argv）：
   ```bash
   umask 077
   python3 -c 'import secrets; print("BRIDGE_LANE_DISPATCH_TOKEN=" + secrets.token_urlsafe(32))' \
     > /home/collin/.config/bridge/laneq.env
   printf '%s\n' 'BRIDGE_LANE_SINK_MODE=shadow' >> /home/collin/.config/bridge/laneq.env
   chmod 0600 /home/collin/.config/bridge/laneq.env
   ```
   不要设置 `BRIDGE_LANE_ALLOW_REAL=1` 或 `BRIDGE_LANE_SINK_MODE=real`；不要添加 `CODEG_TOKEN`（canary 默认 shadow，不触达 codeg）。
3. 构建/上线前静态门：`python3 deploy/test_laneq_deploy_owner.py`、`python3 deploy/test_container_memory_limits.py`、`bash -n ...`。
4. 只选一种常驻管理方式（compose profile 或 systemd 双单元）；**不得同时启用两者**，避免两个 owner 同时驻留。选择 systemd 时额外准备 `/etc/bridge/laneq.env`（0600/0400）并确认 `/usr/local/bin/bridge` 为新二进制；选择 compose 时确认 `run-control-compose.sh` 检测到 0600/0400 `laneq.env` 后自动带 `--profile laneq`，或显式只起 canary 服务。

### 启用 canary（推荐先单独启用 profile，不动既有 9 服务）

```bash
cd <repo>
sudo docker compose -f deploy/docker/compose.control.yml \
  --env-file deploy/docker/control.env \
  --profile laneq up -d laneq-owner
sudo docker ps --filter name=bridge-laneq-owner --format '{{.Names}} {{.Status}}'
curl -fsS http://127.0.0.1:8790/healthz   # 期望 ok:true loop_started:true paused:false role:laneq-serve
curl -fsS http://127.0.0.1:8791/healthz   # 期望 {"external_id":"","detail":"ok mode=shadow"}
sudo docker inspect --format '{{json .State.Health}}' bridge-laneq-owner
```

注意：`run-control-compose.sh` 在全栈发布时若检测到 0600/0400 `laneq.env` 会自动追加 `--profile laneq`；若只要全栈不带 laneq，先不要创建该文件。

### 验收

- 容器内 `laneq sink /healthz` 显示 `mode=shadow`；`laneq serve /healthz` 为 200 且 `loop_started=true`、`consecutive_errors=0`；healthcheck 为 healthy。
- 用低风险 ticket 验证 shadow：观察 `bridge laneq sink-log` 出现 `mode=shadow/outcome=shadow/http_status=200/lock_result=acquired`；确认无 codeg 调用、Pi settings 未变化、无新建 codeg 会话；随后确认队列可 `pause` 阻止新派发、`resume` 恢复（必要时只在隔离/测试队列执行，不在生产队列随意 enqueue）。
- 检查 `/tmp/dispatch-lock-<project>` 释放、`/home/collin/.local/state/bridge/laneq-sink.jsonl` 权限与行数，日志无 token。
- 真实派发（`real`）**不在本 canary 范围**；若后续人工评审启用，必须单独变更：`BRIDGE_LANE_SINK_MODE=real` + `BRIDGE_LANE_ALLOW_REAL=1` + `CODEG_TOKEN`，并按 sink 报告调大 serve `-dispatch-timeout`（避免默认 15s 小于 sink 30s spawn 时限），且另走 canary 流程。

### 回滚

```bash
# 先停新派发（可选但推荐）
bridge laneq pause -db <queue.db> -reason "laneq canary rollback"
# 停掉 laneq-owner（默认 shadow 无 codeg/设置副作用）
sudo docker compose -f deploy/docker/compose.control.yml \
  --env-file deploy/docker/control.env --profile laneq stop laneq-owner
# 彻底移除 orphan/容器（保留 ledger 审计证据，除非确认无 inflight 后归档）
sudo docker compose -f deploy/docker/compose.control.yml \
  --env-file deploy/docker/control.env --profile laneq down --remove-orphans laneq-owner
# 若要持久回滚全栈自动 profile：移走/删除 /home/collin/.config/bridge/laneq.env
```

systemd 路径对应：`sudo systemctl disable --now bridge-laneq-owner.service bridge-laneq-sink.service`；如需保留证据不删 ledger。不要删除生产状态文件；恢复旧镜像/旧配置后按既有 9 服务流程核验。

## 8. 新问题与残余限制

1. **本容器无 Docker daemon**：compose 实际容器启动、镜像 `docker build`、容器内 `/healthz` 运行在本环境无法执行；只做了 YAML/静态测试、Python 契约测试、`bash -n`、以及离线的 `systemd-analyze verify`。真实 compose canary 必须在有 Docker 的控制面执行第 7 节清单。
2. **无 codeg/真实状态**：本环境无 `codeg` 可执行文件、`~/.codeg`、`~/.claude/settings.json` 及 `~/.config/bridge/pi-sync/settings.json` 消费方；`real` 模式（settings 同步、spawn 证明、`CODEG_TOKEN`）仅做静态 fail-closed 守卫测试，未做真实 codeg 冒烟，不能声称 real 已可用。
3. **shadow 运行时语义**：真实 `serve` 的 pause/resume 通过队列 DB 生效；本冒烟用合成 token 与本地 fake 后端覆盖了 shadow 记账/pause/resume/SIGTERM 清理；真实生产队列的控制面 canary 仍须按第 7 节观察 `sink-log` 与无 codeg 副作用。
4. **`run-control-compose.sh` 自动 profile 的运维语义**：只要宿主存在 0600/0400 `laneq.env`，全栈发布脚本就会带 `--profile laneq`。若执行仅 `stop laneq-owner` 而不移走 env 文件，下一次全栈发布仍会自动拉起；持久回滚须同时移走/禁用该文件（或显式改用不带该文件的部署流程）。
5. **systemd 单元为本托管机型假设**：`User=collin`、`/usr/local/bin/bridge`、`/etc/bridge/laneq.env`、`/home/collin/.config/bridge/backends.json` 是宿主约定；若控制面路径/用户不同，canary 前需用 drop-in 调整并重新 `systemd-analyze verify`。本环境未安装/启用这些 systemd unit。
6. **real 超时参数残余风险**（继承 sink 报告）：serve 默认 `-dispatch-timeout=15s` 小于 sink 默认 spawn 超时 `30s` 加设置切换；shadow 不受影响；启用 real 前必须显式调大 serve timeout，不在本支默认改动。
7. **未修改生产**：未部署/重启任何服务，未写生产 owner 配置，未执行生产 canary；部署与回滚命令仅作为第 7 节操作清单。

LANEQ-DEPLOY-OWNER-DONE
