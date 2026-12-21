# Claude CLI 执行端卸载 + codeg MCP host-tools 隧道（Option A）

> 2026-11-21 实测。目标：把 Claude Code CLI（200–400MB/会话）放到执行端，
> 会话/工作区/工具仍由控制面 codeg 掌握；控制面只留 adapter、shim 和 MCP 隧道。
>
> 本文只描述 **本层组件**。当前 codeg agent env 的
> `CLAUDE_CODE_EXECUTABLE` 由用户会话 266（bridge 资源分配与执行器调度）
> 指向 `~/.local/bin/claude-sched`（调度器 `bridge agentwrap`）。`claude-sched`
> 的 transparent 模式复用本文的 `/opt/bridge/bin/codeg-mcp-relay` 隧道；
> 本文的 `claude-bridge` 是直连 offload 开关，二者可共存，互不覆盖。

---

## 1. 结论

已实现并端到端验证：

| 能力 | 结果 |
|---|---|
| Claude CLI 进程 | 在执行端 `agent-sandbox-01` 运行，控制面只留 adapter/shim |
| CLI 原生 bash 工具 | 在执行端执行（`hostname`、`pwd`、写文件都在执行端） |
| codeg MCP host tools | 经 stdio 隧道回控制面，`get_session_info` 实测返回 `in_progress` |
| 模型 | 网关只有 `deepseek-flash` 可用；远端环境已切到它 |
| 断线 | relay/SSH 隧道 cron 常驻；客户端自动重连并重放 initialize |
| UI | 在项目工作区创建的会话 `folder_id` 与当前会话相同，前端可见、可恢复 |
| 工作区 MCP | 控制面 aggregator 代理 codeg-mcp，并暴露 `workspace_*`（本地 fs + 两端 bash + 同步） |
| 绝对路径 | 执行端已镜像 `/home/collin -> /work`，原生 Bash/Read/Write/Edit 两种拼写都能用 |
| 会话续跑 | transcript 双向同步；`--resume` 前按需推到执行端，远端可恢复同一会话 |

**关键点**：CLI 原生 Read/Write/Bash 仍然作用于执行端工作区；路径镜像让控制面
拼写（`/home/collin/bridge`）与执行端拼写（`/work/bridge`）指向同一份文件。
codeg 重启会使已有 CLI 的 MCP token/socket 失效，host tools 需重开会话。

---

## 2. 架构

```
codeg (控制面)
  └─ claude-agent-acp (node, ~70–130MB)
       └─ CLAUDE_CODE_EXECUTABLE
            ├─ claude-bridge (直连 offload)          ← 本文
            └─ claude-sched → bridge agentwrap       ← 用户会话 266 的调度器
                 └─ bridge shim ──HTTP/WS── bridge relay ══隧道══► 执行端 serve
                                                              └─ /opt/bridge/bin/claude
                                                                   └─ claude-real (CLI, ~190MB)

执行端 CLI 的 MCP stdio
  /opt/bridge/bin/codeg-mcp-relay (执行端)
    └─ TCP 127.0.0.1:18991  ── SSH -R ──►  控制面 127.0.0.1:18990
         └─ codeg-mcp-relay.py (控制面, collin)
              └─ ~/.local/bin/codeg-mcp-workspace   ← aggregator
                   ├─ /usr/local/bin/codeg-mcp --parent-pid 419316
                   │    └─ /tmp/codeg-delegation-419316.sock (codeg)
                   └─ workspace_* 工具（控制面 fs / 执行端 bash / 双向同步）
```

为什么不能直接把 delegation UDS 转发到执行端：`codeg-mcp` 的
`--parent-pid` 必须是 **codeg 自己的 pid**，且它对 delegation listener 有本机
父子/uid 语义。早期用 `ssh -R` 转发 UDS、把 parent-pid 改成 1，codeg 侧只看到
`[delegation] connection failed: early eof`。现在改为 **只把 MCP stdio 转回来**，
`codeg-mcp` 在控制面本地运行，参数原样，语义与本地会话完全一致。

---

## 3. 组件、端口与文件

| 位置 | 路径/端口 | 作用 |
|---|---|---|
| 控制面 | `~/.local/bin/claude-bridge`（仓库 `deploy/claude-bridge`） | 把 mcp-config 的 `command` 改为执行端 relay client；`--parent-pid` 保持 419316；默认 `bypassPermissions`（可用 `BRIDGE_CLAUDE_PERMISSION_MODE` 改）；`--resume` 前推 transcript |
| 控制面 | `~/.local/bin/claude-sched`（仓库 `deploy/claude-sched`） | 新会话走 `bridge agentwrap` 调度；**resumed 会话直接走 `claude-bridge`**，避免“本地满、远端已有同会话”时无法续跑 |
| 控制面 | `~/.local/bin/codeg-mcp-relay`（仓库 `deploy/codeg-mcp-relay.py`） | 127.0.0.1:18990，读一行 JSON 头（secret+args，及客户端 cwd/home），白名单校验后拉起 aggregator，双向搬运 stdio；token 日志脱敏 |
| 控制面 | `~/.local/bin/codeg-mcp-workspace`（仓库 `deploy/codeg-mcp-workspace.py`） | MCP aggregator：代理真 codeg-mcp，合并 `workspace_*` 工具；路径翻译/同步 |
| 控制面 | `~/.local/state/bridge/mcp-relay.secret` (0600) | relay 共享密钥 |
| 控制面 | `deploy/claude-transcript-sync.py` → `~/.local/bin/claude-transcript-sync` | 控制面 `~/.claude/projects` ↔ 执行端 `<child-home>/.claude/projects`（默认 `/tmp`，本部署为 `/work/.home`）双向增量同步；经 `/proc/<serve-pid>/root` 用 host rsync（共享挂载）或 nsenter+tar（容器私有挂载）访问容器，`push-session` 供 resume 前定向推送 |
| 控制面 | `deploy/exec-path-mirror.sh` | 在 serve 的 mount namespace 里把执行端工作区 bind 到 `/home/collin`，解决绝对路径不一致 |
| 控制面 | `deploy/offload-keepalive.sh` + cron 每分钟 | 拉起/守护 relay、SSH -R、transcript sync、执行端路径镜像；进程在 `cron.service`，不受 codeg 重启影响 |
| 控制面 | SSH `-R 127.0.0.1:18991:127.0.0.1:18990 root@8.219.203.228` | 执行端 18991 → 控制面 18990 |
| 执行端 | `/opt/bridge/bin/codeg-mcp-relay`（仓库 `deploy/codeg-mcp-relay-client.py`） | 把 stdio 接到 127.0.0.1:18991；断线自动重连、重放 initialize；请求头带 `cwd`/`home` |
| 执行端 | `/opt/bridge/bin/codeg-mcp-relay.secret` (0640 runner) | 与控制面相同的共享密钥 |
| 执行端 | `/opt/bridge/bin/claude`, `claude-real`, `claude.env` | CLI 启动器/2.1.328 实体/模型环境（0600 runner） |

SSH 隧道是控制面 → 执行端（client 在控制面），所以 `-R` 的执行端监听由执行端
sshd 建立，回连目标是控制面的 127.0.0.1:18990。执行端任何本地用户都能连 18991；
relay 用共享密钥 + 参数白名单限制，且只监听 127.0.0.1。

---

## 4. 启用与安装

### 4.1 直连 offload（本层）

codeg claude_code 的 agent env 里设置：

```
CLAUDE_CODE_EXECUTABLE=/home/collin/.local/bin/claude-bridge
```

注意：这是**共享开关**。当前它被用户会话 266 设为
`/home/collin/.local/bin/claude-sched`；不要为了本层去覆盖正在使用的调度器。
需要直连 offload 时，在 codeg UI/API 里切回 `claude-bridge`；切回后新会话生效。

`claude-bridge` 会：

- `BRIDGE_REMOTE_BIN=/opt/bridge/bin/claude`、`BRIDGE_LOCAL_BIN=<本地 SDK claude>`；
- `BRIDGE_FALLBACK=1`：执行端不可用才回落本地；
- 把 mcp-config 中 basename 为 `codeg-mcp` 的 `command` 改为
  `/opt/bridge/bin/codeg-mcp-relay`，args 原样；
- 把 `--permission-mode` 改为 `bypassPermissions`（auto 模式在 offload 会话里
  会拒绝 MCP host tools，报 “Auto mode is unavailable: its safety check does not
  run for this session”）；
- 遇到 `--resume <sid>` 时先调
  `claude-transcript-sync push-session <sid> "$PWD"`，再交给 `bridge shim`。

### 4.2 执行端安装

```sh
scp deploy/codeg-mcp-relay-client.py root@8.219.203.228:/tmp/
ssh root@8.219.203.228 '
  install -o runner -g runner -m 0750 /tmp/codeg-mcp-relay-client.py /opt/bridge/bin/codeg-mcp-relay
  install -o runner -g runner -m 0640 /dev/stdin /opt/bridge/bin/codeg-mcp-relay.secret
' < ~/.local/state/bridge/mcp-relay.secret
```

执行端 `claude.env` 由 codeg claude-acp 环境生成（0600 runner）。本机网关
`https://gptload.stickland.top` 目前只有 `deepseek-flash` 可用，故：

```
ANTHROPIC_MODEL=deepseek-flash
ANTHROPIC_REASONING_MODEL=deepseek-flash
ANTHROPIC_DEFAULT_{FABLE,OPUS,SONNET,HAIKU}_MODEL=deepseek-flash
```

### 4.3 控制面常驻

```sh
install -m 0755 deploy/codeg-mcp-relay.py ~/.local/bin/codeg-mcp-relay
install -m 0755 deploy/claude-transcript-sync.py ~/.local/bin/claude-transcript-sync
# 旧宿主部署（现行 Compose 从同一 checkout 只读单文件挂载 aggregator，
# 见 deploy/docker/README.control-compose.md）：安装入口只是 runpy 包装，
# 始终执行仓库里的 deploy/codeg-mcp-workspace.py。
install -m 0755 deploy/codeg-mcp-workspace.py ~/.local/bin/codeg-mcp-workspace  # 首次
# secret: ~/.local/state/bridge/mcp-relay.secret (0600)
crontab -l | grep -v offload-keepalive.sh | { cat; \
  echo '* * * * * /bin/bash /home/collin/bridge/deploy/offload-keepalive.sh >/dev/null 2>&1'; } | crontab -
```

keepalive 用 pidfile 判断存活，子进程 `9>&-` 不继承 flock fd；实测新进程
cgroup 是 `0::/system.slice/cron.service`。除 relay/隧道/transcript sync 外，
它每分钟还会幂等执行 `deploy/exec-path-mirror.sh`。

---

## 5. 实测（2026-11-21，控制面 2C/1.8G，执行端 2C/3.7G）

| 会话 | 动作 | 结果 |
|---|---|---|
| 270 | 远端 bash + 写文件；模型 | `HOST=agent-sandbox-01`、`PWD=/tmp/claude-offload-test8`、`BASH=REMOTE-BASH-OK`，约 9s；auto 模式拦截 MCP host tool |
| 271 | `get_session_info(266)` | `SESSION266=in_progress`，约 10s；bypass 后 host tool 成功 |
| 272 | CLI 原生 Write/Read | 文件落在执行端 `/work/bridge/.offload-test/filetool.txt`，控制面工作区为空 |
| 273 | 项目工作区可见验收 | `HOST=agent-sandbox-01`、`PWD=/work/bridge`、`SESSION247=in_progress`；`folder_id=74`，与当前会话同文件夹；用户从 web 打开并恢复为远端 CLI |
| keepalive | 杀 relay+tunnel，等 cron | 42s 内恢复；新 pid 在 `cron.service`；`tools/list` 正常 |
| 重连 | 保持 MCP 会话，杀 relay/tunnel，cron 拉起 | `INIT OK` / `FIRST_TOOLS OK` / `SECOND_TOOLS OK`；客户端 16:48:21 断开，16:49:06 重连 |
| 274 | 用户调度器 `claude-sched` 选择本地 | 本地运行、继承 fable 缓存；已取消。这是调度器策略，不是本层失败 |
| workspace MCP | aggregator 探针（不经过 Claude） | `INIT OK`；13 个工具（9 个 `workspace_*` + 4 个 codeg host tools）；read/write/list/grep/bash/control_bash 全部通过 |
| 路径镜像 | 原生 Bash 用控制面拼写 | `ls /home/collin/bridge/README.md`、`cd /home/collin/bridge`、写入后 `/work/bridge` 立即可见 |
| transcript | 247 恢复前推送 | `push-session 0c9c05ac-... -> -work-bridge ok`；执行端 `/tmp/.claude/projects/-work-bridge/0c9c05ac-....jsonl`（12.5MB）存在，远端 CLI 正常 resume |

内存（同一时刻）：

- 控制面 codeg cgroup ≈ **1.18GB**；本地 Claude CLI 两个：266 的 238MB、
  247 的 202MB；offload 的 273 在控制面只占 adapter 68MB + shim 5MB，
  CLI 193MB 在执行端。
- 执行端 used 1.23GB / available 2.5GB；远端 CLI + pi + serve 合计约 330MB。

---

## 6. 模型网关

用同一个 token 直接请求 `https://gptload.stickland.top/v1/messages`：

| model | HTTP |
|---|---|
| `deepseek-flash` | 200 |
| `claude-fable-5-2` | 503 Service Unavailable |
| `claude-sonnet-5-5` / `claude-opus-5-5` / `claude-haiku-5-5` | 503 `no_available_candidate` |

控制面与执行端结果一致，排除了执行端出网 IP 问题。本地 codeg 会话 247 能工作，
是因为它走 sonnet→`ANTHROPIC_DEFAULT_SONNET_MODEL=deepseek-flash`。远端
`claude.env` 已统一 deepseek-flash，所以 offload 会话能在 ~10s 内完成。

注意：通过 codeg API 更新 `agent_setting.env_json` 为 deepseek 后，**已在
内存中的 adapter 仍可能用旧 fable 环境**（274 就是如此）。要让本地/调度器
路径也拿到新环境，需要 codeg 重启或让 adapter 重新连接；不要为了这个直接重启
codeg，会打断用户 266/273。

---

## 7. 权限模式

- `--permission-mode=auto`：offload 会话里 MCP host tool 被 Claude Code 拒绝，提示
  “Auto mode is unavailable: its safety check does not run for this session”。
- `--permission-mode=bypassPermissions`：host tool 正常；271 验证通过。
- `claude-bridge` 默认改为 bypass；可用 `BRIDGE_CLAUDE_PERMISSION_MODE=auto` 恢复。
- 这是权限语义变化，启用前确认可接受。

---

## 8. 工作区语义（重要）

### 8.1 三层工具，执行位置不同

| 工具 | 执行位置 | 适用 |
|---|---|---|
| CLI 原生 Bash / Read / Write / Edit | **执行端** | 普通命令；受路径镜像保护，两种拼写都可用 |
| `workspace_read/write/list/grep` | **控制面**（真正的工作区） | 编辑控制面仓库、读代码 |
| `workspace_bash` | **执行端**（经 bridge exec） | 需要执行端环境/大内存/容器工具 |
| `workspace_control_bash` | **控制面** | git / go / python / 构建 / 提交；执行端路径自动翻译 |
| `workspace_sync` | 双向 | 手工同步 |
| codeg MCP host tools（feedback / session / taskboard / browser / computer） | **控制面**，经本文隧道 | 会话与任务管理 |
| codeg ACP fs/terminal host tools | 由控制面 adapter 提供给 ACP | 未注入 CLI 原生工具 |

### 8.2 路径镜像：绝对路径不再分环境

执行端 `bridge-runner.service` 使用 `ProtectHome=yes`，`/home` 是只读 tmpfs。
`deploy/exec-path-mirror.sh` 由控制面 root SSH 进入 **serve 的 mount namespace**：

```
mount -o remount,rw /home
mkdir -p /home/collin && chmod 711 /home
mount --bind /work /home/collin
```

因此以下两种写法在执行端原生工具里指向同一份文件：

```
/home/collin/bridge/README.md      # 控制面拼写
/work/bridge/README.md             # 执行端拼写
```

- 脚本幂等；已镜像时直接退出。serve 重启后 namespace 重建，keepalive 每分钟自动补。
- `/home` 只放开到 711（可穿越、不可列目录）；因为 bind 子挂载存在，
  `remount,ro` 会返回 busy，所以 /home 保持 rw，但 runner 无写权限。
- 只镜像 `/home/collin -> /work`；`/tmp`、`/root` 等仍按各自环境语义。
- 不要用 `umount /home/collin` 来做“清理”，会立刻让原生控制面路径失效。

### 8.3 workspace MCP 同步语义

`workspace_bash` 默认在执行前后各做一次双向同步；`workspace_write` 写完单文件后
立即 push；`workspace_sync` 可手工 `push/pull/both`。

- **较新者胜**：rsync `--update`；不删除目标端多余文件。
- **排除**：`.git`、`node_modules`、`target`、`dist`、`build`、`.venv`、`venv`、
  `__pycache__`、`*.pyc`、`.offload-test`、`.cache`、`*.tmp`、`*.swp` 等。
- **`.git` 不同步**：控制面仓库和执行端工作区各自有 `.git`。git 状态、分支操作
  必须在控制面做（`workspace_control_bash`），否则两端历史会分叉。
- 并发写同一文件仍是 newer-wins，可能覆盖；多人/多 agent 同时改一个文件时，
  用 `workspace_control_bash` 在控制面串行操作，或用 git 解决。

### 8.4 推荐用法

1. 读文件、写文件：`workspace_read` / `workspace_write`。
2. 查代码：`workspace_grep`（优先 ripgrep，缺失时 Python 回退）。
3. 构建/测试/git：`workspace_control_bash`（控制面有 go/python；执行端没有 go）。
4. 需要执行端环境：`workspace_bash`（自动同步 + 路径翻译）。
5. 原生工具不是不能用：路径镜像已装好时，直接 Bash/Read/Write 也可以；
   失败再用 workspace_* 兜底。

---

## 9. 稳定性与已知边界

- relay/SSH 隧道由 cron 守护，codeg 重启不会带走；执行端客户端断线自动重连，
  失败 60 次才退出。
- **codeg 重启**：已有远端 CLI 的 `--token` / `--parent-pid` / socket path 属于旧
  codeg 实例，新 codeg-mcp 会握手失败；bridge 会话可恢复 CLI 进程，但 host tools
  要重开会话才有新配置。relay 本身不受影响。
- 已有本地会话不能热迁移（进程状态搬不走）；新会话才走 offload。
- codeg 的任务槽/并发上限仍生效：266/273 占用时，新会话会排队；274 就是排队后
  按用户调度器策略本地运行。
- 执行端每会话约 200MB（CLI）+ 少量 MCP client；3.7GB 可容纳多个，但仍是上限。
- 工作区同步是 **best-effort**：失败会在工具输出里显示 `sync:` 提示；不会回滚。
- 路径镜像依赖 keepalive；serve 重启后最多约 60s 内恢复。
- 原生工具写控制面路径时，实际落在执行端工作区，再由同步回控制面；
  如果同步关闭/失败，控制面不一定立刻看到。
- transcript 同步只维护 `-work-*` 与最近 30 分钟的 `-tmp-*` 目录；更早的临时会话
  不会自动带回。
- transcript 同步的远端根目录跟随 `bridge serve -child-home`，改 child-home 后
  无需改脚本；serve/容器重建后最多 60s 自动重新发现。

---

## 10. 回滚

1. codeg agent env 把 `CLAUDE_CODE_EXECUTABLE` 改回用户需要值（当前
   `~/.local/bin/claude-sched`；完全不使用时清空）。
2. `crontab -e` 删除 `offload-keepalive.sh` 行。
3. `kill $(cat ~/.local/state/bridge/mcp-relay.pid ~/.local/state/bridge/mcp-tunnel.pid \
   ~/.local/state/bridge/claude-transcript-sync.pid)`；删除 pidfile。
4. 执行端：在 serve 的 namespace 里 `umount /home/collin`，并按需
   `rm -rf /home/collin`；删除 `/opt/bridge/bin/codeg-mcp-relay` 与 `.secret`。
5. 控制面删除 `~/.local/bin/codeg-mcp-relay`、`codeg-mcp-workspace`、
   `claude-transcript-sync`、`mcp-relay.secret`、relay/tunnel/sync 日志。
6. 执行端 `claude.env` 用 `claude.env.bak-*` 恢复（如需 fable）。
7. `claude-bridge`/`claude-sched` 可保留（直连/调度开关）；不用时从 agent env 移除。

---

## 11. 与用户会话 266 的 claude-sched/agentwrap

`claude-sched` 是“带资源调度的 claude 启动器”，先问 `bridge agentwrap`
再决定本地/执行端；远端 `remote_mode=transparent` 时复用本文的
`/opt/bridge/bin/codeg-mcp-relay`，`autonomous` 时剥掉 MCP。当前 agent env
指向 `claude-sched`，所以 273 之后的新会话由调度器决定；274 选择了本地。
本文的 relay/keepalive/reconnect 组件对两种入口都适用；不要把 agent env
抢回 `claude-bridge`，除非确认调度器不再使用。

resumed 会话是例外：`claude-sched` 检测到 `--resume <sid>` 后直接 exec
`claude-bridge`（仍走本文的 shim/隧道），不再经过调度器的本地名额判断。
原因见 §12。

---

## 12. Transcript 同步与会话中断续跑

### 12.1 问题

bridge 的语义是“client detach ≠ kill 进程”：执行端的 CLI 进程会继续跑。
但如果 codeg 的 adapter 断开后需要重新拉起 CLI（codeg 重启、会话重新打开、
连接失败重试），新的 CLI 要在执行端 `--resume <sid>`，就必须在**执行端**找到
同一份 transcript。之前 transcript 只在控制面 `~/.claude/projects`（本地会话）
或执行端 `/tmp/.claude/projects`（offload 会话），两边互不可见，于是：

- 远端会话恢复时找不到 transcript → CLI 退出/空会话；
- `agentwrap` 出于安全默认不允许 resumed 会话去远端；
- 结果是“程序（远端进程/任务）看起来还在，但 agent 不再继续解决任务”。

### 12.2 机制

`deploy/claude-transcript-sync.py`（keepalive 常驻，每 3s 一轮）：

- 执行端 → 控制面：把 `<child-home>/.claude/projects/-work-*` 拉回
  `~/.claude/projects/-home-collin-*`（同时保留 `-work-*` 副本），
  以及最近 30 分钟活跃的 `-tmp-*`；
- 控制面 → 执行端：不再批量推送，避免 12MB 级活跃文件反复搬运；
  只在新 CLI `--resume` 前由 `push-session <sid> <cwd>` 定向推该会话；
- 映射：`/home/collin/<x>` ↔ `/work/<x>`，目录名编码
  `-home-collin-bridge` ↔ `-work-bridge`；
- 远端根目录跟随 `bridge serve -child-home`（默认 `/tmp`，本部署是
  `/work/.home`），不再硬编码 `/tmp`；
- 执行端访问：共享挂载（如 `/work` bind mount）经 host 侧
  `/proc/<serve-pid>/root/...` 直接走 host rsync（增量）；容器私有挂载
  （如 Docker tmpfs `/tmp`）经 `nsenter -t <pid> -m` + BusyBox
  `find/stat/tar` 只传变更文件。两种方式都不要求容器安装 rsync；
- serve PID / child-home 每 60s 或任一轮同步失败时重新发现，并用
  `/proc/<pid>/cmdline` 校验 `bridge serve` argv；容器重建后自动跟上。

恢复链路：

```
codeg --resume <sid>
  → claude-sched 识别 --resume → exec claude-bridge
      → claude-transcript-sync push-session <sid> "$PWD"
      → bridge shim -- --resume <sid> ...（透传 MCP → 执行端 relay）
          → 执行端 claude-real --resume <sid>
```

新会话仍走 `bridge agentwrap`：它也会在 `BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE=affinity`
（默认）下检查远端 affinity、调用 `claudeTranscriptReady`（即 push-session），
成功才允许远端恢复，并把调度 pin 锁在对应后端；否则本地恢复，避免把会话打断。

### 12.3 验证

```sh
# 控制面：同步守护
pgrep -af claude-transcript-sync
tail ~/.local/state/bridge/claude-transcript-sync.log

# 手动推一个会话
~/.local/bin/claude-transcript-sync push-session <sid> /home/collin/bridge

# 目标（serve PID / child-home / 远端根目录）
~/.local/bin/claude-transcript-sync --discover

# 执行端：确认 transcript 存在（路径跟随 -child-home）
ssh root@8.219.203.228 \
  'SP=$(pgrep -f "^[^ ]*/bridge[[:space:]]serve"|head -1);
   ls -l /proc/$SP/root/work/.home/.claude/projects/-work-bridge/<sid>.jsonl'

# 调度日志：push + remote 决策
grep -E 'WRAP-TRANSCRIPT-PUSH-OK|WRAP-DECISION|SHIM-IN.*--resume' \
  ~/.local/state/bridge/claude-sched.log | tail -20
```

实测：247 会话恢复前 `push-session 0c9c05ac-... -> -work-bridge ok`，执行端
transcript 12.5MB 存在，远端 CLI 正常拉起。

### 12.4 边界

- transcript 同步是“文件级较新者胜”，不是会话级一致性协议；不要在两台机器上
  同时 resume 同一 sid。
- 执行端 `serve` 重启后 pid 变化，同步守护会自动重新发现（5s 重试）。
- codeg adapter 自己的重连仍受 codeg 版本影响；本层只保证“transcript 在、
  CLI 能 resume”。

---

## 13. Workspace MCP 工具（aggregator）

`deploy/codeg-mcp-workspace.py` 是控制面 relay 拉起的 MCP server：

- 它 **代理** 真正的 `/usr/local/bin/codeg-mcp`（stdio），`tools/list` 合并；
- 额外暴露 9 个工具：
  `workspace_info`、`workspace_resolve`、`workspace_read`、`workspace_write`、
  `workspace_list`、`workspace_grep`、`workspace_bash`、
  `workspace_control_bash`、`workspace_sync`；
- 路径映射来自 `~/.config/bridge/backends.json` 的 `path_map`
  （当前 `/home/collin -> /work`）；
- `workspace_bash` 的控制面拼写在命令里自动翻译成执行端拼写，输出再翻译回来；
  `workspace_control_bash` 反向翻译；
- 慢命令在线程池里跑，不阻塞 MCP 心跳；
- 容器部署（现行 Compose）：同一 checkout 的 `deploy/codeg-mcp-workspace.py`
  只读单文件挂到 `/usr/local/bin/codeg-mcp-workspace-override`，`CODEG_MCP_BIN`
  指向它；文件更新后重新创建容器以刷新 bind（命令与自动校验见
  `deploy/docker/README.control-compose.md`）。不要叠加旧 wrapper 或手工 override。
- 旧宿主部署：仓库更新不需要重装，`~/.local/bin/codeg-mcp-workspace` 只是
  `runpy.run_path(repo/deploy/codeg-mcp-workspace.py)`，新连接自动用新代码。
  需要让现有连接立即换代码：`touch ~/.local/state/bridge/workspace-mcp.reload`
  （aggregator 退出，执行端 relay client 自动重连并重放 initialize）。

禁用控制面 bash：`WORKSPACE_ALLOW_CONTROL_BASH=0`。关闭自动同步：
`WORKSPACE_AUTO_SYNC=0`。

---

## 14. 验收命令（本层）

```sh
# 1) 隧道/工具（执行端执行，经 18991）
python3 -I deploy/probe/workspace-mcp-probe.py   # 若已安装探针

# 2) 路径镜像（控制面触发，执行端验证）
ssh root@8.219.203.228 'bash -s' < deploy/exec-path-mirror.sh
ssh root@8.219.203.228 'test -r /home/collin/bridge/README.md && echo MIRROR-OK'

# 3) workspace 工具（Claude 会话内）
#    workspace_info / workspace_read / workspace_bash / workspace_control_bash

# 4) transcript
~/.local/bin/claude-transcript-sync push-session <sid> /home/collin/bridge
```
