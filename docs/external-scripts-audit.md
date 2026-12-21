# 外附脚本审计：哪些能力本该在 bridge 里

审计对象：仓库 `deploy/`（4134 行）+ 宿主/执行端上**仓库外**的脚本、cron、系统单元。
判定标准只有一条：**这个脚本是不是在替代 bridge 本该有的能力？**
是 → 应合并；否 → 保留（部署胶水）或明确划界（别人的补丁）。

## 1. 现状：一条会话实际依赖多少"外附物"

以 claude 会话为例，跑通一次 `codeg → 远端 claude` 的**运行时**依赖：

```
codeg (ACP)
 └─ CLAUDE_CODE_EXECUTABLE=/home/collin/.local/bin/claude-sched   ← 外附 sh
     └─ bridge agentwrap                                          ← 已在 Go
         ├─ sched.Decide                                          ← 已在 Go
         ├─ claude-transcript-sync.py push-session                ← 外附 py（resume 热路径）
         │   └─ ssh root@executor + nsenter + rsync               ← 外附通道
         └─ bridge shim → 隧道 → serve
             ├─ /opt/bridge/bin/claude (91B wrapper) + claude.env  ← 外附 sh/env
             └─ claude 的 MCP → /opt/bridge/bin/codeg-mcp-relay    ← 外附 py 客户端
                 └─ SSH -R :18991 → 控制面 codeg-mcp-relay.py     ← 外附 py 服务
                     └─ /home/collin/.local/bin/codeg-mcp-workspace ← 外附 py 包装
```

外加**cron 驱动的隐式依赖**（宿主 + 执行端各 2 条，`*/2` 双向同步）：

```
*/2 * * * * rsync  ~/.pi/agent/sessions/ → executor:/opt/pi-sessions-from-local/
*/2 * * * * rsync  executor:/opt/bridge-sessions/sessions/ → ~/.pi/agent/sessions/
*/1 * * * * dash-keepalive.sh      # 端口探活拉活 bridge dash
*/1 * * * * offload-keepalive.sh   # 拉活 codeg-mcp-relay + SSH -R
执行端: */2 docker exec bridge-runner tar … 两条
```

问题不在"脚本多"，而在**这些依赖全部是隐式的、无门禁的**：cron 停了、python 没了、
ssh 通了但 nsenter 没权限——会话只会"变慢/退回本地/莫名 resume 失败"，
和 2026-11-22 那次 `start_failed` 属于同一类故障模式：*没有断言，只有症状*。

## 2. 全量清单与判定

| # | 脚本 | 行 | 归谁 | 实际职责 | 替代了 bridge 的哪个缺口 | 判定 |
|---|---|---|---|---|---|---|
| 1 | `deploy/claude-sched` | 58 | 控制面 | codeg 的 `CLAUDE_CODE_EXECUTABLE` 落点：`--version`/`auth status` 短路、`--resume` 分流到 claude-bridge、否则 `agentwrap` | 缺一个"claude 入口"子命令；分派逻辑散在 sh 与 Go 两处（预检、`BRIDGE_LOCAL_BIN` 探测各写一遍） | **合并** → `bridge claude` |
| 2 | `deploy/claude-bridge` | 75 | 控制面 | 旧 wrapper：python 改写 MCP 命令 + 推 transcript + 调 shim | 与 agentwrap 功能重叠（历史遗留）；agentwrap 已覆盖，但 sched 版本仍在 resume 分支调用它 | **删除/合并**（先把 `bridge claude` 做出来） |
| 3 | `deploy/claude-transcript-sync.py` | 305 | 控制面 | 双向增量 rsync `~/.claude/projects` ↔ 执行端 `/tmp/.claude/projects`；`push-session <sid> <cwd>` 供 agentwrap 调用 | **bridge 只同步 pi 的 session 文件**（`internal/sessionfile`），claude transcript 完全没人管 | **合并**（重点）→ `bridge transcript push\|pull <sid>`，走既有 `internal/client`+`internal/archive` |
| 4 | `deploy/codeg-mcp-relay.py` | 212 | 控制面 | 本地 spawn `codeg-mcp`，把 stdio 经 SSH -R 反向透给执行端；带 secret、参数白名单、连接上限 | **bridge 没有 MCP 通道**：隧道里只有 exec/session 字节流，没有"控制面本地进程 ↔ 执行端子进程 stdio"代理 | **合并**（重点）→ `bridge mcp serve`，复用 `internal/tunnel` 的流复用 |
| 5 | `deploy/codeg-mcp-relay-client.py` | 213 | 执行端 | 执行端侧客户端：连 `:18991`、发 JSON 头（含 secret+argv）、双向搬运 stdio、断线重连并重放 `initialize` | 同上 | **合并** → `bridge mcp client`（作为 `codeg-mcp` 的替身被 claude 拉起） |
| 6 | `deploy/codeg-mcp-workspace.py` | 790 | 控制面 | codeg-mcp 的 workspace 变体（cwd/路径改写） | 第三方 codeg-mcp 的适配层，不是 bridge 的职责 | **不并入**（可用 10 行 Go exec 包装替代） |
| 7 | `deploy/dash-keepalive.sh` | 33 | 控制面 | cron 每分钟端口探活拉活 `bridge dash`（注释里还记着 pgrep 自匹配的坑） | 缺守护/自愈；而 `deploy/systemd/bridge-dash.service` 已存在但**没装**（实测 `is-enabled` = 不存在） | **合并**：装 unit 或用 `-supervise`，删 cron |
| 8 | `deploy/offload-keepalive.sh` | 58 | 控制面 | cron 每分钟拉活 codeg-mcp-relay + SSH -R 隧道（pidfile 校验） | 同 #4/#5 的连带产物；还导致 agentwrap 用 `mcpRelayAlive()` 读 pidfile 猜 relay 是否活着（`agentwrap.go:399`） | **合并后整脚本消失** |
| 9 | `deploy/exec-path-mirror.sh` | 60 | 执行端 | root ssh 进 serve 的 mount namespace，`bind /work → /home/collin`，让控制面绝对路径在远端 Bash/Read 里可用；cron 每分钟补（serve 重启后 namespace 重建） | `internal/pathmap` 只管 bridge 自己搬文件，**不管 agent 在远端直接写的绝对路径** | **合并**（中等难度）→ serve 启动参数 `-mirror /home/collin=/work` 自己做 bind mount，失败即拒绝挂载（同 preflight 思路） |
| 10 | `deploy/watchdog/tunnel-watchdog.sh` | 92 | 执行端 | 轮询 `/v1/agents` 判断自己是否在线，连续 2 次失败 → 重启 `bridge-runner` | serve 只会"重连"，管不了"配置写错导致的永久失联"（进程活着、永远连不上） | **合并** → `serve -watchdog-url`：自己知道自己挂没挂，不需要外部 curl+grep/JSON 猜测 |
| 11 | `deploy/watchdog/config-guard.sh` | 83 | 控制面 | 校验 `relay.env` 必须回环、nginx 必须有 443 隧道入口，漂移则从 `/opt/canonical` 黄金副本恢复 | 缺"配置断言 + 自愈"能力 | **合并工具化** → `bridge config check [--restore]`（可单测），timer 保留只作调度 |
| 12 | `deploy/watchdog/codeg-watchdog.sh` | 46 | 控制面 | codeg 进程/健康看门狗 | 不属 bridge 职责（看的是 codeg），但可复用同套自检框架 | **不并入**（保留，未安装） |
| 13 | `deploy/colab-relay.sh` | 99 | 控制面 | 起第二条 relay（独立 token/端口/backend，供 Colab） | 缺"多实例配置"；start/stop/status 与 systemd 职责重叠 | **部分合并** → `bridge-relay@.service` 模板 + `bridge relay -config`；保留 `token` 子命令 |
| 14 | `deploy/codeg-adapter-noresume.sh` | 38 | 控制面 | 改第三方 `claude-agent-acp` 的 `acp-agent.js`，去掉 `resume: {}` 能力声明，逼 codeg 走 `session/load` | 第三方 bug 的补丁（升级即失效） | **不并入**（划界：不是 bridge 的代码）。长期解法是 bridge 提供 ACP 代理层 |
| 15 | `deploy/apply-v2.sh`/`install-binary.sh`/`mount-codeg.sh`/`unmount-codeg.sh`/`safe-change.sh` | 326 | 部署 | 原子替换、灰度、挂载、健康检查 | 属部署纪律，不是运行时能力 | **保留** |
| 16 | `deploy/docker/*`（entrypoint/healthcheck/smoke-test） | 252 | 部署 | 容器入口与自检 | 属部署 | **保留**（`healthcheck-executor.sh` 建议加上 agent 运行时探活，与 `BRIDGE_PREFLIGHT_BINS` 对齐） |
| 17 | `deploy/probe/*` | 245 | 调试 | 连通性/workspace MCP 探针 | 一次性诊断工具 | **保留**（可考虑 `bridge doctor` 收编） |

**仓库外**（同样属于"外附"，不在 git 里、无版本、无测试）：

| 位置 | 物 | 性质 | 判定 |
|---|---|---|---|
| 宿主 crontab | 2 条 `*/2` 双向 rsync pi sessions | 补 shim 在容器场景下的会话文件同步 | **合并**：让 shim 的 `sessionfile` 同步覆盖容器路径，或 serve 暴露 `-session-dir` |
| 宿主 crontab | `dash-keepalive.sh`、`offload-keepalive.sh` | 见 #7/#8 | 合并后删除 |
| 执行端 crontab | 2 条 `docker exec … tar` 同步 pi sessions | 同上（容器版） | 合并后删除 |
| 执行端 `/opt/bridge/bin/claude` | 91B wrapper + `claude.env`（0600） | 凭据/环境注入靠 sh | 合理（凭据不进镜像），但 wrapper 应做 `BRIDGE_PREFLIGHT_BINS` 语义一致的失败即退 |
| 执行端 `/opt/bridge/bin/codeg-mcp-relay` | python 客户端 + `.secret` | 见 #5 | 合并后删除 |
| 执行端 `/opt/bridge/docker/hostbin/{pi,python3}` | 2 个 wrapper | 让容器内命令落回宿主 | 保留（镜像问题，非 bridge 能力） |
| 宿主 `~/.local/bin/{claude-sched,claude-bridge,codeg-mcp-relay,codeg-mcp-workspace,claude-transcript-sync}` | 5 个脚本 | 见 #1–#6 | 合并后只剩 1 个（或 0 个） |

## 3. 合并收益（不只是"少几个文件"）

1. **热路径去 subprocess**：`agentwrap` 现在为每次 resume `exec` 一个 python（30s 超时，
   内部再起 ssh+rsync）。Go 内直接用 `internal/client` + `internal/archive` 走签名接口，
   可复用隧道、可超时分级、可单测。
2. **去掉 cron 的隐式依赖**：cron 挂了 = 能力静默降级。这正是本次事故的同款模式
   （"看着健康，实际跑不了"）。改成 serve 内建自检/自愈后，失败是**显式的**。
3. **把"猜测"换成"事实"**：`mcpRelayAlive()` 读 pidfile 判断 relay 死活 → 变成隧道内
   一条流是否在手。`tunnel-watchdog` 用 curl+grep 猜自己是否在线 → 变成 serve 自己的
   注册状态（它本来就知道）。
4. **断言可测**：`config-guard.sh` 的 grep 逻辑进 Go 后能写表驱动单测（这次事故的教训：
   预检必须能测）。
5. **凭据/参数面收窄**：MCP relay 现在靠 `.secret` 文件 + 两处 python 各自实现参数白名单；
   合并成一条隧道流后，鉴权复用 bridge 既有 token/HMAC（`internal/auth`）。

## 4. 三批合并计划

### 批次 1（低风险，约 1–2 天）：把"入口/守护/断言"收进 Go

| 动作 | 删除物 | 验收 |
|---|---|---|
| `bridge claude -- <argv>`：吸收 `claude-sched` 的短路规则（`--version`/`auth status`）、`BRIDGE_LOCAL_BIN` 探测、resume 分派 | `claude-sched` 58 行 → 3 行 `exec bridge claude -- "$@"` | 单测覆盖 argv 分派；生产 `-p` 会话仍 `code=0` |
| `bridge dash -supervise`（或直接装 `bridge-dash.service`） | `dash-keepalive.sh` + 1 条 cron | dash 被杀后 ≤30s 自起；`systemctl --user status` 可见 |
| `serve -watchdog-url/-watchdog-threshold` 内建自检（连续 N 次查不到自己 → 退出 1 让 systemd 重启） | `tunnel-watchdog.sh` 92 行 | 故意写错 `RELAY_URL` → 90s 内自动重启并打日志 |
| `bridge config check [--restore]`（relay.env 回环 + nginx 443 断言） | `config-guard.sh` 的 grep/恢复逻辑（timer 保留） | 表驱动单测 + DRY_RUN 演练 |

#### 批次 1 落地结果（2026-11-22）

| 计划项 | 实际落地 | 与计划的差异 |
|---|---|---|
| `bridge claude -- <argv>` | `cmd/bridge/claude.go`：`--version`/`-v`/`version` 与 `auth status` 直接 `syscall.Exec` 本地 bin；其余设默认 env 后交 `cmdAgentWrap`；`deploy/claude-sched` 缩成 1 行 `exec` | 原脚本的 `--resume → claude-bridge` 分支按审计判定删除（claude-bridge 与 agentwrap 重叠，且它的 push 失败即本地恢复逻辑 agentwrap 里已有等价实现） |
| dash 守护 | `deploy/systemd/bridge-dash.service` 补 `Restart=always` 后装成 user unit，删 cron 与 `dash-keepalive.sh` | 没做 `-supervise`：systemd 才是主管，二进制里再写一套监督循环等于两份状态 |
| serve 内建看门狗 | `serve -watchdog-timeout`（默认 3m，env `BRIDGE_WATCHDOG_TIMEOUT`），执行端 unit 显式传 `3m` | 计划里的 `-watchdog-url` 不要了：进程自己就知道注册状态，再去 HTTP 问 relay "我上线了吗"是绕远 |
| `bridge config check` | `cmd/bridge/configcheck.go`：整行匹配 `RELAY_LISTEN`、nginx 双标记断言、`-restore` 从黄金副本恢复并保留权限位、`-reload` 先 `nginx -t`、`-maint-flag` 跳过、恢复 relay.env 后 `systemctl restart bridge-relay` | 额外补了两点老脚本有、容易漏掉的行为：**恢复 relay.env 必须重启 relay**（否则"看起来修好了"）、维护标志期间不抢配置 |

看门狗语义修正（`serve`）：`downSince` 只在**曾经连上过**之后才置位。从未注册成功
只告警一次、不退出——配置写错重启多少次都没用，还会把 systemd 打进 start-limit。

同时修掉一个生产事故级调度缺陷：名额计数原来只有全局 `CLICount`，
`max_local_cli=1` 被 pi 会话占满后，显式 pin 本地或 affinity 在本地的 claude 会话
会永远排队直到超时（表现为 ACP `process exited with code 1`）。现在按 agent 分类
计数（`LocalUsage.CLIByAgent`），且 pin:local 只要不越过 cgroup `memory.max`
就落地（high 只节流、不死），越过 max 才排队。

**未闭合项（需要 root）**：控制面 `/etc/systemd/system/config-guard.service`
仍是 `ExecStart=/usr/local/bin/config-guard`（旧 shell）。切换到二进制：

```sh
sudo install -m 0644 deploy/watchdog/systemd/config-guard.service /etc/systemd/system/
sudo rm -f /usr/local/bin/config-guard
sudo systemctl daemon-reload && sudo systemctl start config-guard && journalctl -u config-guard -n 20
```

（`bridge config check` 读 `/etc/bridge/relay.env`（0600 root）与 nginx 站点配置，
必须以 root 运行；非 root 只会报 `permission denied`。）

**已核实的事实**：`--resume` 一个只在远端跑过、本地没有 transcript 的会话，新旧入口
行为一致——都回落到本地并报 `No conversation found with session ID`。这是既存缺口，
不是本次合并引入的；解法在批次 2（transcript 走隧道：远端有就不该往本地找）。

### 批次 2（中等，约 3–5 天）：把 transcript 收进隧道

| 动作 | 删除物 | 验收 |
|---|---|---|
| serve 增加 transcript 端点（复用 `archive` tar + `pathmap`）；`bridge transcript push\|pull <sid>` | `claude-transcript-sync.py` 305 行中的 `push-session` 与常驻循环 | resume 时 `WRAP-TRANSCRIPT-PUSH-OK` 仍出现，且不再产生 ssh 子进程 |
| `agentwrap` 直接调用（删 `claudeTranscriptReady` 里的 `exec.Command`） | 热路径 subprocess | resume 到远端的 e2e 通过（用本次的 ACP 客户端脚本） |
| 删 `claude-bridge`，resume 也走 `bridge claude` | `claude-bridge` 75 行 | 老会话（`--resume <sid>`）远端恢复成功 |
| shim 的 `sessionfile` 覆盖容器内 HOME；必要时 serve 暴露 `-session-dir` | 宿主/执行端 4 条 `*/2` rsync/tar cron | 不靠 cron，pi 会话远端恢复成功 |

### 批次 3（大，1–2 周）：MCP 通道与路径镜像

| 动作 | 删除物 | 验收 |
|---|---|---|
| `bridge mcp serve`（控制面 spawn `codeg-mcp`，stdio ↔ 隧道流）+ `bridge mcp client`（执行端替身，重连重放 `initialize`） | `codeg-mcp-relay.py` 212 + `codeg-mcp-relay-client.py` 213 + `offload-keepalive.sh` 58 + 执行端 `.secret` + 1 条 SSH -R | 远端 claude 的 host tools 可用；杀掉 serve 后客户端重连成功；`agentwrap` 不再需要 `mcpRelayAlive()` |
| `serve -mirror /home/collin=/work`：启动时自己做 bind mount，失败即拒绝挂载 | `exec-path-mirror.sh` 60 + 1 条 cron + root ssh + nsenter | serve 重启后镜像自动重建；远端 `Read /home/collin/x` 成功 |

批次 1+2+3 完成后，控制面 `~/.local/bin` 里 bridge 相关脚本从 **5 个降到 1 个**
（仅保留 codeg 侧必须的入口），`deploy/` 里"运行时能力"类脚本从 1235 行降到 ≈0，
cron 从 6 条降到 0 条。

## 5. 明确不合并的部分

- **`codeg-mcp-workspace.py`（790 行）**：codeg-mcp 的适配层，属 codeg 生态；bridge
  只应提供通道，不该懂 codeg 的 cwd 语义。
- **`codeg-adapter-noresume.sh`**：patch 第三方 npm 包，升级即失效。它的存在说明
  ACP 适配器有 bug，正确方向是"bridge 作为 ACP 代理"而不是"继续打 JS 补丁"。
  现状已记录在 `docs/codeg-old-session-restore.md`。
- **`safe-change.sh` / `install-binary.sh` / `apply-v2.sh` / `mount-codeg.sh`**：部署纪律，
  不该进二进制（但应补 `bridge version` 比对与回滚校验）。
- **`healthcheck-executor.sh`（5 行）**：保留，但内容要与 `BRIDGE_PREFLIGHT_BINS`
  保持一致（探活要能区分"进程活着"与"能跑 agent"）。

## 6. 结论

- 外附脚本不是冗余，而是**能力缺口的补丁**：入口分派、transcript 同步、MCP 通道、
  dash 守护、配置断言、隧道自愈、路径镜像——7 个缺口，对应 7 组脚本。
- 其中 **5 个缺口（入口、transcript、MCP、守护+断言、镜像）适合合并**，且合并后能
  直接消掉这次事故暴露的故障模式（隐式依赖 + 无断言）。
- 最该先做的是 **批次 1**：改动小、可单测、立刻减少"cron 挂了没人知道"的面。
  收益最大的是 **批次 3 的 MCP 通道**：它能把 425 行 python + SSH -R + secret 文件
  换成隧道上的一条流，并顺手去掉 `agentwrap` 里那个 pidfile 猜测。
