# dash 后端身份修复（幽灵卡 / 重复别名 / unknown / 注册表不更新）

- 分支：`fix/dash-backend-identity-20261214`（目标 beta）
- 日期：2026-12-14
- 标记：`DASH-IDENTITY-DONE`
- 输入证据：`executors.json` 仍含 prized（19021，已被
  kaggle-balsercamps-3 复用）；backends.json 两对同 URL 双名
  （kaggle/kaggle-balsercamps-2→19020，kaggle-probe/kaggle-balsercamps→19018）；
  5 台真实 Kaggle 执行端显示 7 张卡；`executors.json` mtime 停在 12-09
  18:36；relay-control 残留 18883；executor-dead 残留
  prized/kaggle/modelscope/kaggle-probe/colab；新设备卡 kind/副标题为
  `unknown`。

## 1. 根因

### 1.1 幽灵卡与注册表停更：`executors.json` 只有一个写入端，且没有对账

`executors.json` 的唯一写入点是 `executor.Apply`（`cmd/bridge/executor.go`、
`executor onboard`、`internal/dash/device_enroll.go:250`）。它是「改配置时跑
一次」的命令：

- 没有定时器、没有对账、没有删除路径（`Apply` 只 upsert，`offboard` 也不
  回写摘要）；
- 因此**只要 apply 之后策略/端口/上下架有变化，摘要就永久停在旧状态**。
  线上最后一次写是 12-09 18:36（`updated:1796812609`），之后 5 天无人
  apply——而这段时间正是 prized 移除、kaggle 五槽接入、18883 组报废的窗口。

`kaggle-balsercamps{,-2,-3,-4,-5}` 是租约型（kaggle）执行端：它们由策略
文件 + relay 建立，**根本不走 `Apply`**，所以摘要里从来没有它们。也就是说
这个文件同时具备两种错：残留（prized）与缺失（balsercamps 五槽），却都被
dash 当成「当前事实」——192.168.0.x:19021 被新执行端复用后，面板按摘要里的
URL 探活，把 kaggle-balsercamps-3 的规格画在 prized 名下，就是那张幽灵在线卡。

### 1.2 7 张卡：注册名重复 + 展示层按名字出卡

backends.json 里同一个本机端口挂了两个名字（历史改名的残留）。relay 侧只有
5 个 agent（真实执行端数），面板却按「名字」逐条出卡，于是 5 台机器 7 张卡。

### 1.3 unknown：合成卡只看 enrollment 元数据

服务器卡由「策略目录 + relay 成员」合成后，kind/副标题只取 enrollment
（注册）元数据；`/v1/health` 明明上报了 `name/host/runtime_kind/runtime_id`，
渲染层却只认卡片类别 `server`，kind 与副标题回落成 `unknown`；`local` 因为
有特判所以正常。

## 2. 方案（B：废弃摘要作为卡片来源，而不是给 writer 打补丁）

| 方案 | 问题 |
| --- | --- |
| 给 `executors.json` 加定时/周期重写 | 需要一个新的「真相推导器」，与 `backends.json`、relay 状态双写；一旦两边不一致又要引入仲裁，冲突面更大 |
| **面板改读三份活来源 + 摘要只做对账**（采用） | 无需新 writer，无双重写入 |

dash 现在只用三份在运行时被持续维护的事实：

- `executors/` 策略目录（配置事实，安装/apply 时写，长期有效）；
- `backends.json`（派发事实，调度器真正用的那份）；
- `relay-status.json`（运行事实，relay 秒级写）。

`executors.json` 降级为「CLI 摘要」：面板每轮对账清理残留、展示 `updated`
新鲜度；超过 24h 标「已过期」，面板降级显示。这样即使摘要继续腐烂，也不会
再污染卡片。

## 3. 改动

| 文件 | 内容 |
| --- | --- |
| `internal/dash/server_identity.go`（新） | 策略目录只读解析、URL 推导、代表名（canonical，health.name 优先）、kind 回填、身份判定、缺口原因 |
| `internal/dash/executors.go` | 服务器卡改三源合并；同 URL 分组去重（别名只展示）；身份不匹配撤销在线；relay 失败覆盖不再盖掉身份判定 |
| `internal/dash/reconcile.go`（新） | 三份状态文件的对账清理 + 摘要新鲜度；每轮执行，删除动作进审计 `registry_prune` |
| `internal/executor/prune.go`（新） | `PruneState`：删「policy_path 已不存在」或「不在 executors/ ∪ backends.json」的条目；幂等；文件损坏不改写 |
| `internal/execstate/prune.go`（新） | `PruneStale`：死亡标记按名字残留 + 超龄清理，与 relay 的 `updateDead` 共用 `.lock` |
| `internal/relayctl/prune.go`（新） | `PruneStale`：仅「relay 已无该 group + 控制项超龄(10m)」才删，经 `UpdateControl` 持锁 |
| `internal/dash/dash.go` | Backend 增加 `runtime_kind/runtime_id/host/health_name/identity_mismatch/aliases/meta_unknown/updated`；Snapshot 增加 `registry`；Refresh 走对账 + 三源；快照深拷贝补新字段 |
| `internal/dash/page.go` | 服务器卡不再回落 `unknown`；kind 徽标 `provider_kind → runtime_kind`；副标题 account→host→runtime_id→缺口；缺口逐字段（未上报/不适用）；身份不匹配徽标；离线卡显示最后在线/原因；新增「注册表摘要」条（新鲜度 + 本轮清理） |
| `cmd/bridge/dash.go` | 新增 `-executor-dead`；`-executors` 帮助文案改为「只做对账+新鲜度」 |
| `docs/runtime-policy.md` | 新增「9. 面板的事实来源」：三源契约、去重/身份/回填规则、摘要对账 |
| 测试 | `internal/{executor,execstate,relayctl}/prune_test.go`、`internal/dash/{server_identity,reconcile,executors}_test.go` |

### 行为契约

1. **对账（A）** 只走代码路径，不手删控制面文件；没有残留时一个字节都不写；
   `executors.json` 解析失败时返回错误、不改写（宁可暂不清理）。
2. **去重（C）** 一个 `backend_url` 一张卡；代表名优先级 `health.name`（且必须
   是该 URL 组内的注册名）> 策略名 > backends.json > relay 成员；其余进
   `aliases`。只改展示/注册层，`backends.json` 一律不动，调度零影响。
3. **身份（D）** health.name 与卡片名不一致 → `identity_mismatch`、`ok=false`、
   `degraded=true`、文案写明真实名字；health 不上报名不算不匹配。
4. **回填（E）** `health.runtime_kind` > 配置 `kind`（`plain`→`resident`）>
   常驻兜底；副标题 account/host/runtime_id；缺口标 `not_reported` /
   `not_applicable`（常驻设备没有租约实例 id），全部有空才显示 unknown。
5. **新鲜度（B）** 摘要 `updated` 超 24h → `registry.stale`，面板显示「已过期」
   并说明面板以三源为准。

## 4. 测试

基线（改动前）：`go test ./internal/dash/... ./internal/executor/...
./internal/execstate/... ./internal/relayctl/...` 全绿。

改动后：`go test ./...` **56 个包全部 ok，0 fail**；`go vet ./...` 干净；
`plug_ui_gate_test.go`（provider 名字门禁）与 JS 语法检查通过。

新增用例覆盖验收项：

| 验收 | 用例 |
| --- | --- |
| 残留清理 | `TestPruneStateRemovesResidualEntries`、`...NoResidueDoesNotRewrite`、`...CorruptFileLeavesItAlone`、`TestPruneStaleDropsUnknownAndOverAge`、`TestPruneStaleWithoutKeepOnlyUsesAge`、`TestPruneStaleGroups`、`TestPruneStaleKeepsEverythingWhenRelayUnreported` |
| 同 URL 去重 | `TestServerCardsDedupeSameURL`（4 名 2 URL → 2 卡 + 别名） |
| 名称不一致不显示在线 | `TestServerCardIdentityMismatchNotOnline`、`TestRemovedExecutorNoGhostCard` |
| kaggle kind/副标题回填 | `TestServerCardKindBackfill`（health 优先 / 配置兜底 / 常驻不适用） |
| 超龄过期 | `TestRegistryStaleExpiry` |
| 审计 | `TestRegistryPruneAudited`（`registry_prune` + 条目名 + 操作者） |
| 三源合并 | `TestServerExecutorCardsMergeRelayAndPolicies`、`TestServerCardsSkipColabPoolMembers`、`TestRegistrySourcesIgnoreStaleRelay` |

## 5. 部署后回测清单（beta）

1. `bridge dash` 启动后看 stderr/审计：出现
   `dash: 注册表对账删除 N 条：executors.json:prized（policy_path 不存在: …）`，
   且 `executors.json` 里 prized 条目消失、`updated` 刷新为当轮时间。
2. 后端页卡数：**5 张 Kaggle 卡**（19018/19020/19021/19022/19023），
   `kaggle` 与 `kaggle-balsercamps-2` 合成一张、`kaggle-probe` 与
   `kaggle-balsercamps` 合成一张，另一名以「别名」出现在卡片 meta 里。
3. 无 `prized` 卡；若仍出现，检查 `executors/prized.json.bak` 是否被当成
   策略（应在 `loadPolicyCards` 被跳过）以及 backends.json 是否还有该后端。
4. 每张 Kaggle 卡：徽标显示 `kaggle`，副标题有 host/实例 id；没有 `unknown`
   字样；缺字段显示「主机 未上报 / 实例 不适用」而不是 unknown。
5. 概览后端区顶部出现「注册表摘要」：`更新于 0s 前 · 新鲜`；把
   `executors.json` 的 `updated` 手改成 2 天前（测试机上），刷新后应变
   「已过期」并提示以三源为准（验证完记得让下一次对账重写或用测试副本）。
6. 身份不匹配演练（测试机）：把某策略 `listen.backend` 指到一个正在跑别的
   执行端的端口 → 该卡应显示 `身份不匹配` + 降级 + 真实自报名，且不再显示
   在线。
7. relay 域：`18883` 控制项应在 10 分钟窗口后消失（relay 有回报且该组不在
   relay-status 中）；`18880/18882` 不受影响。
8. `executor-dead.json`：prized/kaggle/modelscope 等过期或来源外标记被清掉，
   仍在来源内的新死亡标记保留（准入行为不变）。
