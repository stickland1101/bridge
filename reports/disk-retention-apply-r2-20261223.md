# Disk Retention Apply R2 — 真开补口 + 硬出口/逃生验证（2026-12-23）

- Branch: `fix/disk-retention-apply-r2-20261223`（仅此分支可推送；不推 `main`/`beta`）
- Host: `11b55cf0efbd`（执行器隔离 checkout `/work/bridge-diskret2`；无生产控制面视图）
- Base: `main@493e7246` + 8067 baseline merge + 8096 baseline merge
- Marker: **仅在本分支 push 且 `git ls-remote` 自检后追加**（见文末）
- Settlement: **已实现/已验证，待推送+待合入**；生产控制面实际状态仍为 **UNKNOWN**

## 1. 现网/仓内形态核对与 fail-first（先证缺口）

### 1.1 接线/调度/告警形态（代码与仓内证据）

- 单一破坏性写入器：`deploy/disk-retention.py`；默认 dry-run，`--apply` 需
  `--apply-ack keeper-reviewed-dryrun`（或 policy env），缺/错 ack rc=2 零写入。
- 调度：仓内 `deploy/cron/bridge-disk-retention.cron` 与
  `deploy/systemd/bridge-disk-retention.service` 为活跃 apply 行
  `--heartbeat ... --apply --apply-ack keeper-reviewed-dryrun`；
  `install.sh --enable` 默认渲染 dry-run 预览行，只有显式 `--apply --apply-ack` 才安装 apply 行；
  两个 Docker 部署脚本默认按 policy ack 安装 apply，显式置空 env 才只装 dry-run。
- 旧双写手：`deploy/retention-converge.sh` 停用旧 archive/backups/watermark/transcript
  timer/cron，并注释 legacy `session-backups-retention.py` crontab 行；两个 Docker 部署脚本
  在安装统一接线前执行该收敛脚本，失败中止部署。
- 水位告警现形：旧 `bridge-disk-watermark-governor` 定时器退役，水位治理并入统一
  `disk-retention.py`；触发低/临界水位时通过 `write_lane_alert` 写 lane-inbox
  `disk-watermark-alerts`（`external_id=disk-retention`、marker
  `DISK-WATERMARK-CRITICAL-ALERT` / `DISK-WATERMARK-LOW-ALERT`、schema
  `disk-watermark-alert/v1`、默认仅 critical tier 告警、冷却 3600s）；消费方
  `internal/diskalert` 只读该 lane-inbox。新 schedule 是否在真实控制面运行无本机证据。
- 生产控制面状态：本执行器无 `~/.local/state/bridge`、无 crontab、无 systemd/docker
  生产视图；因此**不能证明生产 apply 已真实启用或未启用**，实际状态保持 `UNKNOWN`，
  本分支不把隔离验证冒充控制面已生效。

### 1.2 Fail-first 实测（修改前基线，isolated `/tmp/diskret2-9d80ad0a`）

| 缺口 | 修改前命令/夹具 | 修改前结果（观察到的问题） |
|---|---|---|
| “已启用”核验只看 heartbeat 新鲜度，不看 mode | apply cron 已装 + 新鲜 `mode=dry-run, apply_gate=not-requested` heartbeat；`bash deploy/disk-retention-cron/install.sh --check --apply --apply-ack keeper-reviewed-dryrun --cron-file $D/cron-apply --log $D/disk.log --heartbeat $D/hb.json --require-fresh --no-smoke` | **rc=0**（把仅跑过 dry-run 误判为 apply 已运行/正常） |
| shadow 到期只是元数据，不阻断 apply | policy 副本 `shadow.exit_date=2026-12-01`，40 天前 settled transcript + `disk-retention.py --apply --apply-ack keeper-reviewed-dryrun --now 1798000000` | **rc=0**，`mode=apply halted=false actions=1`，实际删除/归档并 `reclaimed_bytes=3102`（到期后仍盲删） |
| 无显式 retention 出口命令 | `python3 deploy/retention-apply-prod.py --exit-schedule --cron-file $D/cron-apply` | **rc=2** `unrecognized arguments: --exit-schedule` |
| 默认安装不是 apply | `install.sh --enable` 后 `install.sh --check --apply --apply-ack ... --require-fresh` | rc=1 `unsafe: apply 模式但活跃调度行未启用 --apply`（确认安装器 safe default；显式 `--enable --apply --apply-ack` 后通过） |

## 2. 最小修复（仅补真开所需安全/出口缺口）

1. **apply heartbeat 严格证明**（`deploy/disk-retention-cron/install.sh`）：
   `--check --apply --require-fresh` 除新鲜度外，还要求 heartbeat JSON 为
   `schema=bridge-disk-retention-heartbeat/v1`、`mode=apply`、`apply_gate=passed`、
   非 halted/escape；新鲜 dry-run/blocked heartbeat 拒绝 rc=1（`heartbeat not apply`
   并打印具体字段），dry-run check 保持兼容。
2. **硬退出代码化**（`deploy/disk-retention.py` + `deploy/retention-apply-prod.py`）：
   解析 policy `shadow.exit_date`（UTC 当日 00:00 边界），summary 新增
   `shadow.enforced/expired/expires_at` 与 `retention_exit`；到期后 `--apply` 在
   lock/state/heartbeat/evidence/调度/树写入前返回 **rc=2 零写入**
   （`event=retention_exit state=expired action=halt`、summary
   `mode=dry-run/halted=true/skipped=retention-exit-expired/reclaimed_bytes=0`）；
   需新证据/新 policy 重新登记，不自动续期。逃生开关仍优先且完全 inert rc=0。
3. **保留 retention 出口/回滚命令**（`deploy/retention-apply-prod.py`）：
   新增 `--exit-schedule`（别名 `--disable-schedule`），只经 `install.sh --disable`
   移除受管 cron/systemd 目标（保留日志/无关文件，不删数据，不需要 ack，到期后仍可用；
   与 `--apply`/`--install-schedule` 同用 rc=2 拒绝）；`BRIDGE_RETENTION_APPLY_DISABLED=1`
   下仍零写入并优先于 exit。
4. **文档/registry/Makefile**：`docs/disk-retention.md` 补字段、严格 heartbeat、到期阻断、
   `--exit-schedule` 与首轮 apply 后严格 check 说明；`docs/lifecycle-registry.md`
   `disk-retention-dryrun-owner` 行补严格校验/代码硬到期/exit-schedule 登记；
   `Makefile` 新增 `test-retention-apply-r2`。未新增默认删除路径，未放宽 ack/escape/水位阈值。

## 3. 测试矩阵（最终复跑，`TMPDIR=/tmp/diskret2-9d80ad0a`）

| 模块 | 精确命令 | 结果 | rc |
|---|---|---|---|
| R2 新回归 | `python3 deploy/test_disk_retention_apply_r2.py -v` | 6 tests OK | 0 |
| 统一 retention 主回归 | `python3 deploy/test_disk_retention.py -v` | 19 tests OK（冷 Go 构建缓存已热） | 0 |
| 生产 apply 包装回归 | `python3 deploy/test_retention_apply_prod.py -v` | 8 tests OK | 0 |
| apply gate 合同 | `python3 deploy/test_disk_retention_apply_gate.py -v` | 5 tests OK | 0 |
| cron/systemd 安装器 | `python3 deploy/test_disk_retention_cron_install.py -v` | 12 tests OK | 0 |
| 冷启接线 | `python3 deploy/test_disk_retention_wiring.py -v` | 4 tests OK | 0 |
| 8096 启用前验收 | `bash scripts/acceptance/disk-retention-enable-gate-20261223/run.sh` | `ACCEPT_RC=0` | 0 |
| session-backups 回归 | `python3 deploy/test_session_backups_retention.py` | OK | 0 |
| session-archive 回归 | `python3 deploy/test_session_archive_retention.py` | OK | 0 |
| watermark governor 回归 | `python3 deploy/test_disk_watermark_governor.py` | OK | 0 |
| transcript retention 回归 | `python3 deploy/test_transcript_retention.py` | OK | 0 |
| Makefile 入口 | `make test-retention-apply-r2` | OK（6 tests） | 0 |

R2 新回归覆盖：fail-first dry-run heartbeat 被拒/真 apply heartbeat 通过；默认 dry-run 调度被
apply check 拒绝→显式 apply 安装→exit 后 check 失败；直跑与 wrapper 到期 apply 均 rc=2
严格零写入（树 hash 不变，无 lock/state/heartbeat/evidence/cron）；escape 零写且优先；
exit-schedule 只删受管目标、保留无关文件/日志、与 apply 冲突拒绝；隔离真实 apply 回收
>0、0600 evidence、df before/after/delta 齐全。

修改后关键复核输出：

- 新鲜 dry-run heartbeat + apply check：**rc=1**，
  `apply heartbeat invalid: mode='dry-run', apply_gate='not-requested'` /
  `heartbeat not apply`（修前 rc=0）。
- 到期 policy 直跑 apply：**rc=2**，`retention_exit state=expired action=halt`，
  `mode=dry-run halted=true skipped=retention-exit-expired reclaimed_bytes=0`，
  transcript SHA256 前后一致，无 lock/state/heartbeat/gz（修前 rc=0 且删 3102 bytes）。
- `--exit-schedule`：**rc=0**，`action=schedule-disabled`，受管 cron 移除，日志保留
  （修前 rc=2 参数不支持）。

## 4. 真实 retention-round smoke（隔离可丢弃根，apply 模式，附回收量证据）

- 模块：`scripts/acceptance/disk-retention-apply-r2-20261223/run.sh`
- 精确命令：
  `SMOKE_DIR=/tmp/diskret2-9d80ad0a/retention-r2-smoke TMPDIR=/tmp/diskret2-9d80ad0a bash scripts/acceptance/disk-retention-apply-r2-20261223/run.sh`
- 夹具（仅 `$SMOKE_DIR`）：1 个 40 天前 settled `acp-transcripts/a/old.jsonl`（约 9 KiB）
  + 5 个 4096B settled session-backups（1h–5h 前，`SETTLED-SESSIONS-MIGRATED` 存在）；
  `--disk-free-gib 9.0` 进入 low tier；`--skip-images --no-alert --bridge-db $SMOKE_DIR/bridge.db`
  防止触碰真实路径；`--now 1797975000`（2026-12-22 21:30 UTC，早于 2026-12-28 硬到期）；
  wrapper 真实 `--apply --apply-ack keeper-reviewed-dryrun`。
- 结果（**rc=0**）：
  - `mode=apply`、`apply_gate=passed`、`tier=low`、`actions=3`、`reclaimed_bytes=16843`
  - `old.jsonl` 已归档校验后删原，`old.jsonl.gz=218 bytes`
  - backups 由 5 份裁到 3 份：`20261220-000000`、`20261221-000000`、`20261222-000000`
  - evidence：`/tmp/diskret2-9d80ad0a/retention-r2-smoke/evidence.json`（mode `0600`，
    `schema=retention-apply-evidence/v1`，含 `df.before/after/delta_free_bytes`、disk summary
    `reclaimed_bytes=16843`、`retention_exit.expired=false`、exit_date `2026-12-28`）
  - heartbeat：`mode=apply`（`$SMOKE_DIR/heartbeat.json`）
  - df 证据：`before=108239142912`、`after=108206764032`、`delta_free_bytes=-32378880`
    （共享执行器同期其他进程写入导致 df 负抖动；本 smoke 的回收量以工具 summary
    `reclaimed_bytes=16843` 与文件级 218B gz / 2×4096B backup 删除互证）

## 5. Registry surface 列表（改动/核对）

- `docs/lifecycle-registry.md`：`disk-retention-dryrun-owner` 行（**已改**：补严格 apply
  heartbeat、代码/包装硬到期、`retention-apply-prod.py --exit-schedule`；保留
  `production apply enabled`、`≤24h`、hard expiry `2026-12-28`，未改日期/owner）
- `deploy/cron/bridge-disk-retention.cron`（核对：仓内活跃 apply 行带
  `--apply --apply-ack keeper-reviewed-dryrun --heartbeat`）
- `deploy/systemd/bridge-disk-retention.service`（核对：同上 apply 参数）
- `deploy/disk-retention-policy.json`（核对：dry-run default、ack、escape、shadow exit
  `2026-12-28`、watermark/告警配置未放宽）
- `deploy/disk-retention.py`（**已改**：硬到期执行 + summary metadata）
- `deploy/retention-apply-prod.py`（**已改**：到期零写 gate + `--exit-schedule`）
- `deploy/disk-retention-cron/install.sh`（**已改**：apply heartbeat 严格内容校验）
- `deploy/retention-converge.sh`、`deploy/docker/run-control-{docker,compose}.sh`
  （核对：旧双写手退役/部署接线/`--require-fresh` 现有路径，未改）
- `docs/disk-retention.md`、`Makefile`（**已改**：运行/退出语义与 R2 测试入口）
- `reports/disk-retention-apply-r2-20261223.md`（本报告）

## 6. 逃生与 retention 退出标准

- **逃生（全停零写）**：`BRIDGE_RETENTION_APPLY_DISABLED=1` 或底层
  `BRIDGE_DISK_RETENTION_DISABLED=1` / `--disabled`；wrapper rc=0、`escape=on`、
  `halted=true`、`writes=0`，不建锁/state/heartbeat/evidence、不启子进程、不改调度/树。
- **硬退出（fail-closed）**：`shadow.exit_date=2026-12-28` UTC 00:00 起 `--apply` 阻断
  rc=2 零写入（`retention-exit-expired`）；要延期只能重新登记新证据/新 policy，不能只改
  shadow 不退出。`--exit-schedule`（或 `install.sh --disable` / `--enable` 不带 `--apply`）
  只撤受管调度，不删数据，到期后仍可用。
- **≤24h 切流验收**：首轮 apply 后核对 `summary.reclaimed_bytes/actions`、无错误日志，
  第二轮幂等（无新候选时接近 0），严格
  `install.sh --check --apply --apply-ack keeper-reviewed-dryrun --require-fresh` 必须看到
  `mode=apply/apply_gate=passed` heartbeat；异常 ≤24h 内逃生停机并回滚 dry-run。

## 7. New issues / 剩余风险

1. **生产控制面状态 UNKNOWN**：本机无控制面 cron/systemd/docker/state 视图，未在真实
   控制面执行任何删除或安装；需 keeper 在 `hcss-ecs-47d5` 审核 dry-run/告警后合入并在部署/
   首次 apply 后提供真实 heartbeat 与回收证据。
2. **部署切换到 apply 时的严格 heartbeat 过渡**：若部署前已存在新鲜的旧 dry-run
   heartbeat，安装 apply 调度后的 `--check --apply --require-fresh` 会按新规则 fail-closed
   （拒绝把旧 dry-run 当 apply 证明），直到 apply 调度首次跑出 `mode=apply` heartbeat。
   这是预期安全行为，但部署窗口需按首轮 tick 后再验或按 runbook 审核后执行；不要伪造
   heartbeat 绕过。
3. **共享宿主 df 抖动**：smoke 的 `df_delta_free_bytes` 受同机其他进程影响可为负，回收量
   以工具逻辑 `reclaimed_bytes` 与文件级归档/删除证据为准；生产核验需在有稳定基线的
   控制面记录 df before/after。
4. 冷 Go 构建首次超时是执行器模块缓存下载慢，缓存热后 `test_disk_retention.py` 19 tests
   rc=0，非产品缺陷。

## 8. 结算状态

代码、测试、真实隔离 smoke 证据均已落盘；仅允许推送分支
`fix/disk-retention-apply-r2-20261223`，不推 `main`/`beta`。推送并 `ls-remote` 自检后追加
marker；合入前 settlement 保持 **pending merge**。

## 9. Push / ls-remote 自检与 Marker

- 首次分支推送：`git push -u origin fix/disk-retention-apply-r2-20261223` 成功（仅该分支；
  `main`/`beta` 未推送）。
- 自检命令：`git ls-remote origin refs/heads/fix/disk-retention-apply-r2-20261223`
  → `43d012c2c7e4a666242b870e5f5684810910a199`，与本地 HEAD 一致后才写本 marker。
- Settlement 保持 **pending merge**（待合入 `main`；不在本分支合并/推送 main/beta）。

`DISK-RETENTION-APPLY-R2-DONE`
