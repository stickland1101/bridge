# laneq shadow fix 结算报告（2026-12-19）

- 分支：`fix/laneq-shadow-fix-20261219`
- 基线：`fix/laneq-shadow-preflight-20261219`（`f0058d6`）
- 结算 marker：`LANEQ-SHADOW-FIX-DONE`
- 结论：**G1-G4 四个 FAIL 根因已修复；先失败验收脚本未改语义，FAIL=4 → FAIL=0**。原始环境仍有 2 项非隔离/部署管理器 UNKNOWN（见下），完整验收在带真实 shadow serve/sink 的隔离 fixture 下为 `pass=35 fail=0 unknown=2`（exit 2，因仅存环境 UNKNOWN；无 FAIL）。

## 1. 按机制分 commit

| 机制 | commit | 修改模块 | 修复内容 |
|---|---|---|---|
| G1 shadow 队列隔离 guard | `afd52b5` | `internal/lanequeue/shadow_isolation.go`（新）、`internal/lanequeue/shadow_isolation_test.go`（新）、`cmd/bridge/laneq.go`、`deploy/docker/entrypoint-laneq-owner.sh`、`deploy/test_laneq_deploy_owner.py` | shadow 模式下 `serve`/`sink` 必须显式设置并隔离 `BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER`、`BRIDGE_LANE_SINK_LEDGER`（拒绝 `/home/collin`、`/home/bridge`、`/root` state 与 `/tmp/bridge-state` 共享路径）；统一 DB 写入开启时必须显式隔离 `BRIDGE_DB`，否则 fail-closed 拒绝启动；真实模式不套 shadow guard。entrypoint 在拉起子进程前同样拒绝缺失/生产路径。 |
| G2 shutdown marker | `2e76226` | `cmd/bridge/laneq.go`、`deploy/docker/entrypoint-laneq-owner.sh`、`scripts/laneq-deploy-owner-smoke.sh` | owner 信号清理后、serve `engine.Run` 退出并关闭 health listener 后、sink HTTP shutdown 后均输出含 `reason=shutdown` 的单行 marker；smoke 增加三项 marker 断言（owner/serve/sink）。 |
| G3 sink `/healthz` paused 可见性 | `a61844e` | `internal/laneqsink/sink.go`、`internal/laneqsink/health_test.go`（新） | `/healthz` 保持 `detail="ok mode=<mode>"` 兼容，同时返回 `mode` 与显式布尔 `paused`（`false` 也不省略）；单测覆盖 shadow paused=false/true。 |
| G4 healthcheck mode guard | `ea0603b` | `deploy/docker/healthcheck-laneq.sh`、`deploy/test_laneq_deploy_owner.py` | healthcheck 解析两端 `/healthz` JSON：serve 校验 `ok=true`、`role=laneq-serve`、`paused=false`、`loop_started=true`、`degraded=false`、`consecutive_errors=0`；sink 校验 `detail=ok mode=shadow`、`mode=shadow`、`paused=false`。real/paused/degraded/坏 JSON 均非零失败。 |

验收脚本 `scripts/laneq-shadow-preflight-acceptance.sh` 未修改：`git diff --exit-code f0058d6 -- scripts/laneq-shadow-preflight-acceptance.sh` 通过（无差异）。

## 2. 验证命令与结果（脱敏原文）

### 2.1 Go / deploy 回归

- 命令：`go test ./internal/lanequeue ./internal/laneqsink ./cmd/bridge ./internal/dispatch -count=1`
  - 结果：`ok github.com/stickland1101/bridge/internal/lanequeue`、`internal/laneqsink`、`cmd/bridge`、`internal/dispatch` 全部 `ok`，`RC=0`。
- 命令：`python3 deploy/test_laneq_deploy_owner.py -v`
  - 结果：`Ran 10 tests in 2.662s` / `OK`（含新增 shadow 隔离拒绝 3 例与 healthcheck guard 3 例）。

### 2.2 冒烟节（真启动 + 真 healthcheck）

- 修改模块：owner entrypoint（真子进程 supervisor）、`bridge laneq sink`（shadow）、`bridge laneq serve`（暂停感知 + `/healthz`）、`deploy/docker/healthcheck-laneq.sh`。
- 确切命令：
  1. `bash scripts/laneq-deploy-owner-smoke.sh`
  2. 连续复跑 3 次：`for i in 1 2 3; do timeout -k 5 90 bash scripts/laneq-deploy-owner-smoke.sh ...; done`
  3. 另起真实隔离 fixture + 真二进制 entrypoint（`/tmp/lane-shadow-fix-20261219/run-acceptance-fixture.sh`）并调用真实 healthcheck 与验收脚本。
- 结果原文（脱敏）：
  - `sink /healthz`：`{"detail":"ok mode=shadow","mode":"shadow","paused":false}`
  - `serve /healthz (initial)`：`ok=true, role="laneq-serve", paused=false, loop_started=true, ticks=1`
  - `healthcheck-laneq: OK`
  - shadow 记账：`mode="shadow", outcome="shadow", http_status=200, lock_result="acquired"`，`codeg` 未调用。
  - pause：`paused: True ticks: 4 ok: True`；pause 期间 `smoke-2 state=queued sink_records=0`；resume 后 `smoke-2` dispatched 并新增 shadow 记录。
  - SIGTERM：`entrypoint rc=0 children_stopped=yes ports_closed=yes shutdown_markers=owner,serve,sink`；entrypoint log 尾部原文：
    - `laneq sink: shutdown reason=shutdown`
    - `laneq serve: shutdown reason=shutdown`
    - `laneq-owner: shutdown reason=shutdown`
  - 结束：`SMOKE_OK`；连续 3 次复跑均 `rc=0 last=SMOKE_OK`。
  - fixture 真 healthcheck：`fixture healthcheck=OK health_port=<redacted loopback port> sink_port=<redacted loopback port>`。

### 2.3 先失败验收脚本

1. 无 fixture 原始环境：
   - 命令：`cd /work/bridge-lane-27140-11134/bridge && bash scripts/laneq-shadow-preflight-acceptance.sh`
   - 结果：`SUMMARY pass=23 fail=0 unknown=6`（`rc=2`）；四个原 FAIL（`shadow_queue_isolation_guard` / `shutdown_marker` / `sink_health_paused_observable` / `healthcheck_mode_guard`）均为 `PASS`。
2. 隔离 fixture + 真实运行中 owner/shadow serve/sink：
   - 命令（脚本内部）：`LANEQ_ENV_FILE=/tmp/lane-shadow-fix-20261219/fixture/laneq.env BRIDGE_LANE_HEALTH_LISTEN=127.0.0.1:<port> BRIDGE_LANE_SINK_LISTEN=127.0.0.1:<port> bash scripts/laneq-shadow-preflight-acceptance.sh`
   - 结果：`SUMMARY pass=35 fail=0 unknown=2`（`rc=2`）；`runtime.env_file/permissions/parse`、`mode_safe`、`real_flag_off`、`paused_off`、`token_present`、`queue_isolation`、`queue_db`、`state_dir`、`serve_health`、`sink_health`、`process_no_orphan` 均 `PASS`。

### 2.4 UNKNOWN 处置（fixture 能补的已补，不能补的注明原因）

| UNKNOWN | 处置 | 说明 |
|---|---|---|
| `runtime.env_file` | 已补 PASS | 使用隔离 fixture `LANEQ_ENV_FILE=/tmp/lane-shadow-fix-20261219/fixture/laneq.env`（0600、合成假 token，不含真实凭据），并驱动真实进程。 |
| `runtime.state_dir` | 已补 PASS | 隔离 queue 路径祖先 `/tmp/lane-shadow-fix-20261219/fixture` 存在且可写；不写生产 state 目录。 |
| `runtime.serve_health` / `runtime.sink_health` | 已补 PASS | 真实启动 shadow sink + serve 后 loopback 实测 200 且字段满足契约。 |
| `runtime.queue_db` | 已补 PASS | 真实 serve 启动后在隔离路径创建 mode=600 队列 DB。 |
| `runtime.backends_json` | 无法隔离 fixture，保留 UNKNOWN | 脚本硬编码只查 `/home/collin/.config/bridge/backends.json`、`/home/bridge/.config/bridge/backends.json`、`/etc/bridge/backends.json`；在本容器创建这些生产/宿主路径会越过隔离目录并伪造部署环境，因此不写；真实服务的 backends 使用隔离 `/tmp/.../fixture/backends.json`。 |
| `runtime.deployment_manager` | 无法诚实 fixture，保留 UNKNOWN | 容器无 docker 二进制/daemon；有 `/usr/bin/systemctl` 但无 active `bridge-laneq-owner.service`/`bridge-laneq-sink.service`；不能用假 systemctl 冒充真实部署管理器。 |

## 3. 新问题 / 观察节

- 未发现 G1-G4 之外的新代码缺陷或阻塞问题。
- 运行观察：首次执行 `scripts/laneq-deploy-owner-smoke.sh` 被工具 180s 超时中断（日志停在 pause 等待段、无失败断言输出，留下临时 work 目录）；清理后独立重跑及连续 3 次复跑均 `SMOKE_OK`，未复现，不计为产品缺陷，但保留记录供后续排查偶发慢启动/等待。
- 验证边界：全仓 `go test ./... -count=1` 在 300s 工具窗口内未跑完（输出到该时点已完成的包均 `ok`，`cmd/acp-remote` 单项 132s）；受改包定向测试全部通过，未把未完成的全仓结果记为 PASS。
- 契约注意：G4 按前置报告要求校验 `paused=false`，因此 `bridge laneq pause` 暂停窗口内 healthcheck 会判不健康（compose 未配置基于 unhealthy 自动重启）；这是预期 fail-visible 语义，运维 pause 演练需知悉。
- 本报告为纯报告提交，仅新增 `reports/laneq-shadow-fix-20261219.md`，无生产配置/凭据写入。
