# MERGE-BRIDGE-BATCH-1903-20261222

MERGE-BRIDGE-BATCH-1903-DONE

- Marker: `MERGE-BRIDGE-BATCH-1903-DONE`
- repo: `bridge`
- 任务分支：`fix/merge-bridge-batch-20261222-1903`
- 隔离目录：`/work/bridge-merge1903`（full clone，非 shallow；未共享 `/work/bridge` checkout）
- 合前 beta 基线（ls-remote 现查）：`224ab12d7dce64407157f4c0127f213502019d91`
- 新 beta 头（beta 仅 push 一次后 ls-remote 实核）：`d40b9539fe4925737b21e3bf217aadc007c5d72f`
- 本报告提交位于任务分支（beta 头之上），不再次推 beta、不合 `main`、不部署。
- `main` 未碰：合前/合后远端 `main` 保持 `2b77471c6ba931d9d832f229a535de2d88468e11`（待部署不动）。

## Gate0 正面核落点

- `hostname` = `373bf9415328`，不等于控制面 `hcss-ecs-47d5`；12 位 hex 主机名未单独作为沙箱证明。
- 租约宿主：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，`BRIDGE_TRACE_ID=59656371`，执行落在该租约宿主。
- `/work` 存在；`/work/bridge` 是 git 仓（`git rev-parse --is-inside-work-tree` = `true`）；`df -h /work` 可用 105G（≥20G）。
- `/work/bridge` 的 `remote.origin.url` 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 显示 `https://github.com/`、`git@github.com:` 均 rewrite 到 `https://code.stickland.top/v1/cred/v1/git/git/github/`。
- 隔离 clone 直接使用 broker URL（`--no-checkout --single-branch --branch beta`，full clone，`is-shallow=false`）；未匿名直连 github.com，凭据仅经 capability broker，未进入日志、报告、提交，未抄录凭据值。
- 全程未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对。

## 载荷支核对与合入结果

合前用 `git ls-remote origin` 逐支核实：`beta=224ab12d…`，五支头与任务给定前缀一致。逐支核 merge-base / 祖先 / 独有提交 / 冒烟节，并用 `git merge-tree --write-tree origin/beta <branch>` 预判冲突；无冲突支按 `git merge --no-ff` 顺序合入任务分支，冲突支点名跳过、不扣押。

| 支 | 远端分支 | ls-remote 头 | merge-base | 头!=beta / 独有提交(vs 224ab12d) | 冲突预判 | 实际结果 |
|---|---|---|---|---|---|---|
| 7905 | `fix/autodeploy-drill-prep-r2-20261222` | `bc0c300c…` 匹配 | `d025e693` | 是 / 2（含基线合并 `5cdc51b0` + 载荷 `bc0c300c`） | `merge-tree` rc=0 | 合入 `09f5cbc7`，PASS |
| 7907 | `fix/dash-collect-enable-r3-20261222` | `ba2b1cf9…` 匹配 | `d025e693` | 是 / 3（含基线合并 `5cdc51b0` + `cddad103` + `ba2b1cf9`） | `merge-tree` rc=0 | 合入 `a79f8dba`，PASS |
| 7895 | `fix/schema-v14-unify-20261222` | `ac4df1d7…` 匹配 | `9e89ae6a` | 是 / 3 | `merge-tree` rc=1，schema 冲突 | **跳过点名**（不扣押，源支保留） |
| 7861 | `fix/trunk-flag-registry-20261222` | `dacc5358…` 匹配 | `7b63ea2e` | 是 / 4 | `merge-tree` rc=1，schema 冲突 | **跳过点名**（不扣押，源支保留） |
| 7922 | `fix/audit-settle1833-20261222` | `404cdcb5…` 匹配 | `d025e693` | 是 / 3（纯审计报告） | `merge-tree` rc=0 | 随批附带合入 `d40b9539`，PASS |

### 冲突跳过点名（不扣押）

- **7895 schema-v14-unify（ac4df1d7）跳过**：与基线 beta 现有 v15/v16/v17/v18（`train_changes` / `branch_events_sla` / `trunk_queue_gate` / `docs_channel`）冲突，符合任务预判。`git merge-tree` rc=1，冲突文件：`internal/bridgedb/branch_events_test.go`、`internal/bridgedb/schema_v13_test.go`、`internal/bridgedb/schema_verify.go`、`internal/bridgedb/store.go`。未合入、未改 schema、源支保留。
- **7861 trunk-flag-registry（dacc5358）跳过**：`git merge-tree` rc=1，冲突文件：`internal/bridgedb/schema.go`、`internal/bridgedb/schema_v13_test.go`、`internal/bridgedb/schema_v9_test.go`、`internal/bridgedb/schema_verify.go`、`internal/bridgedb/store.go`（`cmd/bridge/main.go`、`internal/dash/dash.go` 自动合并通过，但 schema 面冲突阻断整支）。未合入、未改 schema、源支保留。
- 任务明确不在本批的 `7874` / `7925` / `7927` 未触碰、未拉入、未合并。

## 登记面清单（registry / env / schema / 双写与 shadow）

- **registry**：
  - 7907 更新 `docs/lifecycle-registry.md`（新增 env 两项登记、更新 shadow 行、新增 `dash-db-read-disabled` kill-switch 行）；合后 `python3 scripts/validate-lifecycle-registry.py` = `GREEN registry=docs/lifecycle-registry.md rows=107 cap=42 dead-code=7 dual-write=14 kill-switch=22 shadow=14 workaround=8`，rc=0。
  - 7905/7922：无 registry 行改动；7905 演练包未把生产演练状态改成 PASS，registry 状态维持 UNKNOWN。
  - 7895/7861 未合入，无 registry 改动进入 beta。
- **env**：
  - 7907 新增/登记 `BRIDGE_DASH_DB_READ_ENABLE`、`BRIDGE_DASH_DB_READ_DISABLED`（均已进 registry；回滚优先）；复用既有 `BRIDGE_DB_READ` 语义但要求四域显式开关。
  - 7905 只使用/传递既有 `PIPELINE_ENABLED=0`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`，无新增 env；7922 纯报告无 env 改动。
  - 无 env 撞号。
- **schema**：
  - 本批合入的 7905/7907/7922 均无 schema 迁移、无新表、无 schema 版本变更；beta 现有 v15/v16/v17/v18 保持原样。
  - 7895（v14 派生高水位）与 7861（feature flag migration）因与 beta schema 面冲突均跳过点名，未强行解冲突、未写入 schema。
  - 无 schema 撞号/双写进入 beta。
- **双写 / shadow**：
  - 7907 dash 四读域切流默认关（default_off），2026-12-28 前仍在 shadow 窗口，`BRIDGE_DASH_DB_READ_DISABLED=1` 永远优先；未执行生产 enable，只读 shadow 对照仍 `applied=false`，不新增生产 writer/双写。
  - 7905 真演练只写隔离 `$DRILL_ROOT`，不接触生产 DB/docker/pointer；自动认领保持关闭；无生产双写。
  - 7922 纯审计文档，无写面。
  - 明写：**无新增生产 shadow 写面，无新增双写。**

## 整树门与关键测试（合后 beta 头 `d40b9539` 树，确切命令 + rc 原文）

```text
$ cd /work/bridge-merge1903
$ go build ./...
GO_BUILD_RC=0
（无输出）

$ go vet ./...
GO_VET_RC=0
（无输出）

$ python3 scripts/validate-lifecycle-registry.py
VALIDATOR_RC=0
GREEN registry=docs/lifecycle-registry.md rows=107 cap=42 dead-code=7 dual-write=14 kill-switch=22 shadow=14 workaround=8

$ gofmt -l cmd/bridge/dash.go internal/dash/dash.go internal/dash/unified_sources.go \
    internal/dash/db_read_enable.go internal/dash/db_read_enable_test.go \
    internal/dashcollect/collect.go internal/dashcollect/event_payload_test.go
GOFMT_RC=0

$ bash -n scripts/dash-db-read-cutover-status.sh
BASH_SYNTAX_RC=0

$ python3 -m py_compile scripts/autodeploy-drill-r2-20261222.py
PY_COMPILE_RC=0

$ git diff --check
DIFF_CHECK_RC=0

$ go test -p 1 -run 'TestDashDBReadCutover|TestUnifiedDashDomainsNeedExplicitReadSwitch' -v ./internal/dash
=== RUN   TestDashDBReadCutoverDefaultOff
--- PASS: TestDashDBReadCutoverDefaultOff (0.00s)
=== RUN   TestDashDBReadCutoverRequiresShadowWindow
--- PASS: TestDashDBReadCutoverRequiresShadowWindow (0.00s)
=== RUN   TestDashDBReadCutoverEnvAndRollback
--- PASS: TestDashDBReadCutoverEnvAndRollback (0.00s)
=== RUN   TestUnifiedDashDomainsNeedExplicitReadSwitch
--- PASS: TestUnifiedDashDomainsNeedExplicitReadSwitch (0.00s)
PASS
ok  github.com/stickland1101/bridge/internal/dash  0.026s
DASH_TARGET_RC=0

$ go test -p 1 -run 'TestDashCollect|TestUnifiedDash' -v ./cmd/bridge
=== RUN   TestDashCollectOptionsWiring
--- PASS: TestDashCollectOptionsWiring (0.00s)
=== RUN   TestDashCollectWiringCallSiteIsComplete
--- PASS: TestDashCollectWiringCallSiteIsComplete (0.00s)
PASS
ok  github.com/stickland1101/bridge/cmd/bridge  0.020s
CMD_BRIDGE_RC=0

$ go test -p 1 ./internal/dashcollect
ok  github.com/stickland1101/bridge/internal/dashcollect  5.716s
DASHCOLLECT_RC=0
```

## 受影响模块冒烟（真启动/真调用关键路径，确切命令 + 结果原文脱敏 rc）

### 1) 7905 autodeploy drill R2（真 CLI shadow 两班，隔离 root）

隔离目录 `/tmp/merge1903-59656371/drill-root`，只写隔离证据，不碰生产/不部署。

```text
$ cd /work/bridge-merge1903
$ ./scripts/autodeploy-drill-r2-20261222.py --shift both --dry-run --keep \
    --root /tmp/merge1903-59656371/drill-root
DRILL_RC=0
DRILL PASS    gate0.broker   effective_origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
DRILL PASS    refs.b.after   local_beta=224ab12d7dce local_main=2b77471c6ba9 remote_beta=224ab12d7dce remote_main=2b77471c6ba9
DRILL PASS    refs.b.unchanged  main/beta refs unchanged
DRILL_SUMMARY overall=PASS pass=60 fail=0 unknown=0 blocked=0 rc=0 root=/tmp/merge1903-59656371/drill-root
```

说明：首次在仅 fetch `beta` 的隔离 clone 中运行时，脚本检查本地 `refs/remotes/origin/main` 缺失，按自身契约返回 `DRILL_SUMMARY overall=UNKNOWN pass=8 fail=0 unknown=1 blocked=0 rc=2 stopped_at=refs.a.before`（未把 UNKNOWN 当 PASS）；随后仅从 broker fetch `origin/main`（仍为 `2b77471`）重跑即上面 `60/60 PASS rc=0`，未改脚本、未动 main/beta。

辅助真测入口：

```text
$ python3 deploy/test_canary_gate_rollback_dryrun.py
CANARY_TEST_RC=0
Ran 2 tests in 2.760s
OK

$ python3 deploy/test_pipeline_enabled_wiring.py
PIPELINE_WIRING_RC=0
Ran 4 tests in 1.880s
OK
```

### 2) 7907 真二进制 `bridge db collect-dash -once` + 超大事件发布

隔离目录 `/tmp/merge1903-59656371/smoke`，构建本树真实二进制 `/tmp/merge1903-59656371/bridge`；夹具含 60KB reason + 16KB cwd 的 END 事件和 START 事件，真实 SQLite。

```text
$ /tmp/merge1903-59656371/bridge db collect-dash -once -db .../state/bridge.db \
    -backends .../backends.json -leases .../leases.json \
    -colab-lease .../colab.json -kaggle-lease .../kaggle.json \
    -modelscope-lease .../ms.json -modelscope-ai-lease .../msai.json \
    -sessions .../sessions.jsonl -relay-status .../relay-status.json \
    -provider-status-dir .../provider-status -lock-timeout 2s
COLLECT_RC=0
target=/tmp/merge1903-59656371/smoke/state/bridge.db components=2 leases=0 sessions=1 events=2 telemetry=0 skipped=relay:/tmp/merge1903-59656371/smoke/relay-status.json: invalid relay status version, groups, or timestamp

SQLite (mode=ro):
backends 2
leases 0
sessions 1
events 2
source_observations 4
max_event_payload 12665
source_observations_rows: components=2 events=2 leases=0 sessions=1
max_event_payload 12665 payload_valid_json True ident_ok True
```

### 3) 7907 真 `bridge dash` HTTP 启动（默认关 / 回滚优先）与状态脚本

```text
$ /tmp/merge1903-59656371/bridge dash -listen 127.0.0.1:18765 ... -bridge-db .../bridge.db -legacy-sqlite-reads ...
$ curl -fsS --max-time 5 http://127.0.0.1:18765/api/state
DASH_off_CURL_RC=0
db_read_shadow {'applied': False, 'read_only': True, ...}

$ BRIDGE_DASH_DB_READ_ENABLE=1 BRIDGE_DASH_DB_READ_DISABLED=1 /tmp/merge1903-59656371/bridge dash -listen 127.0.0.1:18766 ...
$ curl -fsS --max-time 5 http://127.0.0.1:18766/api/state
DASH_rollback_CURL_RC=0
  DB 读切流: false (rollback_disabled)
db_read_shadow {'applied': False, 'read_only': True, ...}

$ bash scripts/dash-db-read-cutover-status.sh
state=default_off date=2026-12-22 enable=0 disabled=0
STATUS_DEFAULT_RC=0

$ bash scripts/dash-db-read-cutover-status.sh --require-enabled
STATUS_REQUIRE_DEFAULT_RC=1

$ BRIDGE_DASH_DB_READ_ENABLE=1 BRIDGE_DASH_DB_READ_DISABLED=1 bash scripts/dash-db-read-cutover-status.sh
state=rollback_disabled date=2026-12-22 enable=1 disabled=1
STATUS_ROLLBACK_RC=0

$ BRIDGE_DASH_DB_READ_ENABLE=1 DASH_DB_READ_NOW_DATE=2026-12-29 bash scripts/dash-db-read-cutover-status.sh --require-enabled
state=enabled date=2026-12-29 enable=1 disabled=0
STATUS_ENABLED_RC=0
```

### 4) 7922 纯审计报告支

`docs/investigations/20261222/audit-settle1833-20261222.md` 为纯报告文档，无产品代码、无 CLI 路径变更，按任务“纯报告注明无冒烟”；已随整树 build/vet 与报告文档检查通过，不虚构产品冒烟。

### 5) 跳过支 7895 / 7861

因 schema 冲突未合入 beta，未在本批做合后冒烟；源支保留原头、不删除。其各自报告冒烟节已核，待 rebase 后再按新基线验证。

## beta 推送、源支删除与边界

```text
$ git ls-remote origin refs/heads/beta
224ab12d7dce64407157f4c0127f213502019d91  refs/heads/beta

$ git push origin HEAD:refs/heads/beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   224ab12d..d40b9539  HEAD -> beta
BETA_PUSH_RC=0

$ git ls-remote origin refs/heads/beta
d40b9539fe4925737b21e3bf217aadc007c5d72f  refs/heads/beta
```

- beta 仅推送一次；推后自核 `d40b9539… != 224ab12d…`，且 `d40b9539` 为任务分支报告提交的直接父提交；报告提交只推任务分支，不再推 beta。
- 源支删除尝试（只针对已合入三支，逐个 `git push origin --delete <branch>`）：

```text
=== DELETE fix/autodeploy-drill-prep-r2-20261222 ===
 - [deleted] fix/autodeploy-drill-prep-r2-20261222
DELETE_RC=0

=== DELETE fix/dash-collect-enable-r3-20261222 ===
 - [deleted] fix/dash-collect-enable-r3-20261222
DELETE_RC=0

=== DELETE fix/audit-settle1833-20261222 ===
 - [deleted] fix/audit-settle1833-20261222
DELETE_RC=0
```

- 删后 `git ls-remote --heads origin` 检查：三支均已删除；跳过支 `fix/schema-v14-unify-20261222@ac4df1d7`、`fix/trunk-flag-registry-20261222@dacc5358` 仍在原头保留。未遇 403；无 403 清单项。
- 未推/未合 `main`；未部署、未重启、未改生产配置；未删除任何未确认分支。

## 新问题节

1. **7861 trunk-flag-registry 的 schema 冲突超出预判点名面**：任务预判了 7895 与 beta v15/16/17 的 schema 冲突，但 `git merge-tree origin/beta origin/fix/trunk-flag-registry-20261222` 也返回 rc=1，冲突在 `internal/bridgedb/schema.go`、`schema_verify.go`、`store.go`、`schema_v9_test.go`、`schema_v13_test.go`（该支自带 feature flag migration，与 beta v15/v16/v17/v18 高水位及验证器面重叠）。影响：7861 代码 4 支本批不能直接合入；建议 executor 在 schema 统一/高水位稳定后让 7861 rebase 到新 beta 并重跑 merge-tree 与真 CLI 冒烟。已在本批 mid milestone lane_notify 上报，按冲突跳过规则不扣押本批。
2. 其余无新问题；无把 UNKNOWN 冒充 PASS（首次 7905 隔离 clone 缺本地 origin/main 得 UNKNOWN，已如实记录并补 fetch 后真跑 PASS）。
