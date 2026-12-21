# 容器内存护栏与内存指标（第二次部署）实施报告

- lane：`lane-contmem1003`
- 分支：`fix/container-memory-impl-v2-20261216`（基于 `origin/beta` `964fb22`）
- 范围：第二次部署剩余的第一优先级项——**部署配置 cgroup 内存限额 + `/metrics` 内存指标暴露**；不部署、不重启任何服务。
- 说明：上一 lane `fix/container-memory-impl-20261216`（GOMEMLIMIT/GOGC memtune、relay 缓冲上限/池、dash 采样间隔）已合入 beta（merge `42cb0b2`），本报告不重复其工作。
- 口径：本报告只写实测值；未部署验证的收益不报估算值。

## 1. 改动清单

### 1.1 内存指标暴露（零依赖 JSON `/metrics`）

- `internal/sysprobe/rss.go`：新增 `SelfRSSMB()`，读 `/proc/self/statm` 返回当前进程常驻内存（MiB），读不到返回 `-1`。
- `internal/metrics/memory.go`：新增 `MemorySnapshot()`（返回 `MemoryStats`），实时采集：
  - Go runtime：`heap_alloc_bytes` / `heap_sys_bytes` / `heap_inuse_bytes` / `stack_inuse_bytes` / `sys_bytes` / `next_gc_bytes` / `num_gc`；
  - 生效的 GC 设置：`gomemlimit_bytes`（未设置为 `0`，不输出 MaxInt64 哨兵）、`gogc_percent`（`GOGC=off` 为 `-1`）；
  - 当前进程 RSS：`rss_mb`；
  - cgroup v2 水位：`cgroup_readable` 与 `cgroup_current_mb` / `cgroup_working_mb` / `cgroup_high_mb` / `cgroup_max_mb` / `cgroup_high_events` / `cgroup_max_events` / `cgroup_oom_kills` / `pressure_some10` / `pressure_full10`。
  - `cgroup_readable=false` 时 cgroup 数字全部清零，调用方不能当成 0；不输出 cgroup 路径。
- `internal/server/server.go`：执行端 `GET /metrics` 增加嵌套对象 `"memory"`，保持仅 GET、免签、`Cache-Control: no-store`。
- `internal/relay/relay.go`：relay 新增 `GET /metrics`，返回 `name/uptime_s/agents/enabled/memory`，仅 GET、免签、`Cache-Control: no-store`，不输出 token/cgroup 路径/主机画像。
- 测试：`internal/metrics/memory_test.go`、`internal/server/metrics_test.go`（扩展）、`internal/relay/metrics_test.go`。

### 1.2 部署配置 cgroup 内存限额

- `deploy/docker/compose.control.yml`：11 个常驻 service 全部加 `mem_limit`，由独立插值变量覆盖（默认值见配置与 `docs/container-memory-limits.md`）：
  - `relay` / `dash` 512m；`a2a-server` 1g；`dash-tasks` 384m；`mcp-relay` 2g；`mcp-bridge` 128m；`transcript-sync` 256m；`ui-proxy` 128m；`cred-broker` 256m；`cred-lease` 128m；`executor-link` 128m。
- `deploy/docker/compose.relay.yml`：独立单后端 relay 加 `mem_limit: "${BRIDGE_RELAY_MEM_LIMIT:-512m}"`；Caddy 不加硬顶。
- `deploy/docker/compose.executor.yml`：`mem_limit: "${BRIDGE_MEM_LIMIT:-0}"`（默认 0=unlimited），**不写死执行端硬顶**，保留 README 所述按 cgroup/宿主 `MemAvailable` 动态准入；需要安全边界时显式设 `BRIDGE_MEM_LIMIT`。
- `deploy/systemd/bridge-relay.service`：`MemoryAccounting=yes` / `MemoryHigh=384M` / `MemoryMax=512M`。
- `deploy/systemd/bridge-dash.service`：`MemoryAccounting=yes` / `MemoryHigh=256M` / `MemoryMax=384M`。
- `deploy/systemd/bridge-runner-connect.service`：保持不写死 `MemoryHigh/MemoryMax`（执行端动态容量），仅文档说明可用 drop-in 显式加边界。
- `deploy/docker/run-control-docker.sh`：`bridge-relay` / `bridge-dash` 容器分别加 `--memory "${BRIDGE_RELAY_MEM_LIMIT:-512m}"` / `--memory "${BRIDGE_DASH_MEM_LIMIT:-512m}"`。
- `deploy/docker/control.env.example`：补充 Compose 插值覆盖变量说明（需放 `--env-file`/`.env`/shell，不能只写进容器环境文件）。
- 文档：新增 `docs/container-memory-limits.md`（默认值、覆盖变量、指标口径、回滚）；更新 `docs/docker-deploy.md` §3.3（修正 pids_limit 文档漂移 512→实际 1024，说明 `BRIDGE_MEM_LIMIT` 默认 0）；更新 `docs/observability-and-security-tradeoffs.md` §3（`memory` 字段与免签取舍）。
- 测试：新增 `deploy/test_container_memory_limits.py`（PyYAML 解析 3 个 compose、逐 service 校验 `mem_limit`/覆盖变量、systemd 指令与 `systemd-analyze` 临时副本校验、`run-control-docker.sh` 参数与 `bash -n`）。

## 2. 验证结果（实测）

| 检查 | 结果 |
|---|---|
| `go build ./...` | PASS（exit 0） |
| `go test ./...` | PASS（63 个包 `ok`，8 个无测试文件；exit 0） |
| `go test ./internal/metrics ./internal/relay ./internal/server ./internal/sysprobe` | PASS |
| `python3 deploy/test_container_memory_limits.py` | 9 tests OK |
| `python3 deploy/test_codeg_mcp_relay_memtune.py` | 4 tests OK |
| PyYAML 解析 `compose.control.yml` / `compose.relay.yml` / `compose.executor.yml` | OK（11 / 2 / 1 services） |
| `systemd-analyze verify deploy/systemd/bridge-relay.service` | exit 0 |
| `systemd-analyze verify deploy/systemd/bridge-dash.service` | 沙箱缺 `%h/.local/bin/bridge` 二进制报 exit 1；测试用临时副本把 `ExecStart` 换为 `/bin/true` 后 exit 0（仅验证 unit 语法/指令） |
| `bash -n deploy/docker/run-control-docker.sh` | exit 0 |
| `git diff --check` | 无输出（exit 0） |

### 2.1 `/metrics` 实际进程采样（沙箱内临时端口，非生产）

在 `/tmp/lane-contmem1003/measure` 启动本分支构建的 `bridge-bin`：relay `127.0.0.1:18893`（后端 `127.0.0.1:19013`）+ `serve -name agent` 反向连接（临时 token 文件、`-session=false`），curl 实际端点得到：

- relay `GET /metrics`（HTTP 200，`Content-Type: application/json`，`Cache-Control: no-store`）：
  - `rss_mb=15`
  - `gomemlimit_bytes=100663296`（96 MiB，进程实际生效值）
  - `gogc_percent=75`
  - `cgroup_readable=true`
  - `cgroup_current_mb=8235`、`cgroup_working_mb=1659`、`cgroup_max_mb=11600`（沙箱共享 cgroup `/../../jupyter-children` 的读数，不是 relay 单进程值）
  - `cgroup_high_mb=0`、`cgroup_high_events=0`、`cgroup_max_events=0`、`cgroup_oom_kills=0`、`pressure_some10=0`、`pressure_full10=0`
  - `heap_alloc_bytes=1410576`、`heap_sys_bytes=7766016`、`heap_inuse_bytes=2162688`、`stack_inuse_bytes=622592`、`sys_bytes=12540168`、`next_gc_bytes=3145728`、`num_gc=0`
- 执行端 `GET /metrics`（经 relay 后端端口 19013，HTTP 200，同样响应头）：
  - `rss_mb=16`
  - `gomemlimit_bytes=100663296`、`gogc_percent=75`
  - `cgroup_readable=true`、`cgroup_current_mb=8313`、`cgroup_working_mb=1715`、`cgroup_max_mb=11600`（同一共享 cgroup 读数）
  - 计数器字段：`sessions=0`、`sessions_current=0`、`sessions_total=0`、`reaps_* = 0`、`relay_health_checks=0`；`memory` 对象字段齐全且无 `cgroup_path`。

> 以上只是接口与采样行为实测，不代表部署后内存收益；本次未部署、未重启任何生产服务。

## 3. 逐项回滚

- **`/metrics` 内存字段（server/relay/metrics/sysprobe）**：JSON 新增字段向后兼容；回滚直接 `git revert <本提交>`。不涉及持久化格式迁移。
- **`compose.control.yml`**：删除对应 service 的 `mem_limit` 行后对该 service 执行 `docker compose ... up -d <service>`；或 revert 本提交；或调大对应 `BRIDGE_*_MEM_LIMIT` 变量。
- **`compose.relay.yml`**：删除 `relay.mem_limit` 行后 `docker compose -f compose.relay.yml up -d --force-recreate relay`；或调大 `BRIDGE_RELAY_MEM_LIMIT`。
- **`compose.executor.yml`**：默认 `0` 本来不限；如曾设 `BRIDGE_MEM_LIMIT`，取消该变量重跑 compose 即可。
- **`bridge-relay.service` / `bridge-dash.service`**：`systemctl edit bridge-relay` 或 `systemctl --user edit bridge-dash` 写 drop-in `MemoryHigh=infinity` / `MemoryMax=infinity`，`daemon-reload` 后重启对应 unit；或删除 unit 中该节并 `daemon-reload`。
- **`run-control-docker.sh`**：删除对应 `--memory ...` 参数重跑；或调大 `BRIDGE_RELAY_MEM_LIMIT` / `BRIDGE_DASH_MEM_LIMIT`。
- **文档/测试**：随本提交 revert 即可，无运行期影响。

## 4. 新问题

1. 首次调用 `mcp__codeg_mcp__check_user_feedback()` 失败：`broker round-trip failed: No such file or directory (os error 2)`；后续未再依赖该工具，任务按既定 Gate0 与验收推进。
2. `/work/bridge` 目录存在但不是 git 仓库（仅有 `.pi/mcp.json`）；实际仓库通过凭证代理 clone 到 `/tmp/lane-contmem1003/wt-contmem1003` worktree。
3. 宿主上存在其他 lane 遗留目录：`/work/bridge-lane-cnbcred0848`、`/work/wt-lane-winexe0936`、`/tmp/lane-brokerref0925`、`/tmp/lane-cnbcred0848`、`/tmp/lane-diskmem0925`、`/tmp/lane-winexe0936`；上一 lane 的沙箱目录已消失（其报告“新问题 1”），未清理他人目录。
4. 宿主无 docker/podman：无法执行 `docker compose config` 或实际启动容器验证 `mem_limit` 生效；本次以 PyYAML 解析 + 静态断言 + `systemd-analyze`（临时副本）替代，容器内 cgroup 实际生效需在第二部署窗口验证。
5. `systemd-analyze verify deploy/systemd/bridge-dash.service` 在沙箱直接跑会因 `%h/.local/bin/bridge` 不存在 exit 1；`bridge-runner-connect.service` 同理缺 `/opt/bridge/bridge`。这是沙箱无二进制环境限制，不是 unit 语法错误；测试用临时副本替换 `ExecStart=/bin/true` 后通过。
6. Compose 的 `mem_limit` 插值是 Compose 插值变量，不是容器内环境变量：放 `relay.env`/容器 env_file 不生效，必须放 `--env-file`、`deploy/docker/.env` 或 shell。已在 `docs/container-memory-limits.md` 与 `control.env.example` 标明。
7. 发现既有文档漂移：`docs/docker-deploy.md` §3.3 原写 `pids_limit: 512`，实际 `compose.executor.yml` 为 `1024`；本次已按实际配置修正文档。
8. 本沙箱的 cgroup 读数是共享 cgroup（`/../../jupyter-children`，`cgroup_max_mb=11600`），`cgroup_current_mb` 不能归因到单个 relay/serve 进程；单进程内存看 `rss_mb` 与 Go heap 字段。部署后需在目标容器内确认 `cgroup_readable` 与容器独立 cgroup 读数。
