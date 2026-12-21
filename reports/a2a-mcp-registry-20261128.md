# A2A 第二波：mcp-registry 包实现报告

- 日期：2026-11-28
- 分支：`a2a-mcp-registry-20261128`（基线远端 main `ef8296d`）
- 范围：仅新增 `internal/mcpregistry/`（5 个实现/测试文件对）与本报告；未改 `go.mod`/`go.sum`，未动其他包、续接 P0 文件与第一波文件。

## 提交

| 提交 | 内容 |
|---|---|
| `165f1ae` | 空检查点，验证分支与推权 |
| `0d3abec` | registry / store / extension / allow-list 首次实现 |
| `60de7c8` | 测试用例（冲突、allow-list、Extension 往返、存储持久化） |
| 本次报告提交 | `reports/a2a-mcp-registry-20261128.md` |

每次 push 后均已用 `git ls-remote origin a2a-mcp-registry-20261128` 核对分支头一致。

## 文件

- `internal/mcpregistry/registry.go`：记录类型、存储接口、同步合并、查询、版本比较。
- `internal/mcpregistry/store.go`：`MemoryStore` / `FileStore`，文件存储原子写。
- `internal/mcpregistry/extension.go`：mcp-tools Extension 描述符、metadata/DataPart 编解码。
- `internal/mcpregistry/allowlist.go`：每端点白名单、宿主专属工具拒绝。
- 对应 `_test.go` 四个文件。

## 关键设计

### 记录与同步（registry.go）

记录字段严格按需求：`{toolName, inputSchema(json.RawMessage), serverId, backendAllowList, runtimeAllowList, version}`。主键 `(serverId, toolName)`，不同 server 的同名工具共存。

合并策略（确定性，代码注释中同样写明）：

- 新 `version` 高于旧：替换，旧记录进 `SyncReport.Replaced`。
- 新 `version` 低于旧：视为过期同步，忽略，进 `SyncReport.Stale`。
- `version` 相等且 schema 等价：不算冲突，仅合并 backend/runtime allow-list（`Kept`）。
- `version` 相等但 schema 不同：冲突，**保留旧记录**，返回 `*Conflict` 错误（`errors.As` 可取），同时进 `SyncReport.Conflicts`；同批其它工具照常应用。
- schema 等价按 JSON 压缩后字节比较：纯空白差异不算冲突，字段顺序差异算不同（不重排、不语义归一化）。
- `CompareVersions`：点分纯数字逐段数值比较（`1.10 > 1.9`），否则字典序；规则固定，不引第三方 semver。

### 存储

`Store` 接口 `Load()/Save()` 由 `MemoryStore`、`FileStore` 共同实现。`FileStore` 路径由调用方传入，写入走同目录临时文件 + rename，权限 0644。

注意：文件持久化不能直接用 `json.MarshalIndent`——`encoding/json` 会对 `json.RawMessage` 重新缩进/压缩，破坏“原样保存”。因此 `FileStore.Save` 手工拼接 JSON 数组、把 schema 原始字节直接嵌入；`Load` 反序列化到 `json.RawMessage` 拿到的就是文件里的原始字节，读写往返字节级一致（测试覆盖）。

### Extension（机器可读 schema 的唯一通道）

- URI：`https://<bridge>/extensions/mcp-tools/v1`，`ExtensionURI(host)` 生成；描述符 `DescriptorFor(host)` 含 `uri/version/name/description/mediaType`，`Descriptor.Declaration()` 产出 `capabilities.extensions` 声明用结构。
- metadata：`EncodeMetadata(uri, Record)` → `map[string]any{uri: Payload}`；`DecodeMetadata` 兼容任意 bridge 主机（按 URI 后缀匹配）、兼容进程内构造与过线后 `map[string]any` / `json.RawMessage` / `[]byte` / JSON 字符串。
- DataPart：`EncodeDataPart(Record)` / `DecodeDataPart(DataPart)`，media type `application/vnd.bridge.mcp-tools+json`。
- **无损取舍**：载荷里 `inputSchema` 用 **JSON 文本字符串**而不是嵌套对象。原因：`encoding/json` 序列化 `RawMessage` 时会压缩空白，对象形态过线后无法保证字节等价；字符串形态可保证 marshal→unmarshal→decode 后与原始字节逐字节相同（测试用带缩进/换行/`<>&`/未知字段的 schema 验证）。解码时用 `json.Valid` 校验后还原为 `json.RawMessage`，字段顺序与空白不变。
- 明确声明：A2A `AgentSkill` 只有散文 `description/examples`，MCP JSON Schema → skill 散文翻译注定有损（约束丢失），skill → tool 只能得到自由文本输入工具。**机器可读 schema 一律只走本 Extension**，不在 AgentCard 上自造 schema 字段。

### 每端点 allow-list（allowlist.go）

参考 Strands `makeA2AClient`（allowedEndpoints + 每端点认证引用）与 ADK `tool_filter` / `tool_name_prefix`：

- `Endpoint{Name, URL, AllowedTools, AllowedPrefixes, AllowedBackends, AllowedRuntimes, Auth, AllowHostOnly}`；`Auth` 仅存 scheme/secretRef/header，不存明文凭据。
- `Policy.Allow(endpoint, backend, runtime, toolName) (bool, error)`：允许 `(true,nil)`；拒绝 `(false, *DeniedError)`，错误文本含工具名、端点、backend/runtime 与原因。判定顺序：端点存在 → 宿主专属工具（`AllowHostOnly` 可豁免）→ backend 范围 → runtime 范围 → 白名单（精确名或前缀）。
- 白名单语义：不在精确名/前缀表里的一律拒绝（空 allow-list 即全拒）。
- 宿主专属工具：名字小写包含 `deploy` / `secret` / `credential` / `api-key` / `api_key` / `apikey` / `private-key` / `private_key` / `privkey` 任一即拒绝，错误原因明确为 host-only。规则保守（如 `deployment_status_docs` 也会命中），已在测试与代码注释中说明。

### 查询

`Get`（serverId+toolName）、`ListServer`（按工具名）、`Filter(backend, runtime)`（记录 allow-list 为空视为不限制，非空必须包含）、`List`（按 serverId+toolName 排序）、`Len`。全部公开函数有 Go doc 注释。

## 验证

```
go build ./...                              # OK
go vet ./...                                # OK
go test ./internal/mcpregistry/... -v       # 29 个 PASS，0 失败
```

覆盖的关键用例：

- 高版本替换并记录旧版本；低版本 stale 不覆盖；等版本不同 schema 冲突且保留旧记录；等版本仅空白差异不算冲突；不同 server 同名工具共存。
- allow-list 拒绝 `deploy_prod` / `delete_secret` / `issue_credential` / `get-api-key` / `rotate_api_key` 且错误写明工具名与 host-only；普通工具与前缀白名单放行；未列名工具、未知端点、backend/runtime 越界拒绝。
- Extension metadata 与 DataPart 均做“进程内直解”和“JSON 线路往返”两种字节级等价断言。
- 内存存储存取副本隔离；文件存储跨 registry 重载一致、文件缺失视为空、损坏文件报错、无临时文件残留、持久化失败向上返回（内存态仍保留）。

## 未完成 / 边界

- 未接入任何现有调用路径（按任务约束只新增包）；`internal/mcpregistry` 目前是纯库，后续可由 A2A server 的 tools/list 同步与调用前鉴权接入。
- 记录里的 `backendAllowList/runtimeAllowList` 只由同步过程累积；`Policy` 是端点侧独立白名单，两者尚未在代码里合成单一决策函数（需求 5 的接口即按端点判定，记录列表供 `Filter` 查询）。
- 版本比较不支持 semver 预发布标签（`1.0.0-beta`）的语义排序，会退化为字典序；已在 `CompareVersions` 文档写明。
- 文件存储的手工序列化假设 `InputSchema` 是合法 JSON（同步入口已校验）；外部手改文件导致非法 schema 时 `Load` 会报错而非猜测修复。

## 注册表示例

同步输入：

```json
{
  "serverId": "fs-local",
  "backend": "claude",
  "runtime": "colab",
  "tools": [
    {
      "name": "read_file",
      "inputSchema": {"type":"object","properties":{"path":{"type":"string"}},"required":["path"]},
      "version": "1.2"
    }
  ]
}
```

记录（`Registry.Get` / 文件存储）：

```json
{
  "toolName": "read_file",
  "inputSchema": {"type":"object","properties":{"path":{"type":"string"}},"required":["path"]},
  "serverId": "fs-local",
  "backendAllowList": ["claude"],
  "runtimeAllowList": ["colab"],
  "version": "1.2"
}
```

Extension metadata（`EncodeMetadata` 后经 JSON 线路）：

```json
{
  "https://bridge/extensions/mcp-tools/v1": {
    "serverId": "fs-local",
    "toolName": "read_file",
    "version": "1.2",
    "inputSchema": "{\"type\":\"object\",\"properties\":{\"path\":{\"type\":\"string\"}},\"required\":[\"path\"]}"
  }
}
```