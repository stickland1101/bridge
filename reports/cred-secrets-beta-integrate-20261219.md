# CRED-SECRETS-BETA-INTEGRATE-DONE — 凭据密文库语义合入 beta

- marker: `CRED-SECRETS-BETA-INTEGRATE-DONE`
- lane: `cred-secrets-beta-integrate-20261219`
- branch: `fix/cred-secrets-beta-integrate-20261219`
- source: `fix/cred-secrets-unified-db-20261219@baefcd429c59cbe93547280b0df4cafd12de8c7a`
- target initial: `beta@7c64fdefa6ae1afa10019d1ece7f78cf813e7be8`
- target synced before push: `beta@f096a22fde5f6cc8f1510e2e261dee8c53bcecc9`（laneq 集成前进，26 文件，与凭据路径无重叠）
- merge-base: `9e5fba8638b73503afca37e5c48ae944168c5c5c`
- merge commit: `8ad9fc8`（source 合入初始 beta）
- sync merge commit: `81c4031`（合并前进后的 `origin/beta@f096a22`，无冲突）

## 1. Gate0 与合并前核验

```text
hostname = 842b7b770b51
/work/bridge checkout exists=true
git remote origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
insteadOf GitHub->broker present=true
df /work = 108G total / 104G available
```

隔离 clone：`/work/bridge-credsecrets-1797623764`（broker URL clone，未共享 `/work/bridge` checkout）；会话临时目录 `/tmp/lane-cred-beta`。

合并前 `git ls-remote`：
```text
7c64fdefa6ae1afa10019d1ece7f78cf813e7be8	refs/heads/beta
baefcd429c59cbe93547280b0df4cafd12de8c7a	refs/heads/fix/cred-secrets-unified-db-20261219
```

- `merge-base(beta, source)=9e5fba8638b73503afca37e5c48ae944168c5c5c`
- `git merge-base --is-ancestor source beta` → `rc=1`（尚未合入，不是 no-op）
- source 独有提交 2 个：`15f4dfd feat(creds): unify encrypted keystore in bridge.db (checkpoint)`、`baefcd4 docs(creds): unified DB keystore incident/release report`
- beta 领先 267 个提交，已含 channel-health（`7c64fde`）及其他集成
- 已查收 source 报告 `reports/cred-secrets-unified-db-20261219.md` 第 6 节「冒烟」：真实进程覆盖 phase1–6，记录 `SMOKE_RESULT PASS`、`rc=0`，含密文表、同事务、无明文/主密钥、fallback、逃生、导入幂等。

## 2. 冲突与语义裁决

`git merge --no-ff --no-commit origin/fix/cred-secrets-unified-db-20261219` 仅 1 个文本冲突；其余 25 个变更文件自动合并或新增。

1. `cmd/bridge/dash.go`（唯一冲突）
   - beta 侧：新增 `LaneLedgerPath`、`ExecutorTelemetryDBPath` 两个 Config 字段。
   - source 侧：新增 `CredsBrokerSocket` 字段与 `-creds-broker-socket` / `BRIDGE_CREDS_BROKER_SOCKET` / `BRIDGE_CRED_ADMIN_SOCKET` 解析，旧 `-creds-store/-creds-key-file` 改为逃生期兼容文案。
   - 裁决：两者语义正交，取并集——保留 beta 两个字段，同时加入 `CredsBrokerSocket: *credsBrokerSocket`；`gofmt` 对齐。未删 beta 字段、未改 source 默认/优先级。
   - 依据：beta 字段用于 lane-ledger 与 executor telemetry 读取；source 字段用于让 dash 经 broker 0600 admin socket 管理密钥库且 dash 不持 master.key，互不覆盖。
2. 自动合并语义核验（重点 beta 前进内容）
   - `internal/credbroker/server.go`：保留 beta 的 JSON `/healthz`（含 `Cache-Control: no-store`）与 `/v1/lease/watch`，同时保留 source 的 keystore admin 路由 `/v1/keystore/{list,put,rotate,delete}`（不提供 resolve/decrypt）。
   - `cmd/cred-broker/main.go`：保留 beta 的 ref-policy 文案（fix/feat/*）及 source 的 `-keystore-source` / `-keystore-dualwrite`、启动导入、DB/keys.json 双读与 fail-stale 路径。
   - `internal/credevents/schema.go`：保留 schema v3 `cred_secrets` + `cred_events`，由 `cred_schema_migrations` 记录域版本，未动 core `PRAGMA user_version`。
   - `internal/credbroker/{keystore.go,keystore_db.go,keystore_admin.go,secretstore.go,audit.go}`：保留同事务 `UpsertSecretWithEvent/ImportSecretsWithEvent/DeleteSecretWithEvent`、主密钥永不入 DB、明文永不入 DB、key_ref 解密只在 broker 内。
   - `internal/dash/{creds.go,creds_broker.go,dash.go,page.go}`：dash 优先 broker socket，无 master.key；旧直连路径仅逃生；beta 的 dash 其它语义未改。
   - `deploy/docker/compose.control.yml` + `deploy/test_dockerfile_control_cred_image.py`：dash 传 `-creds-broker-socket` 不传旧 key flag；broker 默认 `BRIDGE_CRED_SECRETS_SOURCE=db` / `DUALWRITE=on`。
   - 全树冲突标记扫描无残留；无关 beta 文件（channelhealth/报告）与 `origin/beta` 字节一致。

## 3. 测试（相关包，rc=0）

```text
$ go build ./...
rc=0

$ go test ./internal/credevents ./internal/credbroker ./internal/dash ./cmd/bridge ./cmd/cred-broker
ok  	github.com/stickland1101/bridge/internal/credevents	0.767s
ok  	github.com/stickland1101/bridge/internal/credbroker	60.357s
ok  	github.com/stickland1101/bridge/internal/dash	16.499s
ok  	github.com/stickland1101/bridge/cmd/bridge	37.899s
?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
test_rc=0

$ python3 deploy/test_dockerfile_control_cred_image.py
Ran 10 tests in 0.081s
OK
deploy_test_rc=0
```

## 4. 冒烟（合并后真进程：临时 broker + dash + 临时 DB/master.key/keys.json + 假上游）

脚本位于 `/tmp/lane-cred-beta/smoke.py`（未入工作树；二进制由合并树 `go build -o /tmp/lane-cred-beta/bin/ ./cmd/cred-broker ./cmd/bridge ./cmd/cred-key` 现编）。仅用假值 `SMOKE_FAKE_*`、临时 0600 hex master key、临时目录/DB、回环端口；输出仅布尔/状态/计数，不打印明文/密文/主密钥。

确切命令与结果原文（脱敏后）：

```text
$ cd /tmp/lane-cred-beta
$ python3 smoke.py
SMOKE init_key=bool:true detail=rc=0 mode=0o600
SMOKE broker1_healthz=bool:true detail=port=60157
SMOKE broker1_admin_sock=bool:true detail=mode=0o600
SMOKE dash_started_without_master_key=bool:true detail=port=55401
SMOKE dash_creds_list_empty=bool:true detail=status=200
SMOKE dash_import_via_broker=bool:true detail=status=200
SMOKE dash_list_metadata_no_secret=bool:true detail=status=200
SMOKE db_cred_secrets_row=bool:true detail=rows=1
SMOKE db_cred_events_same_tx_row=bool:true detail=events=1
SMOKE db_schema_v3_table=bool:true detail=tables_present=true
SMOKE db_no_plaintext_secret=bool:true
SMOKE db_no_master_key=bool:true detail=key_file=hex64 decoded_bytes=32
SMOKE keys_json_no_plaintext_secret=bool:true
SMOKE broker2_restart_healthz=bool:true detail=port=52903
SMOKE broker2_admin_sock=bool:true
SMOKE admin_list_metadata_no_secret=bool:true detail=status=200
SMOKE admin_no_resolve_route=bool:true detail=status=404
SMOKE issue_api_capability=bool:true detail=status=200
SMOKE dataplane_decrypt_inject=bool:true detail=status=200
SMOKE dash2_started_without_master_key=bool:true
SMOKE dash_delete_via_broker=bool:true detail=status=200
SMOKE db_rows_after_delete_zero=bool:true detail=rows=0
SMOKE inject_after_delete_blocked=bool:true detail=status=502
SMOKE logs_and_db_no_plaintext_secret=bool:true
SMOKE_RESULT PASS
smoke_rc=0
```

覆盖：真启动 broker 与 dash（dash 无 master.key、无旧 flag）→ 经 dash POST 录入假 api 密钥 → GET 元数据不含明文/密文/nonce → SQLite 检查 `cred_secrets` 1 行且为 `aes-256-gcm` 密文/nonce、`cred_events` 含同条目审计行、DB/keys.json 无假明文、主密钥（hex 与解码 32 字节）不在 DB → 重启 broker 以 key_ref 加载 DB 条目并签发 API capability → 真调用 `/v1/api/api%2Fmock/v1/ping`，假上游校验 Authorization 等于假密钥（broker 内解密注入），响应无明文 → 经 dash 删除 → DB 行归零，后续注入被拒（502）且上游未收到请求 → 日志/DB 扫描无明文。

## 5. 远端复核与删源支

1. 首次推送集成分支成功（`1c94fec`）；推 beta 被 non-FF 拒绝，复核发现 beta 已前进到
   `f096a22fde5f6cc8f1510e2e261dee8c53bcecc9`（laneq 自动结算/dispatch sink 集成，26 文件）。
2. 在隔离 clone 合并 `origin/beta@f096a22`：`git merge --no-ff --no-edit origin/beta`，无冲突，提交 `81c4031`。
   合并后重跑 `go build ./...`、相关 5 包测试、deploy 静态测试与真进程冒烟（复跑输出同第 4 节，`SMOKE_RESULT PASS`、`resmoke_rc=0`）。
3. 推送集成分支与 beta（均快进成功）：
   - `beta` → `81c40313bb11753e3e4d527d0588c1b07da2870a`
   - `fix/cred-secrets-beta-integrate-20261219` → `81c40313bb11753e3e4d527d0588c1b07da2870a`
   - `git ls-remote` 复核两者均指向 `81c4031`；`git merge-base --is-ancestor origin/fix/cred-secrets-unified-db-20261219 origin/beta` → `rc=0`。
4. 源支删除：`git push origin --delete fix/cred-secrets-unified-db-20261219`
   - 首次 `rc=1`：`error: RPC failed; HTTP 502 ... Everything up-to-date`；随即 `ls-remote` 短暂 503，恢复后确认源支仍在。
   - 服务恢复后重试一次：`- [deleted] fix/cred-secrets-unified-db-20261219`，`delete2_rc=0`。
   - 复核：源支 `fix/cred-secrets-unified-db-20261219` 已不存在；`beta` 与集成分支仍为 `81c4031`。
5. 本报告最终补充提交将再次快进推送集成分支与 beta，最终 tip 以末次 `ls-remote` 为准（见 lane_notify done 摘要）。

## 6. 新问题

无新增阻塞问题。合并与冒烟全部使用临时目录/临时 DB/假 key/回环端口，未触碰真实 secret、生产配置或部署。
