# Dash 统一 DB 采集/概览数字复核（20261219）

- Lane: `fix/dash-unified-recheck-20261219`
- Marker: `DASH-UNIFIED-RECHECK-DONE`
- 基线: `origin/beta` @ `02131b5`（本支从此起）
- 复核 worktree: `/work/bridge-wt-dash-unified-recheck-20261219`
- 结论: 6178/791400b 与 6046/6054 均已被 beta 吸收；统一 DB 采集链路在代码层完整，但**尚未部署**，且发现 owner 与 collect-dash 的写锁冲突（部署前必须解决）。本次在本支修了 3 个确凿小 bug。

## Gate0（隔离与身份）

- `hostname` = `94f517581531`。12 位 hex 本身不当作沙箱证明，另做了正面核对。
- `/work` 存在；磁盘可用约 107G（> 20G）。
- `/work/bridge` 是 git 仓；`origin` 指向 `code.stickland.top`；`insteadOf` 有 4 条映射到 `code.stickland.top`；`credential.helper=!cred-git-helper`。
- 本地 `main` 头 `3300bdc`，与任务给出的线上 bridge sha 一致。
- 默认 fetch refspec 只有 `main`；用 `git ls-remote` 看到 beta=`02131b5` 后显式
  `git fetch origin refs/heads/beta:refs/remotes/origin/beta`。
- 工作分支在独立 worktree，未改动共享 checkout；未合并 beta、未直推 main。

## 6178 / 791400b 是否被 beta 吸收

**是。**

- `791400b`（`fix(dash): degrade provider_status envelope when expected pool missing`）是 `origin/beta` 的祖先（`git merge-base --is-ancestor` 通过），是在 batch AF 第 9 个冲突合并里语义移植进来的。
- beta 上对应实现为 `ef211d0` / `8baacd9`（provider_status 规范池条目与缺池降级）。
- `reports/dash-envelope-pool2-rebase-20261218.md` 记录了语义移植；beta 的
  `buildDataSources` 已包含“期望池缺失 → no_data”的语义，并有
  `provider_status_missing_pool_rebase_test.go` 覆盖验收维度。
- 结论：不需要再合 6178 分支。

## 6046 / 6054 是否在 beta

**是。**

- `c3e20c4`（“never-observed unified domains as no_data detail”）、`aa40dc6`
  （colab-only lease 视为已观测）均为 `origin/beta` 祖先；读源路径由 `70bdf4d`
  （read collected bridge.db domains）等提交补齐。
- `reports/dash-unified-db-readsource-20261218.md` 记录了读源/no_data/Kaggle 契约修复
  （`DASH-UNIFIED-DB-READSOURCE-DONE`）。

## 采集入 DB 的迁移缺口

### 表、写入方、读侧

| 域 | 表 | 采集/写入方 | Dash 读侧 |
|---|---|---|---|
| components | `backends` | `dashcollect.ReadComponents` → `bridgedb.SyncDashComponents`（快照+prune+水位） | `ListDashComponents`；显式启用时作为卡片列表权威 |
| leases | `leases` | `dashcollect.ReadLeases` + `AppendColabLeases` → `SyncDashLeases`；另有原生 `CreateLease`/`TransitionLease`、relay 镜像 | `ListDashLeases` + `applyUnifiedLeases` |
| sessions | `sessions` | `dashcollect.SessionsFromEvents` → `SyncDashSessions`（未发现仓内其它 sessions 表写入方） | `ListDashSessions` |
| events | `events` | `dashcollect.EventInputs` → `SyncDashEvents`（append + dedupe）；另有原生 event 写入（store/relay/lanequeue） | `QueryDashEvents` |
| 水位 | `source_observations` | 上述 Sync* 统一记录 revision/observed_at/row_count/fingerprint | `ReadSourceObservation` / 信封 |

采集入口：`cmd/bridge/db_dash_collect.go` → `dashcollect.CollectOnce`；循环模式
`collect-dash` 默认 10s。缺失的 legacy 文件按“空态”处理，不伪造观测。

### 缺口（代码层 vs 部署层）

1. **未部署**：仓内没有启动 `bridge db collect-dash` 的 service/unit 入口。
2. **写锁冲突（阻塞）**：`db serve` owner 以 `ExclusiveWriter=true` 持排他锁；
   `collect-dash` 直接 `bridgedb.Open`，拿共享写锁。owner 在跑时 collect-dash 失败。
   实测原文：
   ```
   "error": "collect-dash/open: bridgedb: /tmp/.../owner.db: sqlite writer ownership conflict"
   ```
   这违反设计里的“单写者”模型：collector 应通过 owner 的写入接口，或由 owner 内部调度；
   当前两者不能同时运行。
3. **读侧仍是 opt-in**：dash 要 `-bridge-db PATH` + `BRIDGE_DB_READ=components,leases,sessions,events`
   （或 socket 模式），并且纯读验收前 `-legacy-sqlite-reads` 仍会触碰 WAL/SHM。
4. **共享表的写入方交互未覆盖**：`leases`/`events` 同时有采集器和原生写入方；
   幂等、prune 与原生行的冲突没有专门的并发/冲突测试。属于部署后回测项，不是本次可确证的小修。

## 概览三口径

### 1) 缺失 = no_data，不是 0

- 既有 provider-status 缺池逻辑在 beta 已修（6178），本次复核通过。
- **新发现并修复**：统一 DB 不可读、registry 不可用时，只要 provider-status 文件新鲜，概览仍会把会话数显示成可信的 `0`/`ok`。修复后该池显式 `no_data`，带原因且不伪造年龄。
- 修复后冒烟（DB 文件不存在）：
  ```
  sessions=0 status=no_data age=None incomplete=True
  error=live session registry 不可用且 Colab 无在线卡片，会话数未知
  ```

### 2) 新鲜度

- provider-status `updated_at` 超过 300s → `stale`，保留最后已知值并标 `Incomplete`；registry 的 `AgeS` 在 provider 年龄缺失时兜底。
- 冒烟（provider-status 改为 1 小时前）：
  ```
  sessions=1 status=stale age=3865 incomplete=True
  colab ... status=stale stale=True age=3865
  kaggle ... status=stale stale=True age=3865
  ```

### 3) 不混加

- registry 可用时，每池会话数直接取 registry 的 `LiveByPool`；卡片/provider 上报只在 registry 不可用时兜底。exec 的 `active/max_jobs` 与会话数分开累计。
- **新发现并修复**：从统一 DB 还原事件时把 kind 归一成小写（`end`/`start`），而 `sessionlog` 状态机比较的是大写常量（`END`/`START`），导致已结束会话仍被算成 live。修复后冒烟：
  ```
  正常: sessions=1 status=ok
  colab: sessions=1 live=1（provider-status active=2，未混加）
  kaggle: sessions=0 live=0（provider-status active=1，但该会话已 END）
  ```

## 本次在本支的修复（每项单机制）

| Commit | 修复 | 回归用例 |
|---|---|---|
| `f276624` | 长会话的事件全量嵌进 `sessions.metadata_json`，超过 8 KiB 会让整轮采集失败；改为只保留放得下的最新事件，并最终兜底为有界摘要 | `TestCollectOnceBoundsLargeSessionMetadata` |
| `5613346` | 统一 DB 事件 kind 被小写化，`END` 等终态不被状态机识别，已结束会话仍算 live；改为保留规范大写 | `TestUnifiedSessionEventKindKeepsCanonicalCase` |
| `cbfc6b4` | registry 不可用且无在线卡片时，provider-status 新鲜也不能把 0 当可信；显式 `no_data` | `TestOverviewFreshProviderWithoutRegistryIsNoData` |

修复前的采集失败原文（真跑 CLI）：

```
"error": "collect-dash/sessions: bridgedb: invalid input: metadata_json exceeds 8192 bytes",
"ok": false
```

修复后同一 fixture：

```
"sessions": {"present": true, "rows": 2},
"events": {"present": true, "rows": 303},
"ok": true
```

## 真启动冒烟

- 真启动 `bridge dash -listen 127.0.0.1:18765 ...`，真调 `GET /api/state`；等待 `rev>0` 后取原文，不是只跑单测。
- 数据 fixture：3 个 backend、2 条 lease、2 个会话（其中一个 300 条 HEARTBEAT 的长会话）、303 条事件、colab/kaggle provider-status 各 1 份。
- 统一 DB 读开关：`BRIDGE_DB_READ=components,leases,sessions,events` + `-legacy-sqlite-reads`。
- 正常态：`rev=1`、`events_err=""`、`sessions=1 status=ok`；缺 DB 与过期 provider 的结果见上。
- 全部真跑测试：
  ```
  go test ./internal/dash ./internal/dashcollect ./internal/bridgedb ./internal/providerstatus ./internal/sessionlog
  ok  github.com/stickland1101/bridge/internal/dash          19.743s
  ok  github.com/stickland1101/bridge/internal/dashcollect    0.487s
  ok  github.com/stickland1101/bridge/internal/bridgedb       6.772s
  ok  github.com/stickland1101/bridge/internal/providerstatus 1.001s
  ok  github.com/stickland1101/bridge/internal/sessionlog     0.768s
  go build ./cmd/bridge  # OK
  ```

## 部署后回测判据

1. owner 与 collector 同时运行时不得出现 `sqlite writer ownership conflict`；当前代码会失败，先修部署模型再开采集。
2. `bridge db collect-dash -once` 对含 300+ 事件的长会话返回 `ok=true`，且 `sessions.metadata_json <= 8192`。
3. dash 开统一 DB 读后，`/api/state.overview.sessions` 应等于各池 registry `live_sessions` 之和；provider-status 的 active 不得被再加一遍。
4. 已 `END` 的会话不得出现在 live 计数；START/CONNECT/HEARTBEAT/END 混排时与 legacy 读法对账一次。
5. 删掉/移走 DB：`sessions_status=no_data`、`incomplete=true`，不得出现可信的 0/ok。
6. provider-status `updated_at` 超过 300s：`stale` + 最后已知值 + 真实 age，不得仍为 ok。
7. 对比统一 DB 与 legacy 一轮的 per-pool 会话数；差异必须能由“registry 优先/no_data/stale”解释。
8. dash 只读：运行期间不得出现 DB 写锁或 `source_observations` revision 变化。

## 新问题

- **[阻塞] owner/collector 写锁冲突**：`db serve` 排他锁与 `collect-dash` 共享写锁不能共存（原文见上）。建议让 owner 提供采集写入接口，或把 collect-dash 作为 owner 的子任务；不要在两者之间靠重试规避。
- collect-dash 是直接写者，不符合设计中的单写者/socket 模型（同上根因）。
- 共享 `leases`/`events` 表的采集器与原生写入方缺少并发/幂等测试。
- `-legacy-sqlite-reads` 仍非纯读；真正的被动读需要 socket/owner 路径。

## 结论

- 6178/791400b：**已吸收**，无需再合。
- 6046/6054：**已在 beta**。
- 采集入 DB：**代码链路完整，未部署；写锁模型是部署阻塞**。
- 概览三口径：缺 no_data、新鲜度、不混加在代码/冒烟层已验证；本次修复 3 个确凿 bug。线上数字仍需按上述判据在部署后回测。

DASH-UNIFIED-RECHECK-DONE
