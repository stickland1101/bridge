# codeg 残留 ACP adapter 自动回收（任务 D）

日期：2026-11-22
状态：已实现、单测/实机受控验证通过；cron 已启用（2026-11-22 12:24，每分钟）

> 记录位置说明：任务要求写到 `/workspace`，但本机没有 `/workspace`（也没有 `/work`），
> 且当前用户无 sudo。记录落在仓库 `docs/codeg-adapter-reaper.md`，与代码同版本管理。

## 1. 问题

codeg 的 idle sweep（`CODEG_ACP_IDLE_TIMEOUT_SECS=600`）在空闲时只断开 ACP 连接，
**不会 kill** adapter / CLI / bridge shim。这些进程父进程是 codeg-server、与 codeg 同 PGID，
bridge 原来的 session-idle 回收够不到它们，于是：

- 一次堆积过 8 个 adapter + 3 个 CLI；
- 本机 `HeadroomMB(150)` 掉到 244MB，低于 `adapterFits` 阈值 184MB
  （`adapter_cost_mb.claude=120 + adapterSafetyMB=64`）；
- `adapterFits` 是远端候选的全局前置闸门，连内存充裕的 agent/colab 也被拒，
  ACP 最终报 `Claude Code process exited with code 1 / local adapter budget`。

手工清理后 `HeadroomMB` 244MB → 830MB，`AdapterCount` 8 → 1，验证了方向。

## 2. 机制结论（codeg 0.47.0 实测）

1. **活跃信号**：每个活跃 ACP 连接在 codeg-server 里都有一个线程
   `acp-conn-<connection UUID 前 6 位>`（Linux 线程名上限 15 字符）。
2. **归属信号**：adapter 及其后代的环境变量里都有完整的
   `CODEG_CLI_CALLER=<connection UUID>`，包括 `claude-agent-acp`、`pi-acp`、
   `claude`、`bridge` shim、`codeg-mcp` 和工具子进程。
3. **没有官方回收接口**：二进制里能查到 `CODEG_ACP_IDLE_TIMEOUT_SECS`、
   `CODEG_ACP_SPAWN_HANDSHAKE_TIMEOUT_SECS`、`acp_disconnect`、
   `acp_cancel`、`acp_reclaim_leaked_temp` 等，但没有“断连后 kill 子进程”的配置/API。
   idle sweep 和 `acp_disconnect` 都只做逻辑断连。

因此判定规则是：

- 有 `acp-conn-<uuid[:6]>` 线程 → **活跃，绝不杀**；
- 线程消失、进程仍在、并且**曾经被观察到活跃过** → 残留，超过阈值才回收。

## 3. 实现

### 3.1 代码位置

| 文件 | 作用 |
|---|---|
| `internal/sched/reap.go` | 扫描 cgroup/`/proc`、线程匹配、状态机、信号；核心逻辑 |
| `internal/sched/reap_test.go` | 假 `/proc` + 假 signaler 的单测 |
| `internal/sched/policy.go` | 新增 `reap` 策略段与默认值/下限 |
| `cmd/bridge/sched_reap.go` | `bridge sched reap` 子命令、日志轮转、watch/单次 |
| `cmd/bridge/sched.go` | `reap` 子命令分发与 usage |
| `cmd/bridge/main.go` | usage 增加 `reap` |
| `deploy/bridge-sched-reaper/install.sh` | 用户级 cron 安装/关闭/状态/卸载 |

### 3.2 安全不变量

1. 只在 `system.slice/codeg.service`（含嵌套子 cgroup）内操作。
2. 必须能读到 `CODEG_CLI_CALLER`；读不到就跳过。
3. 当前存在对应 `acp-conn` 线程 → 永不杀。
4. 永远保留最新创建的 `keep_newest`（默认 1）个 adapter 整组。
5. 阈值下限 300s；每个 PID 单独按存活时长判断。
6. 默认只杀 adapter / CLI / bridge shim / codeg-mcp（`wrapper`）；
   `tree` 模式才连带工具子进程。
7. 永不杀自己、自己的祖先、codeg-server、PID 1、其他 uid 的进程。
8. 发信号前重新校验 cgroup + starttime + caller + uid，防 PID 复用。
9. SIGTERM → 等待 grace（默认 5s）→ 仅对存活者 SIGKILL 兜底。
10. 单次最多处理 `max_kills`（默认 20）；状态文件 flock 串行化。
11. 扫描/状态文件任何异常 → fail-closed，零 kill。
12. 状态文件按 codeg PID + starttime 分纪元；codeg 重启自动清空。

### 3.3 状态机（防 codeg 升级误杀）

`~/.local/state/bridge/reap-state.json` 记录每个 connection UUID：

- `first_seen` / `last_active` / `adapter_start_ticks`。

只有“`last_active` 存在、当前没有线程”的连接才可清理。若 codeg 未来改了线程命名，
所有连接都不会被标记活跃，reaper 会安全空转，而不是误杀全部会话。
首次安装时若已存在历史孤儿，用 `-bootstrap-orphans` 一次性清理（必须先 `-dry-run` 人工确认）。

### 3.4 策略配置（可选）

`sched.json` 新增（不写也走默认值）：

```json
{
  "reap": {
    "enabled": true,
    "dry_run": false,
    "min_age_s": 300,
    "keep_newest": 1,
    "scope": "wrapper",
    "sigkill": true,
    "max_kills": 20,
    "grace_s": 5
  }
}
```

`min_age_s < 300` 会被规范化到 300；`scope` 只接受 `wrapper` / `tree`。

### 远端连接（2026-11-24）

`reap` 另有两项，只对远端 adapter（`agent_type` 含 `remote`，如
`custom:claude-remote`）生效：

```json
{
  "reap": {
    "disconnect_queued": true,
    "queued_timeout_s": 300,
    "remote_queued_timeout_s": 1800
  }
}
```

背景：远端 agent 在 Colab 上，本地永远没有 agent 进程，旧的 queued 规则
（“adapter 活着但 agent 进程没了”）会在 300s 后误杀正在跑的远端会话
（2026-11-23 的 3 次断连，`reaper.log` 里 `queued: adapter alive but agent
process gone`）。远端连接改看 adapter 的 `/proc io` 计数（rchar/wchar）：
远端 agent 活着就会持续有 ACP 流量；只有计数静默满
`remote_queued_timeout_s`（默认 1800s，不低于 300s）、且线程年龄也超过
该值，才断开。adapter 死了仍走僵尸回收路径（120s）。

## 4. 部署（无 sudo）

本机没有常驻 `bridge serve`；控制面的 `bridge relay` / `dash` 在容器里，PID/cgroup
命名空间看不到宿主 codeg。因此任务 D 的落点是**主机侧 bridge 子命令 + 用户级 cron**：

```bash
# 1) 从干净提交构建（不要用带并发 WIP 的主工作区直接覆盖生产 bridge）
git worktree add /tmp/bridge-reaper-build <reap-commit>
cd /tmp/bridge-reaper-build
CGO_ENABLED=0 go build -trimpath -o ~/.local/bin/bridge-reaper ./cmd/bridge

# 2) 观察模式（推荐先跑 24h）
bash deploy/bridge-sched-reaper/install.sh --observe

# 3) 确认日志无异常后切实际清理
bash deploy/bridge-sched-reaper/install.sh --enable
```

cron 行（安装器自动生成，只改带 `# bridge-sched-reaper` 标记的一行）：

```
* * * * * HOME=/home/collin /home/collin/.local/bin/bridge-reaper sched reap -quiet >>/home/collin/.local/state/bridge/reaper.cron.log 2>&1 # bridge-sched-reaper
```

### 一键关闭 / 回退

```bash
# 临时停（保留 cron，二进制自行跳过）
touch ~/.local/state/bridge/reaper.disabled

# 恢复
rm -f ~/.local/state/bridge/reaper.disabled

# 彻底停
bash deploy/bridge-sched-reaper/install.sh --disable

# 卸载
bash deploy/bridge-sched-reaper/install.sh --uninstall [--purge]
```

全程不重启 codeg、不改 codeg 配置。

## 5. 手工命令

```bash
bridge sched reap -dry-run -json          # 只观察
bridge sched reap -json                   # 实际清理（cron 同款）
bridge sched reap -bootstrap-orphans -dry-run   # 首次历史孤儿盘点
bridge sched reap -scope tree -dry-run    # 评估连带工具子进程
bridge sched reap -watch -interval 60s    # 无 cron 时常驻
```

日志：`~/.local/state/bridge/reaper.log`（JSON 行，5MB 轮转为 `.1`）。

## 6. 验证记录

### 6.1 单测

```bash
go test ./internal/sched -run TestReap -v
```

覆盖：活跃保护、观察到活跃后才杀、never-seen 不杀、bootstrap、keep-newest、
年龄阈值、无 caller、受保护 PID、dry-run、SIGKILL 兜底、tree scope 继承 caller、
codeg 纪元重置、策略下限。

### 6.2 实机 dry-run（2026-11-22 12:10）

```json
{"event":"reap","codeg_pid":927178,"scanned":18,"adapters":5,"groups":5,
 "active":5,"kept":5,"eligible":0,"killed":0,
 "headroom_before_mb":249,"dry_run":true}
```

5 个真实会话全部按活跃保留；当时 `HeadroomMB(150)=249MB`（压力已接近 184MB 闸门）。

### 6.3 受控真实清理

在 codeg cgroup 内启动一个假 adapter（`claude-agent-acp`、随机
`CODEG_CLI_CALLER=deadbeef-...`、无对应线程、年龄 3s），用
`-min-age 2s -allow-short-min-age -keep-newest 0 -bootstrap-orphans` 验证：

```json
{"event":"reap","scanned":19,"adapters":6,"groups":6,"active":5,"kept":5,
 "eligible":1,"killed":1,"actions":[{"pid":933139,"comm":"claude-agent-acp",
 "uuid":"deadbeef-...","signal":"TERM"}]}
```

结果：

- 假进程 933139 被 SIGTERM 回收，`AdapterCount 6 → 5`；
- 5 个真实 adapter PID（927270/927303/928330/929106/929782）全部存活；
- `acp-conn` 线程数清理前后都是 5。

### 6.4 真实 claude ACP 会话

```bash
codeg-cli run -a claude_code -w /tmp -q "Reply with exactly: REAPER_ACP_OK"
```

结果：`REAPER_ACP_OK`，exit 0，**没有再出现** `process exited with code 1` /
`local adapter budget`。

| 指标 | 运行前 | 运行中/后 | 下一分钟 cron（12:26:01） |
|---|---:|---:|---:|
| Headroom(150) | 399MB | 332MB | 408MB |
| AdapterCount | 5 | 6 | 5 |

这次短会话的临时 adapter 在运行结束后自行退出，12:26:01 的 cron 已回到
5 个 adapter / 408MB，没有需要回收的残留。已存在的活跃连接
`d7f3b502-...`（adapter PID 933789，起始 12:13:06）有 `acp-conn-d7f3b5`
线程，cron 按活跃保留；状态文件已记录它的 `last_active`。

同时执行只读的放置检查：

```bash
bridge sched why sid:reaper-check -agent claude -cwd /home/collin/bridge
```

输出 `local: headroom=397MB cli=1 adapters=5`，决策 `remote / agent`，
拒绝列表里**没有** `local adapter budget`，说明 `adapterFits` 已恢复。
“保留最新 1 个 adapter”的边界见第 7 节。

### 6.5 cron 实跑

安装后的第一轮（2026-11-22 12:24:01）：

```json
{"ts":"2026-11-22T12:24:01+08:00","event":"reap","codeg_pid":927178,
 "scanned":17,"adapters":5,"groups":5,"active":5,"kept":5,"eligible":0,
 "killed":0,"sigkilled":0,"skipped":0,
 "headroom_before_mb":361,"headroom_after_mb":355,"dry_run":false}
```

5 个真实会话全部按活跃保留，0 kill；`reaper.cron.log` 无错误。

## 7. 已知限制 / 注意事项

- 默认 `wrapper` scope 不杀工具子进程；如果仍有 bash/构建进程残留，先
  `-scope tree -dry-run` 评估，再切换。
- `keep_newest=1` 会保留最新创建的 adapter。若最新 adapter 恰好是孤儿，
  它会保留到下一个更新的 adapter 出现后才可回收；这会把“无主 adapter”
  上限压到 1 个，但不会立刻归零。需要立即清掉时用
  `-keep-newest 0 -dry-run` 人工确认后再执行。
- bridge 的本地租约在 shim 存活期间不会过期，**残留 shim 会留下“假活租约”**；
  因此租约只作为日志字段（`lease=`），不能作为保护性否决。权威信号是
  `acp-conn` 线程。
- 线程命名是 codeg 内部实现；状态机的 fail-closed 设计保证升级/改名时先空转，
  不会误杀。升级 codeg 后建议先跑一次 `-dry-run` 确认 `active` 数正常。
- 回收器运行在 codeg cgroup 之外（cron），不会把自己的会话算进去；
  手工从会话内运行时，自己的祖先链会被额外保护。
- 本机无 sudo，使用用户级 cron 而不是 systemd timer；若以后有 sudo，可把同一命令
  装成 systemd timer，逻辑不变。

## 8. 降低 adapter 内存占用（2026-11-22）

### 8.1 实测构成

在 7 个 adapter + 2 个 claude CLI 的负载下：

| 类别 | 数量 | RSS 合计 | PSS 合计 | 单进程范围 |
|---|---:|---:|---:|---:|
| `claude-agent-acp` / `pi-acp` adapter | 7 | 524.6MB | 448.4MB | 26.9–188.1MB |
| `claude` CLI | 2 | 386.0MB | 352.6MB | 184–202MB |
| `bridge` shim | 7 | 25.7MB | 25.2MB | 0–8.4MB |
| `codeg-mcp` | 2 | 3.9MB | 1.3MB | 1.6–2.4MB |

adapter 的方差很大：`claude-agent-acp` 见过 57/110/188MB，`pi-acp` 27–53MB。
188MB 那个是长会话堆增长；新启动的通常 40–110MB。

### 8.2 已应用的调整：限制 Node 堆

codeg 每个 agent 的启动环境存放在 `agent_setting.env_json`，并有官方 API：

```text
POST http://127.0.0.1:3080/api/acp_update_agent_env
Authorization: Bearer <CODEG_TOKEN>
{"agentType":"claude_code","enabled":true,"env":{...},"modelProviderId":null}
```

已给 `claude_code` 和 `pi` 增加：

```text
NODE_OPTIONS=--max-old-space-size=128 --max-semi-space-size=4 --v8-pool-size=1
UV_THREADPOOL_SIZE=2
```

（第一轮是 `--max-semi-space-size=8`；第二轮收紧到 4，并限制 V8 worker 线程与
libuv 线程池。两次都用 `agent-env.py apply` 走 codeg API，均有 0600 备份。）

特点：

- **不需要重启 codeg**；新启动的 adapter 继承该环境；
- 已有 adapter 不受影响，等会话结束/回收后自然换代；
- 只限制 V8 老生代和 semi-space，不改变 codeg/bridge 行为；
- 已验证：新 adapter PID 952085 的 `/proc/<pid>/environ` 中出现该 `NODE_OPTIONS`。
  那次短会话被调度器以 `adapter 数 10 已达上限 8` 拒绝，不是堆 OOM；
  失败后 adapter 自行退出，没有留下孤儿。
- 原始环境备份：`~/.local/state/bridge/agent-env-backup-20261122-131411.json`
  （0600，含 agent 密钥，不要提交/外传）。

### 8.3 管理工具

```bash
python3 deploy/bridge-sched-reaper/agent-env.py show
python3 deploy/bridge-sched-reaper/agent-env.py apply \
  --flags "--max-old-space-size=128 --max-semi-space-size=8"
python3 deploy/bridge-sched-reaper/agent-env.py restore \
  --backup ~/.local/state/bridge/agent-env-backup-20261122-131411.json
```

- `show` 只读 DB，密钥脱敏；
- `apply` 先写 0600 备份，再走 codeg API；
- `restore` 从备份恢复，同样只对新 adapter 生效。

### 8.4 效果边界与更大的杠杆

- `--max-semi-space-size=8` 相比默认 16MB，单个 isolate 可省约 8–16MB；
  `--max-old-space-size=128` 主要防止长会话堆长到 188MB 那种量级。
  实际节省取决于堆使用，建议用 8.1 的测量方法观察换代后的新 adapter。
- 更大的杠杆仍是**并发数**和 **CLI**：
  - 每个会话都要一个本地 adapter；8 个活跃 adapter 约 525MB；
  - 2 个 `claude` CLI 约 386MB；把 claude 会话分流到执行端可省这部分，
    但本地 adapter 仍保留；
  - `pi-acp` adapter 明显更轻（27–53MB），能走 pi 的会话优先 pi。
- 如果还想更激进，可把 `NODE_OPTIONS` 调到 `--max-old-space-size=96 --max-semi-space-size=4`，
  但需要观察 `/var/log/codeg-server.log` 是否出现 `JavaScript heap out of memory`；
  出现就回到 128/8 或更大。
- 降低 `CODEG_ACP_IDLE_TIMEOUT_SECS`（600→300）可以让空闲会话更早断连，
  再交给 reaper 回收；但会缩短“长时间无输出任务”的容忍时间，且需要重启 codeg
  才能让 service 环境生效（本次未做）。
- reaper 只回收“已断连”的 adapter，不能降低活跃会话的内存；当前 8 个 adapter
  都对应活跃 `acp-conn` 线程，属于真实容量压力。

### 8.5 开源方案调研（2026-11-22）

按“能省多少 / 风险”排序：

1. **同款 adapter 的独立 Bun 可执行文件（最低风险）**
   `agentclientprotocol/claude-agent-acp` 每个 release 提供 Linux x64 的
   `claude-agent-acp-linux-x64.tar.gz`（约 225MB，内含 `claude` CLI，无需 Node）。
   功能集与 npm 包一致，换掉的是 Node 运行时；RSS 有没有下降需要实测。
   适合先做 A/B 基准，再决定是否把 codeg 的 custom agent command 指过去。

2. **Rust 薄 adapter：`claude-code-cli-acp`（最大潜力，早期）**
   直接驱动真实 `claude` CLI（PTY + transcript JSONL），ACP over stdio。
   预编译 `x86_64-unknown-linux-gnu` 约 2.5MB，Apache-2.0；
   可以完全去掉 57–188MB 的 Node adapter，只保留本来就存在的 `claude` CLI。
   但项目很早期（9 commits / 20 stars），没有功能矩阵，未必覆盖 codeg 用到的
   subagent、MCP-over-ACP、v2、permission 扩展；应先作为独立 custom agent 试点。

3. **Rust 薄 adapter：`pi-acpinator`（pi 会话，低风险）**
   项目自测约 3MiB RSS，对比 Node `pi-acp` 约 76MiB（约 24×；厂商自测，需独立复测）。
   MIT，预编译 linux-x64 约 2.6MB，支持 session/new/load/prompt、工具调用、
   permission、MCP passthrough、cancel。它从 PATH 启动 `pi`，而本机 pi 走
   `/home/collin/.local/bin/bridge`，需要一层 wrapper 或配置验证；适合先拿 pi 会话试点。

4. **ACP 多路复用（架构级）**
   ACP v1 允许一条连接上跑多个 session。`@bytespell/amux`、agentprism 的
   `AcpAgentPool`、Go 的 `chord/acpmux` 都是这个方向：共享一个 adapter 进程，
   省掉每个额外 session 的 Node 运行时基线（约 40–60MB/会话），但每 session 的
   SDK 状态和 CLI 仍在；需要在 codeg 和 adapter 之间加 mux，改造成本高。

5. **会话/transcript 侧**
   已排查 codeg 的 Agent SDK transcript：本机 CLI 是 **2.1.328**，已在
   `anthropics/claude-code#102559` 的修复版本（约 2.1.312）之后；最大的
   JSONL 只有 12MB、0 个重复 UUID、0 个 compact boundary，**不需要去重**。
   adapter 0.109.0 支持 idle compaction；可调
   `CLAUDE_AGENT_ACP_IDLE_COMPACT_DELAY_MS` / `CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS`
   让空闲会话更早压缩上下文，代价是可能丢失细节，需单独评估。

6. **把 adapter 本身放到执行端**
   codeg 的自定义 agent 支持 command；如果用一个小的 stdio-over-relay shim
   把 adapter 转发到远端的 bridge 执行端，本地只剩几 MB 的 Go shim。
   这不是现成项目，但和现有 bridge 架构最契合，属于下一阶段工程。

参考：
- <https://github.com/agentclientprotocol/claude-agent-acp>（README / releases）
- <https://github.com/agentclientprotocol/claude-agent-acp/pull/1524>（Bun 独立可执行文件）
- <https://github.com/moabualruz/claude-code-cli-acp> / <https://docs.rs/crate/claude-code-cli-acp/latest>
- <https://github.com/ahmadaccino/pi-acpinator> / <https://docs.rs/crate/pi-acpinator/0.1.0>
- <https://github.com/anthropics/claude-code/issues/102559>（compaction transcript O(n²)）
- <https://github.com/agentclientprotocol/claude-agent-acp/issues/1454>（idle compaction）
- <https://raw.githubusercontent.com/nodejs/node/v26.x/doc/api/cli.md>（Node/V8 内存参数）
- <https://www.npmjs.com/package/@bytespell/amux>、
  <https://github.com/agentprism/agentprism-workflows/commit/a1a0f2350d48f74faed45e73fb09461b616f43f7>、
  <https://pkg.go.dev/github.com/keakon/chord@v0.8.2/internal/acpmux>（ACP mux）
- 远端 adapter / mux 试点的实测与复现：`docs/acp-remote-pilot.md`
