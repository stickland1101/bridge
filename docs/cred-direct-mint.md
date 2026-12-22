# Cred Broker direct-mint（GitHub App installation token）

- marker: `CRED-MINT-AUDIT-FIX-DONE`
- 相关代码：`internal/credbroker/directmint.go`、`cmd/cred-broker/main.go`、`internal/credtools/githelper.go`

`POST /v1/git/mint` 用 broker git capability 换取单仓、短时效的 GitHub App installation token。该路由默认关闭；只有显式配置 `direct_mint: true` 才会挂载，关闭时数据面按 404 处理。

## 启用前置条件

1. `keystore: true` 且已配置可用的 `key_file`；启动时缺少 direct-mint 私钥会 fail-fast。
2. GitHub App 已安装到目标仓库，并具备所需的 `contents` 权限（fetch 只读、push 读写）。
3. 私钥以 base64 编码的 PEM 存入 keystore，引用名由 `direct_key_ref` 指定，默认 `git/bridge-cred-direct`；私钥只在内存中解码用于 RS256 签名，不落盘、不写日志/审计/错误。
4. `direct_app_id` 与 `direct_install_id` 必须是非空、无前导零的十进制数字字符串（`strconv.ParseUint` 范围内）；`direct_mint` 开启时配置校验与 `NewDirectMint` 都会拒绝前导零/非数字/溢出值。
5. `direct_entry` 默认 `git/github`，必须是 broker 中已存在的 GitHub git entry；该 entry 的 `key_ref` 指向静态 PAT 时仍只用于 relay，mint 使用 `direct_key_ref` 的 App 私钥。

## 配置字段

| 字段 | 默认值 | 说明 |
|---|---|---|
| `direct_mint` | `false` | 是否挂载 `POST /v1/git/mint`；默认关闭，现有配置行为不变 |
| `direct_app_id` | 空 | GitHub App ID，无前导零十进制数字字符串 |
| `direct_install_id` | 空 | GitHub App installation ID，无前导零十进制数字字符串 |
| `direct_entry` | `git/github` | 允许调用 mint 的 broker entry 名（必须是 GitHub git entry） |
| `direct_key_ref` | `git/bridge-cred-direct` | keystore 中存放 App 私钥（base64 PEM）的引用名 |
| `direct_api_base` | `https://api.github.com` | GitHub API 基址（测试/代理可覆盖，必须为 http(s) 且不带 userinfo） |

示例见 `deploy/cred-broker.example.json`。Git helper 侧通过 `BRIDGE_CRED_DIRECT=on` 启用 direct-mint 路径，并用 `BRIDGE_CRED_DIRECT_OP=fetch|push` 选择权限；capability token 只发送给 broker，返回的 installation token 不落盘。

## Capability 范围与安全边界

- 请求必须携带绑定到目标仓库的 git capability；`repo` 为精确 `owner/repo`，`op` 只能为 `fetch` 或 `push`。
- `fetch` 只申请 `contents: read` + `metadata: read`；`push` 申请 `contents: write` + `metadata: read`。
- **ref 维度 fail-closed**：GitHub installation token 是整仓权限，无法表达 `ref_allow`/`ref_deny`/`merge_ref`/`allow_integration`/`force`/`delete` 等限制。因此 mint 在授权后检查 capability grant，只要携带上述任一 ref/操作维度，就返回 `403 scope-exceeded`，不调用上游、不签发 token。普通 lane 的 push grant 都带 `ref_allow`/`merge_ref`，应继续走 ref-aware relay，不能通过 direct-mint 放大为整仓写权限。
- 只有**不带 ref 维度**的仓级 grant 才能 mint（例如仓级 fetch grant；仓级 push grant 需显式预置，常规签发仍要求 ref_allow/merge_ref）。这是有意的安全收紧：mint 宁可不签发，也不把受限 grant 放大成整仓 `contents:write`。
- JWT 使用 RS256，`iat=now-60s`、`exp=now+9m`（`exp-iat=10m`，总寿命不超过 10 分钟）；`iss` 始终序列化为 JSON number（十进制规范形式），非数字/溢出直接报错，不再吞掉 marshal error。
- 审计事件：成功/上游失败记 `use.git.mint`，授权失败记 `deny`；token 响应带 `Cache-Control: no-store`。
