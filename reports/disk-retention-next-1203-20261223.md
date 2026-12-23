# Disk Retention Next — Apply 清单/同口径对账最小安全切片（2026-12-23）

- Branch: `fix/disk-retention-next-1203-20261223`（仅此分支可推送；不推 `main`/`beta`）
- Host: `eaf25efaf4aa`（执行器隔离容器；`/work` 存在；无生产控制面 `hcss-ecs-47d5` 视图）
- Worktree: `/work/bridge-diskret-1203-87071ddd`（隔离 worktree，基于 `1f9fb26` + 本切片提交 `892cf84`）
- 会话 tmp: `/tmp/diskret-1203-87071ddd`（迁移后重建，仅放隔离 smoke/日志）
- Base: `fix/disk-session-git-next-1118-20261223@1f9fb26`（含 `a46995e` checkpoint）；`main@02af4fc` / `beta@75851e6`
- Marker: `DISK-RETENTION-NEXT-1203-DONE`（见文末；推支后 `ls-remote` 自核）
- Settlement: **已实现/隔离验证通过，已推 fix 支待 merge 批**；生产控制面 retention apply 仍为 **UNKNOWN**

## 0. Gate0 / 环境与迁移恢复

- Gate0 记录：本执行器容器无控制面 `hcss-ecs-47d5` 访问，未在控制面执行任何写入、删除、
  调度变更或 apply 启用；生产 apply 状态保持 **UNKNOWN**。`/work` 存在且磁盘 `overlay 108G/可用 106G`
  （`df -h /work` 2%），满足 `df≥20G`；所有仓内写入仅在隔离 worktree 与会话 tmp。
- 网关错误后按磁盘现状续做：源租约迁移导致旧容器 worktree/tmp 丢失，但 checkpoint 提交
  `892cf84` 已在远端分支；本容器从远端分支恢复隔离 worktree（未重做已完成实现/测试），
  重建 tmp 后复跑新夹具、真 smoke 与 registry validator。
- broker URL / rewrite：`origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，
  `credential.helper=!cred-git-helper` 与 `insteadOf` 现网配方已在 `/work/bridge` 配置；
  fetch/worktree 仅按分支进行，未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。
- 共享 checkout `/work/bridge` 保持 `main@02af4fc` 干净，未改动；不删源分支。

## 1. Fail-first 证据（先红后绿）

新夹具：`deploy/test_disk_retention_apply_manifest.py`（schema `bridge-disk-retention-apply-manifest/v1`，
`NOW=1797975000`，`ACK=keeper-reviewed-dryrun`），4 个用例覆盖：

1. dry-run 写清单（0600、`phase=planned`、`plan_sha256`、每项 `reclaimable/recovery/rollback`）
   与同路径 apply 对账 `plan_sha256`/候选集合后 `phase=completed`，`planned_bytes==applied_bytes==reclaimed_bytes`；
2. dry-run 后新增候选造成计划漂移：apply rc=2 零改树、事件 `reconcile state=blocked reason=plan-drift`、
   summary `mode=dry-run halted=true skipped=plan-drift reclaimed_bytes=0`，清单保持 dry-run；
3. `--max-reclaim-bytes 5000` 超限：仅执行帽内 1 个 4096B backup，transcript archive 超帽不动，
   `limit_hits.round_cap>0`、`safety.round_cap>=2`；
4. 保留期/在飞保护：fresh、未结算、10d 未满 90d 的 settled、年轻 archive、无索引旧 archive
   全部不进 items 且保留；40d settled 与索引校验通过的 100d archive 被删且 recovery 含
   `external-backup`；`safety.in_flight>=2`、`not_expired>=2`、`uncertain>=1`；同时断言逃生开关默认关。

修改前（RED）：
`python3 -m unittest -v deploy.test_disk_retention_apply_manifest`
→ **4 FAIL**，均 rc=2 `usage: disk-retention.py ...`（当时 `--apply-manifest` 尚不存在）。

修改后（GREEN，本容器复跑）：
`python3 -m unittest -v deploy.test_disk_retention_apply_manifest`
→ `Ran 4 tests in 6.032s` / `OK`（rc=0）。

既有回归（迁移前执行，7 组 `test_disk_retention*` / `test_retention_apply_prod` 用例全部 `ok`；
wrapper+manifest+r2 组合 18 tests OK）；本容器复跑 lifecycle validator：
`python3 scripts/validate-lifecycle-registry.py` → `GREEN registry=docs/lifecycle-registry.md rows=111 ...`。

## 2. 最小安全切片实现

1. **apply 清单与回滚说明**（`deploy/disk-retention.py`）：
   - 新增 `--apply-manifest <path>` / `--expect-manifest <path>`；默认清单路径为 state 同目录
     `disk-retention-apply-manifest.json`。
   - 清单 schema `bridge-disk-retention-apply-manifest/v1`，原子写 0600；dry-run 写
     `mode=dry-run/phase=planned`，apply 在变更前落 planned 并在完成后更新
     `mode=apply/phase=completed|partial`，逐项记录 `applied/actual_bytes/detail/result`。
   - `items[]` 仅含可回收候选，每项含 `data_class/action/bytes/path/reclaimable/reversible/recovery/rollback`；
     未知 op 或无回滚指令在 cap 前强制降级 `skip/no-rollback-instruction`（apply 永不执行）。
   - `plan_sha256` 对非 skip 项 `(data_class,path,action,bytes)` 排序取摘要；apply 读取已审
     dry-run 清单（`--expect-manifest` 优先，否则同路径既有 dry-run），校验 schema、摘要与候选集合；
     漂移/缺失/坏清单 → rc=2 零变更、`event=reconcile state=blocked`、summary `halted=true`。
   - `safety` 记录 `in_flight/not_expired/uncertain/round_cap/protected/rollback_missing` 计数；
     summary/heartbeat 增补 `manifest_path/manifest_schema/plan_sha256/reconcile/apply_manifest`。
2. **wrapper 透传与证据**（`deploy/retention-apply-prod.py`）：透传 `--apply-manifest`/`--expect-manifest`，
   evidence 与 summary 记录 manifest 路径、plan 摘要与 reconcile 结果。
3. **逃生默认关**：未设 `BRIDGE_DISK_RETENTION_DISABLED` / `BRIDGE_RETENTION_APPLY_DISABLED`
   且未传 `--disabled`；命中逃生 rc=0 全停零写、不写清单、不改树。
4. **接线/文档**：`Makefile` 新增 `test-disk-retention-apply-manifest`；`docs/disk-retention.md`
   登记 §3.1 清单/对账/回滚契约；`docs/lifecycle-registry.md` 更新
   `disk-retention-dryrun-owner` 行；新增真 smoke 脚本
   `scripts/acceptance/disk-retention-apply-manifest-20261223/run.sh`。策略/ack/水位阈值未放宽。

## 3. 登记面清单

- **registry/env 登记**：`docs/lifecycle-registry.md` 的 `disk-retention-dryrun-owner` 行已登记
  apply manifest 契约、plan digest 对账、漂移 rc=2 零写、escape 默认关及证据引用；validator GREEN。
  未新增环境变量/策略键：既有 ack `BRIDGE_DISK_RETENTION_APPLY_ACK` 与逃生
  `BRIDGE_DISK_RETENTION_DISABLED` / `BRIDGE_RETENTION_APPLY_DISABLED` 语义不变，默认仍 dry-run/逃生关。
- **双写面**：无。单一破坏性 writer 仍是 `deploy/disk-retention.py`；wrapper 仅编排/记证据，
  manifest 是计划/回滚元数据，不产生第二写入者；旧 archive/backups/watermark/transcript 双写手保持退役。
- **冲突面**：与本分支 base 的在飞/未合支 `fix/disk-session-git-next-1118-20261223@1f9fb26`
  重叠（本切片叠加其上，未改动其 session-git 计划逻辑；合入需先合该切片或整支携带）；
  与 `main@02af4fc`、`beta@75851e6` 无额外重叠；未触碰共享 `/work/bridge` 的其他工作。
- **schema/表登记**：新增文件级 JSON schema `bridge-disk-retention-apply-manifest/v1`；
  heartbeat 增补 `manifest_path/plan_sha256`，summary 增补 manifest/reconcile 字段；
  无 DB schema/表变更（仅沿用既有 `bridge.db` 读取/回收路径）。

## 4. 全流程（资源清单 + 生命周期）

- 隔离 worktree `/work/bridge-diskret-1203-87071ddd`：从远端分支 `892cf84` 恢复；用于代码/夹具/文档/报告，
  推送后保留待 merge 批，不在此分支合并或直推 `main`/`beta`。
- 会话 tmp `/tmp/diskret-1203-87071ddd`：仅 disposable smoke 树/证据/日志，生命周期到本结算结束，可清理。
- 远端分支 `fix/disk-retention-next-1203-20261223`：仅推送本 fix 支；不删源分支；merge 后按流程处理。
- 生产资源：未创建/修改/删除任何控制面数据、调度、镜像或 state；retention apply 未启用，状态 **UNKNOWN**。
- 未启动后台进程/定时任务；无生产环境变量或配置文件写入。

## 5. 修改模块冒烟（真跑，非仅 unit/build）

### 5.1 本切片 manifest 真 smoke（`deploy/disk-retention.py` + `deploy/retention-apply-prod.py`）

命令：
```sh
SMOKE_DIR=/tmp/diskret-1203-87071ddd/manifest-smoke TMPDIR=/tmp/diskret-1203-87071ddd \
  bash scripts/acceptance/disk-retention-apply-manifest-20261223/run.sh
```
rc/输出原文（rc=0）：
```text
DRY_MANIFEST_OK items=3 planned_bytes=16845 sha=72f5837097c7
APPLY_MANIFEST_OK items=3 reclaimed=16845 backups=20261220-000000,20261221-000000,20261222-000000
ESCAPE_OK rc=0 escape=on halted=true writes=0 manifest_absent=true
SMOKE_RC=0 SMOKE_DIR=/tmp/diskret-1203-87071ddd/manifest-smoke
```
覆盖：wrapper dry-run 生成 0600 planned 清单且树不变 → wrapper apply 复用同一清单
（`--expect-manifest`）对账成功并完成，applied/planned 字节一致，transcript 归档、备份裁到 3 份 →
escape 全停零写且不写清单。

### 5.2 R2 真 smoke 回归（既有 wrapper/真删路径）

命令：
```sh
SMOKE_DIR=/tmp/diskret-1203-87071ddd/r2-smoke TMPDIR=/tmp/diskret-1203-87071ddd \
  bash scripts/acceptance/disk-retention-apply-r2-20261223/run.sh
```
rc/输出原文（rc=0）：
```text
SMOKE_JSON={"action_events": [], "actions": 3, "apply_gate": "passed", "command_rc": 0, "df_after_free_bytes": 113743695872, "df_before_free_bytes": 113743704064, "df_delta_free_bytes": -8192, "evidence": "/tmp/diskret-1203-87071ddd/r2-smoke/evidence.json", "evidence_mode": "0o600", "heartbeat_mode": "apply", "mode": "apply", "reclaimed_bytes": 16843, "retention_exit": {"error": null, "exit_date": "2026-12-28", "expired": false, "expires_at": 1798416000, "owner": "keeper/main-session (hcss-ecs-47d5 control-plane owner)"}, "session_backups_remaining": ["20261220-000000", "20261221-000000", "20261222-000000"], "smoke_dir": "/tmp/diskret-1203-87071ddd/r2-smoke", "transcript_gz_bytes": 218, "transcript_plain_removed": true}
SMOKE_RC=0 SMOKE_DIR=/tmp/diskret-1203-87071ddd/r2-smoke
```

## 6. 新问题 / 剩余风险

1. **生产控制面状态 UNKNOWN**：执行器容器无法触达 `hcss-ecs-47d5`，无控制面 cron/systemd/docker/
   state/heartbeat 视图；未执行任何生产删除或 apply 启用。需 keeper 在控制面审 dry-run 清单后合入，
   并在真实控制面执行首次 apply/回填证据；本报告不把隔离 smoke 冒充生产 PASS。
2. **wrapper 默认不落 dry-run 清单**：`retention-apply-prod.py` 仅在传 `--apply-manifest` 时把清单路径
   传给子进程；若生产调用不显式传该参数，apply 无既有 dry-run 清单可对账，会按 self-plan 继续
   （`reconcile.source=self-plan, matched=None`）。本切片已透传 `--apply-manifest`/`--expect-manifest`
   但未改部署脚本默认参数（避免在控制面接线前扩大改动）；生产启用前应在调用/部署接线显式传入
   清单路径，先 dry-run 审核再带 `--expect-manifest` apply。
3. **分支叠加依赖**：本切片基于未合入的 session-git-next 切片 `1f9fb26`，merge 批需先合入该切片或
   一起合入，避免只摘取本提交导致缺少 `source_gone_*` 等 policy/planner 依赖。

## 7. 结算与 Push / ls-remote 自检

- 代码/夹具/文档/冒烟脚本提交：`892cf84`（已推送 `origin/fix/disk-retention-next-1203-20261223`）。
- 仅推送本 fix 分支；`main`/`beta` 未推送；未删除源分支。
- 本报告提交后再次 `git push origin fix/disk-retention-next-1203-20261223`，并以
  `git ls-remote origin refs/heads/fix/disk-retention-next-1203-20261223` 自核远端头；随后
  `lane_notify done`（marker `DISK-RETENTION-NEXT-1203-DONE`）。
- Settlement 保持 **pending merge**；生产控制面状态保持 **UNKNOWN**。

`DISK-RETENTION-NEXT-1203-DONE`
