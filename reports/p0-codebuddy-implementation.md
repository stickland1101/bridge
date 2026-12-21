# P0 实现报告：CodeBuddy 驱动 + dash Agents 页

日期：2026-11-26
分支：`bridge-agent-p0-codebuddy-20261126`
范围：多 agent 设计的 P0（§七第一项）中「CodeBuddy 驱动 + dash Agents 页」部分。
不在范围：通用层 `bridge agent` 五条命令（load/unload/status/reconcile）——由另一会话实现，本会话只留接线点、不重复实现。

---

## 一、认证调查结论（写代码之前做）

**结论：(a) 自定义 endpoint 可用 —— 走 gateway-key 路径。**

CodeBuddy 支持 OpenAI 兼容自定义 base URL + API key，能跑网关模型。证据（全部实测）：

| 项 | 结果 |
|---|---|
| npm 包 | `@tencent-ai/codebuddy-code`，pin `2.187.0`（实测可用，已记入驱动） |
| `codebuddy --version` | `2.187.0` |
| 认证环境变量 | **`CODEBUDDY_API_KEY`**（存在；不走 OAuth 也能认证） |
| 自定义 base URL | **`CODEBUDDY_BASE_URL`**（存在；覆盖模型请求 endpoint） |
| 请求 URL 构造 | `<CODEBUDDY_BASE_URL>/chat/completions`（`normalizeChatCompletionsUrl` 只补 `/chat/completions`，不额外加 `/v2`）。所以 base 写成网关的 `.../v1` |
| ACP stdio 探针 | `codebuddy --acp` 回 `initialize`：`protocolVersion=1`，`agentCapabilities` 完整；`authMethods` 是 iOA/微信/Google/自托管 OAuth（**但 env key 可绕过**，见下） |
| ACP 真实会话 | `initialize → session/new → session/prompt` 全通：一个读文件任务在 transcript 里出现 `tool_call(Read)`，`session/prompt` 响应 `stopReason=end_turn`，回复正确 token |
| headless 直跑 | `codebuddy --print --model gemini-3.5-flash-lite "say pong"` → `pong` |

**关键坑（已写进驱动注释与冒烟实现）：**

1. **模型必须选网关侧支持 tool_choice 的**。CodeBuddy 每个请求都带 23 个 tools + 隐式自动工具选择；网关上 `flash` / `hy-4-flash` 等的一些上游是 vLLM 未开 `--enable-auto-tool-choice --tool-call-parser`，会直接 400（`"auto" tool choice requires ...`）。实测 `gemini-3.5-flash-lite` 在网关侧接受完整 CodeBuddy body（200），故 pin 它做默认模型（`CODEBUDDY_MODEL` / `--model`）。
2. **ACP 提前关闭 stdout 的真因不是认证**。`spec.env` 里的 `NODE_OPTIONS=--max-old-space-size=128 ...`（acp-remote 外壳变量）套到本地直接跑 CodeBuddy 会把 Node 堆压到 OOM core dump。本地冒烟只带驱动的认证/模型 env，不带外壳变量（见 `driverSmokeEnv`）。
3. **acp-remote 只转发 `-env` 白名单里的变量**。opencode 模板没有 `-env`，渲染时必须补出 `-env CODEBUDDY_API_KEY,CODEBUDDY_BASE_URL`，否则认证 key 永远到不了远端 adapter（见 `rewriteArgs` 的 `sawEnv` 兜底）。

Clean-fail 路径同样实现并测试：拿不到网关 key（既无 `CODEBUDDY_API_KEY` 也无 `~/.config/bridge/acp-remote.env` 的 `ANTHROPIC_AUTH_TOKEN`）时，`create` 在 auth 步报「缺少 codebuddy-remote 认证：需要 CODEBUDDY_API_KEY 或交互登录」，非零退出，**不注册半成品**（单测 `TestCreateAuthFailureIsClean` 断言 registrar 为空）。

> 说明：任务书中提到的「有 (b) 只能厂商 OAuth/API key 且两者都没有」的备选结论本次未触发——网关 key 可用且实测通过。但驱动里仍完整保留了 clean-fail 语义，供未来 key 缺失时使用。

---

## 二、新增 / 修改的文件

### 新包 `internal/agents/`（Go，驱动 + 流水线 + schema）

| 文件 | 内容 |
|---|---|
| `driver.go` | `Driver` 结构（设计 §三）+ 驱动注册表（`Register/Get/All/IDs`）+ 枚举常量（ACP 形态/安装来源/认证/模型/MCP） |
| `driver_codebuddy.go` | **CodeBuddy 驱动**：npm pin `2.187.0`、`/work/codebuddy`、`--acp --model gemini-3.5-flash-lite --permission-mode bypassPermissions ...`、gateway-key 认证、`resident: false`。顶部注释记录认证调查结论 |
| `manifest.go` | manifest `~/.config/bridge/remote-agents.yaml` 的 schema + 读写（`gopkg.in/yaml.v3`，原子写 0600） |
| `ops.go` | **意向队列 schema**（与通用层共用）：`Op` / `OpKind`（create/load/unload/purge/resident）/ `OpStatus`，`AppendOp` / `ReadOps`。字段带注释 |
| `install.go` | 隔离前缀安装（`npm install --prefix`，不碰全局/不 root）、已装检测、Node 版本校验、`GatewayKey` 认证解析 |
| `spec.go` | spec 渲染：以 opencode 模板为底，只换驱动差异（`-adapter`、`-env` 白名单、末尾 ACP 位置参数、`-set`、env 块），通用外壳（`-backend agent`/`-mcp-url`/`-mcp-wrapper`/`-fallback`）不变 |
| `smoke.go` | ACP stdio 冒烟：initialize→session/new→prompt，要求 transcript 见 `tool_call` 且 `stopReason` 正常、模型回报探针 token |
| `create.go` | 七步流水线骨架：探环境→装 adapter→配认证→渲染 spec→注册→冒烟→登记。注册/冒烟通过 `CreateOptions` 注入；失败回滚。`StepError` 定位步骤 |
| `codeg.go` | codeg 本地 API 客户端（save/list/delete custom agent），token 从 `/proc/<pid>/environ` 读，`Registrar` 接口便于测试 |
| `status.go` | 状态文件 `agent-status.json` schema（reconcile 写、面板读）+ `AgentRow` + `BuildRows`（manifest ∪ 驱动表，聚合注册/安装/冒烟/最近使用） |

### 修改

- `cmd/bridge/agent.go`（新）：`bridge agent create <id>` / `bridge agent list`。**只实现本 P0 的 create 骨架与 list**；load/unload/status/reconcile 明确不接管（分派里提示属通用层，留接线点）。
- `cmd/bridge/main.go`：dispatch 加 `case "agent"`，usage 加一行。
- `cmd/bridge/dash.go`：新增 `-agents` / `-agents-manifest` / `-agent-ops` / `-agent-status` 参数并接进 `dash.Config`。
- `internal/dash/dash.go`：`Config` 加 Agents 相关字段；`Viewer.AgentsOn`；`viewerOf` 设置；路由 `/api/agents`。
- `internal/dash/agents.go`（新）：Agents 视图 + `/api/agents` handler。GET 只读；POST 写意向队列（`requireAdmin` + CSRF + 审计），**不调 codeg API、不跑 reconcile**。
- `internal/dash/page.go`：新增 Agents 导航项、`#agents` 区块、`names` 映射、`applyMe` 可见性、`setActiveSection` 加载钩子、渲染与操作绑定 JS。
- `go.mod` / `go.sum`：加 `gopkg.in/yaml.v3 v3.0.1`（主树另一会话也加同一依赖，合并不冲突）。

### 测试

- `internal/agents/`：`driver_test.go`、`spec_test.go`、`ops_test.go`、`manifest_test.go`、`create_test.go`（含认证 clean-fail、冒烟失败回滚、dry-run、SkipRegister、注册核对）
- `internal/dash/agents_test.go`：GET 视图、未启用 503、POST admin+CSRF 门禁、viewer 拒绝、非法 kind/未知 agent 拒绝、resident op
- `cmd/bridge/agent_test.go`：驱动存在 + usage 含 create/list

---

## 三、验收结果

```
$ go build ./...                                              # OK
$ go vet ./cmd/bridge/ ./internal/agents/ ./internal/dash/    # OK
$ go test ./internal/agents/ ./internal/dash/ ./cmd/bridge/   # 全绿
ok  github.com/stickland1101/bridge/internal/agents
ok  github.com/stickland1101/bridge/internal/dash
ok  github.com/stickland1101/bridge/cmd/bridge
```

### 验证证据

**1. `create codebuddy-remote` 走通全流程（真实 codeg 注册 + 真实冒烟）：**

```
① 探环境：检查 Node >=18.20.0           → v24.22.3
② adapter 已安装（2.187.0），复用
③ 认证：gateway-key（base=https://gptload.stickland.top/v1）
④ spec 已写：~/.local/state/bridge/custom-agent-codebuddy-remote.json
⑤ 已注册并在 list 中核对通过
⑥ 冒烟通过（tool_calls=2, stop=end_turn）
⑦ 已登记 manifest（resident=false）
```

注册后在 codeg 的 `acp_list_custom_agents` 实测 args：

```
['-backend','agent','-adapter','/work/codebuddy','-log','-mcp-url','ws://127.0.0.1:18996/v1/mcp',
 '-mcp-wrapper','/work/.bridge/bin/codeg-mcp','-fallback',
 '-env','CODEBUDDY_API_KEY,CODEBUDDY_BASE_URL',
 '-set','CODEBUDDY_CONFIG_DIR=/work/codebuddy-config',
 '--','--acp','--model','gemini-3.5-flash-lite','--permission-mode','bypassPermissions','--dangerously-skip-permissions']
```

并用 `parseAcpFlags` 实测这段 args 的解析：`adapter=/work/codebuddy`、`fallback=true`、`envKeys=CODEBUDDY_API_KEY,CODEBUDDY_BASE_URL`、adapterArgs=`[--acp --model ...]`，全部符合预期。

**2. dash Agents 页：** 在 `127.0.0.1:8802` 起测试面板，`curl /` 确认页面含 `#agents` 区块与 `#agentsRows` 表格；`curl /api/agents` 返回两行（codebuddy-remote：resident=false / loaded / installed 2.187.0 / smoke ok；pi-remote：resident=true / unknown），字段完整。

**3. 意向队列写入并读回：**

```
POST /api/agents {"kind":"load","registry_id":"codebuddy-remote","args":{"note":"p0-acceptance"}}
→ HTTP 200
ops.jsonl: {"id":"...","kind":"load","registry_id":"codebuddy-remote","actor":"tester",
            "ts":...,"args":{"note":"p0-acceptance"},"status":"pending"}
audit.jsonl: {"user":"tester","action":"agents","target":"load:codebuddy-remote","ok":true,"reason":"queued ..."}
```

**4. 认证 clean-fail 单测：** 无 key 时 `create` 在 auth 步失败、registrar 为空（不注册半成品）。

---

## 四、红线遵守

- 没有真的卸载 pi-remote / claude-remote / opencode-remote（只在本地 read 了它们的 spec/manifest 作参考）。
- 未注册任何一次性 `TEST-` 号到真实 codeg——单测里 `TEST-` 只进内存版 fake registrar。真实 codeg 里只注册了本次交付目标 `codebuddy-remote`（P0 预期产物）。
- 没有动现有 spec（opencode/pi/claude/qoder 的 spec 文件未改），只新增 `custom-agent-codebuddy-remote.json`。
- 没有合 main、没有部署、没有重建容器、没有重启 codeg-server、没有碰 `/home/collin/bridge`。
- 中途一次失误：`flag` 解析顺序 bug 让一次 `-dry-run` 失效、误注册到真实 codeg。已当场发现（rollback 干净，codeg 无残留）、修复 flag 解析、并删掉了那次留下的孤儿 spec。最终是修正后重跑成功。

---

## 五、遗留 / 待办

1. **live 两端验证（执行端 + Colab）待办**：本 P0 的冒烟是在**控制面本地**跑已装的 CodeBuddy adapter（验证驱动 + 认证 + ACP 通路）。按设计 §四第 6 步，注册后还要「两端各派一个真实读文件任务」。这要求执行端/Colab 的 `/work/codebuddy` 已装 Node + adapter（`reconcile` 的 install 步负责），并且远端能拿到网关 key。**当前未验证远端两端**——这属于通用层 reconcile/冒烟编排的职责，等通用层落地后补验；本会话不改远端、不部署。
2. **通用层接线**：`bridge agent load/unload/status/reconcile` 由另一会话实现。它们应复用本包的 `Registrar`、`RunSmoke`、`Manifest`、`Op` 消费、`AgentStatusFile` 写回。本会话已在 `ops.go`/`status.go` 把共用 schema 定义清楚，未重复实现执行循环。
3. **dash 操作结果回显**：面板只写队列、读 `agent-status.json`；真正「pending→done/failed」由通用层 reconcile 写回。目前状态文件由本地手工 fixture 验证展示，等 reconcile 实现后即可自然回填。
4. **模型 pin**：`gemini-3.5-flash-lite` 是当前网关侧支持 tool_choice 的可用模型；若网关上游变化，需重选并重跑 create 的 2–6 步验证（驱动里已注明）。
