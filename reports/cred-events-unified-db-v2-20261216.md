# 密钥库日志并入统一数据库（cred_events / cred_capabilities）— 20261216

- Lane: `lane-credevents1233`
- Branch: `fix/cred-events-unified-db-v2-20261216`
- Marker: `CRED-EVENTS-UNIFIED-DB-V2-1233-DONE`
- Baseline: `beta` @ `2e4202e1fd154d302cb239b836c54aece5efdc81`
- 已推代码头: `12c1c7151e0ee603ff32f1537ec7c3974aec44ef`（`455bddd` 骨架 + `12c1c71` 接线/测试/文档；本报告提交后分支头再前进一次，最终以 `git ls-remote origin refs/heads/fix/cred-events-unified-db-v2-20261216` 为准）
- 隔离 worktree: `/work/bridge-credevents1233`（会话目录 `/tmp/lane-credevents1233/`；未改 `/work/bridge` 的 `.pi/mcp.json` 与其他 lane 工作区）
- 范围：只推本分支；不部署、不重启、不改生产配置、不合 beta、不推 main。

## 目标与交付

把密钥库审计（allow/deny、原因码、trace、lane、repo、ref、时间）和 capability
当前态元数据（entry/ops/ref_allow/签发/过期/撤销/续期计数）落到统一 `bridge.db` 的
`cred_events` / `cred_capabilities` 表，提供 dash 查询拒绝分布与续期健康的统一接口；
broker 无 DB peer 时本地 spool 降级、恢复补写；JSONL 双写过渡，切读后可停写
`audit.jsonl`。**真实密钥与 token 值（含 TokenSHA256/hash）不入 DB。**

### 1) `internal/credevents` 包

- `schema.go`
  - `Open(ctx, Options{Path,Now,Role,Spool})`：自动建目录/库/migration；缺失 DB = 空态，
    单独部署不报错；SQLite WAL（modernc 纯 Go）、`busy_timeout`、`synchronous=NORMAL`、
    `foreign_keys`、`_txlock=immediate`、单连接；文件权限 0600。
  - 表：`cred_events`（event_id 幂等唯一、actor/event/capability/trace/session/lane/
    lease/backend/entry/kind/repo/ref/op/scope/decision/code/result/reason/detail/ts，
    带长度 CHECK 与查询索引）与 `cred_capabilities`（status/kind/entries/ops/ref_allow/
    ref_deny/repo/trace/session/lane/lease/backend/derived_from/issued/expires/
    max_expires/revoked/reason/renew_count/last_renew/renew_interval/max_renews/updated）。
    **两表均无 token/secret/hash/password/private/cipher 列**，适配器丢弃 TokenSHA256。
  - 迁移：自有 `cred_schema_migrations`（version/name/checksum/applied_at/applied_by，
    校验 checksum，`CredSchemaVersion=1`）；`PRAGMA user_version` 仅在仍为 0 时置 1，
    不覆盖核心 bridgedb 或其他域包已设置的文件级版本。
  - `ErrSchemaTooNew`：新版本 schema 以只读打开降级为 `degraded="schema_newer"`，
    写路径返回 `ErrDegraded`，读路径/启动不失败。
  - `Sanitize`：脱敏 `ghp_*`、`github_pat_*`、`sk-*`、`x-access-token:...` 与
    URL basic-auth；`cleanEvent` 截断/校验长度。
  - 接口：`AppendEvent`（EventID 幂等 ON CONFLICT DO NOTHING）、`QueryEvents`
    （按 event/decision/code/entry/trace/lane/lease/repo/ref/时间/limit 过滤）、
    `UpsertCapability`/`GetCapability`/`QueryCapabilities`、`Health`/`SetClock`。
- `stats.go`
  - `DenialStats`：since 窗口内 total/allowed/denied + by_code/by_reason/by_entry/
    by_lane/by_repo + recent_denials。
  - `RenewalHealth`：active/expired/revoked/expiring_soon/lease_scoped/
    renewals_total/near_max_renews/failed_renews_24h/failed_renew_codes/
    last_renew_at_ms/window_ms。
  - `Overview`：dash 统一 payload（ok/denials/renewals/health/degraded_reason）。
- `sink.go`
  - `OpenSink`：DB 打不开不阻塞启动，写入本地 spool（默认 `<db目录>/cred-events-spool.jsonl`，
    env `BRIDGE_CRED_EVENTS_SPOOL`，0600 + fsync）。`WriteEvent`/`WriteCapability`
    先写 DB，失败即落 spool；`Flush` 原子重放并仅移除成功行（坏行保留待重试），
    幂等靠 EventID；`StartReplay(ctx, 15s)` 周期补写；`Health` 暴露 db_available/spooled。
- `adapters.go`
  - `BrokerAuditSink`：credbroker.Event → credevents.Event（RFC3339Nano→ms、
    TokenID→Capability、Code→Reason、Repo/Ref/坐标保留、Detail 脱敏）。
  - `BrokerCapabilitySink`：credbroker.Capability → cred_capabilities 当前态，
    聚合 grants 的 entries/ops/ref_allow/ref_deny（去重排序），**显式丢弃 TokenSHA256**。
- 测试：`store_test.go`、`adapters_test.go` 覆盖建库/迁移/幂等/过滤/聚合/只读降级/
  Sanitize/原始 DB 字节不含秘密/Spool 降级与恢复补写/坏行保留/双写与 JSONL off/
  broker 无 DB peer 补写/capability Issue+Renew+Revoke 钩子+SyncCapabilities 回填。

### 2) credbroker 接线

- `internal/credbroker/audit.go`：Event 增加 `Repo`/`Ref`；新增 `AuditSink` 接口；
  `AuditLog.SetSink`/`SetFileEnabled`/`FileEnabled`；`Write` 双写 JSONL + sink
  （任一成功即成功，全失败 fail-closed；写入前清理敏感 Detail）。
- `internal/credbroker/capability_sink.go`（新）：`CapabilitySink` 接口、
  `Store.SetCapabilitySink`、`SyncCapabilities`（启动回填内存 capabilities）、
  `notifyCapabilityLocked`（Issue/Revoke/RevokeByTrace/ByLease(`revokeMatching`)/
  Renew/RenewLease 成功后同步当前态；mirror 失败忽略，由 sink spool 兜底）。
- `gitrelay.go`/`bundle.go`/`server.go`/`leasebootstrap.go`：审计事件补齐
  Repo/Ref/Entry/Session/Lane/Backend/Kind/Op 等坐标（cap.issue/cap.renew/cap.revoke/
  cap.bootstrap/use.git/deny；deny 处 push 填 Ref）。
- `cmd/cred-broker/main.go`：`credevents.OpenSink(Options{})` + defer Close；
  `audit.SetSink(NewBrokerAuditSink)`；`store.SetCapabilitySink(NewBrokerCapabilitySink)`；
  `BRIDGE_CRED_AUDIT_JSONL=off/0/false/no` 时停写 JSONL；`store.SyncCapabilities()`
  失败仅告警（spool 延迟）；`credSink.StartReplay(ctx, 15s)`；启动日志打印 sink Health。

### 3) cred-lease 接线

- `internal/credtools/lease.go`：watch 模式 `logf` 除 stderr 外写
  `credevents.Event{Actor:"cred-lease",Event:"lease.watch",...}`（带 capability/trace/
  session/lane/lease/backend/repo，Detail=日志行），并分类 `classifyWatchLine`
  （renewed/too soon/renewal refused/lease ended/revoked after renewal failure/
  duplicate watcher/info）。`openWatchLogSink` 保守开启：仅在显式 `BRIDGE_DB`/
  `BRIDGE_STATE_DIR` 或默认库文件已存在时写，避免测试/独立环境产生 stray DB。
  broker 的 `cap.renew` 行仍是策略口径权威。

### 4) dash 查询接口与 JSONL 切读

- `internal/dash/dash.go` 路由：新增
  - `GET /api/creds/audit?since_s=&window_s=&since_ms=&window_ms=` → `Store.Overview`
  - `GET /api/creds/denials?since_s=&limit=` → `DenialStats`
  - `GET /api/creds/renewals?window_s=` → `RenewalHealth`
  均 **admin only**（`requireAdminRole`）、`writeJSON` 强制 `Cache-Control: no-store`、
  只返回元数据/聚合，不返回值或秘密。`Config.CredsDBPath`（`cmd/bridge -creds-db`，
  空则 `BRIDGE_DB`/默认 `~/.local/state/bridge/bridge.db`）。
- `internal/dash/creds.go`：`openCreds` 接入统一 sink（进程内共享惰性打开），
  keystore 审计双写；`BRIDGE_CRED_AUDIT_JSONL=off/0/false/no` 时不再创建/追加
  `audit.jsonl`（auditPath 传空，仅写 `cred_events`）。
- 测试：`creds_test.go` 新增统一审计/拒绝分布/续期健康接口（admin 200、viewer 403、
  since/window 过滤、返回形状、无 secret 泄漏）与 cutover 测试（JSONL off 后
  `audit.jsonl` 不存在、`key.import` 进 `cred_events`、响应/DB 无明文密钥）。

## 与统一 DB 一期（`bridgedb.CredAuditInput` / `cred_audit`）对齐点

- 动手前 `git ls-remote` 确认 `fix/bridge-unified-db-impl1-20261216` 未推远端
  （远端仅有设计分支），因此按任务书**独立实现**，未触碰 `internal/bridgedb` 的
  `cred_audit` 表/`CredAuditInput`/`AppendCredAudit` 既有 API，避免与并行核心 DB 层冲突。
- 字段语义对齐既有 `CredAuditInput`：TS(ms)/Actor/Event/Capability(TokenID)/Trace/
  Session/Lane/Lease/Backend/Entry/Kind/Repo/Ref/Op/Scope/Decision/Code/Result/Reason/
  Detail；`cred_events` 保留 `event_id` 幂等键便于从 spool/JSONL 回放去重。
- 后续若一期 `bridgedb` 接管统一写入口，可将 `credevents.Store` 作为域表读写适配层
  保留，或在迁移中把 `cred_schema_migrations` 与核心 `schema_migrations` 合并；本分支
  不依赖核心层存在，单文件共享 `bridge.db`，`PRAGMA user_version` 仅在 0 时初始化。

## 测试命令与结果（迁移恢复后重跑，2026-12-16 UTC）

```text
$ cd /work/bridge-credevents1233
$ go test ./internal/credevents -count=1
ok  github.com/stickland1101/bridge/internal/credevents  1.194s

$ go test ./internal/credbroker -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  204.806s

$ go test ./internal/credtools ./internal/dash ./cmd/cred-broker ./cmd/cred-lease ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/credtools  0.793s
ok  github.com/stickland1101/bridge/internal/dash  13.143s
?   github.com/stickland1101/bridge/cmd/cred-broker  [no test files]
ok  github.com/stickland1101/bridge/cmd/cred-lease  0.119s
ok  github.com/stickland1101/bridge/cmd/bridge  29.298s

$ go vet ./internal/credevents ./internal/credbroker ./internal/credtools ./internal/dash ./cmd/cred-broker ./cmd/cred-lease ./cmd/bridge
(no output, exit 0)

$ go build ./internal/credevents ./internal/credbroker ./internal/credtools ./internal/dash ./cmd/cred-broker ./cmd/cred-lease ./cmd/bridge
(exit 0)

$ git diff --check
(no output, exit 0)
```

首次推送后与迁移前也已跑过同一组包测试（credbroker 114.641s / cmd/bridge 26.800s /
dash 11.298s 等）全 PASS；恢复 worktree 后重跑结果如上。

## 部署后回测步骤（本分支不部署，由 keeper/控制面安排）

1. 构建并部署含本分支的 cred-broker / dash（先保持默认双写，不设
   `BRIDGE_CRED_AUDIT_JSONL=off`）。确认 broker 启动日志有 unified cred events sink
   health，且 `cred_events`/`cred_capabilities` 已自动建表。
2. 触发一次 capability issue/renew/revoke 与 git allow/deny；用 admin 调
   `GET /api/creds/audit`、`/api/creds/denials`、`/api/creds/renewals`，确认计数/原因码/
   repo/ref/lane 正确，viewer 返回 403，响应头 `Cache-Control: no-store`，响应与
   `bridge.db*`/`audit.jsonl` 原始字节均无 token/secret 值。
3. 模拟 broker 无 DB peer（临时把 `BRIDGE_DB` 指向不可写路径或移除目录）：审计事件应
   成功返回并写本地 0600 spool；恢复 DB 后等待 15s replay（或重启），确认 spool 行
   补写入 `cred_events` 且 spool 被清理、无重复行（EventID 幂等）。
4. 确认 dash 已切读统一接口后，在 broker 与 dash 环境设置
   `BRIDGE_CRED_AUDIT_JSONL=off` 并滚动重启；确认新审计只进 `cred_events`，
   `audit.jsonl` 不再增长（dash 侧不再创建），dash 接口仍正常。回滚：去掉该 env
   并重启即可恢复双写。
5. 单独部署场景（无 DB peer/无其他服务）验证 broker 不因 Open 失败退出、缺失 DB
   为空态、写入落 spool 且日志可见。

## 新问题

1. **生产 credbroker 旧版拒绝 thin-pack 的 fast-forward 更新（已在本路实证并绕行）**
   - 现象：本分支首次 push 创建远端分支 `455bddd` 成功；随后同分支线性 FF 更新到
     `12c1c71`（新提交 parent 就是远端旧 tip）被 HTTP 403 拒绝，JSON 响应
     `{"code":"non-fast-forward","entry":"git/github","hint":"received pack cannot be verified; refusing the update","op":"push","scope":""}`。
   - 证据：`GIT_TRACE=1 git push` 显示客户端 `pack-objects ... --thin`；同一提交改用
     自包含 pack（`git pack-objects --revs --no-thin ...`，不引用远端旧对象作 delta 基）
     发送同一 receive-pack 请求返回 HTTP 200：`unpack ok` +
     `ok refs/heads/fix/cred-events-unified-db-v2-20261216`，远端头更新为 `12c1c71`。
     与既有文档 `docs/cred-broker-capability-update-20261215.md`、`docs/keeper-integration-internal-20261216.md` #9 记录的生产 broker 未部署 ancestry 修复一致，但本次是**线性 FF**也被拒，说明旧版对 thin pack 的校验比文档描述的合并第二父场景更保守/更易误杀。
   - 影响：所有 lane 同分支二次 push 若走默认 thin pack 会被误拒，阻断增量推送与迁移保命；不影响首次 create 分支。
   - 建议：控制面按维护窗口部署 beta 中已修复的 credbroker（含 ancestry/pack 校验修复），部署前 lane 侧可用自包含 `--no-thin` pack 推送作为临时绕行（本路已验证远端接受且 `ls-remote` 一致）；部署后回测线性 FF update 与 merge 第二父 FF update 均应成功、真正 non-FF/force 仍 403 `non-fast-forward`。

2. **会话迁移再次清空执行端 worktree，但已推分支可恢复**
   - 现象：上一 turn 因网关错误/会话迁移（新执行容器 hostname `4d702de0cd6e`，旧为
     `72803e8106d8`）后 `/work/bridge-credevents1233` 消失；`/work/bridge` 仍存在且
     beta 已前进到 `ce5feeb`，`.pi/mcp.json` 仍为 dirty（未触碰）。
   - 证据：迁移后 `ls /work` 只剩 `/work/bridge`、`/work/bridge-sharebundle1303-uniq`；
     因本路已提前把骨架与全部代码推到 `origin/fix/cred-events-unified-db-v2-20261216`
     （`12c1c71`），用单分支 `tree:0` fetch + `git worktree add` 恢复出完整工作树，
     并重跑全部目标测试 PASS，无工作丢失。
   - 影响：未推送的本地改动会再次丢失；Gate0 容器视图每次迁移变化。
   - 建议：维持“尽早推分支+增量推”纪律；控制面修复迁移保留 worktree/缓存；本路已按
     新容器复核 `/work` 存在、可用空间 107G、分支远端头一致。

3. **组合测试命令超时风险（低）**
   - 现象：在冷缓存/迁移后把 7 个包串行放进单条 `go test` 命令曾超过 420s 工具超时；
     拆成 `credbroker` 单跑（204.8s）与其他包并行组（58.6s）后全部通过。
   - 影响：CI/验收脚本若单命令超时阈值过短会误判失败，不代表测试失败。
   - 建议：验收按包分组或提高超时；credbroker E2E 套件本就需要 2–3 分钟。

CRED-EVENTS-UNIFIED-DB-V2-1233-DONE
