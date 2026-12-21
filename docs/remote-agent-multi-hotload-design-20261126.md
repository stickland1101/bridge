# 多 agent remote 热装载 / 卸载兼容设计（含自动创建 + 前端）

日期：2026-11-26
范围：Codex、Antigravity、traecli、command code、CodeBuddy、OpenCode、Qoder；pi / claude 已验证常驻。
前置文档：`~/workspace/remote-agent-hotload-design-20261126.md`（通用机制：注册层 vs 产物层、manifest、reconcile、unload 守卫）。本文是其扩展：通用层不变，新增 per-agent 驱动、自动创建流水线、dash 前端。

## 一、结论先行

- 热装载/卸载机制本身与 agent 无关（`acp_save_custom_agent` / `acp_delete_custom_agent`，已实测），**兼容性差异全部收敛到每个 agent 的驱动**：ACP 形态、安装方式、认证、模型配置、权限模式、MCP 接法六件事。
- 自动创建 = 驱动流水线：探环境 → 装 adapter → 配认证/模型 → 渲染 spec → 注册 → 冒烟。任何一步失败就回滚，不留半注册的 agent。
- 前端放在 bridge dash 新增 Agents 页，沿用 dash 已有模式：面板写意向文件、reconcile 执行、审计留痕；CLI（在做的 `bridge agent`）与前端共用同一后端。

## 二、兼容矩阵（Codeg 官方名单 + 实测，2026-11-26 核实）

Codeg 共 20 个 agent，16 个原生 ACP；Claude Code 与 Codex 需官方 ACP 适配器。括号内为本设计的状态。

| agent | ACP 形态 | adapter 启动 | 安装来源 | 认证（关键） | 权限模式 | 状态 |
|---|---|---|---|---|---|---|
| Pi | 原生 | `/work/pi-acp-pkg.cjs` | 制品包 | gptload（models.json） | 无 bypass，不设 mode | 已验证，常驻 |
| Claude Code | 适配器 | `/work/acp-bun/claude-agent-acp` | npm `@agentclientprotocol/claude-agent-acp` | 共享 `~/.claude` 登录 | bypassPermissions | 已验证，常驻 |
| OpenCode | 原生 | `/work/opencode acp` | 发布包 v2.3.0 | credential store（opencode.db 行复制） | modes 为 null，不设 mode | 已验证，按需 |
| Qoder | 原生 | `/work/qoder --acp`（待定） | npm `@qoder-ai/qodercli` | 待查（协调员进行中） | 待查快照 | 进行中，按需 |
| CodeBuddy | 原生 | `/work/codebuddy --acp` | npm `@tencent-ai/codebuddy-code`，Node ≥ 18.20 | 浏览器 OAuth 或 `CODEBUDDY_API_KEY`；无 CLI credential store 可委托 | 待查快照（新会话 Full Access） | 待验证，P0 |
| Codex | 适配器 | `codex-acp`（npm） | npm `@agentclientprotocol/codex-acp`，Node ≥ 20.3（20.0–20.2 每条消息都失败） | 共享 `~/.codex`（`CODEX_HOME`），`CODEX_PATH` 可指自有 codex 二进制 | 待查快照 | 待验证，P1 |
| traecli | 原生 | `traecli acp serve --yolo` | 厂商安装器自装 | TRAE Enterprise 旗舰 plan + 登录；Codeg 迄今只在 macOS 测过 | `--yolo` 即 bypass | 待验证，P1 |
| Antigravity | 原生 | 下载树内启动器（无 PATH 命令名） | 发布包整树下载 | Google 账号 | 待查 | 待验证，P2（先勘察） |
| Command Code | 原生（独立 CLI） | 待查 | Node 22+，独立 CLI | 待查：独立 CLI 是否接受自定义 provider | 待查快照 | 待验证，P2（先分清两个东西） |

补充说明：

- **CodeBuddy**：历史 `~/.codebuddy/projects/`（`CODEBUDDY_CONFIG_DIR` 可移）；模型随账号/地区变化；认证是门槛——OAuth 无法 headless，优先走 API key 路径，拿不到 key 就明确报“需用户登录”停下，不硬绕。
- **Codex**：适配器自带 runtime（依赖 `@openai/codex`），远端不需要预装 codex CLI；但登录态在 `~/.codex`，远端要像 opencode 那样同步登录态或配 key，具体路径待实测。
- **Antigravity**：不能从 PATH 发现，只能整树下载后找 ACP 入口。先勘察 codeg 在控制面本地的安装形态（下载树长什么样、入口是哪个脚本），再定 adapter 落点；没勘察完不写驱动。
- **Command Code 有两个东西**，必须分清：codeg 内置的 command_code（容器内 opencode，transcript 在 `acp-transcripts/codeg-command-code`，之前已确认内置 agent 不再支持送到执行端）与独立 Command Code CLI（Node 22+，原生 ACP）。remote 版只能用独立 CLI；它是否接受自定义 provider（走 gptload）还是只连厂商后端，待验证。
- **MCP 接法差异**（Codeg 文档）：多数 agent 走 ACP `mcpServers` 透传或 `-mcp-wrapper /work/.bridge/bin/codeg-mcp`；OpenClaw 完全拒绝 MCP（不在本次范围）；OpenCode 2、Codex、TRAE CLI、Command Code 不接受 SSE server；Pi 会丢 Codeg 的 companion MCP server。驱动里按 agent 记 `MCPMode`，不假设统一。
- **模型与模式来自 agent 本身**，不是 codeg 配置：每个 agent 上报什么，composer 里就有什么。驱动只管“默认模型怎么设”（配置文件 / 环境变量 / ACP `set_model` 三种，per-agent）。

## 三、统一抽象：AgentDriver

每个 agent 一个驱动（Go，`internal/agents/` 新包，驱动注册表），字段：

```go
type Driver struct {
    RegistryID   string // 如 codex-remote
    ACPKind      string // native | adapter | bridge
    Install      InstallSpec // npm 包+pin 版 | 发布包 URL+sha | 自装查找（PATH/~/.local/bin）
    NeedsNode    string // 如 ">=20.3"，空表示不需要 Node
    AdapterPath  string // 远端落点，如 /work/codex-acp
    ACPArgs      []string // 传给 adapter 的参数，位置参数放末尾（Go flag 解析遇首个非 flag 即停，opencode 已踩过）
    Env          map[string]string // -env / -set
    ModelConfig  ModelSpec // 默认模型怎么设：config 内容模板 | env 键 | set_model
    Auth         AuthSpec // gateway-key | credential-store-copy | api-key-env | oauth-interactive(需用户)
    BypassProbe  string // 如何探测权限模式：读快照 available_modes，选含 Bypass 的项；无则不设
    MCPMode      string // wrapper | native-passthrough | none
    HistoryDir   string // 如 ~/.codebuddy/projects/，及 HOME 覆盖要求
    SmokeTest    string // 冒烟任务：真实读文件任务
}
```

驱动注册表是数据，不是 if-else 堆：加一个 agent = 加一条驱动记录 + 走同一条流水线。已验证的 pi/claude/opencode 先入表（把现有 spec 的关键参数反填进去），Qoder 待协调员结论入表。

## 四、自动创建流水线：`bridge agent create <id>`

1. **探环境**：Node 版本（按 `NeedsNode`）、远端可达性（执行端/Colab 分别记）、已有安装（避免重复装）。
2. **装 adapter**：npm 包装到隔离前缀 `~/.local/share/bridge/agents/<id>/`（不碰全局 npm、不 root，仿 Ta 的做法）；发布包走 release 直下 + sha 校验；自装类只查找不安装，找不到就报“请先装厂商安装器”。
3. **配认证/模型**：gateway-key 类注入 gptload baseURL + key（只在该 agent 支持自定义 provider 时）；credential-store 类复制登录态行（opencode 模式）；api-key-env 类写 env；oauth-interactive 类直接停下，报清用户需要做什么（在哪登录、登录态文件在哪）。
4. **渲染 spec**：以现有 remote spec 为模板（acp-remote tarball + `-backend agent` + `-mcp-url` + `-mcp-wrapper` + `-fallback`），只替换驱动差异部分；写 spec 文件（持久事实来源）。
5. **注册**：`acp_save_custom_agent`，`acp_list_custom_agents` 核对 sha/args。
6. **冒烟**：两端各派一个真实读文件任务，transcript 见 tool_call + 正常 `turn_end` 才算成；失败回滚（delete + spec 归档），不留半成品。
7. **登记**：写入 manifest（默认按需 `resident: false`，除非用户指定常驻）。

版本 pin：仿 codeg 做法，驱动里 pin 已知好版本；`bridge agent upgrade <id>` 改 pin 后重走 2–6 步验证。

Node 运行时：npm 类 agent 的远端需要 Node；执行端镜像烘 Node LTS，Colab 租约启动时装（或走 artifacts）。`ensure-node` 是流水线第 1 步的一部分，缺 Node 就先装 Node，不跳过。

## 五、热装载/卸载兼容（通用层 + 驱动差异）

- 通用层不变：load = save + 核对 + 冒烟；unload = 守卫活会话 → delete → 核对消失 → spec 归档；缓存与远端产物默认保留（`--purge` 才清）。
- 驱动差异只在三处：unload 前是否要清登录态（credential-store 类不清，留着给下次重装用）、重装后是否要重推登录态（Colab 轮转会丢，reconcile 在新租约上重装 adapter 时顺带重推）、冒烟任务是否需要模型（vendor 模型类 agent 用厂商侧模型冒烟，不走 gptload）。
- Colab 轮转：manifest 按后端记安装态；新租约上来 reconcile 发现 adapter 缺失就重跑安装步（不重新注册，注册还在 DB 里）。
- 恢复旧会话前须先 load 对应 agent（通用设计已写，不再重复）。

## 六、前端：bridge dash 新增 Agents 页

现状：`bridge dash` 是控制面只读面板（默认 127.0.0.1:8765，Basic 认证，admin/viewer 角色 + 审计日志），聚合后端容量与主机画像；已有“面板写文件、守护进程读”的先例（placement 拖拽写规则文件、relay 控制文件）。

设计：

- `internal/dash` 增加 Agents 视图：一张表列全部已知 agent——manifest 状态（常驻/按需）、codeg 注册态（已加载/已卸载）、每后端 adapter 安装态（执行端/Colab）、版本 pin、lastUsed、冒烟结果。
- 操作：创建（选 agent → 展示认证前置条件 → 执行自动创建）、加载、卸载、清理、设常驻。创建向导先把认证前置条件亮出来（例如 CodeBuddy 需要 API key 或登录），缺条件不让点执行。
- 交互模型沿用 dash 已有模式：**面板不直接调 API**。操作写进意向队文件 `~/.local/state/bridge/agent-ops.jsonl`（带操作人、时间、参数，审计留痕），`bridge agent reconcile`（cron 每分钟）按序执行并写回结果；页面轮询结果展示。CLI 与前端共用同一后端实现。
- 权限：读所有人，写操作仅 admin 角色（复用 dash 现有 admin/viewer 与审计）。

## 七、分批落地

- **P0（通用层，在做）**：在做的 `bridge agent` 五条命令就是底座；驱动入表 pi/claude/opencode（已验证）+ Qoder（协调员结论一到就入表）；CodeBuddy 自动创建（npm 路径最简单，API key 优先）。
- **P1**：Codex（适配器 npm + `~/.codex` 登录态同步）、traecli（安装器 + plan 门槛，先在 Linux 远端验证安装器可用性）。
- **P2**：Antigravity（先勘察 codeg 本地下载树形态再写驱动）、command-code-remote（先验证独立 CLI 的 ACP 入口与自定义 provider 支持）。
- 每个新驱动的验收与 opencode 同标准：两端真实任务验证通过才算完成；认证走不通就停下报“需用户做什么”，不伪造通过。

## 八、风险

- 认证是反复出现的阻塞点（opencode 已验证）：vendor OAuth 类 agent 无法 headless，自动创建必须能干净失败。
- 部分 agent 的模型只认厂商后端（traecli、CodeBuddy 的模型随账号走），gptload 路由不适用；驱动里如实记，不承诺网关模型。
- Node 版本矩阵（Codex ≥ 20.3、Command Code 22+、CodeBuddy ≥ 18.20）：远端 Node 版本要纳入 reconcile 检查。
- Antigravity 与 command-code-remote 仍有未勘察项，P2 不承诺时间。
