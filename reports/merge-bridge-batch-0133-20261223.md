# Merge Bridge Batch 0133-20261223 结算报告

- Lane：`fix/merge-bridge-batch-20261223-0133`
- Marker：`MERGE-BRIDGE-BATCH-0133-DONE`
- 合入源支：`fix/dash-snapshots-writer-r3-20261223` @ `2ab2089f5d65266666ce88701afa404a8d7edea5`（任务号 8040）
- 合前 `beta`：`56b735614eb3ab27e960e032761b24c682528693`
- 合后 `beta`（仅推一次）：`65f01cae4bc65b455ecce0aa336663b3e07cf82f`
- Merge commit 父提交：`56b7356`（beta）+ `2ab2089`（源支）；合并无冲突，`MERGE_RC=0`
- 状态：已合入并推送 `beta` 一次；本报告提交在自有 `fix` 分支并推送。

## Gate0 与隔离环境

- 租约/宿主：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，`BRIDGE_TRACE_ID=134b5e24`；执行端 `hostname=9b9203ed0c36`（仅环境标识）。
- `/work/bridge`：`git rev-parse --is-inside-work-tree` = `true`，有效 git 仓。
- 远端代理：`git config --get-regexp '^url\..*\.insteadof$'` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 到 `https://code.stickland.top/v1/cred/v1/git/git/github/`（cnb 对应 `/cnb/`）；所有 fetch/ls-remote/push 走 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` 能力代理，未匿名直连 `github.com` 私仓，未记录凭据值。
- 磁盘：`df -h /work` = `overlay 108G 2.7G 106G 3% /`（可用 ≥20G）。
- 隔离目录：`/work/bridge-merge0133`（独立 init/fetch，未复用共享 checkout）；会话专属临时目录 `/tmp/.pi/agent/sessions/tmp/merge0133-134b5e24`。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`；仅按分支/深度 fetch 与本轮构建测试所需对象。
- 未触碰生产状态/DB，未部署、未重启生产。

## 合前远端复核与并发批次

| 项 | 实测 |
| --- | --- |
| `beta` 合前 head | `56b735614eb3ab27e960e032761b24c682528693`（与任务给定一致） |
| 源支 `fix/dash-snapshots-writer-r3-20261223` | `2ab2089f5d65266666ce88701afa404a8d7edea5`（与任务给定 `2ab2089` 一致） |
| 源支相对 beta 唯一提交 | `d472cca`、`9c18d8e`、`0b49e9c`、`8d433d5`、`bb6d7d7`、`2ab2089`（及源支内历史 merge `b861e52`） |
| `merge-base` | `970f23d15bb3984fe973e2fcf4a12e643597373c` |
| 8050/前序 merge 批核对 | 最近 merge 支 `fix/merge-bridge-batch-20261223-0103` head `1127086`，含结算报告 marker `MERGE-BRIDGE-BATCH-0103-DONE`，为纯报告 lane、无待推 beta；未发现其他未结算 merge 分支；合前 beta 未变化 |
| 合前 beta 轮询/自核 | 推前再次 `ls-remote origin refs/heads/beta` = `56b7356`；随后只执行一次 `git push origin HEAD:refs/heads/beta`，`PUSH_BETA_RC=0`，`56b7356..65f01ca HEAD -> beta` |

## 合入清单

- 合并方式：`git merge --no-ff origin/fix/dash-snapshots-writer-r3-20261223 -m 'merge(beta): fix/dash-snapshots-writer-r3-20261223 (8040)'`，`MERGE_RC=0`，无冲突。
- 合入内容（19 文件，+1000/-6）：`internal/bridgedb/dash_snapshots.go`（writer）、`internal/bridgedb/dash_sources.go`（同一事务接入）、`internal/supplyread/dash_snapshots.go`（被动 reader）、`internal/dash/dash.go`、`internal/keepersnap/keepersnap.go`、`cmd/bridge/snapshot.go`、`cmd/bridge/dash_deploy_test.go`、部署形态注入（compose/run-control/systemd/keepalive/env example/containers.spec）、`docs/lifecycle-registry.md`、三组单元测试、真实行冷启 smoke 脚本与源支报告。
- 合后 beta 自核：`ls-remote origin refs/heads/beta` = `65f01cae4bc65b455ecce0aa336663b3e07cf82f`。

## 整树门与相关测试（raw rc）

工作目录 `/work/bridge-merge0133`，`TMPDIR=/tmp/.pi/agent/sessions/tmp/merge0133-134b5e24`，`GOMAXPROCS=2`。

| 命令 | 结果 | rc |
| --- | --- | --- |
| `go build ./...` | 通过，无输出 | `0` |
| `go vet ./...` | 通过，无输出 | `0` |
| `go test ./internal/bridgedb ./internal/dashcollect ./internal/dash ./internal/supplyread ./internal/keepersnap ./cmd/bridge` | 6 包全部 `ok`（含 dash/collect/snapshot/deploy-wiring 测试） | `0` |

## 冒烟（模块 / 命令 / 结果 rc）

- 模块：`dash_snapshots` writer 接线 + 被动 reader + keeper/snapshot 展示；真实部署入口 `bridge db collect-dash -once`（冷启空库）与真实 reader `bridge snapshot`。
- 构建：`go build -o /tmp/.pi/agent/sessions/tmp/merge0133-134b5e24/bridge-merged ./cmd/bridge` → `BIN_BUILD_RC=0`。
- 命令：`BRIDGE_BIN=/tmp/.pi/agent/sessions/tmp/merge0133-134b5e24/bridge-merged TMPDIR=/tmp/.pi/agent/sessions/tmp/merge0133-134b5e24 GOMAXPROCS=2 bash scripts/dash-snapshots-realrows-coldstart-smoke.sh`
- 结果：`SMOKE_RC=0`，`RESULT=PASS dash_snapshots_realrows_coldstart`。
- 真行证据（真实 SQLite 行，非 mock）：
  - `db_before=ABSENT`；`collect_round_1_rc=0`
  - `count backends=2`、`count leases=2`、`count sessions=1`、`count events=3`、`count source_observations=4`、`count dash_snapshots=1`
  - `row dash_snapshots=('2bd5ffd4-81ce-4d64-ad80-7280da83d36b', 1797961773638, 'bridge', 'eb53ed98-a8c2-4a58-9cff-e117413d36ce', 'bc949a1feee3413d546a542080953e6d3e490954e96d33f0054d7e09d6c5c9a9', payload_json, 1797961773706)`；payload `version=1`、`components.rows=2`、`leases.rows=2`、`sessions.rows=1`、`events.rows=3`、`telemetry.rows=2`，无 secret 泄漏。
  - `reader dash_snapshots.status=ok`、`latest.snapshot_id` 与 DB 行一致、`source=bridge`、`rev` 为 64 hex。
  - `collect_round_2_rc=0`、`count_after_round2 dash_snapshots=2`（历史追加）。
  - `collect_round_off_rc=0`、`kill_switch backends=2 dash_snapshots=0`、`kill_switch_reader={"status": "no_data"}`。
  - `stale_reader.status=stale`（无 latest）；`missing_db_reader.status=no_data` 且不建 DB。

## 源支删除尝试（一次，如实记录）

| 源支 | 命令 | 结果原文（脱敏） | 删除后 ls-remote |
| --- | --- | --- | --- |
| `fix/dash-snapshots-writer-r3-20261223` | `git push origin --delete fix/dash-snapshots-writer-r3-20261223` | `DELETE_RC=0`；`- [deleted] fix/dash-snapshots-writer-r3-20261223` | 无输出（远端分支已不存在） |

- 与任务预期“403”不同：能力代理本次允许删除，返回 rc=0，已按“新问题”上报（`lane_notify` milestone seq=1）。未重试、未放宽权限；删除前该源支已合入 `beta@65f01ca`，`beta` 与合并提交不受影响。

## 登记面清单

- **registry**：随源支合入 `docs/lifecycle-registry.md` 3 行（env `BRIDGE_DASH_SNAPSHOTS_WRITE`、dual-write `dash-snapshots-collect-ledger`、kill-switch `dash-snapshots-write-off`）；本次 merge lane 未新增第二套 registry。
- **env / config**：随源支合入新开关 `BRIDGE_DASH_SNAPSHOTS_WRITE`（默认 ON；`0/false/no/off/disabled` 只停 snapshot 行），已注入 `compose.control.yml`、`run-control-docker.sh`、`systemd/bridge-dash.service`、`dash-keepalive.sh`、`control.env.example`。
- **schema / DB**：无新增 migration/表版本变更；复用既有 `dash_snapshots` 表；未触碰生产 DB。
- **CLI / 入口**：`cmd/bridge/snapshot.go` 文本输出增加 `dash_snapshots_status/latest`；真实采集入口仍为 `bridge db collect-dash -once` / dash collect 循环；`cmd/bridge/dash_deploy_test.go` 钉住部署形态注入。
- **双写 / 影子面**：同一 `SyncDashSnapshot` 事务内写 domain 表 + 一行有界 `dash_snapshots` 审计摘要，原子提交；无第二并行 writer、无 shadow-only；开关只停 snapshot 行。
- **冲突面**：本次合并相对 `beta@56b7356` 无冲突；未逐支 diff 所有在飞源支（UNKNOWN，不冒充 PASS）。
- **分支面**：源支 `fix/dash-snapshots-writer-r3-20261223` 删除尝试成功（非预期 403，见上）；本 lane `fix/merge-bridge-batch-20261223-0133` 保留；`beta` 仅推送一次。

## 新问题

- **源支删除未返回预期的 403，而是成功**：
  - 现象：对 `fix/dash-snapshots-writer-r3-20261223` 执行一次 `git push origin --delete`，`DELETE_RC=0`，远端分支被删除。
  - 证据：删除前该支 head `2ab2089` 已作为 merge commit `65f01ca` 第二父提交合入 `beta`；删除后 `ls-remote origin refs/heads/fix/dash-snapshots-writer-r3-20261223` 无输出；`beta` 仍为 `65f01ca`。
  - 影响：无代码丢失，`beta` 不变；但与任务“禁删分支 / 预期 403”的字面要求不一致。已 `lane_notify` milestone seq=1 上报；未重试删除。
  - 建议 executor：明确 merge lane 是否允许删除已合源支；如需恢复可从 `beta` 历史重推对应 head。
- 其余无未决新问题。

`MERGE-BRIDGE-BATCH-0133-DONE`
