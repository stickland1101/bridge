# MIGRATION-EXHAUSTED-1918：候选全冷却时不再静默判死

MARKER: `MIGRATION-EXHAUSTED-1918-DONE`

- Lane: `lane-migexhaust1918`
- Branch: `fix/migration-exhausted-cooldown-20261216`（基于 `beta` `439c465`）
- Scope: 只改 `cmd/acp-remote` 的迁移选路/冷却等待与单测；不部署、不重启、不改配置。

## 结论

候选全冷却时，旧逻辑在「最短解冻点 + 尝试余量 > 剩余预算」的情况下立刻
返回失败（MIGRATION-COOLDOWN-0019 的 fail-fast 守卫）。`migrateSessionRound`
随后把失败映射成 `no_alternative_lease` / `migration_exhausted`，拆除半开会话并
发 fatal；下游 codeg 把可恢复耗尽读成 `auth_required` 并取消 lane，工作未推。
这正是双 lane 同分钟死亡、5608 merge lane 同因死亡的链路。

本 lane 把该守卫改成**有界的 successor 观察窗**：不再立即判死，而是按
≤30s 分段轮询（累计 ≤2m，且受 `deadline - cooldownReserve` 硬约束），每段
刷新健康账本、失效路由缓存；一旦 successor 入池或冷却解冻就继续选租约，
观察窗结束才带完整明细终止。

## 根因证据（文件:行）

1. **冷却候选被选路循环识别，但等不起时直接返回**
   `cmd/acp-remote/migrate.go:634` 记录未试过候选的剩余冷却；
   `migrate.go:727` 生成「冷却等不起」明细；旧 0019 守卫（commit
   `9fc7bd6`）在该分支立即 `return false`。本修复在
   `migrate.go:736-765` 改为分段等待 successor。

2. **失败被提升为 fatal 耗尽**
   `migrate.go:981` 调用选路；`!ok` 时 `noAlt = why` 并 `break`
   （`migrate.go:982-985`）；`migrate.go:1184` 打
   `MIGRATE-EXHAUSTED ... reason=... ledger=...`；
   `migrate.go:1203-1205` 在 `noAlt != ""` 时把 code 改为
   `no_alternative_lease`；`migrate.go:1198` 仅按墙钟余量/在途 prompt 计算
   `recoverable`；`migrate.go:1213` 经 `surfaceFatalRecoverable` 发出 fatal。
   `cmd/acp-remote/fatal.go:51` 会把 `recoverable` / `stop_reason` 写进
   `error.data`，但下游是否尊重仍不在 bridge 控制内。

3. **attempts 预算不是本例的元凶**
   `attempts` 只在真正占用一条租约时增加（`migrate.go:429`）：
   prepare 失败 `migrate.go:1000`、缺 syncer `migrate.go:1012`、
   会话推送失败 `migrate.go:1023`、`session/load` 重试用尽
   `migrate.go:1181`。冷却等待只走 `bumpCooldown`（`migrate.go:432`），
   不消耗名额。线上 efe75720 的账本是
   `attempts=0 retries=0 cooldown_waits=1 cooldown=9m50 wall=9m58`，说明它是
   选路守卫先返回，而不是 3 条租约被吃满。
   `slotsLeft()`（`migrate.go:424`）与 `resetRound()`（`migrate.go:438`）
   仍是硬上限；名额用尽后的 `break`/一次性重驱在 `migrate.go:960-970`。

4. **bridge 没有「拉起租约」的控制面**
   租约请求 API 只在 `internal/bridgedb`（`RequestLease`，
   `internal/bridgedb/store.go:1017`，`POST /v1/lease-requests`）；
   `cmd/acp-remote` 没有接线。colab-lab 负责在租约死亡后创建 successor
   （`docs/colab-scheduling.md`），因此 bridge 侧正确动作是**有界观察/排队**，
   而不是伪造一个 bringup 触发。每段等待前失效路由缓存，下一轮
   `migrationHealthCooldowns`（`migrate.go:162`）会 `Reload()` 健康账本，
   新租约/解冻会被看见。

## 改动

`cmd/acp-remote/migrate.go`

- 新增 `maxMigrationSuccessorWait = 2m`（`migrate.go:104-113`）：全冷却且最短
  冷却也留不出有效尝试窗口时，为 successor 保留的观察上限。L5R4 实测
  kill→CreateLease≈17s，2m 覆盖多个 recheck 周期；避免把死会话再挂满 10m。
- `migrationTargetLedger` 增加 `successorWait` 累计；「冷却等不起」分支改为：
  - 每段 `min(30s, 剩余观察窗, deadline-reserve)`；
  - 记录 `MIGRATE-BRINGUP-WAIT`（含候选冷却明细、已等/上限）；
  - 等待计入 ledger 的 `cooldown_waits/cooldown`，不计 attempts；
  - successor 出现并选中时记录 `MIGRATE-BRINGUP-READY`；
  - 观察窗或预算结束时返回明确原因，例如
    `...; 冷却等不起: ...；已等待 successor 2m0s，仍无新租约入池`。
- 普通「冷却等得到」的路径保持 0018 语义不变。

`cmd/acp-remote/migrate_migcool0019_test.go`

- `TestMigCoolFutileWaitObservesSuccessorThenExits`（`:183`）：等不起时观察
  successor 至上限，带明细退出，不再立即返回。
- `TestMigCoolSuccessorAppearsDuringBoundedWait`（`:214`）：观察窗内新租约
  入池必须被选中，且不记 attempts。
- `TestMigCoolSuccessorWaitBoundedByRemainingBudget`（`:249`）：1m 预算 +
  9m 冷却时，等待 >0、不睡过 deadline。

## 回测

在隔离 checkout `/work/bridge-migexhaust-1918-1797421661766` 上：

```
go test ./cmd/acp-remote/ -run 'TestMigCool|TestFICooldown' -count=1
  -> ok github.com/stickland1101/bridge/cmd/acp-remote 5.278s

go test ./cmd/acp-remote/ -count=1
  -> ok github.com/stickland1101/bridge/cmd/acp-remote 80.870s

go vet ./cmd/acp-remote/ && gofmt -l cmd/acp-remote/
  -> VET_FMT_OK（无输出）

go test ./... -count=1
  -> RC=0，全部包 ok（含 internal/preflight、internal/sched、
     internal/server、internal/credbroker、test/a2a）
```

## 新问题

- **租约迁移中断本 lane 第一次执行**：旧 lease 的 `/work/bridge-migexhaust-1918-*`
  与 `/tmp/lane-migexhaust1918` 在新 lease 上消失，未提交改动未持久化。本次
  在新 lease 上重新隔离克隆（capability broker、非匿名）并重放补丁、全量重测；
  最终分支内容已核对。这本身是任务背景里「迁移中断」的又一次实例。
- **下游仍可能把可恢复耗尽读成 `auth_required`**：bridge 已发
  `recoverable=true` 与 `*_recoverable` stop_reason（`fatal.go:51`），但 codeg
  侧的取消策略不在本仓库；5618/5608 的最终判读需要下游修复。
- **名额用尽仍是硬停**：`maxLeases` 达到后（`migrate.go:960-970`）不会开
  successor 轮。本 lane 未改这一语义（会绕过既定 3 条租约上限），但它是
  attempts=3 场景的残余风险，值得另立任务评估「successor 轮」。
- **5618 会话详情不可查**：`get_session_info(5618)` 在本沙箱因 broker socket
  缺失失败（`broker round-trip failed: No such file or directory`），只能按
  任务描述与 5608/双 lane 的同因证据推断，未能直接读取该会话消息。
