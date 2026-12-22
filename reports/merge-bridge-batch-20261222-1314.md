# MERGE-BRIDGE-BATCH-1314-DONE

- lane / task branch: `fix/merge-bridge-batch-20261222-1314`
- repo: `bridge` (`stickland1101/bridge`)
- marker: `MERGE-BRIDGE-BATCH-1314-DONE`
- date: 2026-12-22 UTC
- isolated worktree (lane id named): `/work/bridge-fix-merge-bridge-batch-20261222-1314`
- dedicated tmp dir: `/tmp/lane-fix-merge-bridge-batch-20261222-1314`
- beta baseline (`ls-remote` at start): `cec4f8de24b6230154a155206e754dbb1725b6db`
- main baseline (`ls-remote` at start): `0de6d2bce5f1d8269c5f0a3917db0638d08abcbc`
- 结论：**PASS**（7798/7800/7808 三支均**已在 beta**，逐项以文件级/行级证据确认并跳过合并；未合入 7799/7807；分支仅新增本报告，整树 build/vet、registry validator、目标模块真跑与冷启冒烟全绿；只推本任务分支，未推 beta/main，未删支，冻结待主会话 PR）。

## 1. Gate0 正面落点（写前核对）

| 检查 | 实测 | 判定 |
|---|---|---|
| hostname 不是控制面 `hcss-ecs-47d5` | `hostname=33407aeafef5`（12 位 hex 不单独作为沙箱证明） | PASS |
| 落点 `/work/<repo>` 且为 git 仓 | cwd `/work/bridge`；`git -C /work/bridge rev-parse --show-toplevel` = `/work/bridge` | PASS |
| remote 为目标仓且经 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`insteadOf` 覆盖 `https://github.com/`、`git@github.com:`、cnb | PASS |
| 磁盘充足 | `df -h /work`：`overlay 108G 5.2G 103G 5% /` | PASS |
| 隔离 | `git worktree add -b fix/merge-bridge-batch-20261222-1314 /work/bridge-fix-merge-bridge-batch-20261222-1314 origin/beta`；临时目录 `/tmp/lane-fix-merge-bridge-batch-20261222-1314` | PASS |
| 凭据 | 仅走 broker / credential helper；未读取、复制或记录任何凭据值 | PASS |

未触发 BLOCKED/零写停；未匿名直连私仓；未触碰共享 `/work/bridge` 的工作分支。

## 2. 开工 `ls-remote` 与目标逐支核验

```text
$ git ls-remote origin refs/heads/beta refs/heads/main refs/heads/fix/merge-bridge-batch-20261222-1314
cec4f8de24b6230154a155206e754dbb1725b6db	refs/heads/beta
0de6d2bce5f1d8269c5f0a3917db0638d08abcbc	refs/heads/main
# fix/merge-bridge-batch-20261222-1314 开工时远端不存在
```

| 任务号 | 源支 | 远端源支现状 | 在 beta 的证据 | 处置 |
|---|---|---|---|---|
| 7798 | `fix/pi-rpc-probe-20261222` | `ls-remote` 0 行（1230 合后已删） | beta 历史含 `5b00853f merge(beta): fix/pi-rpc-probe-20261222 (7798)`；`git diff --stat b507e37b HEAD -- probes/pi-rpc-probe-20261222` 空输出 `rc=0`（8 个 probe/报告文件逐字节一致） | **已在 beta，跳过合并，注证据** |
| 7800 | `fix/registry-shadow-expiry-20261222` | `ls-remote` 0 行（1230 合后已删） | beta 含 merge `106a0fdf`（载荷 `3aea9da2`）；`git diff --stat 3aea9da2 HEAD -- reports/registry-shadow-expiry-20261222.md` 空输出 `rc=0`；`disk-retention-dryrun-owner` 行在 `106a0fdf` 与 `HEAD` 的 `diff -u` 空输出 `rc=0`（Expires `2026-12-28`） | **已在 beta，跳过合并，注证据** |
| 7808 | `fix/collect-cron-ensure-wire-20261222` | `ls-remote` 0 行（1248 合后已删） | beta 含 merge `a4eca8a2`（第二父 `a56b8a77`）；`git diff --stat a56b8a77 HEAD -- deploy/docker/run-control-compose.sh deploy/docker/run-control-docker.sh deploy/test_collect_dash_cron_install.py reports/collect-cron-ensure-wire-20261222.md` 空输出 `rc=0`（4 文件一致） | **已在 beta，跳过合并，注证据** |
| 7799 | `fix/collect-dash-cron-solidify-20261222` | `ls-remote` 0 行 | 更早已入 beta（1230）；**本 lane 不合并** | 按任务书**不合** |
| 7807 | `fix/audit-train1230-20261222` | `ls-remote` 0 行 | 已在 beta 基线 `cec4f8de` 的第一父历史中（1248 附带合入，纯审计报告 `reports/audit-train1230-20261222.md`）；**本 lane 不合并** | 按任务书**不合** |

补充：`ls-remote` 仅见 `fix/collect-install-fail-loud-20261222 @ aa629fd9`（不在本任务目标清单），本 lane 未合并、未改动、未删除。

## 3. 冲突预测与实际合并

- 三支目标均**已进入 beta 基线**，本 lane **未产生 merge commit**；`git status` 在写报告前为 clean，无冲突标记、无 unmerged paths。
- 冲突预测/核对：7798 只新增 `probes/pi-rpc-probe-20261222/*`，已与 beta 逐字节一致；7800 只改 `docs/lifecycle-registry.md` 一行与报告，已一致（后续 7806 reconciler 行修改不回触该行）；7808 只改 4 个 deploy/报告文件，已一致。无待合入载荷，冲突面为空。
- 7799/7807 按任务书不合并；7799/7807 相关既有历史保留在 beta 基线，不在本 lane 重放。

## 4. 整树门与模块测试（隔离 worktree @ beta `cec4f8de`）

```bash
cd /work/bridge-fix-merge-bridge-batch-20261222-1314
go build ./...
go vet ./...
python3 scripts/validate-lifecycle-registry.py
python3 scripts/validate-lifecycle-registry.py --self-test
python3 deploy/test_collect_dash_cron_install.py
python3 deploy/test_disk_retention.py
go test ./internal/sched ./internal/bridgedb ./internal/lanequeue ./internal/lanelledger -count=1
python3 -m py_compile probes/pi-rpc-probe-20261222/rpc_probe_v2.py probes/pi-rpc-probe-20261222/rpc_length_probe.py
```

结果：

```text
BUILD_RC=0
VET_RC=0
GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8
REGISTRY_RC=0
REGISTRY_SELFTEST_RC=0    # 4 条预期 RED 负例 + GREEN positive fixture
COLLECT_TEST_RC=0         # Ran 11 tests ... OK
RETENTION_TEST_RC=0       # Ran 19 tests ... OK
GO_TARGET_TESTS_RC=0
  ok github.com/stickland1101/bridge/internal/sched     5.895s
  ok github.com/stickland1101/bridge/internal/bridgedb 14.001s
  ok github.com/stickland1101/bridge/internal/lanequeue 28.290s
  ok github.com/stickland1101/bridge/internal/lanelledger 5.529s
PROBE_PYCOMPILE_RC=0
```

## 5. 冒烟节（合后树，真实脚本/二进制/DB）

### 5.1 冷启冒烟：owner entrypoint + bridge 二进制从空目录冷启

```bash
go build -o /tmp/lane-fix-merge-bridge-batch-20261222-1314/bridge ./cmd/bridge
# BUILD_BIN_RC=0
TMPDIR=/tmp/lane-fix-merge-bridge-batch-20261222-1314/tmp \
BRIDGE_BIN=/tmp/lane-fix-merge-bridge-batch-20261222-1314/bridge \
  bash scripts/pipeline-tables-realrows-coldstart-smoke.sh
# OWNER_COLDSTART_RC=0
```

关键原文：

```text
db_before=ABSENT
owner_round1_rc=0
round1_count_lanes=1
round1_count_changes=1
round1_count_trains=1
round1_count_pipeline_events=2
owner_round2_rc=0
round2_count_lanes=1
round2_count_changes=1
round2_count_trains=1
round2_count_pipeline_events=4
owner_round3_rc=0
round3_count_pipeline_events=4
owner_round4_rc=0
round4_count_pipeline_events=4
healthcheck_rc=0
escape_rc=0
escape_switch=PASS
escape_healthcheck_rc=0
RESULT=PASS pipeline_tables_realrows_coldstart
```

模块：`deploy/docker/entrypoint-reconciler-owner.sh` + `cmd/bridge` + `internal/{bridgedb,lanelledger,lanequeue}`；真实空目录冷启、幂等、healthcheck 与 escape 开关均 PASS。
同时用真实二进制复核冷启 DB：`bridge db health -db <fixture>/escape/state/bridge.db -json` → `DB_HEALTH_RC=0`，`health.status=ok`、`schema_version=14`、`binary_schema_version=14`。

### 5.2 7808 collect-dash cron `--ensure`（真实安装器，临时 cron-dir，不碰宿主 `/etc/cron.d`）

```bash
T=$(mktemp -d /tmp/lane-fix-merge-bridge-batch-20261222-1314/collect-smoke.XXXXXX)
bash deploy/collect-dash-cron/install.sh --ensure --dry-run --cron-dir "$T/cron.d" --log "$T/state/collect-dash.cron.log"
bash deploy/collect-dash-cron/install.sh --ensure --cron-dir "$T/cron.d" --log "$T/state/collect-dash.cron.log"   # create
bash deploy/collect-dash-cron/install.sh --ensure --cron-dir "$T/cron.d" --log "$T/state/collect-dash.cron.log"   # idempotent
# 修改目标后重跑 -> conflict
BRIDGE_COLLECT_DASH_CRON_DISABLED=1 bash deploy/collect-dash-cron/install.sh --ensure --cron-dir "$T/cron.d" --log "$T/state/collect-dash.cron.log"
bash deploy/collect-dash-cron/install.sh --ensure --cron-dir "$T/cron.d" --log "$T/state/collect-dash.cron.log"   # restore
bash deploy/collect-dash-cron/install.sh --status --cron-dir "$T/cron.d" --log "$T/state/collect-dash.cron.log"
```

结果原文/rc：

```text
DRY_RC=0; target_after_dry=no; out=[dry-run] would create: .../bridge-collect-dash
P1_RC=0; out=已确保（新建）：.../bridge-collect-dash
P2_RC=0; out_len=0
CONF_RC=1; unchanged=yes; out=冲突：... ensure 不覆盖。先审计 diff，再用 --enable 显式接管，或 --disable 后重跑。
DIS_RC=0; present_after_disabled=no; out=已禁用（BRIDGE_COLLECT_DASH_CRON_DISABLED）：已移除 ...
RE_RC=0; out=已确保（新建）：.../bridge-collect-dash
STATUS_RC=0
```

模块：`deploy/collect-dash-cron/install.sh`；三态/幂等/冲突不覆盖/禁用移除/恢复/status 全部真跑。

### 5.3 7800 registry shadow expiry 与 retention dry-run（真实 validator + 真实脚本）

```bash
python3 scripts/validate-lifecycle-registry.py
# GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8
# REGISTRY_RC=0

# 临时 fixture 真跑 dry-run 零写：
python3 deploy/disk-retention.py --root "$T/root" --config deploy/disk-retention-policy.json \
  --disk-free-gib 100 --state "$T/state" --lock "$T/lock" --no-alert \
  --shadow-records "$T/state/shadow.json" --heartbeat "$T/state/heartbeat.json"
# RET_DRY_RC=0; tree_unchanged=yes; err_len=0
# SUMMARY {'mode': 'dry-run', 'apply_requested': False, 'apply_gate': 'not-requested', 'actions': 0, 'reclaimed_bytes': 0, 'errors': 0}
```

模块：`scripts/validate-lifecycle-registry.py`、`deploy/disk-retention.py`；validator GREEN、dry-run 不改 `--root` 文件。

### 5.4 7798 pi-rpc-probe

- 纯报告/probe 证据支（`probes/pi-rpc-probe-20261222/*`，无生产代码/接口变更），已在 beta 逐字节一致；
- 仅做脚本语法真跑 `python3 -m py_compile probes/pi-rpc-probe-20261222/rpc_probe_v2.py probes/pi-rpc-probe-20261222/rpc_length_probe.py` → `PROBE_PYCOMPILE_RC=0`；
- 未重跑联网模型 probe（需要真实模型调用，本批只验证已结算证据资产入 beta，不伪称新增运行）。**纯报告/probe，no-runtime-smoke**。

### 5.5 未合支说明

- 7799、7807 按任务书未合并；7807 为纯审计报告支，若单独评估属 no-smoke。
- `fix/collect-install-fail-loud-20261222` 不在本任务清单，未合并、未冒烟。

## 6. 登记面清单（registry / env / 双写 / schema / 冲突面 / shadow）

| 面 | 结论 | 证据 |
|---|---|---|
| registry | 本 lane 无新增/修改行；基线验证 GREEN `rows=105 cap=42 kill-switch=21 shadow=14`；7800 目标行与 `106a0fdf` 完全一致 | `REGISTRY_RC=0`；`ROW_7800_DIFF_RC=0` |
| env | 无新增/改名/默认值变更（本 lane 无代码变更；7808 既有 `BRIDGE_COLLECT_DASH_CRON_DISABLED` 行为在 5.2 复验） | 合并 diff 仅本报告 |
| 双写 | 无新增双写；collect cron 仍单文件管理 `/etc/cron.d/bridge-collect-dash`，宿主手装 crontab 条目 owner=keeper（执行端不可见，不伪造判定） | 5.2 真跑；历史 7808 报告 |
| schema | 无新表/DDL/migration；冷启真实 DB `schema_version=14` | `DB_HEALTH_RC=0` |
| 冲突面 | 无待合载荷；三支内容已在 beta，无冲突；7799/7807 未合 | 第 2、3 节 |
| shadow | 无新增 shadow-only 面；registry `shadow=14` 不变 | validator 输出 |

## 7. 全流程节

### 7.1 触碰资源

- 隔离 worktree `/work/bridge-fix-merge-bridge-batch-20261222-1314`（新分支 `fix/merge-bridge-batch-20261222-1314` 自 `origin/beta@cec4f8de`）。
- 新增报告 `reports/merge-bridge-batch-20261222-1314.md`（本文件），无源码/配置/schema 变更。
- 临时目录 `/tmp/lane-fix-merge-bridge-batch-20261222-1314`（临时二进制、collect/retention fixtures、coldstart fixture、命令输出；未触碰生产 DB、宿主 `/etc/cron.d`、生产容器/部署）。
- 远端：仅本任务分支（先推 beta 基线 checkpoint，再推报告提交）；未推 `beta`/`main`，未删除任何源支。
- lane inbox：`merge-bridge-batch-20261222-1314` start / done 事件（trace `79f78474`）。

### 7.2 不存在时处置

- 源支远端引用不存在：`ls-remote` 0 行，进一步以合并提交 + 文件/行内容比对确认已入 beta，记录证据后跳过，不重建/不误判为缺交。
- 载荷 commit 因浅克隆 graft 不能直接 `merge-base --is-ancestor`：改用 beta 树内文件逐字节 diff 与行级 diff 证明（见第 2 节），不伪造祖先判定。
- 生产 live crontab/生产 DB 不可见：记 UNKNOWN/owner=keeper，未声称已实测或已清理。
- 冷启 `bridge.db` 初始不存在：冷启冒烟本身从 ABSENT 建库，已验证。

### 7.3 PLAN / 欠账

1. 本 lane 只推分支不合 beta/main；beta 仍为 `cec4f8de`，冻结本分支待主会话 PR/推进流程。
2. 7798/7800/7808 已在 beta `cec4f8de` 内，无需重复合入；后续只需主会话确认并推进部署/PR。
3. 7800 历史欠账仍在（policy `shadow.exit_date=2026-12-29` vs registry `2026-12-28`），属 retention owner；本 lane 不改语义。
4. 7799/7807 按任务书不合并；`fix/collect-install-fail-loud-20261222`（含 7807 退回项修复）仍为独立分支，是否另批合入由主会话决定。
5. collect cron 控制面部署后清理手装 crontab 条目（owner=keeper，执行端不可见）。

## 8. 新问题 / 异常记录

1. **beta 已包含全部三支目标**：任务书要求“已入则跳过注证据”，故本批无新 merge commit，分支仅带结算报告；beta 头不变（`cec4f8de`）。
2. **浅克隆 graft 导致祖先判定假阴性**：`106a0fdf`/`3aea9da2`/`b507e37b` 等在 .git/shallow 边界下 `merge-base --is-ancestor` 返回非祖先，但树内文件/行内容已逐字节一致；本报告以内容 diff 为证据并明示，不将其误报为“未合入”。
3. **未合并的已结算支**：`fix/collect-install-fail-loud-20261222 @ aa629fd9` 不在本任务清单且未被要求合入，保持原样；如需纳入后续批次请主会话明确。
4. 未观察到 403/推送异常；未推 beta/main，未删支。

## 9. 结算与远端自核

- 本任务分支：`fix/merge-bridge-batch-20261222-1314`；报告提交后推送（仅该分支，fast-forward）。
- beta 远端头（`ls-remote`）：`cec4f8de24b6230154a155206e754dbb1725b6db`（未变）。
- main 远端头（`ls-remote`）：`0de6d2bce5f1d8269c5f0a3917db0638d08abcbc`（未变）。
- 冻结待主会话 PR；最终分支头与远端回读见 done 通知与提交后 `ls-remote` 记录。

`MERGE-BRIDGE-BATCH-1314-DONE`
