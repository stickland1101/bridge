# CRED-DIRECT-MANIFEST-WINDOW-R2-DONE — Manifest 单窗向导直写密钥库

- marker: `CRED-DIRECT-MANIFEST-WINDOW-R2-DONE`
- lane: `fix/cred-direct-manifest-window-r2-20261222`
- branch: `fix/cred-direct-manifest-window-r2-20261222`
- repo: `bridge`
- base: `5460d01597a45ef05fc1549963508db2740d33d9`
- checkpoint commit: `55ed213a9397270e70fba17f00a7dacefaf2ba86`（已推送；本报告 + 冒烟脚本为结算提交）
- isolated clone: `/work/bridge-cred-manifest-r2-76e73015`（共享 `/work/bridge` 未修改）
- session tmp: `/tmp/lane-cred-manifest-r2-76e73015`

## Gate0

- 宿主容器 `8855143c8e55`，`/work/bridge` 为 git 仓库，overlay 108G、可用约 106G（>=20G）。
- 全局 git config 的 `insteadOf` 将 `https://github.com/` 与 `git@github.com:` 改写到 `https://code.stickland.top/v1/cred/v1/git/git/github/`；`credential.helper=!cred-git-helper`；凭据走 capability broker。
- 隔离 clone 使用 broker 改写后的 URL；仅在本 fix 分支操作。私钥/token 未出现在本报告、日志或命令输出中。

## 结论与范围

仓内没有 8005 字面定义；cred-broker 的管理面设计是 0600 unix socket（`admin_socket`），因此把新的转换端点挂在 broker 管理 socket，并默认关闭：

- `POST /app-manifests/{code}/conversions`：仅当 `config.manifest_window: true` 且 `keystore: true` 时挂载在 broker **admin socket**；数据面不挂载。
- 转换调用 GitHub 兼容 API（默认 `https://api.github.com`，可配置 `github_api_base` 仅用于 loopback mock），把返回的 AppID + RSA 私钥直接写入加密密钥库 `git_app` 条目；私钥只在请求内存中存在，不落临时文件、不回显、不写审计/日志。
- dash 侧一个按钮 `#credManifestBtn` 启动流程：dash 生成一次性 state（10 分钟、绑定当前管理员、内存态）并返回 GitHub manifest 表单地址与 manifest；浏览器同窗 `POST` 到 GitHub（`input name=manifest` + `f.submit()`）；GitHub 回调 `/api/creds/manifest/callback` 时 dash 校验 admin + state，经 broker admin socket 调转换端点，303 回跳 `?creds_manifest=ok&name=...`；页面自动显示结果并刷新凭据列表。无次要说明标签。
- **避开铸造面**：不实现 installation token minting，不改 `DirectGit`；只接 manifest conversion → 密钥库写入接口。
- 新增 `git_app` kind：要求 `app_id > 0`、RSA 私钥 PEM（PKCS#1/PKCS#8、>=2048 bits、`key.Validate()`）、<=64 KiB；`AppID` 以 JSON 元数据 `app_id` 输出并镜像在 `username` 字符串列（无 schema DDL）；`CheckGrant`/默认策略与 `git` 相同。

### 修改文件

- `internal/credbroker/manifest_window.go`（新）：转换处理器、路径/JSON/私钥校验、上游 fail-closed、审计。
- `internal/credbroker/manifest_window_test.go`（新）：先行的失败夹具（见下）。
- `internal/credbroker/capability.go`：`KindGitApp = "git_app"`。
- `internal/credbroker/keystore.go`：`KeyInput.AppID`、`KeyEntry.AppID`、按 kind 的私钥校验、`Rotate` 按条目 kind 校验、`CheckGrant`/默认策略分支。
- `internal/credbroker/config.go`：`manifest_window`（默认 false）与 `github_api_base` 校验。
- `internal/credbroker/server.go`：`ManifestWindow` 字段；仅 `AdminHandler()` 在启用时挂载 `/app-manifests/`。
- `internal/credbroker/keystore_admin.go`：admin put 接线 `app_id`；list 返回 `manifest_window` 布尔。
- `cmd/cred-broker/main.go`：配置开启时 `EnableManifestWindow`，失败 fail-closed 退出。
- `internal/dash/creds_manifest.go`（新）：`/api/creds/manifest/start` 与 `/api/creds/manifest/callback`。
- `internal/dash/creds_manifest_test.go`（新）：先行的失败夹具。
- `internal/dash/creds_broker.go`、`creds.go`：读取 `manifest_window`、输出 `app_id`、接线 `git_app`。
- `internal/dash/dash.go`：显式路由 case、`ManifestRedirectURL`/`ManifestGitHubWebBase`/`ManifestAppName` 配置与一次性 state 存储。
- `internal/dash/page.go`：`#credManifestBtn` 单按钮、同窗 manifest 表单提交、回跳提示与查询串清理。
- `cmd/cred-manifest-mock/main.go`（新）：test-only loopback mock conversion；仅转换响应返回临时 RSA 私钥，`/report` 只暴露计数/布尔值。
- `scripts/acceptance-cred-manifest-window-20261222.sh`（新）：可复现真冒烟脚本。

## 先写失败夹具（实现前红灯）

命令：`go test ./internal/credbroker ./internal/dash -run 'Manifest' -count=1`（`rc=1`，实现前失败原文节选）：

```text
# github.com/stickland1101/bridge/internal/credbroker [github.com/stickland1101/bridge/internal/credbroker.test]
internal/credbroker/manifest_window_test.go:71:4: c.ManifestWindow undefined (type *Config has no field or method ManifestWindow)
internal/credbroker/manifest_window_test.go:120:16: srv.EnableManifestWindow undefined (type *Server has no field or method EnableManifestWindow)
internal/credbroker/manifest_window_test.go:153:38: out.Entry.AppID undefined (type KeyEntry has no field or method AppID)
internal/credbroker/manifest_window_test.go:153:75: undefined: KindGitApp
# github.com/stickland1101/bridge/internal/dash [github.com/stickland1101/bridge/internal/dash.test]
internal/dash/creds_manifest_test.go:68:17: srv.EnableManifestWindow undefined (type *credbroker.Server has no field or method EnableManifestWindow)
internal/dash/creds_manifest_test.go:115:10: view.ManifestWindow undefined (type credsView has no field or method ManifestWindow)
FAIL
```

夹具覆盖：默认关闭（admin/data 均 404、`manifest_window=false`、dash start 503）；配置校验；mock conversion 写入 `git_app` 且响应/审计/目录无 PEM 明文；上游失败/坏 PEM 不写入；dash viewer/缺 CSRF 403；单按钮两次点击流程、state 重放 400、回跳 303、无明文与无 Authorization。

## 测试结果

```text
$ go test ./internal/credbroker ./internal/dash -run 'Manifest' -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  0.656s
ok  github.com/stickland1101/bridge/internal/dash         0.648s
rc=0

$ go test ./internal/credbroker -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  111.938s
rc=0

$ go test ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/dash  16.884s
rc=0

$ go build ./...
rc=0

$ go vet ./...
rc=0
```

## 冒烟节

模块/确切命令/结果原文（脱敏；真实二进制启动 + 真调用关键路径）：

| 模块 | 确切命令 | 结果原文（脱敏 rc） |
|---|---|---|
| cred-broker admin conversion + mock conversion | `bash scripts/acceptance-cred-manifest-window-20261222.sh`（内部：`cred-broker -config <tmp>/brokerA/config.json`；`curl --unix-socket <sock> -X POST .../app-manifests/smoke-code/conversions`；`curl --unix-socket <sock> .../v1/keystore/list`；`curl http://127.0.0.1:<data>/app-manifests/nope-code/conversions`） | `broker_list_before_http=200 body={"entries":[],"manifest_window":true,"ok":true}`；`broker_convert_http=200 ... "kind":"git_app","app_id":123456 ... pem_marker=0`；`broker_list_after_http=200 ... "name":"git_app/bridge-smoke-app" ... "manifest_window":true`；`mock_after_broker={"app_id":123456,"denied":0,"hits":1,"last_path":"/app-manifests/smoke-code/conversions","saw_auth":false,...}`；`data_plane_http=404 body=404 page not found`；`grep_plaintext_state_rc=1`；`grep_code_state_rc=1`；`rc=0` |
| dash 单按钮两次点击流程 | 同上脚本（内部：真实 `bridge dash -listen 127.0.0.1:<dash> -trust-proxy-auth -creds-broker-socket <sock> ...`；`POST /api/creds/manifest/start`；模拟 GitHub 回调 `GET /api/creds/manifest/callback?code=smoke-code&state=...`；重放 `format=json`；`GET /api/creds`；`GET /`） | `dash_manifest_start_http=200 action_ok=true manifest_ok=true state_len=43`；`dash_manifest_callback_http=303 Location: /?creds_manifest=ok&name=git_app%2Fbridge-smoke-app body_bytes=0`；`dash_creds_after_http=200 ... "name":"git_app/bridge-smoke-app" ... "app_id":123456 ... pem_marker=0`；`dash_manifest_replay_json_http=400 body={"error":"state 无效或已使用","ok":false}`；`mock_final={"app_id":123456,"denied":0,"hits":2,...,"saw_auth":false,...}`；`dash_page_http=200 has_button=1 has_start=1 has_manifest_input=1 has_submit=1`；`grep_plaintext_state_rc=1`、`grep_plaintext_logs_rc=1`、`grep_code_state_rc=1`、`grep_code_logs_rc=1`；`SMOKE_PASS`；`rc=0` |
| 整树 build/vet | `go build ./...`；`go vet ./...` | `build_rc=0`；`vet_rc=0` |

说明：mock 只生成进程内临时 RSA 私钥并在 conversion 响应中返回；脚本对所有 broker/dash 状态文件与日志扫描 `PRIVATE KEY|BEGIN RSA|BEGIN PRIVATE|"pem"` 与一次性 `smoke-code`，均为 `rc=1`（无命中）。响应/审计/列表均只含元数据。

## 登记面清单

| 面 | 本支状态 | 说明 |
|---|---|---|
| registry / migration | 无新增 | 零 DDL；不新增表、不 bump schema；复用既有 `cred_secrets` 密文列与 `username` 元数据列。 |
| 密钥库 kind | 已新增 | `KindGitApp="git_app"`（`capability.go`）；`KeyInput.AppID`/`KeyEntry.AppID`；`validateKeyInput` 要求 `app_id>0`，`username` 镜像十进制 AppID；`normalizePolicy`/`CheckGrant` 与 `git` 同策略（默认 `fetch/push`、fix/feat refs）。 |
| 密钥校验 | 已扩展 | `checkKeySecretForKind`：`git_app` 走 `validateManifestPrivateKeyPEM`（PKCS#1/PKCS#8、RSA >=2048、`key.Validate()`、<=64KiB）；其它 kind 保持原单行规则；`Rotate` 按条目 kind 校验。 |
| 配置开关 | 已新增，默认关 | `Config.ManifestWindow` JSON `manifest_window`（默认 false）；`Config.GitHubAPIBase` JSON `github_api_base`（默认 `https://api.github.com`；仅 loopback 允许 http）；`manifest_window` 需要 `keystore:true`。未新增 env 变量。 |
| broker 路由 | 已新增（仅 admin socket，opt-in） | 启用时 `AdminHandler()` 挂载 `/app-manifests/`；仅 `POST /app-manifests/{code}/conversions`；`DataHandler()` 永不挂载；默认关闭时 404。管理面仍无 decrypt/resolve 路由。 |
| broker 列表响应 | 已扩展 | `/v1/keystore/list` 增加 `"manifest_window": bool`；条目含 `app_id` 元数据；绝不返回值/密文。 |
| dash 路由 | 已新增 | `/api/creds` 增加 `manifest_window` 与 `app_id`；`POST /api/creds/manifest/start`（admin + `X-Bridge-Dash`）；`GET /api/creds/manifest/callback`（admin + 一次性 state）。显式路由 case 置于 `/api/creds` 之前。 |
| dash UI | 已新增 | `#creds` 面板 `#credManifestBtn` 单按钮（仅 `manifest_window:true` 可见）；`manifestStart` 同窗 `form POST` + `input name=manifest` + `f.submit()`；回跳 `handleManifestReturn` 提示并刷新；无次要说明标签。 |
| 审计/事件 | 已接线 | broker `manifest.convert` allow/deny（`upstream-*`/`entry-exists`/`keystore-rejected`/`verify-failed`；detail 仅 `app_id/version`，无 code/PEM）；dash `creds.manifest.start`/`creds.manifest.callback`（无 code/PEM/state）。 |
| mock / 测试工具 | 仅测试 | `cmd/cred-manifest-mock` loopback 模拟 conversion；`/report` 只回计数与布尔；不接入生产启动。 |
| 冲突面 | 已知并行 lane 重叠 | 兄弟 lane `fix/cred-direct-s1-mint-20261222` 也在独立 worktree 添加 `KindGitApp`/`AppID` 等铸造面；本支未依赖、未修改该 worktree；若合并需对账 `capability.go`/`keystore.go`/`config.go`/`dash` 同名新增。 |

## 新问题

无。

## 分支与自核

- 只推 `fix/cred-direct-manifest-window-r2-20261222`；未推 main/beta，未删除任何分支。
- checkpoint `55ed213a9397270e70fba17f00a7dacefaf2ba86` 已推并 `ls-remote` 自核；结算提交推送后再次用 `git ls-remote origin refs/heads/fix/cred-direct-manifest-window-r2-20261222` 自核头。
- Marker: `CRED-DIRECT-MANIFEST-WINDOW-R2-DONE`。
