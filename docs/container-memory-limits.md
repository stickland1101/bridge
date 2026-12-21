# 容器内存护栏与内存指标（第二部署）

> 范围：第二次部署的 cgroup 内存限额与 `/metrics` 内存暴露。
> 本改动只进代码与部署配置，不执行部署/重启；不再预设 GOMEMLIMIT/GOGC 或
> 容器/systemd 自设硬限，只有部署显式设置 env/覆盖变量才生效。

## 1. cgroup 内存限额

### 1.1 控制面 compose（`deploy/docker/compose.control.yml`）

每个常驻 service 都通过 Compose 插值变量暴露 `mem_limit`，不填时默认 `0`（不设硬顶）；只有显式正数才形成 cgroup 内存边界。
变量要放在 `--env-file` 指定的文件、`deploy/docker/.env` 或 shell 环境里；Compose
插值不会读取容器内的环境文件。

| service | 默认 `mem_limit` | 覆盖变量 |
|---|---|---|
| `relay` | `0`（不限） | `BRIDGE_RELAY_MEM_LIMIT` |
| `a2a-server` | `0`（不限） | `BRIDGE_A2A_MEM_LIMIT` |
| `dash` | `0`（不限） | `BRIDGE_DASH_MEM_LIMIT` |
| `dash-tasks` | `0`（不限） | `BRIDGE_DASH_TASKS_MEM_LIMIT` |
| `mcp-relay` | `0`（不限） | `BRIDGE_MCP_RELAY_MEM_LIMIT` |
| `mcp-bridge` | `0`（不限） | `BRIDGE_MCP_BRIDGE_MEM_LIMIT` |
| `transcript-sync` | `0`（不限） | `BRIDGE_TRANSCRIPT_SYNC_MEM_LIMIT` |
| `ui-proxy` | `0`（不限） | `BRIDGE_UI_PROXY_MEM_LIMIT` |
| `cred-broker` | `0`（不限） | `BRIDGE_CRED_BROKER_MEM_LIMIT` |
| `cred-lease` | `0`（不限） | `BRIDGE_CRED_LEASE_MEM_LIMIT` |
| `executor-link` | `0`（不限） | `BRIDGE_EXECUTOR_LINK_MEM_LIMIT` |
| `laneq-owner` | `0`（不限） | `BRIDGE_LANE_OWNER_MEM_LIMIT` |
| `reconciler-owner` | `0`（不限） | `BRIDGE_RECONCILER_MEM_LIMIT` |

默认不预置单容器内存硬顶，也不预置 `pids_limit`；需要真实边界时用对应覆盖变量
显式设正数。内存/进程压力由实测指标与失败退避处理；连接上限由显式
`CODEG_MCP_RELAY_MAX_CONN` 控制（默认 0=不限）。

### 1.2 独立 relay compose（`deploy/docker/compose.relay.yml`）

`relay` service 默认 `mem_limit: 0`（不限），同样由 `BRIDGE_RELAY_MEM_LIMIT` 显式覆盖
（放 `.env` 或 shell，不要写进只作为 `env_file` 的 `relay.env`）。Caddy 服务
不设内存硬顶，避免 TLS 终止层被误杀。

### 1.3 执行端 compose（`deploy/docker/compose.executor.yml`）

执行端**默认不设硬顶**（`mem_limit: "${BRIDGE_MEM_LIMIT:-0}"`，`0` = unlimited）。
这是为了保留已有动态准入语义：执行端按容器 cgroup 余量/宿主 `MemAvailable` 与
实测每会话占用动态计算可接会话数，写死低硬顶会让容量公式被误伤。
需要安全边界时在 shell 或 `/opt/bridge/docker/.env` 设置 `BRIDGE_MEM_LIMIT=2g`；
此时硬顶会被 cgroup 水位读取并参与动态准入。

### 1.4 systemd unit

- `deploy/systemd/bridge-relay.service`、`bridge-dash.service`、
  `bridge-laneq-sink.service`、`bridge-laneq-owner.service`、
  `bridge-reconciler-owner.service`：
  仅 `MemoryAccounting=yes` 做记账/遥测，不预置 `MemoryHigh`/`MemoryMax` 自设硬限。
- `bridge-runner-connect.service` 同样不写死（执行端动态容量，见 README 与
  `docs/docker-deploy.md` §3.3）。

需要真实硬边界时，用 `systemctl edit <unit>` 写 drop-in 显式设置
`MemoryHigh`/`MemoryMax`，不需要改仓内 unit。

### 1.5 旧 docker run 脚本（`deploy/docker/run-control-docker.sh`）

`bridge-relay` 与 `bridge-dash` 容器分别加
`--memory "${BRIDGE_RELAY_MEM_LIMIT:-0}"` /
`--memory "${BRIDGE_DASH_MEM_LIMIT:-0}"`（默认 0=不限），也不再带 `--pids-limit`
自设进程帽，与 compose/systemd 默认口径一致；显式正数覆盖才设边界。

## 2. 内存指标暴露

- 执行端 `GET /metrics` 新增嵌套对象 `"memory"`（`internal/metrics/memory.go`）。
- relay `GET /metrics` 新增只读端点，返回 `name/uptime_s/agents/enabled/memory`。
- 两个端点都保持免签、仅 GET、`Cache-Control: no-store`；`memory` 只包含当前
  进程的 Go runtime / cgroup 数字，**不输出 cgroup 路径**，不改变“免签端点不含
  主机画像”的前提。

`memory` 字段口径：

- `rss_mb`：当前进程 `/proc/self/statm` 常驻内存（MiB），读不到为 `-1`；
- `heap_alloc_bytes` / `heap_sys_bytes` / `heap_inuse_bytes` /
  `stack_inuse_bytes` / `sys_bytes` / `next_gc_bytes` / `num_gc`：
  `runtime.MemStats`；
- `gomemlimit_bytes`：进程当前生效的 `GOMEMLIMIT`，`0` 表示未设置；
- `gogc_percent`：进程当前 `GOGC`，`-1` 表示 `GOGC=off`；
- `cgroup_readable`：当前进程 cgroup v2 是否可读；`false` 时下面的数字都不可信，
  不要当成 0 使用；
- `cgroup_current_mb` / `cgroup_working_mb` / `cgroup_high_mb` /
  `cgroup_max_mb` / `cgroup_high_events` / `cgroup_max_events` /
  `cgroup_oom_kills` / `pressure_some10` / `pressure_full10`：`internal/sysprobe`
  的 cgroup v2 快照。

示例（本机实测形状）：

```json
{
  "name": "relay",
  "uptime_s": 3,
  "agents": 0,
  "enabled": true,
  "memory": {
    "rss_mb": 12,
    "heap_alloc_bytes": 1234567,
    "heap_sys_bytes": 2345678,
    "heap_inuse_bytes": 1500000,
    "stack_inuse_bytes": 524288,
    "sys_bytes": 8000000,
    "next_gc_bytes": 4194304,
    "num_gc": 3,
    "gomemlimit_bytes": 0,
    "gogc_percent": 75,
    "cgroup_readable": true,
    "cgroup_current_mb": 12,
    "cgroup_working_mb": 10,
    "cgroup_high_mb": 384,
    "cgroup_max_mb": 512,
    "cgroup_high_events": 0,
    "cgroup_max_events": 0,
    "cgroup_oom_kills": 0,
    "pressure_some10": 0,
    "pressure_full10": 0
  }
}
```

## 3. 校验

```bash
python3 deploy/test_container_memory_limits.py
python3 deploy/test_codeg_mcp_relay_memtune.py
go test ./internal/metrics ./internal/relay ./internal/server ./internal/sysprobe
```

`test_container_memory_limits.py` 用 PyYAML 解析三个 compose 文件、检查每个
service 的 `mem_limit` 与覆盖变量、检查 systemd unit 的 `MemoryHigh/MemoryMax`
以及 `run-control-docker.sh` 的 `--memory`；本机有 `systemd-analyze` 时还会用
临时副本验证 unit 语法（把缺失的二进制 ExecStart 换成 `/bin/true`）。

## 4. 回滚

每一项都可以单独回滚，不需要同时改多个组件：

- **compose.control.yml**：删除对应 service 的 `mem_limit` 行并
  `docker compose ... up -d <service>`（会 recreate 该容器）；或整项 revert 本次提交。
  也可以把对应 `BRIDGE_*_MEM_LIMIT` 调大。
- **compose.relay.yml**：删除 `relay.mem_limit` 行，或用
  `BRIDGE_RELAY_MEM_LIMIT` 调大后 `up -d --force-recreate relay`。
- **compose.executor.yml**：默认 `0` 本来就不限；若曾设置 `BRIDGE_MEM_LIMIT`，
  取消该变量即可回到无限/动态准入。
- **systemd relay/dash**：`systemctl edit bridge-relay`（或
  `systemctl --user edit bridge-dash`）写 drop-in：
  `MemoryHigh=infinity` / `MemoryMax=infinity`，然后 `daemon-reload` 并重启对应
  unit；或删除 unit 中该节并 `systemctl daemon-reload`。
- **laneq-owner**：调整/删除 compose 中 `laneq-owner.mem_limit` 或用
  `BRIDGE_LANE_OWNER_MEM_LIMIT` 覆盖；systemd 两个 laneq unit 用 drop-in 覆盖
  `MemoryHigh`/`MemoryMax` 后 `daemon-reload` 并重启对应 unit。
- **reconciler-owner**：调整/删除 compose 中 `reconciler-owner.mem_limit` 或用
  `BRIDGE_RECONCILER_MEM_LIMIT` 覆盖；systemd `bridge-reconciler-owner.service`
  用 drop-in 覆盖 `MemoryHigh`/`MemoryMax` 后 `daemon-reload` 并重启该 unit。
- **run-control-docker.sh**：删除两条 `--memory ...` 参数，按原流程重跑；或把
  `BRIDGE_RELAY_MEM_LIMIT` / `BRIDGE_DASH_MEM_LIMIT` 调大。
- **/metrics 内存字段**：向后兼容的 JSON 新增字段，采集方不读即无影响；如确需
  撤掉，revert 本次提交即可（不涉及状态/数据格式迁移）。
