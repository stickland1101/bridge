# 去自设限制结算（2026-12-19，fix/no-self-imposed-limits-20261219）

原则：外部/用户定义的真实硬边界（A）保留；凭经验拍出的默认并发/会话/队列/成本/预留/资源帽（B）从代码与示例默认值移除（0=不限或字段缺省），改由实测 RSS/CPU/余量、OOM/失败信号、连续失败退避/熔断驱动；无遥测时不预设帽。旧行为夹具改为显式参数，不依赖默认值。

## A/B 清单与处置

| 类别/限制 | 位置 | A/B | 处置 |
|---|---|---|---|
| 舰队 8–18、补 13、DS1–2、subq 官方 10、MemAvailable<100MB 门 | 既有调度/运维策略与代码真内存门 | A | 保留，不改 |
| 结构/输入安全边界：prompt 1MiB、dispatch/task-class/depends/error-detail、body/payload/metadata、IO/stack/timeout、dangerous prefixes/CleanRoot | internal/sched/envsep/a2aserver/executor 等 | A | 保留 |
| 队列硬上限 max_depth 512 / backtest 64；中继 MAX_CONN_HARD_CAP=1024 | internal/lanequeue、deploy/codeg-mcp-relay.py | A | 保留（仅显式配置可达） |
| 槽位策略 13/18/8/30s | internal/lanequeue/control.go | A | 保留为显式操作策略；默认队列深度不再由它推导自设帽 |
| 观测窗口 180s、采样间隔 15s | internal/sched/plateau.go | A | 保留（阶段观测/采样，不是成本预设） |
| settle grace cap 30m / 迁移隔离与 tar 边界 / 会话备份保留上限 | internal/sessionclient、cmd/acp-remote/migrate_preserve*、deploy/session-backups-retention.py | A | 保留安全/时延边界 |
| 中继规范重建 pids_limit=256 | deploy/relay-spec-guard.py、deploy/watchdog/canonical/relay-rebuild-spec.json | A | 保留为显式宿主规范校验；compose/systemd 默认不再预置 |
| 资源/会话默认帽：reserve 512MB、safety 1.3、ceiling 256、min 1；max-jobs 4/max-sessions=max-jobs；动态容量公式 -1 与 adapter safety 64 | internal/config、internal/server、cmd/bridge/serve.go | B | 默认 0/unlimited 或 1.0；无正数显式配置不启用固定帽 |
| 路由/调度自设估算：reserve_slots、负载/内存百分比、pressure/resume 成本、本地 CLI/adapter 帽、成本 map 默认值、affinity TTL/max_entries/wait、plateau 成本/唤醒/gate | internal/sched/{policy,decide,plateau,plateau_bucket}.go | B | 默认 0/缺省；未知遥测不放行时也不制造帽；实测 RSS 优先；失败/真实压力才退避；移除预留表 256 条帽 |
| 本地内存计算 -1 与 `+64/-64` 估算 | internal/sched/decide.go | B | 改 localMemFits(headroom, need)：未知按不设帽、实测 0 才拒绝；adapter 归属仅真实不足 |
| 队列：max_depth 26、backtest 4、max_batch 64、settle tickets 64、list limit、laneqshadow 64/4/64 | internal/lanequeue、cmd/bridge/laneq.go、internal/laneqshadow/runner.go、deploy 文档 | B | 默认 0=不限；只显式正数才限制；更新帮助与测试 |
| mailbox attempts 5/rate 30/poll20/maxpoll50 | internal/mailbox | B | 默认 0=不限；负值 normalize；死信扫仅显式正数门控 |
| 回测 action cache 512 条/64MiB；envsep 四默认帽 1024/50/8192/7200 | internal/backtest、internal/envsep | B | 默认 0=不限；显式正数生效；负值校验 |
| 通道稳定模型 in-flight min/max/hardcap | internal/channelhealth | B | 默认 0；仅显式正数形成边界 |
| 清理：reap max_kills 20、zombie max_close 5、orphan max_kills/destroy pgids 10 | internal/sched/{reap,zombieclose}.go、internal/server/orphan.go、cmd/bridge | B | 默认 0=不限/不杀；显式正数仍截断；dry-run 语义保留 |
| 准入默认：executor max-concurrent 回退 2、enroll 默认 2 与 >64 拒绝、relay 默认 256、suspend 16、coldstart pending 32 | internal/executor、internal/enroll、internal/relay、cmd/acp-remote | B | 默认 0=不限；负值 normalize；示例/标志同步 |
| 内存自设帽：GOMEMLIMIT 64/96/128MiB、GOGC 75；antigravity 的 resume 尝试/等待/UV 线程；`-sync-max-mb 64` | cmd/{bridge,cred-broker,a2a-server,acp-remote}/main.go、internal/agents/spec.go、cmd/acp-remote/main.go | B | 移除 memtune 预设与 spec 注入；仅模板/驱动显式 env 生效；sync-max-mb 默认 0=不限 |
| dash kaggle budget 10、settings max_load_per_cpu<=0 拒绝 0 | internal/dash | B | 默认 0；0/不限合法，负值 400 |
| provider-status 历史 cap 500（及显式 >1,000,000 被忽略） | deploy/provider-status-retention.py | B | 默认 0=保留全部历史；仅显式正数 cap；不设自设上界 |
| 部署默认：compose 512m/2g、pids_limit 256/512/1024、cpus 2.0；systemd MemoryHigh/Max、CPUQuota 180%、TasksMax 512；workspace 线程池 4；relay 默认 64；session-mem 300；Windows 回退 2 | deploy/{docker,systemd,windows}、deploy/*.sh、deploy/codeg-mcp-relay.py、deploy/codeg-mcp-workspace.py，示例/文档 | B | 默认 0/不设限制、删除固定线程池/回退；只显式 env/覆盖变量或规范才设边界；示例同步 |

## colab-lab 只读同类问题清单（未跨仓修改）

- `kaggle/bootstrap.py:117,1532`：`MAX_SESSIONS` 默认 2 / `-max-sessions` 自设会话帽。
- `tests/test_kaggle_stagger_plan_20261218.py`：`DEFAULT_MAX_CONCURRENT == 5`。
- `tests/test_kaggle_provider_sessions_max_20261215.py`、`tests/test_ms_tunnel_selfheal_20261210.py`：会话/并发上限相关夹具。
- `harness/kaggle_lease.py`：`DEFAULT_MAX_CONCURRENT = DEFAULT_ONLINE_TARGET + DEFAULT_SUCCESSOR_SLOTS`、`max_starts_per_day` 日启动帽。
- `harness/admin_pools.py`：`max_concurrent` 池上限。
- `tests/test_sentinel.py`：`test_sentinel_slot_defaults_to_2_when_max_concurrent_ge_3` 槽位默认 2。

## 测试（HEAD 实测，原始 rc）

| 命令 | 结果 | rc |
|---|---|---|
| `go test ./internal/agents -count=1 -timeout=300s` | ok 0.057s | 0 |
| `go test ./internal/sched -count=1 -timeout=300s` | ok 5.031s | 0 |
| `go test ./internal/laneqshadow -count=1 -timeout=300s` | ok 0.227s | 0 |
| `go test ./internal/lanequeue -count=1 -timeout=300s` | ok 14.813s | 0 |
| `go test ./cmd/bridge -count=1 -timeout=300s` | ok 53.904s | 0 |
| `go test ./cmd/acp-remote -count=1 -timeout=300s` | ok 95.720s | 0 |
| `go test ./cmd/a2a-server -count=1 -timeout=300s` | ok 0.127s | 0 |
| `go test ./cmd/cred-broker -count=1 -timeout=300s` | no test files（编译通过） | 0 |
| `python3 deploy/test_provider_status_retention.py` | 15 tests OK | 0 |
| `python3 deploy/test_container_memory_limits.py` | 9 tests OK | 0 |
| `python3 deploy/test_laneq_deploy_owner.py` | 11 tests OK | 0 |
| `python3 deploy/test_codeg_mcp_relay_conn_limit.py` | 22 tests OK | 0 |
| `python3 deploy/test_codeg_mcp_relay_memtune.py` | 4 tests OK | 0 |
| `python3 deploy/test_acp_remote_sync.py` | 9 tests OK | 0 |

前序提交 `1df98b9` 已实跑通过：`internal/config`、`internal/server`、`internal/executor`、`internal/enroll`、`internal/mailbox`、`internal/backtest`、`internal/dash`、`internal/router`、`internal/channelhealth`、`internal/lanequeue`、`cmd/bridge`、`cmd/acp-remote`（均 rc=0）。

## 真启动/真调用冒烟（原始 rc）

- 构建：`go build -o /tmp/nolimit-smoke-r5/bin/bridge ./cmd/bridge` → `BUILD_BRIDGE_RC=0`；`go build -o /tmp/nolimit-smoke-r5/bin/acp-remote ./cmd/acp-remote` → `BUILD_ACP_RC=0`。
- `HOME=/tmp/nolimit-smoke-r5/home BRIDGE_STATE_DIR=/tmp/nolimit-smoke-r5/state /tmp/nolimit-smoke-r5/bin/bridge sched status` → `SCHED_STATUS_RC=0`；输出 `mode: observe`、`budget: max_local_cli=0 reserve=0MB safety=0MB adapter_cap=memory-only (max_local_adapters=0 ignored)`、`admission: enabled=true ... gate=0MB reserve=0MB fallback=0`、真实宿主 `mem_avail=11355MB load1=4.26 cpu=2`。
- 真启动 dash：`HOME=... BRIDGE_STATE_DIR=... /tmp/nolimit-smoke-r5/bin/bridge dash -listen 127.0.0.1:18899 -interval 5 -events-file '' -tasks '' -exec-queue '' -lane-queue '' -relay-control '' -relay-status '' -leases .../state/leases.json -sched .../state/sched.json`；`/api/sched` HTTP `200`（982B），`/api/settings` HTTP `200`（2961B），`DASH_EXIT_RC=0`。sched 返回 `max_local_cli=0,max_local_adapters=0,admission.gate_mb=0,reserve_mb=0,wake_burst=0,wake_rate_s=0`；settings `ok=True`，sched local/remote/colab/kaggle/modelscope 各显式估算/预留/负载/内存帽均为 `0/{}`。dash 启动日志见真实 `sched admission ledger calibrated`。
- `/tmp/nolimit-smoke-r5/bin/acp-remote -h` → `ACP_HELP_RC=0`；帮助原文 `-sync-max-mb int ... push 前本地目录大小上限（MB，0=不限；默认不限）`。

## 新问题

无（本分支内发现并已修的 provider-status 显式 cap 自设上界计入上表，不遗留）。
