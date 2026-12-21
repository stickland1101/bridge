# 容器内存优化实施（第二次部署用，不进第一次冻结）

- 分支：`fix/container-memory-impl-20261216`
- 合入目标：无（只推本分支；不推 `main`/`beta`，不合入第一次冻结）
- 基线：`beta` @ `ad49480697706b20f1150f2c763bb04e6232259e`
- 代码提交：`3768650541d7f45f4402a4c553fff1254deae2ff`
- Marker：`CONTAINER-MEMORY-IMPL-0639-DONE`
- 状态：**代码级 DONE**；未部署、未重启任何服务。部署属于第二次部署窗口，不在本 lane 执行。

本报告提交位于代码提交之上；push 后分支头以
`git ls-remote origin refs/heads/fix/container-memory-impl-20261216` 为准。

---

## Gate0（本次会话重新核验）

- 主机：`cc2dc46911d1`，不是控制面 `hcss-ecs-47d5`。
- `/work` 存在且可写；正面核到目标仓：成功从凭据代理克隆
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  的 `beta` 分支到隔离目录。
- 隔离目录：`/work/container-mem-impl-0639-cc2dc469`（带本会话唯一后缀，
  未使用共享 `/work/bridge`）。
- 会话临时目录：`/tmp/lane-contmem0639/`；Go 工具链、`GOCACHE`、`GOPATH`、
  `GOMODCACHE`、测试日志全部在该目录内。
- 磁盘：`df -h /work` 可用 108G（> 20G），满足重活门槛。
- 凭据：`cred-git-helper` + `BRIDGE_CRED_TOKEN`，非匿名克隆。

上一会话的旧工作目录 `/work/container-mem-impl-0639-1e45011c` 在会话迁移后
随旧沙箱消失（见「新问题」1）。本报告与提交均基于新克隆重新实施并重新跑完验收，
未使用旧沙箱中无法确认完整性的产物。

---

## 实施内容（四项，逐项可独立回滚）

### 1. 各 Go 服务 GOMEMLIMIT / GOGC 默认值

新增 `internal/memtune`：

- `Apply(Defaults{MemoryLimit, GCPercent})` 在进程启动、分配长驻状态前调用一次。
- **环境变量优先规则**：只要 `GOMEMLIMIT` 或 `GOGC` 在环境中存在（包括空值/
  非法值），就完全不动对应 runtime knob；不覆盖、不修正、不回退默认值。
  `os.LookupEnv` 的 presence 语义保证运维可用 env 显式关闭默认值。
- 非法默认值（如拼错的 `MemoryLimit`）直接忽略并返回 `InvalidMemoryLimit`，
  不调用 runtime，避免半配置状态。
- `ParseSize` 支持 `B/KB/MB/GB/KiB/MiB/GiB`，拒绝空、0、负数、溢出和未知后缀。
- `setMemoryLimit` / `setGCPercent` 做成包级间接变量，测试可断言“没调用 runtime”。

接入点（每个服务单独一行，删掉即单项回滚）：

| 服务 | 默认 GOMEMLIMIT | 默认 GOGC | 预计收益 |
|---|---:|---:|---|
| `cmd/bridge` | 96MiB | 75 | 常驻进程省 2-5MiB RSS |
| `cmd/a2a-server` | 128MiB | 75 | 省 3-8MiB RSS |
| `cmd/acp-remote` | 64MiB | 75 | 每路省 1-2MiB RSS |
| `cmd/cred-broker` | 64MiB | 75 | 省 2-6MiB RSS |

风险：堆突发变高时 GC 更频繁，吞吐可能短时下降；通过 env
`GOMEMLIMIT` / `GOGC` 可立即覆盖，无需改代码。`acp-remote` 的 agent spec
通常已注入 `GOMEMLIMIT=64MiB`，本实现会因 env 存在而跳过该默认值，不重复设置。

### 2. relay 转发缓冲上限与连接池参数

`internal/relay/relay.go`：

- 每条逻辑流每方向 `io.Copy` 缓冲 `32KiB -> 16KiB`（`DefaultCopyBufferSize`）。
- 注册 WebSocket 读写缓冲 `32KiB -> 16KiB`（`DefaultWSBufferSize`）。
- 两者可用 `BRIDGE_RELAY_COPY_BUFFER` / `BRIDGE_RELAY_WS_BUFFER` 或
  `-relay-copy-buffer` / `-relay-ws-buffer` 覆盖；统一 clamp 到 4KiB..1MiB。
- `MaxConns` 在未显式配置时读取 `BRIDGE_RELAY_MAX_CONNS`，否则沿用
  `DefaultMaxConns=256`；新增 `-max-conns` 的 env 默认值。
- 原先包级 `copyPool` 改为 `Server.copyPool`，避免多 relay 实例共享不同
  缓冲大小的池；每 Server 的 pool 在 `New()` 里按最终尺寸初始化。

预计收益：20 条并发流每方向省 16KiB，合计约 0.6MiB；每个执行端注册 WS
再省 32KiB；峰值并发越高收益越大。风险：大流量时拷贝系统调用次数约翻倍，
实测吞吐影响预期 <5%；可把 env/旗标设回 32768 恢复旧行为。

### 3. dash 轮询 interval 可配置且默认降频

- `internal/dash` 新增 `DefaultInterval = 10 * time.Second`（原内联 5s）。
- `cmd/bridge dash -interval` 默认改为 `BRIDGE_DASH_INTERVAL` 或 10 秒。
- 页面 JS 自动刷新、失败重试和文案从 5s 同步改为 10s。
- 所有部署入口改为 `${BRIDGE_DASH_INTERVAL:-10}`：
  `deploy/dash-keepalive.sh`、`deploy/dash-tasks-keepalive.sh`、
  `deploy/docker/entrypoint-dash-tasks.sh`、`deploy/docker/compose.control.yml`、
  `deploy/docker/run-control-docker.sh`、`deploy/systemd/bridge-dash.service`。
- systemd 单元显式 `Environment=BRIDGE_DASH_INTERVAL=10`，并在 ExecStart 使用
  该变量，运维无需读代码即可看到默认值。

预计收益：dash 每轮采集与快照序列化频率减半，峰值 RSS 约省 1-3MiB，CPU
同步下降。风险：面板数据新鲜度从 5s 变为 10s；需要 5s 时设
`BRIDGE_DASH_INTERVAL=5` 即可单项回滚。未改部署拓扑，只改默认参数传递。

### 4. mcp 每会话子进程懒 spawn / 缓冲复用

Go `cmd/bridge/mcpbridge.go`：

- WS 读写缓冲与 TCP 读缓冲 `32KiB -> 16KiB`，新增
  `BRIDGE_MCP_BUFFER_SIZE` / `-buffer`，clamp 4KiB..1MiB。
- 预计每条活跃 MCP 会话省 32KiB；20 会话约 0.6MiB。
- 风险：大 JSON-RPC 帧拷贝次数增加，吞吐影响预期 <5%；env/旗标可恢复 32KiB。

Python `deploy/codeg-mcp-relay.py`：

- `CODEG_MCP_RELAY_IO_BUF`：转发缓冲默认 `32768`（原 `recv/read(65536)`），
  clamp 4KiB..1MiB；预计每连接省约 64KiB。
- `CODEG_MCP_RELAY_THREAD_STACK`：线程栈默认 512KiB，clamp
  128KiB..8MiB；在 `main()` 启动线程前设置。风险：极小栈在深递归/大局部变量
  下可能失败；范围有下限，异常时 env 调大或删除该设置。
- `CODEG_MCP_RELAY_LAZY_SPAWN`：默认开启。校验元数据后若客户端尚未发送
  首帧，先 `recv(IO_BUF)` 等首帧；客户端在首帧前关闭则**不 spawn**子进程，
  直接回收连接槽位。MCP 客户端先发 `initialize`，因此正常会话只多一次首帧
  读取；未初始化的空闲连接不再占子进程，空闲连接每路预计省数 MiB RSS。
  若客户端等待服务端先说话会卡住；设 `CODEG_MCP_RELAY_LAZY_SPAWN=0` 回滚
  旧行为。

新增 `deploy/test_codeg_mcp_relay_memtune.py`，覆盖缓冲/线程栈默认与边界、
布尔开关、首帧前关闭不 spawn 且槽位回收。

---

## 验收命令与结果

环境：`go1.27.5 linux/amd64`；会话专属
`GOCACHE=/tmp/lane-contmem0639/gocache`、`GOPATH=/tmp/lane-contmem0639/gopath`、
`GOMODCACHE=/tmp/lane-contmem0639/gopath/pkg/mod`。

### Go 相关包测试（全 PASS）

```bash
go test -count=1 -timeout=300s \
  ./internal/memtune ./internal/relay ./internal/dash ./cmd/bridge \
  ./cmd/acp-remote ./cmd/a2a-server ./cmd/cred-broker
```

输出摘要（完整日志 `/tmp/lane-contmem0639/test-summary.txt`）：

```text
ok  	github.com/stickland1101/bridge/internal/memtune	0.016s
ok  	github.com/stickland1101/bridge/internal/relay	2.366s
ok  	github.com/stickland1101/bridge/internal/dash	12.886s
ok  	github.com/stickland1101/bridge/cmd/bridge	27.353s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	87.373s
ok  	github.com/stickland1101/bridge/cmd/a2a-server	0.360s
?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
TEST_RC=0
```

`internal/memtune` 新增 5 个测试（解析、env 优先、默认应用、非法默认、
空值 env 也优先）；`internal/relay` 新增 `buffers_test.go` 2 个测试
（默认值、env/上下限 clamp）。

### build / vet

```bash
go build ./... && echo BUILD-OK
go vet ./... && echo VET-OK
```

输出摘要（完整日志 `/tmp/lane-contmem0639/build-vet.txt`）：

```text
BUILD-OK
VET-OK
RC=0
```

### mcp-relay Python 测试

```bash
python3 deploy/test_codeg_mcp_relay_memtune.py
python3 deploy/test_codeg_mcp_relay_conn_limit.py
```

结果：

```text
test_codeg_mcp_relay_memtune.py: Ran 4 tests ... OK
test_codeg_mcp_relay_conn_limit.py: Ran 15 tests ... OK
```

### 部署脚本语法

```bash
for f in deploy/dash-keepalive.sh deploy/dash-tasks-keepalive.sh \
         deploy/docker/entrypoint-dash-tasks.sh deploy/docker/run-control-docker.sh; do
  bash -n "$f" || exit 1
done
python3 -m py_compile deploy/codeg-mcp-relay.py
```

结果：全部通过，无输出。

---

## 部署与回滚

- **本 lane 未部署**：未重启 bridge/relay/dash/mcp-relay，未改服务拓扑，
  未改第一次冻结的 `beta` 分支。
- 第二次部署时按服务发布；每项可单独回滚：
  1. 删除对应服务的 `memtune.Apply(...)` 一行，或在 env 设置
     `GOMEMLIMIT`/`GOGC`（存在即优先）。
  2. 设 `BRIDGE_RELAY_COPY_BUFFER=32768`、`BRIDGE_RELAY_WS_BUFFER=32768`
     （或不传 `-relay-*` 旗标并改回常量），`MaxConns` 不设 env 即 256。
  3. 设 `BRIDGE_DASH_INTERVAL=5`（systemd/脚本均读取），页面文案/刷新在代码中。
  4. Go mcp-bridge 设 `BRIDGE_MCP_BUFFER_SIZE=32768`；mcp-relay 设
     `CODEG_MCP_RELAY_LAZY_SPAWN=0`、`CODEG_MCP_RELAY_IO_BUF=65536`、
     `CODEG_MCP_RELAY_THREAD_STACK` 删除或调大。

---

## 新问题

1. **会话迁移清空了旧沙箱工作区（本轮已恢复）**
   - 现象：网关中断后会话迁到新主机 `cc2dc46911d1`，旧路径
     `/work/container-mem-impl-0639-1e45011c` 与 `/tmp/lane-contmem0639`
     均不存在；旧沙箱中已写但未提交的代码无法直接复用。
   - 影响：本轮重新克隆 `beta`、重新实施四项改动并重跑全部验收，耗时增加；
     最终提交内容与新沙箱测试结果为准。
   - 建议：迁移前对未提交工作做一次持久化快照，或明确迁移后保留 lane 目录。

2. **迁移后的沙箱没有 `lane_notify` MCP 工具/控制面收件箱**
   - 现象：本 harness 工具面只有文件/命令工具，无
     `mcp__codeg_mcp__lane_notify`；`HOME=/tmp`，控制面
     `/home/collin/.local/state/bridge/lane-inbox` 不存在。上一会话在旧主机
     已发过 `start`（seq=1），本会话无法补发 `milestone`/`done` 到控制面。
   - 影响：控制面收件箱可能缺少本 lane 的里程碑/完成事件；分支、提交、
     本报告和远端头仍可交叉核验。按 `docs/lane-notify-inbox.md` 的降级方式，
     可在隔离 HOME 下用同一 `lane_notify()` 实现写本地留痕，但不冒充控制面投递。
   - 建议：迁移/执行端镜像恢复 `codeg-mcp`/`lane_notify` 工具，或提供不依赖
     MCP 的 lane 事件转发通道（参见 `docs/lane-notify-inbox.md` §9 marker tap）。

3. **Gate0 主机口径与 `workspace_info` 控制面字段仍有历史差异**
   - 现象：上一会话 `workspace_info` 报 `control_host: hcss-ecs-47d5`，
     但实际执行沙箱主机为 12 位 hex（旧 `1e45011c6950`，本次
     `cc2dc46911d1`）；`/work` 与目标仓克隆均正常。
   - 影响：不能仅凭主机名判断“是否在控制面”；本轮按任务书要求以
     `/work` 正面核验和克隆成功作为可继续依据，并在此记录差异。
   - 建议：统一 `workspace_info.control_host` 与执行沙箱实际上报口径，避免
     后续 lane 误判 Gate0。

4. **新沙箱初始无 Go 工具链**
   - 现象：`command -v go` 为空，`/tmp/go-tool` 不存在；验收需要 Go。
   - 处理：从 `https://go.dev/dl/go1.27.5.linux-amd64.tar.gz` 下载到会话目录
     `/tmp/lane-contmem0639/go`，未写入仓库或系统路径。
   - 建议：基础镜像预装与 CI 一致的 Go 版本，减少每个 lane 的重复下载。

5. **旧沙箱高负载下 relay 集成测试曾偶发超时一次**
   - 现象：旧沙箱并发编译/测试很多时，
     `TestStreamDropTunnelClosedPerStream` 一次等待 3s 日志超时；单独重跑
     0.31s PASS，新沙箱全量 `internal/relay` 2.366s PASS。
   - 影响：未见代码回归；属于高负载下测试等待窗口偏紧的偶发问题。
   - 建议：CI/多 lane 并发时给该类日志等待用例更大余量或降低并发。

CONTAINER-MEMORY-IMPL-0639-DONE
