# CRED-SECRETS-UNIFIED-DB-DONE — 凭据密钥库并入统一 bridge.db

- marker: `CRED-SECRETS-UNIFIED-DB-DONE`
- lane: `cred-secrets-unified-db-20261219`
- branch: `fix/cred-secrets-unified-db-20261219`
- base: `origin/main=9e5fba8638b73503afca37e5c48ae944168c5c5c5c`（以现场 `ls-remote` 为准；不是派发单里的旧 `b4ce142`）
- checkpoint commit: `15f4dfd`（已推送，后续仅补本报告）
- 范围：仅本分支；不合 main/beta、不部署、不改现网、不碰真实 secret/token/master.key。全部测试/冒烟只用假 key、临时 master key、临时目录/DB/端口。

## 1. 设计结论

- 密钥库密文迁入统一 `bridge.db` 的 `cred_secrets` 表；**主密钥永不入 DB**，仍为独立 0600 文件，解码后 32 字节，broker 进程加载时做权限/符号链接/格式校验。
- 新表是 `credevents` 域内 schema **v3**，由 `cred_schema_migrations` 记录，避免与 core `bridgedb` 共用 `PRAGMA user_version` 冲突；`CredSchemaVersion=3`。
- 密钥条目写入与 `cred_events` 审计行在**同一 SQLite 事务**提交（`UpsertSecretWithEvent` / `ImportSecretsWithEvent` / `DeleteSecretWithEvent`）；失败整体回滚，不落半条、不 spool 密钥值。
- 加解密仍只在 broker 进程内：AAD=`credbridge-key-v1|name|kind|version`，AES-256-GCM，随机 96-bit nonce；密文/nonce/加密版本可迁，值不重录；若旧格式不兼容，导入时在 broker 内存解密后重加密，明文不落日志/磁盘。
- dash 不再读取 `master.key` / `keys.json`：管理面操作经 broker 的 0600 unix admin socket；dash 进程无主密钥 flag、无读取路径。旧直连 `-creds-store/-creds-key-file` 仅作为逃生期兼容路径保留，配置 socket 时不使用。
- broker admin socket 只增加 `/v1/keystore/list|put|rotate|delete`；**不提供 decrypt/resolve 端点**，数据面不挂任何 keystore 管理路由。`cred://`/API 注入时的解密保持在 broker 内部，响应不回显值、密文、nonce 或 fingerprint。
- 观测期行为：DB 写成功后镜像回 `keys.json`（默认开，供逃生切换）；可显式关闭 mirror 进入“DB 写 + `keys.json` 只读兜底”。

### 1.1 `cred_secrets` 列结构（v3 migration）

| 列 | 类型/约束 | 说明 |
|---|---|---|
| `name` | TEXT PRIMARY KEY，CHECK 1..128 | 条目名（非密） |
| `kind` | TEXT NOT NULL DEFAULT ''，CHECK len≤32 | git/ai/api/site |
| `cipher` | TEXT NOT NULL DEFAULT 'aes-256-gcm'，CHECK len≤64 | 加密算法名 |
| `enc_version` | INTEGER NOT NULL DEFAULT 1，CHECK ≥1 | 加密/格式版本（不丢旧条目字段语义） |
| `nonce` | TEXT NOT NULL DEFAULT ''，CHECK len≤128 | base64 raw-std nonce |
| `ciphertext` | TEXT NOT NULL DEFAULT ''，CHECK len≤65536 | base64 raw-std AEAD 密文 |
| `version` | INTEGER NOT NULL DEFAULT 1 | 条目版本（AAD 组成部分） |
| `fingerprint` | TEXT NOT NULL DEFAULT ''，CHECK len≤128 | HMAC 指纹（内部，不回显） |
| `username` | TEXT NOT NULL DEFAULT ''，CHECK len≤512 | git/site 元数据 |
| `upstream` | TEXT NOT NULL DEFAULT ''，CHECK len≤2048 | 上游 base URL 元数据 |
| `policy_json` | TEXT NOT NULL DEFAULT '{}'，CHECK len≤8192 | ops/repos/refs/hosts/models 策略 |
| `created_at` / `updated_at` | INTEGER NOT NULL DEFAULT 0 | epoch ms |
| `expires_at` | INTEGER NOT NULL DEFAULT 0 | 条目过期时间 ms（0=无） |
| `rotate_after_days` | INTEGER NOT NULL DEFAULT 0 | 轮换提醒天数 |
| `last_used_at` / `use_count` | INTEGER NOT NULL DEFAULT 0 | 使用统计元数据 |

索引：`idx_cred_secrets_kind(kind)`、`idx_cred_secrets_updated(updated_at)`。

## 2. 双读、导入与逃生语义

1. **打开顺序（默认 source=db）**
   - 先读 `bridge.db` 的 `cred_secrets`；同一 entry 名以 DB 胜出。
   - 同时读取 `keys.json` 中 DB 尚无的条目作为只读兜底/过渡可读（DB 优先、文件兜底），用于一次性导入前及冷启动降级。
   - `keys.json` 读取沿用现有 key file 校验/解密校验；损坏条目在导入前拒绝写入，不产生部分导入。
   - 冷启动 DB 读取失败且 `keys.json` 存在：记录 `DBError()`，以 `keys.json` 条目继续服务（不 panic、不全拒、不退出）；之后读请求保留 last-known-good 内存解密缓存，DB 抖动 fail-stale；写请求不会假装成功写 DB。
   - `source=keys_json`（逃生）：完全忽略 DB，读写只走 `keys.json`。
2. **一次性导入 `ImportLegacy`**
   - 默认 `db` 启动时自动调用；先对全部候选在内存解密校验，再以**单个事务**写入全部缺失条目并追加一条聚合审计事件 `key.import.legacy`（`source=keys.json entries=N existing=E imported=I names=...`，只含名称/计数，不含值/密文）。
   - 已存在于 DB 的名称不覆盖，重复执行幂等；失败回滚计数清零。启动日志可核对 entries/existing/imported/names。
3. **观察期双写**
   - DB 模式 `dualWriteKeys=true`（默认）：每次 `Put/Rotate/Delete` 成功后同步原子重写 `keys.json` 镜像；镜像失败记 `LastMirrorError()`，不回显值。
   - 关闭方式：`-keystore-dualwrite off` 或 `BRIDGE_CRED_SECRETS_DUALWRITE=off`（`0/false/no` 也关）；之后 DB 写、`keys.json` 只读兜底，不再更新镜像。
4. **内存缓存与 fail-stale**
   - `ResolveEntrySecret` 按条目 `version` 缓存内存解密结果；写入/轮换/删除/master key 轮换时失效。
   - 过期或不可解密条目按现有错误路径拒绝；管理写后立即 `Verify` 确认可解密。
5. **dash 管理面**
   - dash `-creds-broker-socket`（优先 env `BRIDGE_CREDS_BROKER_SOCKET`，其次 `BRIDGE_CRED_ADMIN_SOCKET`）直接通过 unix socket 调 broker 管理面；不持有主密钥。
   - dash 仍做 admin/CSRF（`X-Bridge-Dash`）检查与操作审计 `creds.<op>`；broker 不可用时返回 503「密钥库服务不可用：…」，不崩、不降级写文件。
   - 旧 `-creds-store/-creds-key-file` 路径保留，仅用于未配置 socket 的逃生/回退；新部署不再传。

## 3. 验收测试

### 3.1 FAIL_TO_PASS（验收先行，原始失败原文脱敏）

1. `internal/credevents/cred_secrets_test.go::TestCredSecretsTableExistsAfterOpen`
   - 实现前失败：`cred_secrets table missing after Open: name="" err=sql: no rows in result set`（schema v2 无 `cred_secrets` 表）。
   - 现状图：密文只在 `keys.json`；DB 无该表/无条目。
2. `internal/credbroker/keystore_admin_http_test.go::TestKeystoreAdminListEndpointExists`
   - 实现前失败：`admin GET /v1/keystore/list status=404, want 200 body=404 page not found`（同时验证数据面无该管理路由）。
3. 其余验收面（dash 无 master.key、录入与审计同事务、数据面无 resolve 路由、双读兜底等）在实现后补齐为转绿测试：
   - `TestCredsBrokerModeDashWithoutMasterKey`（dash Config 只有 `CredsBrokerSocket`+`CredsDBPath`，无 `CredsKeyFile/CredsStorePath`）
   - `TestUnifiedDBSecretAndAuditShareTransaction`（触发器令 audit 写失败 → Put 失败且内存/DB/keys.json/spool 全回滚）
   - `TestKeystoreAdminRoutesNoResolveEndpoint`（`resolve/decrypt/get` 在 admin 与 data 均非 200；数据面 mutation 路由不可达）
   - `TestKeyStoreDBModeDualReadImportEscapeSwitch`、`TestKeyStoreColdStartDBFailureAndFailStale`、`TestKeyStoreImportLegacyRejectsCorruptBeforeWriting`、`TestUnifiedDBImportLegacyOneTime`

实现后转绿命令与输出（`GOCACHE=/tmp/lane-credsecrets-8932-162122/.gocache`）：

```text
$ go test ./internal/credevents -run 'TestCredSecretsTableExistsAfterOpen|TestSecretRowsCiphertextOnlyAtomicAndImportDelete' -count=1 -timeout 90s
ok  github.com/stickland1101/bridge/internal/credevents  0.085s
rc=0

$ go test ./internal/credbroker -run 'TestKeystoreAdminListEndpointExists|TestKeystoreAdminRoutesNoResolveEndpoint|^TestUnifiedDB' -count=1 -timeout 120s
ok  github.com/stickland1101/bridge/internal/credbroker  0.212s
rc=0

$ go test ./internal/dash -run 'TestCredsBrokerModeDashWithoutMasterKey' -count=1 -timeout 90s
ok  github.com/stickland1101/bridge/internal/dash  0.074s
rc=0
```

### 3.2 PASS_TO_PASS / 回归结果

```text
$ go build ./...
BUILD_OK

$ go test ./internal/credevents -count=1 -timeout 90s
ok  github.com/stickland1101/bridge/internal/credevents  0.522s

$ go test ./internal/credbroker -count=1 -timeout 180s
ok  github.com/stickland1101/bridge/internal/credbroker  53.213s

$ go test ./internal/dash -run 'Creds|Cred|State' -count=1 -timeout 120s
ok  github.com/stickland1101/bridge/internal/dash  4.950s

$ python3 deploy/test_dockerfile_control_cred_image.py
Ran 10 tests in 0.050s
OK
```

覆盖的 PASS_TO_PASS 行为：录入只写不回显；GET/列表只元数据无明文无密文无 nonce/无 fingerprint；delete 生效且后续注入失败；失败事务回滚（含审计触发器失败）；缺 DB/缺 `keys.json` 空态可启动；`cred://`/API 注入保持 broker 内解密；capability 签发/审计与数据面鉴权不回归；dash 密钥库 UI `creds_on` 形态与权限（admin-only、`X-Bridge-Dash`）不变；DB 文件字节扫描无假 key 明文、无 master key。注：本仓库不存在 `internal/credsecrets` 包，不作为测试目标。

## 4. 部署与容器 spec

### 4.1 部署顺序（先 broker 后 dash）

1. 保留现有 `master.key`、`keys.json`、`audit.jsonl`，备份后再变更；**不要**把 master key 放进 DB/镜像/备份包。
2. 先上新 broker（默认 `source=db`、`dualwrite=on`）：启动时自动把 `keys.json` 一次性导入 `bridge.db` 并双写镜像；核对日志 `entries/existing/imported/names` 与 `cred_secrets` 行数。此时旧 dash 仍可读 `keys.json`。
3. 再上新 dash：容器命令加 `-creds-broker-socket ...`；移除任何旧 `-creds-store/-creds-key-file` 传参（存在部署 override 时）。dash 不再加载 master.key。
4. 观察期结束后再把 broker 设 `-keystore-dualwrite off` / `BRIDGE_CRED_SECRETS_DUALWRITE=off`，进入 DB 写 + `keys.json` 只读兜底。

### 4.2 本分支 compose 变更（`deploy/docker/compose.control.yml`）

- `dash` command 增加：
  - `-creds-broker-socket /home/bridge/.local/state/bridge/cred-broker/admin.sock`
  - dash **不传** `-creds-store` / `-creds-key-file`；不在 dash 挂载或 argv 中放 `master.key`。
- `cred-broker` 增加环境默认：
  - `BRIDGE_CRED_SECRETS_SOURCE: "${BRIDGE_CRED_SECRETS_SOURCE:-db}"`
  - `BRIDGE_CRED_SECRETS_DUALWRITE: "${BRIDGE_CRED_SECRETS_DUALWRITE:-on}"`
- 其余 profile/挂载/healthcheck 不变；`deploy/test_dockerfile_control_cred_image.py` 新增 dash socket 断言与 broker env 默认断言。

### 4.3 broker 新/相关 flag 与 env 全列

| 配置 | 取值 | 默认 | 语义 |
|---|---|---|---|
| `-keystore-source` / `BRIDGE_CRED_SECRETS_SOURCE` | `db`/`bridge.db`/`sqlite` 或 `keys_json`/`keys.json`/`legacy`/`file` | `db` | flag 优先 env；非法值 exit 2；`keys_json` 为逃生读写仅文件 |
| `-keystore-dualwrite` / `BRIDGE_CRED_SECRETS_DUALWRITE` | `on/1/true/yes` 或 `off/0/false/no` | `on` | flag 优先 env；关闭后 DB 写、不再镜像 keys.json；非法值 exit 2 |
| `-config` | path | 必填 | broker JSON 配置；`keystore=true` 启用密钥库 |
| `-data-addr` / `-admin-socket` / `-state-dir` | 覆盖值 | config 值 | 本机回环数据面 / 0600 unix 管理面 / 状态目录 |
| `BRIDGE_DB` | path | `BRIDGE_STATE_DIR/bridge.db` 或默认 state | 统一 DB；broker 与 dash 必须指向同一个 DB |
| `BRIDGE_CRED_EVENTS_SPOOL` | path | `<state>/cred-events-spool.jsonl` | DB 暂不可用时审计事件 spool（不含密钥值） |
| `BRIDGE_CRED_AUDIT_JSONL` | `off/0/false/no` | on | 关闭独立 audit.jsonl 过渡副本（DB 审计仍权威） |

### 4.4 dash 相关 flag/env

| 配置 | 默认/回退 | 说明 |
|---|---|---|
| `-creds-broker-socket` / `BRIDGE_CREDS_BROKER_SOCKET` / `BRIDGE_CRED_ADMIN_SOCKET` | 空（回退旧直连路径） | 推荐新路径：broker 0600 unix admin socket |
| `-creds-db` / `BRIDGE_DB` | 默认统一 `bridge.db` | dash 读 creds 事件/查询使用，不直接读密钥密文 |
| `-creds-store` / `-creds-key-file` | 空 | **仅旧版逃生**；配置 socket 时不使用、不读取 master.key |

> 隔离说明：本分支保证 dash 进程不加载/不传 master key flag；既有 compose 中 dash 的整个 state 卷挂载未改动（`cred-broker/master.key` 是该卷下的既有子目录）。若需文件系统级隔离，下一步应把 `cred-broker` 子目录拆出 dash 挂载；本轮不改现网挂载布局，已在此列出。

## 5. 回滚点、manifest 要点、观察期与 canary

### 5.1 回滚点

- **首次切换前**：broker 先按旧形态/或先恢复旧 dash；`bridge.db` 新增 `cred_secrets`/schema 行是增量的，旧组件不读不受影响；`keys.json` 保留。
- **Broker DB 模式异常**：设 `BRIDGE_CRED_SECRETS_SOURCE=keys_json`（或 `-keystore-source keys_json`）重启 broker，立即改读 `keys.json`；若此前 mirror 为 on，`keys.json` 与 DB 同步可无丢失回退；若 mirror 已 off，则 DB 中新写入尚未镜像，切换前必须先核对/补写，不能盲目回退。
- **Dash 新路径异常**：可临时用旧 `-creds-store/-creds-key-file` 直连路径（需原 master.key/keys.json，且 mirror on 期间 keys.json 可用），或回滚 dash 镜像；不删除任何 state 文件。

### 5.2 Manifest 要点

- 代码：`internal/credevents/{schema.go,secrets.go,secret_adapter.go,sink.go,adapters.go,query_test.go,cred_secrets_test.go}`；`internal/credbroker/{keystore.go,keystore_db.go,keystore_admin.go,secretstore.go,audit.go,server.go,..._test.go}`；`internal/dash/{creds.go,creds_broker.go,dash.go,page.go,..._test.go}`；`cmd/cred-broker/main.go`；`cmd/bridge/dash.go`。
- 部署：`deploy/docker/compose.control.yml`、`deploy/test_dockerfile_control_cred_image.py`。
- 数据：`bridge.db` 迁移 `cred_secrets_table`（域 schema v3），新增 `cred_secrets` 表与索引；无 core schema 改动；master key 文件格式/存储方式不变。
- 兼容：旧条目密文直接搬运，不要求重录；`TEMP_MODEL`/ai/nbapi 若在 `keys.json`，导入时保留并计入 existing/imported；dash UI 形态不变。

### 5.3 观察期与 `keys.json` 保留

- 建议观察期：dash 切到 broker 后至少 **14 天**（覆盖至少 2 次 broker/dash 重启、一次 canary、无回滚事件），期间保持 `dualwrite=on`，持续核对 DB 行数/审计/注入。
- 观察期通过后可 `dualwrite=off`（DB 权威、`keys.json` 只读兜底）；`keys.json` 至少继续保留 **30 天**（或两个发布周期），并保留离线 master key 备份；确认无需回退后再按运维变更流程归档/清理，**本轮代码不自动删除 `keys.json` 或 master.key**。

### 5.4 canary 验收要点

- 仅在临时目录/临时 DB/临时 master key/loopback 端口运行，不读生产 secret/master.key。
- 断言：无 `master.key` 的 dash 能经 broker 录入/列表/删除；列表/响应不含明文、密文、nonce、fingerprint；broker 数据面注入能解密；删除后注入失败；DB 不可用时 `keys.json` fallback 可读/可注入；重启导入核数幂等；`keys_json` 逃生可读且不写 DB；DB/keys.json/audit/log 字节扫描无假明文、DB 无 master key；admin socket 0600、数据面无管理路由。
- 运行本报告第 6 节脚本并检查 rc=0 与 `SMOKE_RESULT PASS`，再跑第 3 节 Go 测试与 `deploy/test_dockerfile_control_cred_image.py`。

## 6. 冒烟（真实进程：临时 broker + dash + 临时 DB/master key/keys.json + 假 key）

脚本位于会话临时目录 `/tmp/lane-credsecrets-smoke-8932-162122/smoke.py`（运行后移出工作树，未提交；二进制由本分支 `go build ./cmd/cred-broker ./cmd/bridge ./cmd/cred-key` 现编到该临时目录）。使用假值 `SMOKE_FAKE_*`、临时 master key、临时目录/DB/本机端口；输出只用布尔/计数，绝不打印假 key、密文或 master key。

确切命令与结果原文：

```text
$ cd /tmp/lane-credsecrets-8932-162122
$ rm -rf /tmp/lane-credsecrets-smoke-8932-162122/{broker-key,state,home,notadb}
$ python3 /tmp/lane-credsecrets-smoke-8932-162122/smoke.py
SMOKE phase1 dash_import=bool:true dash_without_master_key=bool:true list_metadata=bool:true db_rows=1 no_plaintext=bool:true
SMOKE phase2 broker_decrypt_inject=bool:true dash_delete=bool:true deleted_inject_blocked=bool:true db_rows=0
SMOKE phase3 fallback_keys_json_read=bool:true fallback_inject=bool:true db_unavailable=bool:true
SMOKE phase4 import_accounting=bool:true imported=1 existing=0 db_rows=1
SMOKE phase5 escape_keys_json_read=bool:true escape_inject=bool:true db_untouched=bool:true
SMOKE phase6 db_plaintext_absent=bool:true keys_json_plaintext_absent=bool:true logs_plaintext_absent=bool:true master_key_in_db=bool:false db_rows=1
SMOKE_RESULT PASS
rc=0
```

冒烟覆盖顺序：
1. broker 空库 + dash（命令只有 `-creds-broker-socket/-creds-db`，无 master.key/旧 flag）→ 经 dash POST 录入假条目 → 列表元数据 → DB 行数 1、DB/keys.json 无明文。
2. 重启 broker 加载 DB 条目 → 经 admin socket 签发 API capability → 数据面 `/v1/api/...` 请求 mock 上游，上游只回布尔确认 Authorization 注入等于假 key（证明 broker 内解密注入）→ dash delete → DB/镜像行清除，capability 解密注入被拒。
3. 仅把条目放回 `keys.json`、DB 设为不可用目录 → broker 以 `keys.json` fallback 启动、日志出现 `database unavailable at open; serving keys.json fallback`，admin list 可读且 API 注入仍成功。
4. 正常 DB 启动自动导入 → 日志 `legacy keys.json import entries=1 existing=0 imported=1 names=[api/legacy]`，DB 行数 1。
5. 再构造仅存在于 `keys.json` 的 `api/escape`，broker 用 `-keystore-source keys_json` 启动 → 经 dash/admin 可读并可解密注入，DB 仍只有 `api/legacy`（逃生不写 DB）。
6. 停进程后扫描 DB、keys.json、日志/审计/spool：假明文均不存在；DB 内 `cred_secrets` 行仅 `aes-256-gcm` 密文/nonce；master key 字节不在 DB。

## 7. 新问题

无（本轮未发现需要新增上报阻塞的问题；未触碰真实密钥/生产配置，未做部署）。
