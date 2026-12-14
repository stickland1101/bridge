# cred-broker 密钥库导入（GitHub App 私钥）

Branch: `fix/cred-broker-secret-import-20261214`（只推本分支，未合入 beta/main，未部署生产）
Marker: `CRED-BROKER-SECRET-IMPORT-DONE`

## 1. 结论与边界

本 lane 在既有 cred-broker 结构上补齐“密钥库条目导入”闭环：

- 新增 `internal/credbroker/secrets.go`：AES-256-GCM 加密密钥库，逐条 AAD，0600 落盘，加载时逐条解密，任何一条打不开即 fail-closed。
- `github_app` 条目保存 `app_id`、`installation_id` 和 RSA 私钥 PEM；使用时本地签 RS256 JWT，向 GitHub 换 installation token，并按条目缓存 token。
- 配置中新增 `secret_ref`（entry 级和 api header 级）。`secret_ref` 只走密钥库 resolver；没有密钥库时硬错，不回退 `token_env`/`token_file`。
- 管理面：cred-broker admin unix socket 新增 `/v1/secret/{list,import,update,delete}`；dash 新增 admin-only 导入页；CLI `cred-secret` 支持 import/update/delete/list/rotate-key。
- 私钥/静态 token 只从 0600 文件或 stdin 进入，永不进 argv；审计、日志、UI、错误串均只出现名称、版本、指纹、过期时间。
- 默认关闭：不配置 `secret_store` 时启动行为、数据结构、旧 `token_env`/`token_file` 路径完全不变，零回归。

明确不做：

- 不读取、不迁移生产 staged PAT；仓库内测试只用临时测试条目和假密钥。
- 不生成或提交真实 GitHub App 私钥、真实 installation token、真实 master key。
- 不把私钥放到聊天、lane、临时文件或环境变量；`BRIDGE_CRED_MASTER_KEY` 仅作为部署期可选注入方式，优先级低于显式文件。
- 不重写 broker 的 capability/store/audit 模型。

## 2. 数据模型与加密

密钥库文件是 JSON，权限必须 `0600`，目录建议 `0700`。每条记录独立加密：

- 算法：AES-256-GCM。
- AAD：`bridge/credbroker/v1/<name>|<type>|<app_id>|<installation_id>`，防止条目间密文搬移或元数据篡改。
- 随机 nonce 每次写入重新生成。
- 记录字段：`name`、`type`、`version`、`created_at`、`updated_at`、`fingerprint`、`nonce`、`ciphertext`。
- 明文 payload 只含：`upstream`、`username`、`app_id`、`installation_id`、`private_key_pem`、`token`。
- `fingerprint` 是私钥/token 的 SHA-256 前 12 位十六进制，只用于人工核对，不可逆推。

`github_app` 的 token 不落盘：进程内按条目名称缓存，`Put`/`Delete` 清缓存；写入缓存时检查条目版本，避免旧的换 token 请求覆盖新条目。

## 3. 主密钥保管（必须执行）

主密钥是 32 字节随机值，可用 raw、base64 或 hex 表示。生成：

```sh
umask 077
mkdir -p /etc/cred-broker
head -c 32 /dev/urandom > /etc/cred-broker/master.key
chmod 600 /etc/cred-broker/master.key
chown root:root /etc/cred-broker/master.key
sha256sum /etc/cred-broker/master.key   # 只记录哈希，用于核对备份，不要记录内容
```

存放要求：

- 只放在 cred-broker 运行用户可读的 `0600` 普通文件；不能是 symlink、目录或组/其他可读文件。
- 与密钥库文件分目录/分介质保存；不要进 Git、镜像层、日志、备份 tar 的同一路径。
- 至少一份离线备份（加密介质或密码管理器附件），并记录 `sha256sum` 以便核对。
- `BRIDGE_CRED_MASTER_KEY` 可作为容器/编排注入的替代，但会出现在进程环境；能用文件就不要用环境变量。

**丢失后果：密钥库内所有条目永久不可解，无法通过任何后门恢复。** 只能删除密钥库、重新生成主密钥、重新导入所有上游凭据。因此备份必须独立于主机。

轮换步骤（在线，单进程）：

```sh
# 1) 生成新钥并单独保存
umask 077
head -c 32 /dev/urandom > /etc/cred-broker/master.key.new
chmod 600 /etc/cred-broker/master.key.new

# 2) 用旧钥打开、全量重封为新钥；成功后原子替换主密钥文件
cred-secret rotate-key \
  -secrets /var/lib/cred-broker/secrets.json \
  -master-key /etc/cred-broker/master.key \
  -new-master-key-file /etc/cred-broker/master.key.new \
  -write-key

# 3) 重启 cred-broker，确认旧钥已打不开、新钥可用
# 4) 销毁 master.key.new 和旧钥备份，更新离线备份
```

`rotate-key` 先全量解密再换钥重封；任一条失败会回滚到旧钥，不会留下半套密钥库。审计写 `secret.rotate`，Detail 只含条目数和版本信息。

## 4. 配置

```json
{
  "data_addr": "127.0.0.1:18996",
  "admin_socket": "/var/lib/cred-broker/admin.sock",
  "state_dir": "/var/lib/cred-broker",
  "secret_store": "/var/lib/cred-broker/secrets.json",
  "master_key_file": "/etc/cred-broker/master.key",
  "github_api_base": "https://api.github.com",
  "entries": [
    {
      "name": "git/github",
      "upstream": "https://github.com",
      "username": "x-access-token",
      "secret_ref": "cred/github_app/bridge"
    }
  ]
}
```

约束：

- `secret_store` 必须是绝对路径；`master_key_file` 依赖 `secret_store`，不能单独出现。
- 任一条目使用 `secret_ref` 时，`secret_store` 必须配置，否则配置校验失败。
- `secret_ref` 与 `token_env`/`token_file` 三选一，不能同时出现。
- `github_api_base` 允许省略（默认 `https://api.github.com`）；显式配置时拒绝 loopback 的 `http://`，防止把 installation token 发到本机明文端口。
- 旧配置不带这些字段时行为不变。

## 5. 导入方式

### 5.1 CLI（broker 停止时使用；运行中用 5.2 的 admin socket/dash）

```sh
# GitHub App：私钥从 0600 文件或 stdin
cred-secret import \
  -secrets /var/lib/cred-broker/secrets.json \
  -master-key /etc/cred-broker/master.key \
  -audit /var/lib/cred-broker/audit.jsonl \
  -name cred/github_app/bridge \
  -type github_app \
  -app-id 123456 \
  -installation-id 12345678 \
  -private-key-file /root/bridge-app.private-key.pem

# 已存在则覆盖更新
cred-secret update ...same flags...

# 静态 token（git_pat/api_key）
cred-secret import ... -name cred/git_pat/legacy -type git_pat -token-stdin

cred-secret list ...
cred-secret delete -name cred/git_pat/legacy ...
```

只输出元数据（名称/类型/版本/指纹），不输出私钥或 token。`github_app` 拒绝 token 输入，静态类型拒绝私钥输入；`-private-key-file` 与 `-private-key-stdin` 必须且只能给一个。私钥/token 文件必须是普通文件、非 symlink、权限 `0600`，否则 CLI 拒绝读取。

### 5.2 dash（admin-only）

启动 dash 时增加：

```sh
bridge dash ... -cred-broker-socket /var/lib/cred-broker/admin.sock
```

管理员登录后左侧出现“凭据库”，页面地址 `/cred-secrets`。页面仅允许 admin；viewer 访问返回 403。写操作要求 `X-Bridge-Dash` 头，私钥只经同源 POST 发往本地 unix socket，页面不清洗、不回显、不写 localStorage。未配置 socket 时页面和 API 均为 404，旧 dash 行为不变。

### 5.3 cred-broker admin socket

`/v1/secret/list`（GET）、`/v1/secret/import`、`/v1/secret/update`、`/v1/secret/delete`（POST）。请求体上限 1 MiB，错误串稳定且不回显 payload/路径。仅当 `secret_store` 配置时注册这些路由。

## 6. 启用顺序（等用户回 App ID + Installation ID 后）

1. 用户在 GitHub App 设置页确认 App ID、Installation ID，并把私钥文件以 0600 放到控制面主机；不通过聊天发送私钥。
2. 按第 3 节生成并离线备份 master key。
3. 用第 4 节配置 `secret_store`/`master_key_file`，暂时保留旧 `token_env`/`token_file` 条目。
4. 启动 cred-broker，确认日志无密钥、`secrets.json` 为 0600、启动成功。
5. 用 CLI 导入 `cred/github_app/<slug>`，记下指纹；`cred-secret list` 核对。
6. 把目标 entry 改成 `secret_ref`，先在一台非生产/测试后端验证 clone + push。
7. 观察审计出现 `secret.use` 且 `TokenID`/`Detail` 不含 token；确认 installation token 缓存命中（同一条目短时间只换一次）。
8. 生产切换后再删除旧 `token_env`/`token_file` 和对应环境变量/文件；删除前确认没有其他 entry 引用。
9. 需要回滚时把 entry 改回旧字段并重启；密钥库文件保留不动。

## 7. 审计与脱敏

事件：`secret.import`、`secret.update`、`secret.delete`、`secret.use`、`secret.rotate`。Detail 只含 version/fingerprint/expires_at 等非敏感元数据。

`audit.go` 新增多行 PEM 清洗：`-----BEGIN ... PRIVATE KEY-----` 到对应 END 整段替换为 `[redacted-private-key]`，并在通用 token/secretish 规则之前执行；另补 `ghs_` installation token 前缀。日志、审计、测试快照均断言不含 PEM 头和 token。

## 8. 与并行 lane 的冲突面

- 与 lane 4840（UI 设备管理）冲突点集中在 `internal/dash/page.go` 导航区和 `internal/dash/dash.go` 路由/`Viewer` 字段；本 lane 只加一个独立导航项、一个路由后缀、一个 `cred_secrets_on` 开关，不改现有 admin/设备页面结构。
- 与 lane 4841（Windows）无代码路径冲突；本 lane 使用 `flock`、`0600`、unix socket，Windows 部署不在本分支承诺范围。
- 若 4840 已改 `page.go` 导航，合入时保留双方导航项即可；`/cred-secrets` 路由和 `credsecrets.go` 为独立文件，冲突面最小。

## 9. 回测记录

基线：`origin/beta` = `c7bb34d3fef0cfa8fc1455a80530fce5c35ac974`。

本分支：

```sh
go test ./... -count=1
go test -race ./internal/credbroker -count=1
go test -race ./internal/dash -run 'TestCredSecrets' -count=1
```

结果：本分支 `go test ./...` 全部包通过；`internal/credbroker` 与 `internal/dash` 在 beta 基线也全通过，本分支新增失败 0；`-race` 净。

首轮全量曾出现一次 `internal/server/TestRunRecordsTombstoneOnExit` 失败（既有时间敏感用例，本分支未改该包）；该用例单跑通过、全量重跑全部通过，未见与本改动相关的新增失败。

新增测试覆盖：

- `TestSecretStoreGitHubAppEncryptedJWTAndCache`：mock GitHub API 验签 JWT、缓存只换一次 token、落盘/审计无 PEM/token、删除后失效。
- `TestSecretStoreValidationAndFailClosed`：重复条目、坏 PEM、坏 ID、未知类型、主密钥缺失/0644/过短/错误密钥均 fail-closed。
- `TestSecretStoreRotateMasterKey`：旧钥打不开、新钥可开、审计 `secret.rotate`、`WriteMasterKey` 原子替换。
- `TestSecretAdminSocketRoundTrip`：admin socket 导入/列表/删除往返，只回元数据。
- `TestSecretConfigSecretRef`：`secret_ref` 三选一、无密钥库硬错、路径与 loopback 校验。
- `TestSanitizePrivateKeyPEM`：多行 PEM 与 `ghs_` token 清洗。
- `TestE2EGitHubAppKeyringRelay`：真 git clone/push 走密钥库 installation token，mock GitHub API 只调 1 次，删除条目后 fetch 失败，三个落盘文件均无明文。
- dash：`TestCredSecretsPageAdminOnly`（admin 200 / viewer 403 / viewer 写 403）、`TestCredSecretsDisabledWithoutSocket`（未配置 404）。

## 10. 已知限制

- installation token 缓存只在单进程内；多副本部署时每个副本各自换 token，GitHub 侧仍受 rate limit 约束。
- 轮换主密钥要求单进程且无并发写；多副本需先停写或逐副本滚动。
- 文件级 CLI 写入与运行中的 broker 不是多写者模型：broker 内存中的条目在启动时加载。broker 运行期间请走 admin socket/dash 导入；直接改文件后需重启 broker 才会生效。不要同时用两个 CLI 进程写同一密钥库。
- 密钥库没有自动备份；master key 丢失不可恢复，备份责任在部署方。
- Windows 未验证（依赖 unix socket/flock/0600 语义）。
