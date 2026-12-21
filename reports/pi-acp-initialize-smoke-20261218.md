# pi-acp initialize 真调用冒烟 + BRIDGE_LANE/cfg.lane 生产注入核 — 2026-12-18

Branch: `fix/pi-acp-initialize-smoke-20261218`
Base: `beta` @ `26eea485ee94bf939442b3935897a902982f69db`
Marker: `PI-ACP-INITIALIZE-SMOKE-DONE`

## 1. 现网先失败验收（FAIL_TO_PASS）

隔离 checkout：`/work/bridge-lane-oke-20261218`；会话临时目录：
`/tmp/lane-oke-20261218`。

先写验收探针（真实 ACP NDJSON `initialize` JSON-RPC over stdio）：

```bash
python3 /tmp/lane-oke-20261218/accept_pi_acp_initialize.py \
  deploy/docker/pi-acp-mcp-patched-dist.js /tmp/lane-oke-20261218
```

修复前失败原文（rc=1）：

```text
INITIALIZE_RESPONSE=<none>
ADAPTER_RC=1
STDERR=node:internal/modules/package_json_reader:314
  throw new ERR_MODULE_NOT_FOUND(packageName, fileURLToPath(base), null);
        ^

Error [ERR_MODULE_NOT_FOUND]: Cannot find package '@agentclientprotocol/sdk' imported from /work/bridge-lane-oke-20261218/deploy/docker/pi-acp-mcp-patched-dist.js
    at Object.getPackageJSONURL (node:internal/modules/package_json_reader:314:9)
    at packageResolve (node:internal/modules/esm/resolve:772:81)
    at moduleResolve (node:internal/modules/esm/resolve:859:18)
    at defaultResolve (node:internal/modules/esm/resolve:989:11)
    at #cachedDefaultResolve (node:internal/modules/esm/loader:747:20)
    at ModuleLoader.resolve (node:internal/modules/esm/loader:724:38)
    at ModuleLoader.getModuleJobForImport (node:internal/modules/esm/loader:320:38)
    at ModuleJob._link (node:internal/modules/esm/module_job:182:49) {
  code: 'ERR_MODULE_NOT_FOUND'
}

Node.js v22.23.5
```

修复后，同一探针对生产打包形态（`npm pi-acp@0.0.35` 包树 + 覆盖
patched dist，依赖 `@agentclientprotocol/sdk` 位于包树 `node_modules`）实跑
`initialize`，rc=0：

```text
INITIALIZE_RESPONSE={"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"pi-acp","title":"pi ACP adapter","version":"0.0.35"},"authMethods":[...],"agentCapabilities":{"loadSession":true,...}}}
ADAPTER_RC=killed_after_response
fixed_rc=0
```

## 2. 根因与单机制修复

- **根因：打包/运行形态缺依赖，不是 lane 注入缺失。**
  - 裸跑仓库内 `deploy/docker/pi-acp-mcp-patched-dist.js` 是 ESM 源码，按 Node
    解析规则找不到 `@agentclientprotocol/sdk`；生产 Dockerfile 走的是
    `npm pi-acp@0.0.35` 包树（`/opt/bridge/pi-acp-pkg/node_modules` 带同层依赖）
    再覆盖 patched dist，单文件消费者则使用 esbuild 内联依赖的 bundle。
  - `BRIDGE_LANE`/`cfg.lane` 主链已在：`cmd/acp-remote` 默认 `-env` 白名单、
    `loadAcpConfig` → `cfg.lane/cfg.estMB` → `preflight.Options`、
    `internal/agents` 模板驱动 `driverEnvWhitelist()`。核对中发现
    `RenderAntigravitySpec` 独立渲染路径的 `-env` 只写了认证 key，漏了
    `BRIDGE_LANE`/`BRIDGE_EST_MB`，已统一复用同一个 `driverEnvWhitelist()`。
- **单机制修复**：沿用 `scripts/sync_pi_acp_dist.py` 既有 manifest 单源机制，
  增加 `smoke` 子命令：真实构建生产包树并校验 `@agentclientprotocol/sdk`
  可导入，再对包树 patched dist 与 esbuild 重建 bundle 各发一次真实 ACP
  `initialize`，断言 `protocolVersion=1` 且 `agentInfo.name=pi-acp`；同时给
  `scripts/test_pi_acp_dist_sync.py` 补离线 initialize 通过/失败场景。
- 变更文件：
  - `scripts/sync_pi_acp_dist.py`（新增 `smoke` 子命令 + initialize 探针）
  - `scripts/test_pi_acp_dist_sync.py`（新增 2 个离线场景，共 7 场景）
  - `internal/agents/spec.go`（antigravity `-env` 复用 `driverEnvWhitelist`）
  - `internal/agents/spec_test.go`、`internal/agents/driver_test.go`
    （所有驱动 + antigravity 的 lane declaration 白名单回归）
  - `cmd/acp-remote/main_split_test.go`（生产注入链：env → 默认 `-env`
    白名单 → `cfg.lane/cfg.estMB` → `preflight.Options` → `collectAcpEnv`）

## 3. PASS_TO_PASS 清单与结果

| 命令 | 结果 |
|---|---|
| `python3 scripts/sync_pi_acp_dist.py check` | `PASS source: dist_sha256=63afc889...fc1a06 max_tokens=4 five_pins=5`（rc=0） |
| `python3 scripts/test_pi_acp_dist_sync.py` | `PASS test_pi_acp_dist_sync (7 scenarios)`（rc=0） |
| `go test ./internal/agents ./cmd/acp-remote -count=1 -timeout 360s` | `ok internal/agents 0.173s`、`ok cmd/acp-remote 90.080s`（rc=0） |
| `go test ./internal/sched ./internal/preflight -count=1 -timeout 180s` | `ok internal/sched 6.047s`、`ok internal/preflight 23.677s`（rc=0） |
| `go test ./cmd/bridge -run 'TestExec\|TestLane' -count=1 -timeout 180s` | `ok cmd/bridge 0.121s`（rc=0） |
| `bash scripts/build-pi-acp-pkg.sh /tmp/lane-oke-20261218/bundle` | bundle sha `58ab67b0...6068153` 与 manifest 一致（rc=0） |
| `PIACP_BUNDLE=/tmp/lane-oke-20261218/bundle/pi-acp-pkg.cjs python3 tests/test_piacp_retry_settled.py` | `Ran 11 tests in 76.976s OK (skipped=1)`（rc=0） |

## 4. 冒烟

### scripts/sync_pi_acp_dist.py（真实 initialize 冒烟）

确切命令：

```bash
python3 scripts/sync_pi_acp_dist.py smoke
```

原始输出（脱敏，rc=0）：

```text
PASS source: dist_sha256=63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06 max_tokens=4 five_pins=5
PASS package-deps: @agentclientprotocol/sdk importable from npm pi-acp@0.0.35 layout
INITIALIZE-SMOKE label=production-package-layout(pi-acp@0.0.35) adapter=/tmp/.../node_modules/pi-acp/dist/index.js rc=0 response={"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"pi-acp","title":"pi ACP adapter","version":"0.0.35"},"authMethods":[{"id":"pi_terminal_login","name":"Launch pi in the terminal","description":"Start pi in an interactive terminal to configure API keys or login","type":"terminal","args":["--terminal-login"],"env":{}}],"agentCapabilities":{"loadSession":true,"mcpCapabilities":{"http":false,"sse":false},"promptCapabilities":{"image":true,"audio":false,"embeddedContext":false},"sessionCapabilities":{"list":{},"delete":{}}}}}
INITIALIZE-SMOKE label=built-bundle(pi-acp-pkg.cjs) adapter=/tmp/.../pi-acp-pkg.cjs rc=0 response={"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"pi-acp","title":"pi ACP adapter","version":"0.0.0"},"authMethods":[...],"agentCapabilities":{...}}}
PASS initialize smoke (production package layout + built bundle)
```

### scripts/test_pi_acp_dist_sync.py（离线夹具真跑）

```text
$ python3 scripts/test_pi_acp_dist_sync.py
PASS test_pi_acp_dist_sync (7 scenarios)
rc=0
```

### internal/agents/spec.go（独立渲染路径真调用）

临时 Go 冒烟入口（`go run ./.tmp_smoke_agents`，调用后已删除）直接调用
`agents.RenderAntigravitySpec("antigravity-remote")` 并解析 `-env`：

```text
SMOKE_ANTIGRAVITY_ENV_WHITELIST=AGY_LLM_GATEWAY_API_KEY,AGY_LLM_GATEWAY_URL,BRIDGE_EST_MB,BRIDGE_LANE rc=0
```

同时 `go test ./internal/agents -run 'TestDriverSpecEnvWhitelistCarriesLaneDeclaration|TestRenderAntigravitySpec|TestRenderSpec' -count=1` 通过（`ok 0.033s`）。

### cmd/acp-remote（BRIDGE_LANE/cfg.lane 生产注入链真跑）

```bash
go test ./cmd/acp-remote -run 'TestLaneAndEstDeclarationProductionInjection|TestLoadAcpConfig|TestCollectAcpEnv|TestParseAcpFlags' -count=1 -timeout 180s
```

输出：`ok github.com/stickland1101/bridge/cmd/acp-remote 0.102s`（rc=0）；
覆盖真实 `parseAcpFlags` 默认 `-env` 白名单、`loadAcpConfig` 读
`BRIDGE_LANE=build-go`/`BRIDGE_EST_MB=777` 到 `cfg.lane/cfg.estMB`、
`preflight.Options`/`Policy.ProfileEstMB` 消费，以及 `collectAcpEnv` 下发
远端 env 对。

## 5. 新问题

无新增产品缺陷。运维备注：仓库内 patched dist 裸文件本身不是可独立运行
产物（缺少同层 `node_modules`），生产必须走 Dockerfile 包树或内联 bundle；
新增 `sync_pi_acp_dist.py smoke` 已把这两种可运行形态纳入真 initialize 门禁。

`PI-ACP-INITIALIZE-SMOKE-DONE`
