# Relay supply R5：stale checkpoint 的前置拆小与 hold 锚点（2026-12-23）

- Lane：`fix/relay-supply-r5-20261223`
- Marker：`RELAY-SUPPLY-R5-DONE`
- Repo：`bridge`；基线 `origin/main` @ `493e724`
- 隔离目录：`/work/bridge-relayr5`；会话专属临时目录
  `/tmp/relay-supply-r5-65a7de31`（未用共享 checkout 写入）
- 代码 checkpoint：`2edb3b6`（`fix(supply): anchor stale-alert hold to the latest checkpoint`）
- 状态：**已结算待合**（merge 后才算完成；本 lane 未合 main/beta、未部署）

## 1. Gate0（正面条件）

| 条件 | 实测 | 结论 |
| --- | --- | --- |
| 落租约宿主 | `hostname=85b9a96b6098`；`workspace_info` control_host=`hcss-ecs-47d5`，path_map `/home/collin -> /work` | 通过（12 位 hex 只作一项，不单独证明沙箱） |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` → `true` | 通过 |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 覆盖 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` | 通过 |
| `df >= 20G` | `df -h /work` → overlay 108G，可用 104G | 通过 |
| 隔离目录 | 从 broker depth-1 clone 到 `/work/bridge-relayr5`，唯一 lane 目录 | 通过 |
| 会话专属 /tmp | `/tmp/relay-supply-r5-65a7de31`（`TMPDIR`） | 通过 |
| 凭据 | capability broker 下发；日志/报告/提交不含 token | 通过 |

`/work/bridge` 只用于读 remote、`insteadOf`、schema 与历史报告证据；写入全部在隔离 clone。

## 2. 本路范围：只做一个切面

只做 **colab 补台水位（supply watermark）里的 stale checkpoint 前置**：

- 这里的 checkpoint 指 `pool_watermark` 的上一采样点。`watermark_stale` 是唯一
  看“上一采样点”而不是当前样本的规则。
- “前置拆小”是把原来一个 70 行的 `evaluateSupplyStaleTx` 拆成：
  `supplyStaleCheckpoint`（上一采样点 + open 告警）、`stale`、`holdAnchorMS`、
  `holdActive` 四个判定，以及 `observeStaleTx` / `holdTx` / `closeTx` 三个写动作。
- 同一切面里修一个真实边界：hold 原来从 `opened_at_ms` 起算。长故障中只要还有
  样本，`opened_at_ms` 会远早于恢复时刻，恢复后的第一个健康轮就直接 close，
  与注释承诺的“恢复后仍保留 `StaleHoldMS` 供 keeper 轮询”不一致。
- 现在 hold 锚定到最近一次 stale checkpoint（`max(opened_at_ms, last_seen_at_ms)`），
  且 hold 期间不再推进 `last_seen_at_ms`，避免每个恢复轮都把窗口往后滑。

未改阈值默认值、未改 `SampleMaxGapMS` / `RelayMaxAgeMS`、未改低水位规则、
未改 `relay_agents` 采样口径、未改 schema。

## 3. 先失败夹具（fail-first）

新增 `TestSupplyStaleHoldAnchoredToLatestCheckpoint`：open 于 +16m，+2h 仍有
stale 样本（更新 checkpoint），+2h1m 恢复。旧实现按 `opened_at_ms` 判断，
hold=2m 已过期，恢复轮直接 close：

```text
--- FAIL: TestSupplyStaleHoldAnchoredToLatestCheckpoint (0.33s)
    supply_watermark_test.go:294: first recovery poll must hold, transitions=[{53f60795-50f9-4ce7-b722-78c583396408 watermark_stale:supply watermark_stale supply closed SUPPLY-watermark_stale-supply-CLOSED recovered: supply watermark stale: last sample 1h44m0s old > 15m0s (observed_at_ms=1797768960000) 1797775260000}] err=<nil>
FAIL
FAIL	github.com/stickland1101/bridge/internal/bridgedb	0.354s
FAIL
rc=1
```

修复后同一夹具覆盖三次恢复轮：第一、二轮保持 open 且 checkpoint 不前进，
第三轮（距最近 stale checkpoint 超过 hold）才 close。

## 4. 测试（相关面）

```text
$ TMPDIR=/tmp/relay-supply-r5-65a7de31 go test ./internal/bridgedb \
    -run 'TestSupplyStale' -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  1.774s
rc=0

$ TMPDIR=/tmp/relay-supply-r5-65a7de31 go build ./...
rc=0

$ TMPDIR=/tmp/relay-supply-r5-65a7de31 go vet ./...
rc=0

$ TMPDIR=/tmp/relay-supply-r5-65a7de31 go test \
    ./internal/bridgedb ./internal/dashcollect ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb   10.348s
ok  github.com/stickland1101/bridge/internal/dashcollect 4.578s
ok  github.com/stickland1101/bridge/cmd/bridge          66.214s
rc=0
```

说明：更早一次同命令组合跑出现过一次 `internal/dashcollect` 的
`TestCollectOnceConcurrentCollectsBothSucceed` 失败（见“新问题”），单测重跑与
整包重跑均通过；不以一次通过掩盖该 flake。

## 5. 冒烟节

- **模块/路径**：`internal/bridgedb/supply_watermark.go` 的 stale checkpoint 状态机，
  经真实 CLI `bridge db collect-dash -once`（真实临时 DB、真实 relay-status 文件）
  和只读 `bridge db supply -json` 驱动，不是只跑 unit/build。
- **确切命令**：

```bash
TMPDIR=/tmp/relay-supply-r5-65a7de31 \
  bash scripts/acceptance/relay-supply-r5-20261223/smoke.sh
```

- **结果原文（脱敏；无 token/凭据），rc=0**：

```text
== build ==
build_rc=0
== seed a round, then backdate it by 2h ==
backdate_rc=0
== resume after the gap: stale alert opens ==
stale_open_rc=0 last_seen_at_ms=1797982464281
== simulate a long outage with a fresh stale checkpoint ==
anchor_backdated_rc=0
== first recovery poll must hold, not close ==
stale_open_rc=0 last_seen_at_ms=1797982454418
== second recovery poll must not slide the anchor ==
stale_open_rc=0 last_seen_at_ms=1797982454418
== hold expiry closes the alert ==
stale_closed_rc=0 open_alerts=[]
SMOKE_RC=0
rc=0
```

冒烟覆盖：真实采集落库 → 回拨 2h 触发 stale 告警 → 人为构造“长故障但最近仍有
stale checkpoint” → 恢复首轮保持 open、次轮 checkpoint 仍不前进 → hold 到期后
close。`last_seen_at_ms` 是夹具值，不是生产时间。

## 6. 登记面清单

| 面 | 结果 |
| --- | --- |
| registry | **无**。没有新增 provider/account/port/pool/zone、CLI 子命令或 lifecycle registry 条目。 |
| env | **无**。没有新增/修改环境变量；冒烟只复用既有 `BRIDGE_SUPPLY_STALE_HOLD_MS` 缩短 hold。 |
| 双写面 | **无**。`supply_alerts` 仍只由 `RecordSupplyWatermark` 一个事务写；hold 只更新 `updated_at_ms`，没有第二个持久化点。 |
| 冲突面 | **无新增**。不写 account map、proxy control、`relay-status.json`；只触达 `watermark_stale:supply` 这一行。 |
| schema | **不变**。无新表/新列/迁移；`supply_alerts` 仍是 v9 定义。语义变化仅是 hold 期间不推进 `last_seen_at_ms`。 |

## 7. 新问题

1. **dashcollect 并发采集测试有一次 flake（未归因本 lane）**：
   `TestCollectOnceConcurrentCollectsBothSucceed` 报
   `resolve sqlite writer path .../001/bridge.db: no such file or directory`。
   证据：同一次组合跑失败，随后单测与整包重跑均通过。影响：CI 噪声，可能掩盖
   真实回归。建议：单独排查 writer path 的临时文件/rename 与并发 open 的竞态。
2. **无中间样本的长故障仍可能立即 close**：若故障期间完全没有采样，
   `last_seen_at_ms` 仍是 open 时的值，恢复首轮仍可能直接 close。彻底修复需要
   recovery 标记（schema）或独立评估时钟；本 lane 不扩 schema，故保留为欠账。
3. **生产值 UNKNOWN**：生产 `relay_agents` 台数、实际 hold 配置与告警投递不在本
   执行端可见，不伪造 PASS。

## 8. 全流程节

- **资源**：`/work/bridge-relayr5` 隔离 clone、`/tmp/relay-supply-r5-65a7de31`、
  broker remote；未碰生产目录、`main`/`beta`、docker、生产数据库。
- **缺失怎么办**：checkout 缺失→按 broker + `insteadOf` 配方 depth-1 重建；
  DB 不存在→冒烟先真实采集建库；stale 告警不存在→本轮打开；hold 未到期→只
  heartbeat，不 close。
- **欠账（PLAN）**：① 修 dashcollect 并发 writer-path flake；② 若要覆盖“无中间
  样本”的 hold，需带 recovery 标记的 schema 变更或独立时钟；③ 合并后用生产
  `bridge db supply -max-age` 与 keeper 告警投递做 30min 验收。

## 9. 结算

- Base：`origin/main` @ `493e724`。
- 代码 checkpoint：`2edb3b6`；只推 `fix/relay-supply-r5-20261223`。
- 未直推 main/beta；未删分支；未做部署/重启。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`；未整读大文件或 reports。
- 推送后 `ls-remote --heads origin fix/relay-supply-r5-20261223` 自核；最终 head 见
  lane_notify done 的 commit 字段。
- **已结算待合**：需要 keeper 合并后才算完成。

RELAY-SUPPLY-R5-DONE
