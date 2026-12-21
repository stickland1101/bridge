# dash 逐池对账验证报告（2026-12-21）

- 任务分支：`fix/dash-bypool-verify-20261221`（repo `bridge`）
- 基线：`origin/beta` = `554b1f5d`（验证时；beta 会移动，推送前已重新自核）
- 前序：7255 `dash-bypool2` 已结算（分支 `fix/dash-bypool-reconcile2-20261221`，head `c4517e9c`）
- 结论：分支头健康、可干净合入 beta；逐池口径总体正确；本次修了 2 个小缺口（缺失 relay 不合成 0、对账聚合年龄取最旧源）。

## 1. dash-bypool2 分支头与 beta 祖先关系

| 检查 | 命令 | 结果 |
| --- | --- | --- |
| 分支头 | `git ls-remote origin refs/heads/fix/dash-bypool-reconcile2-20261221` | `c4517e9c` |
| beta 头 | `git ls-remote origin refs/heads/beta` | `554b1f5d` |
| merge-base | `git merge-base origin/beta c4517e9c` | `c4f502ec`（旧基线） |
| 分叉 | `git rev-list --count <mb>..origin/beta` / `<mb>..c4517e9c` | beta ahead **9**，分支 ahead **3** |
| 是否 beta 祖先 | `git rev-list --count origin/beta..c4517e9c` | 3（非 0）→ **不是 beta 祖先** |
| 可合性 | `git merge-tree --write-tree origin/beta c4517e9c` | rc=0（无冲突） |

分支相对 beta 的内容：5 文件 +627/-2（`internal/dash/unified_sources.go`、`unified_sources_test.go`、`reports/dash-bypool-readside-20261221.md`、`reports/dash-bypool-reconcile2-20261221.md`、`scripts/acceptance-dash-bypool-readside-20261221.sh`）。

独立复跑（detached `c4517e9c`，go1.27.5）：

```
$ go test ./internal/dash ./internal/dashcollect ./internal/sessionlog
ok  github.com/stickland1101/bridge/internal/dash        32.9s
ok  github.com/stickland1101/bridge/internal/dashcollect 4.5s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.4s
```

结论：分支已结算但**尚未合入 beta**；头与 beta 非祖先关系，但可干净合并，建议按正常合并流程合入。

## 2. 逐池对账口径核对

| 口径 | 来源/字段 | 缺失时 | 新鲜度 | 结论 |
| --- | --- | --- | --- | --- |
| relay agents 台数（colab/kaggle/常驻） | `overview.pools[]` 的 `relay_agents`，来自 `pool_watermark`（`local` 映射 `resident`） | 无该池行 → `supply_status=no_data` 且**无** `relay_agents`；行存在但 relay 未观测且值为 0 → 值省略（本次修复） | `supply_age_s`/`supply_observed_at_ms`，超窗口或 relay 未观测 → `stale` | 通过 |
| 上次已知非零值 | 同上 | 保留数字供诊断，但 `supply_status=stale`、`relay_observed=false` | `supply_age_s` | 通过 |
| device 池 | 无供给水位映射 | `supply_status=no_data`，无 `relay_agents` | 无 | 通过 |
| session_registry `by_pool` | 实活 registry：colab/kaggle/local/device | 源 `no_data` 时无 `count`/`by_pool` | 源 `age_s` | 通过（`count == sum(by_pool)` 不变量成立；beta 上计数偏高见「新问题」） |
| session_reconcile 的 `relay_agents` | `relay-status.json` 的 `groups[].agents` 总和 | 文件缺 → `no_data`，无 `count`/`by_pool` | `age_s`、`stale` | 通过（只有总台数，无逐池；逐池在 overview supply 口径，二者不可混加） |
| keepersnap supply | 必需池 colab/kaggle/resident（modelscope 可选） | `no_data`，无数字 | 每池 `age_s`/`status` | 通过 |

## 3. 本次修补（2 个小缺口）

1. `internal/supplyread/supplyread.go` `View`：`relay_observed=0` 且 `relay_agents=0` 时不再暴露 0（0 只是列默认值，不是「观测到 0 台」）；非零 last-known 值仍保留并标 stale。回归测试 `TestViewUnobservedRelayDoesNotSynthesizeZero`（修复前失败：`unobserved relay zero must be omitted, got ... RelayAgents:0x...`；修复后 PASS）。
2. `internal/dash/session_reconcile.go`：聚合 `age_s` 原来恒为 `0`（`dataSourceAge(now, now)`），会让过期源看起来新鲜。改为取有数字源中最旧者；任一有数源年龄未知则整体省略；没有数字也省略。回归测试 `TestSessionReconciliationAggregateAgeUsesOldestSource`（修复前：`聚合 age 应取最旧源 120s，得到 0x...`；修复后 PASS）。

## 4. 新问题

- **beta 尚未合入 dash-bypool2 的 SID 修复**：真实冒烟在 beta 上复现 `session_registry count=8`、`by_pool.local=5`（fixture 只有 4 个逻辑会话）。这是已结算未合并的已知问题，不是本 lane 新发现；分支 `c4517e9c` 的相关单测通过。
- `go build ./...` 在 `scripts/acceptance/zombie-freeze-20261221` 因同目录两个 package（`server` / `sessionclient`）失败；`go build ./cmd/... ./internal/...` rc=0。该目录在 beta 上已存在，与本 lane 改动无关。
- `session_reconcile` 的 relay 源只有总台数、没有 `by_pool`；逐池台数在 `overview.pools[]` 的 supply 口径。两者名字相似但源和单位不同，报告表格已注明，避免被相加。

## 5. 冒烟

模块：`internal/supplyread`、`internal/dash`、`internal/keepersnap` + `cmd/bridge dash` 真实 HTTP；脚本 `scripts/acceptance-dash-bypool-verify-20261221.sh`（temp HOME，所有状态在临时目录，无凭据/生产路径）。

```
$ go build ./cmd/... ./internal/...
build_cmd_internal_rc=0

$ go test ./internal/dash ./internal/supplyread ./internal/keepersnap ./internal/dashcollect ./internal/bridgedb ./internal/sessionlog -count=1
ok  github.com/stickland1101/bridge/internal/dash        14.0s
ok  github.com/stickland1101/bridge/internal/supplyread  0.05s
ok  github.com/stickland1101/bridge/internal/keepersnap  0.32s
ok  github.com/stickland1101/bridge/internal/dashcollect 1.39s
ok  github.com/stickland1101/bridge/internal/bridgedb    2.58s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.06s

$ ./scripts/acceptance-dash-bypool-verify-20261221.sh
collect_ok=true sessions_rows=8 events_rows=12
$ curl -fsS 'http://127.0.0.1:<port>/api/state?full=1'
overview_pools={"colab":{"relay_agents":3,"relay_observed":true,"supply_age_s":30,"supply_status":"ok"},
 "device":{"relay_agents":null,"relay_observed":null,"supply_age_s":null,"supply_status":"no_data"},
 "kaggle":{"relay_agents":null,"relay_observed":null,"supply_age_s":30,"supply_status":"stale"},
 "local":{"relay_agents":2,"relay_observed":true,"supply_age_s":30,"supply_status":"ok"}}
session_registry={"age_s":0,"by_pool":{"colab":2,"device":0,"kaggle":1,"local":5},"count":8,
 "detail":"event_live=8 stale_sids=0 source=bridge.db","error":null,"status":"ok"}
relay_agents={"age_s":120,"by_pool":null,"count":4,"stale":true,"status":"stale"}
reconcile_age_s=120
PASS: per-pool supply values carry freshness; missing relay pool omitted; reconcile age=oldest source
missing_relay_raw={"detail":"relay 状态文件尚未上报","key":"relay_agents","label":"Relay 执行端",
 "scope":"relay-status.json groups[].agents（执行端注册口径，非会话槽；只做存在性对账，不相加）",
 "status":"no_data","unit":"relay agents"}
PASS: missing relay source is no_data with count omitted; unobserved pool still has no 0
ALL PASS (per-pool relay agents + missing!=0 + freshness)
```

DASH-BYPOOL-VERIFY-DONE
