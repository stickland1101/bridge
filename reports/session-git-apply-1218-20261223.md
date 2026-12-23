# session-git apply 清单/同口径对账安全切片（2026-12-23）

- Branch: `fix/session-git-apply-1218-20261223`（仅此分支可推送；未推 `main`/`beta`）
- Marker: `SESSION-GIT-APPLY-1218-DONE`（仅结算；见文末）
- Base: `fix/disk-session-git-next-1118-20261223@1f9fb26`（8247 的 dry-run 生产推送点）
- Worktree: `/work/wt-session-git-apply-1218-ca255d73`（唯一后缀；基于共享 broker checkout 的隔离 worktree）
- Session tmp: `/tmp/session-git-apply-1218-ca255d73`（仅隔离夹具/日志/smoke）
- Settlement: **已实现、隔离验证通过、已推 fix 支待 merge**；生产 `--apply` 状态仍为 **UNKNOWN**

## 0. Gate0 / 环境

- `/work` 存在；`workspace_info` 的 `control_host=hcss-ecs-47d5`，容器 `hostname=b4fd8789666a`
  （容器名，不是控制面主机名）。本会话未在生产控制面执行写入、删除、调度变更或 apply 启用。
- `df -h /work`：`overlay 108G 1.8G 106G 2%`，可用远高于 20G 租约预检线。
- `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  `credential.helper=!cred-git-helper`，`url.https://code.stickland.top/...insteadOf` 现网 rewrite 存在。
  未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；未删源分支。
- 生产数据未读未删；apply 清单只写隔离临时树。

## 1. Fail-first 证据（先红后绿）

新夹具：`deploy/test_disk_retention_apply_manifest.py`（manifest schema
`bridge-disk-retention-apply-manifest/v1`），4 个用例覆盖：

1. dry-run 写 0600 `phase=planned` 清单（`plan_sha256`、逐项 reclaimable/recovery/rollback），
   同路径 apply 对账后 `phase=completed`，`planned_bytes==applied_bytes==reclaimed_bytes`；
2. dry-run 后新增候选造成计划漂移：apply rc=2 零改树，`event=reconcile state=blocked
   reason=plan-drift`，summary `halted=true`、`reclaimed_bytes=0`，清单保持 dry-run；
3. `--max-reclaim-bytes 5000` 超限：只执行帽内 1 个 4096B backup，超帽项不动，
   `limit_hits.round_cap>0`、`safety.round_cap>=2`；
4. 保留期/在飞保护：fresh、未结算、10d 未满 90d、年轻 archive、无索引旧 archive 全部保留；
   40d settled 与索引校验通过的 100d archive 被删且 recovery 含 `external-backup`；
   `safety.in_flight>=2`、`not_expired>=2`、`uncertain>=1`；同时断言逃生开关默认关。

修改前（仅把新夹具放入 base）：
`python3 -m unittest -v deploy.test_disk_retention_apply_manifest`
→ rc=1，`FAILED (failures=4)`，原文 `disk-retention.py: error: unrecognized arguments: --apply-manifest ...`。

修改后：
`python3 -m unittest -v deploy.test_disk_retention_apply_manifest`
→ rc=0，`Ran 4 tests in 3.456s` / `OK`。

## 2. 最小安全切片

1. **apply 清单与回滚说明**（`deploy/disk-retention.py`）：新增 `--apply-manifest` /
   `--expect-manifest`；默认 `disk-retention-apply-manifest.json`。dry-run 写
   `mode=dry-run/phase=planned`，apply 变更前落 planned、完成后写
   `phase=completed|partial`，逐项 `applied/actual_bytes/detail/result`。
   `plan_sha256` 由非 skip 项的 `(data_class,path,action,bytes)` 排序摘要生成；apply 必须与
   已审 dry-run 清单的 schema/摘要/候选集合一致，漂移/缺失/坏清单 → rc=2 零变更。
   `items[]` 仅含可回收候选，带 `reclaimable/reversible/recovery/rollback`；未知 op 或无回滚
   指令在 cap 前强制降级 `skip/no-rollback-instruction`，apply 永不执行。
   `safety` 输出 `in_flight/not_expired/uncertain/round_cap/protected/rollback_missing`；
   summary/heartbeat 增补 `manifest_path/manifest_schema/plan_sha256/reconcile/apply_manifest`。
2. **wrapper 透传与证据**（`deploy/retention-apply-prod.py`）：透传
   `--apply-manifest`/`--expect-manifest`，evidence/summary 记录 manifest 路径、plan 摘要与
   reconcile 结果。
3. **逃生默认关**：未设 `BRIDGE_DISK_RETENTION_DISABLED`/`BRIDGE_RETENTION_APPLY_DISABLED`
   且未传 `--disabled`；命中时 rc=0 全停零写、不写清单、不改树。
4. **接线/文档**：`Makefile` 新增 `test-disk-retention-apply-manifest`；`docs/disk-retention.md`
   登记清单/对账/回滚契约；`docs/lifecycle-registry.md` 更新
   `disk-retention-dryrun-owner` 行；新增真 smoke 脚本
   `scripts/acceptance/disk-retention-apply-manifest-20261223/run.sh`。策略/ack/水位阈值未放宽。

## 3. 登记面清单

- **registry/env 登记**：`docs/lifecycle-registry.md` 的 `disk-retention-dryrun-owner` 行已登记
  apply manifest 契约、plan digest 对账、漂移 rc=2 零写、escape 默认关及证据引用；
  `python3 scripts/validate-lifecycle-registry.py` → `GREEN ... rows=111` rc=0。
  未新增 env 或 policy 键：既有 ack `BRIDGE_DISK_RETENTION_APPLY_ACK`、逃生
  `BRIDGE_DISK_RETENTION_DISABLED`/`BRIDGE_RETENTION_APPLY_DISABLED` 语义不变。
- **双写面**：无。单一破坏性 writer 仍是 `deploy/disk-retention.py`；wrapper 只编排/记证据，
  manifest 是计划/回滚元数据，不产生第二写入者；旧 archive/backups/watermark/transcript
  双写手保持退役。
- **冲突面（与在飞/已结算未合支重叠）**：
  - `fix/disk-session-git-next-1118-20261223@1f9fb26`：本支 base，未合入 beta；必须先合该支或整支携带。
  - `fix/disk-session-git-prune-0903-20261223@ae4ba5dc`：已结算并已进 beta，同样改
    `deploy/disk-retention.py` 的 session-git 规划；合入前需一次 merge/rebase 审阅。
  - `fix/disk-retention-next-1203-20261223@9862328e`：已结算未合，含同一 apply-manifest 切片的等价实现；
    两者只应合入一份，避免重复/冲突。
  - `fix/disk-retention-r2-1218-20261223@b88811e8`：未合 checkpoint，只有报告骨架，无代码冲突。
  - 未 fetch/改上述分支内容，未删除任何源支。
- **schema/表登记**：新增文件级 JSON schema `bridge-disk-retention-apply-manifest/v1`；
  heartbeat/summary 增补 manifest/reconcile 字段；**无 DB schema/表变更、无迁移**。

## 4. 全流程（资源清单 + 生命周期）

| 资源 | 生命周期/现状 |
|---|---|
| 隔离 worktree `/work/wt-session-git-apply-1218-ca255d73` | 本结算期创建并保留待 merge；不合并、不改共享 checkout。 |
| 会话 tmp `/tmp/session-git-apply-1218-ca255d73` | 仅 disposable 夹具/日志/smoke；结算后可清理。 |
| 远端分支 `fix/session-git-apply-1218-20261223` | 只推此 fix 支；不删源支；merge 后按流程处理。 |
| 生产 session-git / bridge.db / 调度 / 镜像 | 未创建、未修改、未删除；apply 未启用，状态 **UNKNOWN**。 |
| 后台进程/定时任务 | 无。 |

不适用项：生产 apply/canary、部署与定时器切换、真实控制面数据回滚演练均不在本执行器权限内，
留给 keeper/主会话；本支不把隔离 smoke 冒充生产 PASS。

## 5. 修改模块冒烟（真跑，非仅 unit/build）

| 模块 | 确切命令 | rc / 状态原文 |
|---|---|---|
| 新 manifest 夹具（fail-first） | `python3 -m unittest -v deploy.test_disk_retention_apply_manifest`（base+夹具） | rc=1；`FAILED (failures=4)`；`unrecognized arguments: --apply-manifest` |
| 新 manifest 夹具（修复后） | 同上 | rc=0；`Ran 4 tests in 3.456s`；`OK` |
| Makefile 接线 | `make test-disk-retention-apply-manifest` | rc=0；`Ran 4 tests in 3.790s`；`OK` |
| wrapper 真 smoke | `SMOKE_DIR=/tmp/session-git-apply-1218-ca255d73/manifest-smoke TMPDIR=/tmp/session-git-apply-1218-ca255d73 bash scripts/acceptance/disk-retention-apply-manifest-20261223/run.sh` | rc=0；`DRY_MANIFEST_OK items=3 planned_bytes=16845 sha=7a960dc5fb4f`；`APPLY_MANIFEST_OK items=3 reclaimed=16845`；`ESCAPE_OK rc=0 escape=on halted=true writes=0 manifest_absent=true`；`SMOKE_RC=0` |
| R2 真 smoke 回归 | `SMOKE_DIR=/tmp/session-git-apply-1218-ca255d73/r2-smoke TMPDIR=/tmp/session-git-apply-1218-ca255d73 bash scripts/acceptance/disk-retention-apply-r2-20261223/run.sh` | rc=0；`SMOKE_JSON={... "mode":"apply","reclaimed_bytes":16843,"apply_gate":"passed","command_rc":0 ...}`；`SMOKE_RC=0` |
| 统一 retention 主回归 | `python3 deploy/test_disk_retention.py` | rc=0；`Ran 19 tests in 160.572s`；`OK` |
| apply gate 合同 | `python3 deploy/test_disk_retention_apply_gate.py` | rc=0；`Ran 5 tests in 0.445s`；`OK` |
| cron/systemd 安装器 | `python3 deploy/test_disk_retention_cron_install.py` | rc=0；`Ran 12 tests`；`OK` |
| 冷启接线 | `python3 deploy/test_disk_retention_wiring.py` | rc=0；`Ran 4 tests`；`OK` |
| 生产 apply 包装 | `python3 deploy/test_retention_apply_prod.py` | rc=0；`Ran 8 tests in 9.753s`；`OK` |
| R2 apply 回归 | `python3 deploy/test_disk_retention_apply_r2.py` | rc=0；`Ran 6 tests`；`OK` |
| R2 enable 回归 | `python3 deploy/test_disk_retention_enable_r2.py` | rc=0；`Ran 5 tests`；`OK` |
| session-git next 验收 | `python3 deploy/test_session_git_next_acceptance.py` | rc=0；`Ran 6 tests`；`OK (skipped=1)` |
| lifecycle registry | `python3 scripts/validate-lifecycle-registry.py` | rc=0；`GREEN registry=docs/lifecycle-registry.md rows=111 ...` |
| 语法 | `python3 -m py_compile deploy/disk-retention.py deploy/retention-apply-prod.py deploy/test_disk_retention_apply_manifest.py` | rc=0 |

纯文档：`docs/disk-retention.md`、`docs/lifecycle-registry.md` 由上述 registry validator 与
manifest 字段断言核对，无独立运行时冒烟。

## 6. 新问题 / 剩余风险

1. **生产控制面状态 UNKNOWN**：本执行器无控制面 cron/systemd/docker/state/heartbeat 视图；
   未执行任何生产删除或 apply 启用。需 keeper 在控制面审 dry-run 清单后合入并回填真实证据。
2. **wrapper 默认不落 dry-run 清单**：只有显式传 `--apply-manifest` 才把清单路径交给子进程；
   生产接线前应在调用处显式传入，先 dry-run 审核再带 `--expect-manifest` apply。
3. **分支叠加依赖**：本支基于未合入的 `1f9fb26`；merge 批需先合该支或整支携带，并处理与
   prune-0903 / next-1203 的同文件重叠。

## 7. 结算 / Push 自检

- 代码/夹具/文档/smoke 提交：`9b65ab3a`（已推送 `origin/fix/session-git-apply-1218-20261223`）。
- 仅推送本 fix 支；`main`/`beta` 未推送；未删除源分支。
- 本报告提交后再 push，并以 `git ls-remote origin refs/heads/fix/session-git-apply-1218-20261223`
  自核远端头；随后 `lane_notify done`。
- Settlement: **pending merge**；生产 apply 保持 **UNKNOWN**，不当作 PASS。

`SESSION-GIT-APPLY-1218-DONE`
