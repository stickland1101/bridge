# MERGE-BRIDGE-BATCH-1248-DONE

- lane: `fix/merge-bridge-batch-20261222-1248`
- repo: `bridge` (`stickland1101/bridge.git`)
- trace: `0316744f`
- marker: `MERGE-BRIDGE-BATCH-1248-DONE`
- date: 2026-12-22 UTC
- isolated worktree (used for final gates/smokes after shared-checkout interference): `/work/bridge-merge-batch-1248-cec4` @ `cec4f8de24b6230154a155206e754dbb1725b6db`
- beta baseline: `5b00853fdad984a7f59050650d58a02a8170c3cb`
- main/deployed baseline (unchanged): `0de6d2bce5f1d8269c5f0a3917db0638d08abcbc` (`sha-0de6d2b`)

## 1. Gate0 正面落点

| 检查 | 结果 | 判定 |
|---|---|---|
| hostname 非控制面 `hcss-ecs-47d5` | `hostname=33407aeafef5`（12 位 hex 不单独作为沙箱证明） | PASS |
| `/work` 存在且目标仓是 git 仓 | `/work` 存在；`/work/bridge` 是 git work tree | PASS |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；全局 `insteadOf` 含 GitHub https/ssh 与 cnb https/ssh 四条 rewrite | PASS |
| df 充足 | `df -h /work`：overlay 108G，Avail 107G（2%） | PASS |
| 凭据 | 仅走 capability broker / credential helper；未读取、复制或记录凭据值 | PASS |

结论：Gate0 PASS，未触发 BLOCKED/零写停。未匿名直连 github.com 私仓；未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对。

## 2. 合前核验（fetch + 祖先 + merge-tree 冲突预判）

按任务书只 fetch 指定 refs；5 个载荷支均存在：

| 任务号 | 源支 | head | 与 beta 祖先关系 | merge-tree 预判 | 处置 |
|---|---|---|---|---|---|
| 7801 | `fix/sched-dynamic-null-20261222` | `7e22db70947a` | 非祖先；merge-base `9b9a9b967326` | rc=0（tree `c7274578`） | 正常 merge |
| 7805 | `fix/lane-snapshot-display-20261222` | `65e40c0580fa` | 非祖先；merge-base `9b9a9b967326` | rc=0（tree `a27752e9`） | 正常 merge |
| 7806 | `fix/train-changes-wiring-20261222` | `9fa89cd243e0` | 非祖先；merge-base `616fa1cae511` | rc=1：`docs/lifecycle-registry.md` 冲突 | 解决后 merge |
| 7808 | `fix/collect-cron-ensure-wire-20261222` | `a56b8a77c812` | 非祖先；merge-base `5b00853fdad9` | rc=0（tree `05139ca3`） | 正常 merge |
| 7807 | `fix/audit-train1230-20261222` | `7b0a83ea9e09` | 非祖先；merge-base `5b00853fdad9` | rc=0（tree `67334651`） | 已结算（见下），随批附带合入 |

7807 结算判定：branch 含最终提交 `7b0a83ea audit: train1230 independent spot-check settlement (AUDIT-TRAIN1230-DONE)`，报告末 marker `AUDIT-TRAIN1230-DONE`，故为**已结算**，随批附带合入；仅新增 `reports/audit-train1230-20261222.md`（+212，纯报告、无代码变化）→ no-smoke。

7806 冲突语义：`docs/lifecycle-registry.md` 中 `disk-retention-dryrun-owner` 行同时被 7806 与 beta 已有 1230 修复修改；按要求取 **beta/1230 的完整行**（hard expiry 2026-12-28、3d review=2026-12-24、7783/7796 evidence）。同时保留 7806 的：
- `reconciler-owner-shadow-tick` 行补明 `changes 1:1 lane, trains.change_id -> changes.change_id, pipeline_events append-only history; no separate train_changes table`；
- `docs/bridge-unified-db-design.md` 的 pipeline 表设计真相；
- `internal/bridgedb/pipeline_test.go` 的 `TestPipelineSchemaHasNoSeparateTrainChangesTable`；
- `reports/train-changes-wiring-20261222.md`。

冲突解决后 `docs/lifecycle-registry.md` 无冲突标记；7806 结论按仓内设计真相落盘：**无独立 `train_changes` 表**，`changes` / `trains` / `pipeline_events` 三表与 `trains.change_id` 关系为设计真相。

## 3. 合并与 beta 推送（一次）

分支 `fix/merge-bridge-batch-20261222-1248` 从 `origin/beta` (`5b00853f`) 创建，依次 merge：

| merge commit | 载荷 |
|---|---|
| `d03875d3` | `origin/fix/sched-dynamic-null-20261222` (7801) |
| `ea7651d7` | `origin/fix/lane-snapshot-display-20261222` (7805) |
| `72b132dc` | `origin/fix/train-changes-wiring-20261222` (7806，registry 冲突取 beta 行) |
| `a4eca8a2` | `origin/fix/collect-cron-ensure-wire-20261222` (7808) |
| `cec4f8de` | `origin/fix/audit-train1230-20261222` (7807，已结算纯报告) |

合后 `git diff --stat 5b00853fdad9..cec4f8de`：17 文件，+1248/-38（含 4 个载荷报告 + 7807 审计报告）。

push 前核验：5 个源支 tip 均为 `HEAD` 祖先（全部 `ancestor=YES`）；`docs/lifecycle-registry.md` 无冲突标记。push 前再次 `ls-remote`：`beta` 仍为 `5b00853f`（`LSREMOTE_PRE_RC=0`）。

只 push beta 一次：

```text
$ git push origin HEAD:refs/heads/beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   5b00853f..cec4f8de  HEAD -> beta
PUSH_BETA_RC=0
```

post-push `ls-remote`（`LSREMOTE_POST_RC=0`）：

```text
cec4f8de24b6230154a155206e754dbb1725b6db	refs/heads/beta
0de6d2bce5f1d8269c5f0a3917db0638d08abcbc	refs/heads/main
```

- **新 beta 头：`cec4f8de24b6230154a155206e754dbb1725b6db`**
- beta：`5b00853f` → `cec4f8de`
- **403：无**（push rc=0）
- 未 push `main`，未部署；`main` 保持 `0de6d2b`。

## 4. 源支删除尝试

beta 推送后逐支尝试一次，不重试；5/5 rc=0，**403 清单为空**：

| 源支 | 命令 | rc | 结果原文 |
|---|---|---|---|
| `fix/sched-dynamic-null-20261222` | `git push origin --delete fix/sched-dynamic-null-20261222` | 0 | ` - [deleted]           fix/sched-dynamic-null-20261222` |
| `fix/lane-snapshot-display-20261222` | `git push origin --delete fix/lane-snapshot-display-20261222` | 0 | ` - [deleted]           fix/lane-snapshot-display-20261222` |
| `fix/train-changes-wiring-20261222` | `git push origin --delete fix/train-changes-wiring-20261222` | 0 | ` - [deleted]           fix/train-changes-wiring-20261222` |
| `fix/collect-cron-ensure-wire-20261222` | `git push origin --delete fix/collect-cron-ensure-wire-20261222` | 0 | ` - [deleted]           fix/collect-cron-ensure-wire-20261222` |
| `fix/audit-train1230-20261222` | `git push origin --delete fix/audit-train1230-20261222` | 0 | ` - [deleted]           fix/audit-train1230-20261222` |

事后 `ls-remote` 上述 5 refs：0 行（`LSREMOTE_DEL_RC=0`）。

## 5. 整树门 + validator（合后在隔离 worktree `cec4f8de` 重跑）

全部命令在 `/work/bridge-merge-batch-1248-cec4`（HEAD=`cec4f8de`）执行：

```text
GO_BUILD_RC=0
GO_VET_RC=0
REGISTRY_RC=0
GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8
GO_TEST_MODULES_RC=0
ok  	github.com/stickland1101/bridge/internal/sched	4.953s
ok  	github.com/stickland1101/bridge/internal/bridgedb	8.761s
ok  	github.com/stickland1101/bridge/internal/lanequeue	21.973s
ok  	github.com/stickland1101/bridge/internal/lanelledger	2.646s
CRON_TEST_RC=0
...........
----------------------------------------------------------------------
Ran 11 tests in 0.758s

OK
COMPOSE_SYNTAX_RC=0
DOCKER_SYNTAX_RC=0
```

确切命令：

```bash
cd /work/bridge-merge-batch-1248-cec4
go build ./...
go vet ./...
python3 scripts/validate-lifecycle-registry.py
go test ./internal/sched ./internal/bridgedb ./internal/lanequeue ./internal/lanelledger -count=1
python3 deploy/test_collect_dash_cron_install.py
bash -n deploy/docker/run-control-compose.sh
bash -n deploy/docker/run-control-docker.sh
```

## 6. 受影响模块冒烟（合后树 `cec4f8de`，真实二进制 / 真实进程 / 真实 DB）

二进制：`go build -o /tmp/mb1248-smoke2.JUSx5r/bridge ./cmd/bridge` → `BUILD_BIN_RC=0`。

### 6.1 collect ensure dry-run（7808）

```bash
T=$(mktemp -d /tmp/mb1248-cron2.XXXXXX)
bash deploy/collect-dash-cron/install.sh --ensure --dry-run \
  --cron-dir "$T/cron.d" --log "$T/state/collect-dash.cron.log"
```

结果原文（`COLLECT_ENSURE_DRYRUN_RC=0`）：

```text
[dry-run] would create: /tmp/mb1248-cron2.c75Qd8/cron.d/bridge-collect-dash
cron_target_exists=no
```

### 6.2 owner 冷启真行 + pipeline 真行（7806/7805 共同底座）

```bash
BRIDGE_BIN=/tmp/mb1248-smoke2.JUSx5r/bridge \
  bash scripts/pipeline-tables-realrows-coldstart-smoke.sh
```

`OWNER_COLDSTART_SMOKE_RC=0`，结果节选原文：

```text
fixture_work=/tmp/.pi/agent/sessions/tmp/pipeline-tables-realrows.7ibfkq
db_before=ABSENT
owner_round1_rc=0
round1_count_lanes=1
round1_count_lane_events=1
round1_count_dynconc_ticks=1
round1_count_dynconc_state=1
round1_count_dynconc_metrics=4
round1_count_lane_queue=1
round1_count_lane_bindings=1
round1_count_changes=1
round1_count_trains=1
round1_count_pipeline_events=2
round1_row_changes=('lane-pipeline-realrows-20261222', '', 'fix/pipeline-smoke-20261222', 'lane-pipeline-realrows-20261222', '0123456789abcdef0123456789abcdef01234567', 'PIPELINE-SMOKE-DONE', 'running', 'reconciler-owner', 1797916015585, 1797916015588)
round1_row_trains=('train:lane-pipeline-realrows-20261222', 'lane-pipeline-realrows-20261222', '', 'fix/pipeline-smoke-20261222', 'lane-pipeline-realrows-20261222', '0123456789abcdef0123456789abcdef01234567', 'PIPELINE-SMOKE-DONE', 'running', 'observed', 'reconciler-owner')
owner_round2_rc=0
round2_count_pipeline_events=4
owner_round3_rc=0
round3_count_pipeline_events=4
owner_round4_rc=0
round4_count_pipeline_events=4
read_status_counts={'changes': 1, 'dynconc_metrics': 16, 'dynconc_state': 1, 'dynconc_ticks': 4, 'lane_bindings': 1, 'lane_events': 1, 'lane_queue': 1, 'lanes': 1, 'pipeline_events': 4, 'trains': 1}
healthcheck_rc=0
escape_rc=0
escape_count_lanes=1
escape_count_lane_queue=1
escape_count_lane_bindings=1
escape_count_changes=0
escape_count_trains=0
escape_count_pipeline_events=0
escape_switch=PASS
escape_healthcheck_rc=0
RESULT=PASS pipeline_tables_realrows_coldstart
```

### 6.3 laneq list + db health（7805，真实 DB 同时含真实 ticket 与 synthetic snapshot）

在 owner 冷启冒烟产生的真实 DB 副本中注入一条原始 `lane_queue` synthetic 投影行 `lane-snapshot:lane-smoke-injected`（原始表两行均存在），再跑真实二进制：

```text
raw_tickets=[('disp-pipeline-realrows-20261222', 'disp-pipeline-realrows-20261222', 'dispatched', 'legacy_mirror'), ('lane-snapshot:lane-smoke-injected', 'lane-snapshot:lane-smoke-injected', 'queued', 'legacy_mirror')]
inject_rc=0

$ BRIDGE_DB_READ=lane_queue /tmp/mb1248-smoke2.JUSx5r/bridge \
  laneq list -unified-db /tmp/mb1248-smoke2.JUSx5r/laneq-fixture/bridge.db \
  -db /tmp/mb1248-smoke2.JUSx5r/laneq-fixture/legacy-missing.db -json
LANEQ_LIST_RC=0
# stats: total=1 queued=0 dispatched=1 depth=0
# tickets: ["disp-pipeline-realrows-20261222"]   # synthetic snapshot 未进入 ticket 视图

$ /tmp/mb1248-smoke2.JUSx5r/bridge db health \
  -db /tmp/mb1248-smoke2.JUSx5r/laneq-fixture/bridge.db -json
DB_HEALTH_RC=0
# health.status=ok schema_version=14
# stats.lane_queue: total=1 queued=0 dispatched=1 depth=0
```

判定：合成投影仍在原始表可诊断，但 `laneq list` 与 `db health` 均排除它，不计入 depth。

### 6.4 其他载荷

- 7801 `internal/sched`：`go test ./internal/sched` 通过（含 dynamic JSON 无 null 回归测试）。
- 7806 `internal/bridgedb`：`go test ./internal/bridgedb` 通过（含 `TestPipelineSchemaHasNoSeparateTrainChangesTable`）；冷启真行冒烟见 6.2。
- 7808 deploy：`python3 deploy/test_collect_dash_cron_install.py` 11 tests OK；两个 run-control 脚本 `bash -n` rc=0；dry-run 见 6.1。
- 7807：纯报告支（仅新增审计报告），no-smoke。
- 7805：模块测试 + `laneq list` / `db health` 真跑见 6.3。

## 7. 登记面清单（registry / env / schema / 双写 / 冲突 / shadow）

| 面 | 结论 | 证据 |
|---|---|---|
| registry | 无新增行、无撞号；7806 仅补明既有 `reconciler-owner-shadow-tick` 行；`disk-retention-dryrun-owner` 冲突取 beta/1230 行；validator GREEN rows=105 | `docs/lifecycle-registry.md`；`REGISTRY_RC=0` |
| env | 无新增/改名/默认值变更；7808 保持既有 `BRIDGE_COLLECT_DASH_CRON_DISABLED`；7806 复用既有 `BRIDGE_OWNER_PIPELINE` 等；7801/7805 无 env 变更 | 各支 diff 文件清单 |
| schema | 无新表/DDL/migration；schema 保持 v14；7806 测试锁定无 `train_changes`，真相为 `changes`/`trains`/`pipeline_events` | `internal/bridgedb/pipeline_test.go`；`db health` schema_version=14 |
| 双写 | 无新增双写；7805 过滤 legacy_mirror synthetic 投影、不删 native；7806 生产 pipeline writer 仅 reconciler-owner 单一路径且同事务；7808 cron 为单文件管理 | 合并 diff；6.2/6.3 真跑 |
| 冲突面 | 仅 7806 `docs/lifecycle-registry.md` 一处文本冲突，已按任务书取 beta 行并保留 7806 reconciler 行；其余支合并 merge-tree rc=0 / 无文件重叠 | 第 2 节 |
| shadow | 无新增 shadow-only 面；registry shadow 行数保持 14 | validator 输出 `shadow=14` |

## 8. 全流程节

### 8.1 碰到的资源与落点

- 代码/文档/报告（合后 diff 17 文件）：`deploy/docker/run-control-compose.sh`、`deploy/docker/run-control-docker.sh`、`deploy/test_collect_dash_cron_install.py`、`docs/bridge-unified-db-design.md`、`docs/lifecycle-registry.md`、`internal/bridgedb/{lane_import.go,pipeline_test.go}`、`internal/lanelledger/{materialize.go,materialize_test.go,queue.go}`、`internal/lanequeue/unified_test.go`、`internal/sched/{dynamic_json_test.go,policy.go}`，以及 4 个载荷报告与 7807 审计报告；本结算报告。
- 远端：broker 上 `refs/heads/beta`（唯一一次 push，`5b00853f`→`cec4f8de`）、本 lane 分支（checkpoint/final）、5 个源支删除；`main` 未触碰。
- 隔离工作树：`/work/bridge-merge-batch-1248-cec4`（因共享 `/work/bridge` 被其他 lane 切走而创建，见第 9 节）。
- 临时冒烟资源：`/tmp/mb1248-gates2.NMhsje`、`/tmp/mb1248-smoke2.JUSx5r`、`/tmp/.pi/agent/sessions/tmp/pipeline-tables-realrows.7ibfkq`、`/tmp/mb1248-cron2.*`（仅临时 fixture，不入库；未触碰生产 DB/宿主 `/etc/cron.d`）。
- 凭据：只经 broker/helper，未读取值或复制到日志/报告/提交。

### 8.2 不存在时怎么办（已处理 / 未冒充）

- 源支对象初始不在本地 → 只 fetch 指定 refs；5 支均存在。
- 7807 若未结算 → 应跳过并注明；实测已结算（`AUDIT-TRAIN1230-DONE`），故随批合入。
- 7806 registry 冲突 → 取 beta/1230 整行，保留 7806 其他语义；未用 `--ours`/`--theirs` 整文件覆盖。
- 共享 checkout 被切走 → 不干扰其他 lane，改用独立 worktree 重跑全部门与冒烟。
- 生产 `bridge.db`、宿主 cron/部署环境在本沙箱不存在 → **未声称完成**，部署侧验证与清理列入 PLAN 欠账。
- 7807 为纯报告无代码 → 明确 no-smoke，而非伪造冒烟。

### 8.3 欠账入 PLAN

1. **部署/main 推进**：本批仅合 beta，未合 main、未部署；`main`/已部署仍为 `0de6d2b`，需后续部署流程纳入新 beta 头 `cec4f8de`。
2. **collect-dash cron 部署面**：run-control 脚本已改 `--ensure`；部署到控制面后需核对宿主 `/etc/cron.d/bridge-collect-dash` 与仓库源一致；若冲突先审计 diff 再显式 `--enable`；删除宿主手装 crontab 条目（owner=keeper，7808 报告 PLAN）。
3. **生产 DB 复核**：本 lane 无生产 `bridge.db` 访问；部署侧应只读复核 schema v14、无 `train_changes` 表、`changes/trains/pipeline_events` 行数与关系（7806 报告欠账）。
4. **并发共享 checkout 风险**：本次共享 `/work/bridge` 被其他 lane 切支；后续 merge/基础设施 lane 建议开工即用独立 worktree/clone 或显式锁，避免门禁/冒烟跑错树。
5. **7805 报告既有后续债**：lane 删除后的孤儿 snapshot 清理、`IncludeSnapshots` 诊断口收窄、`internal/dynconc/demand.go` 是否排除 synthetic queued row，随 7805 报告入 beta，供后续 lane 处理。

## 9. 新问题

1. **共享 `/work/bridge` 检出于本批门禁期间被其他 lane 切换**：reflog 显示另一 lane `fix/disk-retention-prod-verify-20261222` 在本批 checkpoint 后 checkout 并提交 `6d3197cc`；共享 checkout 首次 `laneq list` 冒烟因此跑到别的树，出现 synthetic snapshot 未被过滤（该树无 7805 修复）。已检测 HEAD/reflog 异常，未改动其他 lane 分支，创建独立 worktree `/work/bridge-merge-batch-1248-cec4` @ `cec4f8de` 重跑整树 build/vet、validator、模块测试与全部冒烟；本报告只采信隔离 worktree 的 PASS 结果。
2. **7807 报告支已结算**：最终 marker `AUDIT-TRAIN1230-DONE`，作为纯报告支附带合入（不占代码支名额），无代码冒烟。
3. **7806 registry 冲突已按约定解决**：`disk-retention-dryrun-owner` 取 beta/1230 更完整行；`reconciler-owner-shadow-tick` 保留 7806 的 no-`train_changes` 说明。
4. **main/部署仍落后于 beta**：`main=0de6d2b` 未含本批；本 lane 按约束不 push main、不部署。
5. 无其他阻塞；未触发 `lane_notify blocked`。

## 10. 结算

- beta：`5b00853fdad9` → `cec4f8de24b6230154a155206e754dbb1725b6db`（只 push 一次，rc=0，无 403）。
- 源支删除：5/5 rc=0，403 清单空。
- 整树 build/vet rc=0；validator GREEN rc=0；受影响模块测试全绿；collect ensure dry-run / owner 冷启真行 / laneq list+db health 冒烟均 PASS。
- 本 lane 分支：checkpoint `cec4f8de` 已推；本报告提交后再推同一分支（fast-forward，不推 main）。done 在分支含本 marker 并推送、`ls-remote` 自核头≠基线且独有提交>0 后发送。

`MERGE-BRIDGE-BATCH-1248-DONE`
