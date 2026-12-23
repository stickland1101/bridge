# 控制面磁盘分级保留（单一策略源）

本文件定义控制面磁盘保留的统一入口 `deploy/disk-retention.py` 与单一真相源策略
`deploy/disk-retention-policy.json`。目标是源码级根治，不手工删除；不引入第二套与现有
retention 平行的实现，而是把仓内已验证的归档、备份、水位与分支合并判定复用到一个
可 dry-run、可加锁、可限流、可逃生、日志结构化的编排器里。

## 1. 单一真相源策略

`deploy/disk-retention-policy.json`（`schema=bridge-disk-retention-policy/v1`）集中定义：

| 项 | 值/来源 | 说明 |
|---|---|---|
| 水位阈值 | `watermark.critical_below_gib=8.5`、`low_below_gib=9.5`（GiB） | 由实测 `statvfs` 空闲字节驱动；测试/演练可用 `--disk-free-bytes`/`--disk-free-gib` 注入，仅用于覆盖测量值，不在代码内写死预估数字 |
| tier 动作 | `normal`：仅归档；`low`：归档 + 备份清理 + 已结算且已推/已合 session-git 回收 + 已结算旧 lane-inbox 目录清理 + `bridge.db` lane_events/lane_inbox/WAL 维护；`critical`：再加“最旧已归档且过保留期的 `.jsonl.gz`”删除 | 每轮都显式输出 `actions_log`（含各动作布尔值与 escape 状态） |
| 转录 | `archive_after_days=14`、`archive_retention_days=90`、`settle_seconds=1.0` | 在飞（近期 mtime 守卫或尾部未结算）绝不压缩/删除；已结算且过期先归档压缩、校验解压+sha256、写 JSONL 索引后才删原文件 |
| session-backups | `max_count=3`（2026-12-22 指标修正，原 6；`_dir_bytes` 是 apparent 字节，硬链接会高估，先以固定槽位 3 收敛，删除新增一份后触发 delete-one-add-one）、`max_age_hours=24`、`max_total_bytes=1GiB`、`migration_gate=SETTLED-SESSIONS-MIGRATED` | 保留最新 N 份与 `latest`；迁移门缺失/空/符号链接时 fail-closed 不删；仓内脚本+安装说明见 `docs/session-backups-retention.md` |
| session-git | `keep_per_session=8`、`history_max_bytes=67108864`（64MiB，0 关闭字节上限）、`settled_after_hours=24`、`latest_max_age_hours=72`、`source_gone_after_hours=168`、`source_gone_keep_per_session=1`、`session_max_age_hours=720`、`integration_refs` 含 origin/main、origin/beta 等 | 每会话按时间从新到旧连续保留：最多 8 份且总表观字节不超过 `history_max_bytes`（最新一份永不因超限删除）；仅当 tier 允许（low/critical）且快照已结算、工作树干净时才可回收。仓库/head 存在时要求分支可验证已合入 integration ref 或已推到远端；控制面上 repo path 不存在（执行器租约已回收）是生产常态：只有 repo path 全部不存在、每行 head 格式合法且干净时才按 source-gone 处理；超过 168h 后每会话只保留最新 1 份恢复点、其余历史可回收，根级 latest 在有更新历史时视为冗余；会话整体空闲超过 720h 也只解锁最新恢复点之外的历史，最新恢复点永不自动回收。近期写入、dirty、畸形、head 缺失/非法、可见仓库但未合入等不确定项一律保留；summary 的 `session_git` 块输出计数与 skip_reasons |
| lane-inbox | `root=~/.local/state/bridge/lane-inbox`、`settled_after_hours=72`（默认 >3 天可配，2026-12-22 事故证据阈值带注释）、`alert_lanes=[disk-watermark-alerts]` | 复用 `deploy/lane_inbox.py` 的 `list_lanes/load_lane/classify/validate_done_fields`；只删尾部为合法 `done` 且全目录事件 >3 天的已结算 lane 目录；未结算（start/blocked/milestone）、gap/重复/畸形、近期、告警 lane 恒 `skip`；文件系统目录与 DB `lane_inbox` 表都覆盖 |
| bridge-db | `path=~/.local/state/bridge/bridge.db`、`bridge_bin_env=BRIDGE_BIN`、`lane_events{max_age_days=30,max_rows=200000}`、`lane_inbox{max_age_days=30,max_rows=200000}`、`wal_checkpoint_mode=TRUNCATE` | 不在 Python 内直接删库：复用 `bridge db prune-lane-events` / `prune-lane-inbox`（age first + newest-row cap 双限，仅显式维护路径删除、dry-run 走 `OpenSnapshotReadOnly`：复制 DB/WAL/SHM 到私有临时目录并以 `mode=ro` 回放 WAL 的一致快照，源树只读不写，避免 `immutable=1` 忽略 WAL 导致清单小于 apply 范围）与 `bridge db checkpoint-wal`（dry-run 仅 `stat -wal` 零打开，apply 后返回 `wal_bytes_after`；`-wal-mode` 非法值即使 DB 缺失也 fail-closed rc≠0）；候选字节为 ESTIMATE，受单轮 cap 截断 |
| 安全轨 | 默认 dry-run；`escape_env=BRIDGE_DISK_RETENTION_DISABLED` 或 marker 文件 `~/.local/state/bridge/disk-retention.disabled`（`--disabled-file`/`BRIDGE_DISK_RETENTION_DISABLED_FILE` 可覆盖）；`max_reclaim_bytes_per_round=2GiB`；flock 锁 | 逃生开关命中时输出 `event=escape` + `summary.escape=on/halted=true`，零写入；锁被占输出 `summary.skipped=lock-held` 并零写入返回 0 |
| 水位告警 | `alerts.enabled=true`、`tiers=[critical]`、`cooldown_seconds=3600`、`lane_inbox_root=~/.local/state/bridge/lane-inbox`、`lane_id=disk-watermark-alerts` | 复用 `deploy/disk-watermark-governor.py:write_lane_alert` 的 v1 lane-inbox 格式（不写第二套）；critical 时写 `kind=blocked`、`marker=DISK-WATERMARK-CRITICAL-ALERT`、`source=disk-retention` 事件，冷却期内不重复写；写失败只在 summary 记 `alert_error`，不影响保留动作 |
| apply 门 | `apply_gate.enabled=true`、`ack=keeper-reviewed-dryrun`、`ack_env=BRIDGE_DISK_RETENTION_APPLY_ACK` | `--apply` 必须同时给 `--apply-ack keeper-reviewed-dryrun` 或该 env；缺失/不匹配时 `event=apply_gate state=blocked`、summary `mode=dry-run/apply_gate=blocked/reclaimed_bytes=0`、rc=2，且在创建锁之前返回、不写 heartbeat/state/lock，保证全零写入；部署脚本默认取 policy ack，显式置空 env 才只装 dry-run 预览 |
| 保护名单 | `protection.codeg_data_paths`（`~/.local/.codeg`、`~/.codeg`、`~/.config/codeg`、`~/.local/state/codeg`）+ `protection.rollback_images`（线上 + 最新 2 回滚，由 `deploy/image-retention.py` 负责） | 任何命中的候选强制转 `skip`（`protected-path:*`）并计入 `limit_hits.protected_paths`；回滚镜像语义不在本工具内重写 |
| 旧镜像 | 仅点名，不在本工具范围 | 由既有 `deploy/image-retention.py` 负责；部署成功链由 `deploy/deploy-cleanup.py` 复用其规划/删除，保 live+2 回滚镜像 |
| shadow 出口 | `shadow.exit_date=2026-12-28`（与 registry hard expiry 一致，不延长）、`verify_within_hours=24`、`halt_rollback_within_hours=24`、`owner=keeper/main-session (hcss-ecs-47d5 control-plane owner)`、`cutover_condition` | dry-run 默认写 `disk-retention-shadow.json` 的 would-delete 清单+金额；到期前 keeper 审阅并切 `--apply`；首轮 apply 后 ≤24h 内完成结果核验/第二轮幂等验证，出现异常 ≤24h 内用逃生开关停机并回滚 dry-run，2026-12-28 硬退出，不允许只 shadow 不退出 |
| 部署链清理 | `deploy/deploy-cleanup.py` + `deploy/deploy_agent.py` PASS 路径 | 仅 `--status PASS` 且 `--apply` 才删旧镜像/旧 DB snapshot（保最新 1 份+当前 run）/`-bak-` 容器；FAILED/ROLLED_BACK/UNKNOWN 零删除，清理失败不回滚成功部署 |

阈值是策略配置，不是事故期估算值；事故证据（2026-12-21 控制面剩余约 5.3G、
acp-transcripts 约 4.2G、session-backups 约 3.0G、session-git 约 1.4G、bridge.db 约
192M）只用于排序优先级，不写进代码或策略阈值。

## 2. 三类数据假设表（生产者 / 消费者 / 在飞口径）

| 数据类 | 生产者 | 消费者/恢复路径 | 在飞或不确定判定（保守：不确定=保留） |
|---|---|---|---|
| 转录 `acp-transcripts` / `.pi` sessions | codeg / pi 会话写入；路径解析见 `cmd/bridge/laneq.go:defaultSettleTranscriptsDir` 与 `internal/keepersnap/keepersnap.go` | `session-archive-retention.py` 归档索引查询、`cmd/bridge` transcript 分析、`laneq --settle-transcripts` | mtime 落在 7 天强守卫内；或尾部最后事件不是 ACP `turn_end` / pi assistant `stopReason=stop`；或双 stat 稳定窗内仍在变化；分类跳过原因显式含 `in-flight`/`skip-inflight`/`uncertain` |
| session-backups | 仓外 colab-lab `session_backup_cron.sh` 写入带 `YYYYMMDD-HHMMSS` 目录到 `~/.local/state/colab-lab/session-backups` | 会话恢复 / 已结算会话迁移 | 最新一份与 `latest` 目标永远保护；迁移门 `SETTLED-SESSIONS-MIGRATED` 缺失/空/非普通文件时整类不删（`gate-blocked`）；只处理命名合法且 realpath+inode 复验通过的根内目录 |
| session-git 快照 | `cmd/acp-remote/session_git_snapshot.go` 每 90s 写 `~/.local/state/bridge/session-git/<key>.json` 与 `<sid-or-key>/snapshot-<unixnano>.json`，自身按份数（8）与字节预算（64MiB）裁剪 | lane 追踪/重连恢复读取快照（`latestControlPlaneSnapshot` 取根级 latest 与历史最新一份的较新者，因此删冗余 latest 不丢恢复点） | 每会话保留最新至多 8 份且合计不超过 64MiB（最新一份始终保留），根级 latest 保留 72h；快照年龄 <24h、近期根级 writer、dirty、畸形、仓库可见但未合入/未推，均 skip；repo path 全部不存在时按 `source_gone_after_hours` 保留最新恢复点、超过 `session_max_age_hours` 也只回收最新恢复点之外的历史；head 缺失/非法或 dirty 一律保留 |
| 6242 retention 部署载荷 | 当前 beta 分支未找到 6242 payload 文件；部署状态 UNKNOWN | 不假设其存在或已部署 | 本路复用仓内现有 retention 模块，不新增第二套 payload，不把 UNKNOWN 当 PASS；生产实际启用由主会话/keeper 在现场核对 |
| bridge.db lane_events/lane_inbox/WAL | `internal/bridgedb/retention.go:PruneLaneEvents/PruneLaneInbox/CheckpointWAL`、`cmd/bridge/db.go db prune-lane-events/prune-lane-inbox/checkpoint-wal` | 控制面查询/审计/lane 跟踪/lane inbox 表 | dry-run 零写（passive read-only / 只 `stat` `-wal`）；apply 单事务双限 prune + WAL checkpoint；默认 `normal` tier 显式 `defer-tier-normal`，low/critical 才启用；原始 `prune-events` 仍由既有 DB maintenance 接线独立治理 |

### 复用 vs 新建

- **复用（未复制逻辑）**：`deploy/session-archive-retention.py`（尾部结算分类、7 天守卫、
  原子 gzip+解压/sha256 校验、索引写读、gzip 体积测量）、
  `deploy/session-backups-retention.py`（`plan()` 纯规划、迁移门、命名/realpath/inode
  安全复验、目录字节统计）、`internal/branchcleanup` 的“合并/pushed 才可删，否则拒绝”
  判定语义（session-git 通过本地 `git merge-base --is-ancestor` / `branch -r --contains`
  实现，不联网、不输出凭据）；现有 cron/systemd 接线风格。
- **新建**：`deploy/disk-retention-policy.json`（单一真相源）、
  `deploy/disk-retention.py`（统一编排/清单/锁/限流/结构化日志）、
  `deploy/test_disk_retention.py`、`deploy/cron/bridge-disk-retention.cron`、
  `deploy/systemd/bridge-disk-retention.{service,timer}`、本文件与 `Makefile` 测试入口。

## 3. 工具与 dry-run 清单

默认 dry-run，`--apply` 才执行；两者使用同一份计划，所以清单预测的
`summary.reclaimed_bytes` 与首次 apply 的实际值一致（归档节省量用同一 gzip 参数只计数
不落盘测量，且 gzip header 不写临时路径保证确定性）。

```sh
# 给定临时目录树做 dry-run 清单（不写树）
python3 deploy/disk-retention.py --root /tmp/tree --config deploy/disk-retention-policy.json \
  --index /tmp/tree/archive-index.jsonl --lock /tmp/tree/lock --state /tmp/tree/state.json \
  --disk-free-gib 8.0

# 仅临时树真实执行一轮（生产必须 keeper 先审 dry-run 再启用）
python3 deploy/disk-retention.py --root /tmp/tree --config deploy/disk-retention-policy.json \
  --index /tmp/tree/archive-index.jsonl --lock /tmp/tree/lock --state /tmp/tree/state.json \
  --disk-free-gib 8.0 --apply --apply-ack keeper-reviewed-dryrun
```

### 3.1 Apply 清单、同口径对账与回滚说明

`--apply-manifest <path>` 在 dry-run 与 apply 共用同一 JSON 清单（schema
`bridge-disk-retention-apply-manifest/v1`，原子写 0600）；apply 未显式给路径时默认写到
state 同目录的 `disk-retention-apply-manifest.json`。清单在任何数据变更前先落盘
`phase=planned`，apply 完成后更新为 `phase=completed`（失败为 `partial`），包含：

- `plan_sha256`：按 `(data_class, path, action, bytes)` 排序后的计划摘要；dry-run 与 apply
  共享同一 planner 与同一摘要算法。
- `items[]`：仅列非 skip 的 allowlist 可回收候选，每项含 `reclaimable=true`、`action`、
  `bytes`、`reversible`、`recovery`（如 `local-recoverable-from-archive` /
  `external-backup-only` / `regenerate-from-source-or-backup`）与逐项 `rollback` 指令；
  未知 op 或没有回滚指令的候选在 cap 前强制降级为 `skip/no-rollback-instruction`，
  apply 永不执行。
- `safety`：`in_flight` / `not_expired` / `uncertain` / `round_cap` / `protected` /
  `rollback_missing` 计数，便于核对超限/保留期/在飞保护确实未被选中。
- `reconcile`：apply 复用同一 `--apply-manifest` 路径（或显式 `--expect-manifest`）时，
  若该路径存在 `mode=dry-run` 清单则先对账 `plan_sha256` 与候选集合；发生漂移（例如
  dry-run 后新增了可回收数据）时 apply 在变更任何数据前 **rc=2 拒绝**，输出
  `event=reconcile state=blocked reason=plan-drift`、summary `mode=dry-run halted=true
  skipped=plan-drift reclaimed_bytes=0`，并保持 dry-run 清单与数据树不变。

逃生开关默认关闭（`BRIDGE_DISK_RETENTION_DISABLED` / `BRIDGE_RETENTION_APPLY_DISABLED`
未设且未传 `--disabled`），默认仍是 dry-run；命中逃生时 rc=0 全停零写入且不写清单。
`deploy/retention-apply-prod.py` 透传 `--apply-manifest` / `--expect-manifest`，并把
manifest 路径、`plan_sha256` 与 reconcile 结果写入 0600 evidence 与 wrapper summary。

输出为 stdout JSON lines：

- `event=item`：`data_class`、`path`、`action`（候选：`archive` /
  `delete-backup` / `reclaim-session-git` / `delete-expired-archive` /
  `delete-lane-inbox` / `prune-lane-events` / `prune-lane-inbox` / `checkpoint-wal`；跳过：
  `skip`）、`bytes`（可回收字节，DB 为 ESTIMATE）、`reason`（如 `in-flight-recent-mtime`、
  `skip-inflight`、`uncertain-*`、`keep-newest-per-session`、
  `archive-index-missing`、`archive-verify-failed`、`gate-blocked`、
  `defer-tier-normal-*`、`round-cap`）、`mode`，apply 时附 `applied`。
- `event=summary`：`mode`（`dry-run`/`apply`）、`tier`、`escape`、`halted`、
  `actions_log`、`reclaimed_bytes`、`actions`、`skipped`、`free_bytes`、
  `free_source`、`max_reclaim_bytes`、`missing_roots`、`errors` 等，并带：
  - `watermark`：`tier/free_bytes/source/measure_path/low_below_gib/`
    `critical_below_gib/thresholds_source`（水位值 + 来源）；
  - `retention`：`source`（策略文件）、`schema`、实际六个 `roots`
    （含 `lane_inbox`/`bridge_db`）、
    `transcripts/session_backups/session_git/lane_inbox/bridge_db` 保留量配置、
    `max_reclaim_bytes` 与其 `max_reclaim_bytes_source`（CLI/env/policy）；
  - `shadow`：`records_path/exit_date/cutover_condition/owner/enforced/expired/
    expires_at`；summary 另带 `retention_exit`（`exit_date/expires_at/expired/
    owner`）与 `shadow_records/shadow_would_delete_count/shadow_would_reclaim_bytes/
    shadow_exit_date/shadow_owner`；
  - `threshold_hits`：水位 low/critical 是否命中与当前 tier；
  - `limit_hits`：`round_cap`、`protected_paths` 与 `total` 触限计数；
  - `protection`：codeg 数据保护路径、回滚镜像保留策略与来源。
  - `manifest_path`、`manifest_schema`、`plan_sha256`、`reconcile`（`source`/
    `expected_plan_sha256`/`actual_plan_sha256`/`matched`/`same_caliber`/`mismatches`）
    与 `apply_manifest` 引用块；
  - `apply_gate`：`not-requested`/`passed`/`blocked`（含 `apply_gate_reason`）与确认来源；
  - 告警：`alert_triggered`、`alert_written`、`alert_skipped`（`cooldown`/`disabled`/
    `above-alert-threshold`/`lane-inbox-failed`）、`alert_marker`、`alert_lane_id`、
    `alert_path` 或 `alert_error`。
- 逃生：`event=escape` + summary `halted=true`；硬到期：`event=retention_exit
  state=expired action=halt` + summary `mode=dry-run/halted=true/skipped=
  retention-exit-expired/reclaimed_bytes=0`、rc=2，且在创建锁之前返回（零写入）；
  锁冲突：`event=lock state=held` + summary `skipped=lock-held`；缺配置：
  `event=config_missing` + 空结果 summary 且不崩溃。

关键安全规则：在飞/不确定转录零入选；归档只有解压+sha256+索引成功后才会删原文件；
过期 `.jsonl.gz` 删除必须同时满足 critical tier、超过 `archive_retention_days`、索引中
存在对应 `action=archive` 记录、且当前 gzip 能完整解压并匹配 `bytes_in`；单轮 cap
按计划顺序截断，剩余条目以 `round-cap` 跳过；所有删除前复验 inode/realpath/符号链接。

## 4. 定时接线与迁移序（统一单 writer，不双跑）

仓库交付的定时接线是**单一破坏性 writer**（`deploy/disk-retention.py`）的活跃 apply 行；
安装器/CLI 默认仍是安全 dry-run：

- systemd：`deploy/systemd/bridge-disk-retention.service` 的活跃 `ExecStart=` 带
  `--heartbeat ... --apply --apply-ack keeper-reviewed-dryrun`，注释行保留 dry-run 预览；
  配 `bridge-disk-retention.timer`（每 15 分钟）。`install.sh --enable --systemd-dir DIR`
  默认渲染 dry-run 预览行（`--apply` 行保持注释），只有显式 `--apply --apply-ack <policy ack>`
  才渲染活跃 apply 行。管理真实 user 目录（`${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user`）时
  安装器还会 `daemon-reload` 并 `enable --now` timer；自定义目录默认只写 units，
  `--activate` 强制激活、`--no-activate` 跳过。`--check --apply` 在真实目录（或
  `--require-active-timer`）会验证 timer 已 enabled 且 active，未激活即失败。
- cron：`deploy/cron/bridge-disk-retention.cron`（`/etc/cron.d` 形式）活跃行为 apply（带
  ack 门 + per-run heartbeat），注释行保留 dry-run 预览；`install.sh --enable` 默认切换为
  dry-run 行。cron 与 systemd 二选一，不要同时安装。Alpine/busybox 控制面没有
  `/etc/cron.d`：安装器自动改用 `/etc/crontabs/<user>`（`--cron-style busybox` 可显式指定），
  去掉 user 列与 SysV env 行，crontab 文件 0600；`--cron-style sysv` 可强制旧形态。
- 安装器 `deploy/disk-retention-cron/install.sh` 幂等管理单一目标（`/etc/cron.d/bridge-disk-retention`，
  或 `--systemd-dir DIR` 管理 service+timer；`--enable` / `--dry-run` / `--status` / `--check` /
  `--disable` / `--uninstall`，`--cron-file` 可测临时目标）。`--enable --apply --apply-ack <policy ack>`
  缺 ack 或 ack 与 `apply_gate.ack` 不一致时 rc=2 零写入；重复 enable 原子覆盖，永不产生重复
  调度行或隐式 apply。`--check` 必须带上与目标一致的 `--apply`/`--apply-ack`（默认按 dry-run
  校验，看到活跃 apply 行即 `unsafe`），要求受管文件与期望内容逐字节一致，并在临时缺失根上
  用 `--disk-free-bytes 0` 实跑一轮 dry-run smoke 校验 `mode=dry-run/tier=critical/rc=0`、
  metadata 字段，以及水位告警确实写成 `alert_triggered=true/alert_written=true`（告警写隔离
  的临时 lane-inbox，不碰生产）。`--check --apply` 本身就要求新鲜 heartbeat（无需再显式
  `--require-fresh`）；systemd 行的 `%h` heartbeat 路径会按 `$HOME` 展开后校验。
- **生产 apply/enable 包装**：`deploy/retention-apply-prod.py` 默认 dry-run，`--apply`
  必须带 `--apply-ack <policy ack>`（缺/错 ack 或与 `--image-inventory` 同用均 rc=2 零写入）；
  `BRIDGE_RETENTION_APPLY_DISABLED=1`（及底层各 escape env）为全停零写逃生（rc=0，不建锁/
  state/heartbeat/evidence，不启动子进程/不调用 docker）；每次运行记录 `df` 前后可用字节、
  disk/image 子命令 summary 与各步 rc 到 0600 原子 evidence JSON；`--install-schedule` 经
  `install.sh` 安装（默认 dry-run 行；`--apply` 才渲染带 ack+heartbeat 的活跃 apply 行），
  `--converge` 调 `retention-converge.sh` 退役旧双写手；policy shadow `exit_date` 到期后
  `--apply` 在调度/证据/磁盘动作前 rc=2 零写入（`retention_exit state=expired`），
  `--exit-schedule`（别名 `--disable-schedule`）为 retention 出口/回滚，只移除受管
  cron/systemd 目标（不删数据、不要求 ack、到期后仍可用；与 `--apply` 同用拒绝）。
- **旧双写手收敛**：`deploy/retention-converge.sh` 幂等停用旧
  `bridge-session-archive-retention.timer`、`bridge-session-backups-retention.timer`、
  `bridge-disk-watermark-governor.timer`、`bridge-transcript-retention.timer`，移除对应
  `/etc/cron.d/bridge-{session-archive-retention,session-backups-retention,disk-watermark-governor,transcript-retention,transcript-archive}`，
  并把用户/root crontab 里的 `session-backups-retention.py` 行注释为 `# legacy-retired:`。
  两个部署脚本在安装统一接线前的步骤 `1b` 先执行该脚本，失败即中止部署（拒绝遗留双写手）。
  旧 archive/backups/watermark/transcript 仓内调度文件已退役：archive/backups/transcript
  cron 的活跃 `--apply` 行删除并标 `RETIRED`，archive/backups systemd service 去掉 `--apply`
  （仅 dry-run 预览），watermark governor 降级为 alert-only/delegated（不再执行任何
  `--apply` 子进程，退出码只有 0/2）。
- **部署脚本接线**：`deploy/docker/run-control-compose.sh` 与
  `deploy/docker/run-control-docker.sh` 先调用 `deploy/retention-converge.sh`，再读取 policy
  `apply_gate.ack`：shell env `BRIDGE_DISK_RETENTION_APPLY_ACK` 优先于 control.env 同名键，
  未设时默认用 policy ack 安装单条 `--apply --apply-ack ...` 调度（并记录 ack 来源）；只有
  显式设置 `BRIDGE_DISK_RETENTION_APPLY_ACK=` 空值才只安装 dry-run 预览。安装后的 `--check`
  失败会**中止部署**（不再只告警）；apply 模式总是追加 `--require-fresh`（不再只在
  heartbeat 已存在时追加），因此“装好但从未真跑”不会通过部署。collect-dash
  cron 同理已由 `deploy/collect-dash-cron/install.sh` 与两个部署脚本固化，两个安装器都只原子
  覆盖各自受管目标，不叠加调度行。
- **运行证据/新鲜度**：每次运行（含 dry-run）都把
  `mode/tier/watermark/reclaimed_bytes/alert_written` 原子写入
  `~/.local/state/bridge/disk-retention-heartbeat.json`；被 apply gate 拒绝的调用不写。
  `--check --require-fresh`（`--max-heartbeat-age-minutes`，默认 45）在 heartbeat 缺失
  （从未真跑）或过旧（已停跑）时 rc=1；`--check --apply` 隐含同样的 freshness 要求；
  与 `--apply` 同用时还要求最新 heartbeat 的
  schema=v1、`mode=apply`、`apply_gate=passed`，新鲜 dry-run/blocked heartbeat 会被
  拒绝（rc=1，`heartbeat not apply`），避免"调度是 apply 但实际只跑过 dry-run"被误判；
  `--status` 打印 heartbeat 年龄与日志尾部。
- **告警消费方**：`internal/diskalert` 只读消费 `disk-watermark-alerts` lane-inbox
  事件（单真相源，不写第二套），并按 `external_id` 聚合：一个 writer 的 done 不会
  掩盖另一个仍 blocked 的 writer。`bridge snapshot` / dash `GET /api/keeper/snapshot`
  的 `disk_alert` 输出 `state/freshness/age_s/free_gib/unacked`。writer 在磁盘回到
  alert 水位以上时会写 `kind=done, marker=DISK-WATERMARK-RECOVERED` 自动关闭
  episode；若关闭也写不进 lane，status 文件保留 `alert_recovery_fallback=true`。
  `bridge snapshot -disk-alert-status`（默认 `<state>/disk-watermark-governor.json`）
  读取该回退通道并与 lane 对账：lane 更新的观测优先，只有显式 fallback 证据才在
  lane 缺证据时生效。缺失或不可读证据为 `unknown` 且数值字段省略（绝不报 0）；
  超过 30 分钟的观测标 `stale` 但仍保留 `critical`，由 keeper 判读。

迁移序（避免旧调度器与新工具双跑/互相抢删）：

1. **停旧调度**：部署脚本自动执行 `deploy/retention-converge.sh`（幂等）；也可在控制面先
   手工跑一次并核对输出 `legacy retention schedules retired; deploy/disk-retention.py is the
   sole destructive writer`。若宿主机仍有 `~/bin/session-backups-retention.py` 手装 cron，也
   一并删/注释；若 `bridge-disk-memory-governance` 仍会压缩同目录转录，先停用以免与新工具
   竞争；镜像保留 `bridge-image-retention`、telemetry 60MB 封顶可保持原样。
2. **确认旧任务无残留**：`systemctl list-timers | grep -E 'session-archive|session-backups|disk-watermark|transcript-retention'`
   为空；`crontab -l` / `/etc/cron.d` 无未注释的 `session-backups-retention.py`，且
   `/etc/cron.d` 无旧 archive/backups/watermark/transcript 文件。旧任务残留时不要启用新
   `--apply`。
3. **安装新接线（默认 dry-run 预览）**：
   `sudo bash deploy/disk-retention-cron/install.sh --enable`（cron）或加
   `--systemd-dir ~/.config/systemd/user`（systemd，二选一；真实 user 目录会自动
   `daemon-reload` + `enable --now` timer，自定义目录加 `--activate`）；
   手动/部署跑一轮确认输出 JSON lines，检查 `summary.tier`、候选/跳过原因与
   `reclaimed_bytes`（此时树零变更）。部署脚本默认直接安装 apply 接线（policy ack）；若需
   先看 dry-run，显式 `BRIDGE_DISK_RETENTION_APPLY_ACK=`。
4. **首次生产启用（由主会话/keeper 执行）**：先审核 dry-run 清单与 critical 告警事件；
   确认后用安装器**替换为单条 apply 调度**（不是手工启第二行）：
   `sudo bash deploy/disk-retention-cron/install.sh --enable --apply --apply-ack keeper-reviewed-dryrun`
   （或部署时设 `BRIDGE_DISK_RETENTION_APPLY_ACK=keeper-reviewed-dryrun`，或不设由部署脚本
   采用 policy ack；systemd 用户单元用 `--systemd-dir` 加同样参数）。随后
   `sudo bash deploy/disk-retention-cron/install.sh --check --apply --apply-ack keeper-reviewed-dryrun`
   在首轮 apply heartbeat 落盘后应 rc=0（`--check --apply` 已隐含 freshness；刚装好尚未
   跑到首轮时它会因缺 apply heartbeat 如实失败，用 `--status` 看结构/缺证据，等首轮 tick
   后再判 OK，不要伪造 heartbeat）。
5. **≤24h 出口与回滚**：首轮 apply 后 ≤24h 内核对 `summary.reclaimed_bytes` / `actions` 与
   日志无 `apply-failed`/错误/不一致，并跑第二轮验证接近幂等（无新候选时
   `reclaimed_bytes=0`）；出现任何异常立即设 `BRIDGE_DISK_RETENTION_DISABLED=1`（或
   `--disabled`）全停零写入（`escape=on`、`halted=true`），并在 ≤24h 内回滚到 dry-run
   （`install.sh --enable` 不带 `--apply` 或 `retention-apply-prod.py --exit-schedule`
   移除受管调度）。2026-12-28 为 hard expiry（代码/包装强制：到期后 `--apply` rc=2 零写入，
   需重新登记新证据/新策略，不自动续期）：届时必须已完成切流或删除 cron/units，禁止
   开放式 shadow。

## 5. 生产启用序列与预期回收估算方法

生产实际目录在本开发容器不可见，**禁止**在非控制面容器运行真实目录；以下序列由主会话/
keeper 在 `hcss-ecs-47d5` 控制面执行，生产启用前必须以现场 dry-run 清单为准。

1. 在控制面按第 4 节停旧调度，确认无残留。
2. 部署当前分支的 `deploy/disk-retention.py` + `deploy/disk-retention-policy.json`（及任一
   定时接线），先以默认 dry-run 运行一轮：
   `python3 ~/bridge/deploy/disk-retention.py --disk-path / > ~/.local/state/bridge/disk-retention-dryrun.jsonl`
3. 审核清单：确认 in-flight/uncertain 条目全部为 `skip` 且原因可读；统计各类候选。
4. 启用 `--apply` 跑首轮，记录 summary 的 `reclaimed_bytes`/`actions`/`tier`；紧接着再跑
   一轮验证幂等（除非期间有新到期数据，否者应接近 0 回收）。
5. 后续每轮由实测 `statvfs` 自动决定 tier；日志保留 JSON lines 供审计，逃生开关随用随停。

**预期回收量估算方法（ESTIMATE，不是代码内硬编码承诺）**：

- 预估只能来自现场 dry-run 的 `summary.reclaimed_bytes`（受单轮 cap 约束），按数据类拆分：
  - `transcripts` 归档：候选原文件字节减去同参数 gzip 实测压缩后字节（dry-run 已用只计数
    测量，故清单值等于首轮实际归档节省量）；
  - `transcripts` 过期归档删除：仅 critical tier 下，索引记录通过解压校验且超过保留期的
    `.jsonl.gz` 字节总和；
  - `session-backups`：`plan()` 按最新 3 份/24h/总字节淘汰的候选目录字节总和（迁移门打开时；2026-12-22 由 6 修正为 3）；
  - `session-git`：每会话超出份数上限（8）或字节预算（64MiB）且结算+已推/已合的快照字节总和；源仓库已不在控制面且 head 合法、工作树干净时，超过 168h 的历史除最新 1 份外的字节总和；超过 720h 的会话同样只计最新恢复点之外的历史；受单轮 cap 截断；
  - `lane-inbox`：尾部合法 `done` 且超过 `settled_after_hours=72`（3 天）的 lane 目录内普通文件字节总和（未结算/gap/近期/告警 lane 不计）；
  - `bridge-db`：`prune-lane-events`/`prune-lane-inbox` 的 `bytes_estimated` 与 `checkpoint-wal` 的 `wal_bytes_before`（ESTIMATE，apply 后按 `wal_bytes_after` 结算净减）。
  - 部署链：旧镜像（保留 live+2 回滚之外）、过期 DB snapshot（保留最新 1 份）、遗留 `-bak-` 容器，由 `deploy/deploy-cleanup.py` 在 PASS 部署后回收，失败/回滚路径不动。

- 如果现场空闲空间处于 low/critical，单轮首轮回收还受 `max_reclaim_bytes_per_round`
  （默认 2 GiB）限制；多轮总回收需要按每轮 cap 递推，并扣除期间新写入量，因此只能标注为
  **ESTIMATE**。
- 工具把这条递推显式化：summary（以及 shadow、heartbeat）的
  `watermark_projection` 给出 `free_bytes`、`planned_reclaim_bytes`（cap 前）、
  `reclaimable_this_round_bytes`（cap 后）、`projected_free_bytes`、
  `deficit_to_low_bytes`、`rounds_to_low`（按当前 cap 还需几轮）与 `blockers`
  （`round-cap` / `insufficient-reclaimable` / `missing-roots` / `plan-errors` /
  `apply-not-requested`）。它是“若本轮计划全部成功”的投影，**不是已回收事实**；
  apply 后仍以 `reclaimed_bytes` 为实际值。df 回升到 9.5 GiB 之前不得把
  `projected_free_bytes` 当作 PASS。以 2026-12-21 证据（约 4.2G 转录 / 3.0G 备份 / 1.4G session-git）为例，
  若全部满足候选条件，首轮预计可回收量级为 GiB 级并受 cap 截断，但精确值必须以控制面
  dry-run summary 为准，不能把事故数字当作工具阈值或保证值。
- 生产第一轮实际值（`reclaimed_bytes`）用于校准估算；第二轮幂等值验证没有重复回收或误删。

## 6. 测试与验收

- `make test-disk-retention`（`python3 deploy/test_disk_retention.py` + `python3 deploy/test_session_git_prune_acceptance.py`）：
  FAIL_TO_PASS 夹具覆盖 in-flight 近期 mtime / 未结算旧转录零入选且跳过原因明确、
  已结算旧转录归档可解压且索引可查、excess backups 保留最新 3 份（count 6→3 指标修正）、session-git 只回收已合并
  分支最旧 2 份且未合分支 uncertain 保留、dry-run 零改树、apply 回收字节与清单一致、二次
  apply 幂等、normal/low/critical 分级动作与日志、逃生开关零变更、锁占用让行、缺配置/空树
  不崩溃、过期归档删除需索引+解压校验；并新增超水位 dry-run 清单 rc=0 且零删除（含水位
  来源、保留量来源、水位命中/触限计数、codeg 数据/回滚镜像保护名单）、disk-full（注入
  free=0）、缺失目录（missing_roots=4/errors=0）、round-cap 触限计数、受保护 codeg 路径
  强制 skip 的夹具；另有水位告警首次落盘、冷却期不重复、normal 不告警且告警不改树，
  以及缺 apply 确认时 rc=2 零写入的夹具；并覆盖未覆盖增长源 `lane-inbox` 与
  `bridge.db`（真实 schema v13 + 非空 WAL）夹具：dry-run 列出 `delete-lane-inbox`/
  `prune-lane-events`/`prune-lane-inbox`/`checkpoint-wal` 且零改树，settled/近期/未结算/gap/告警 lane 全部
  skip 且原因明确，normal tier 显式 `defer-tier-normal`，escape 零写，apply 回收字节与
  清单一致，已删 lane 与旧 `lane_events`/`lane_inbox` 行消失、近期行保留、WAL 归零/移除，二次 apply 幂等；
  部署清理 `DeploymentCleanupTest` 覆盖 PASS 真删与 FAILED/ROLLED_BACK/UNKNOWN 零删除。
- session-git 生产形态验收（`deploy/test_session_git_prune_acceptance.py`，先红后绿）：repo path
  已随租约消失、多日未动的历史只保留每会话最新恢复点并回收其余；根级 latest 在有更新历史时
  回收；in-flight（近期 writer）、dirty、畸形会话全保留；head 缺失/非法与 repo dirty 的行
  永不回收；即使超过 `session_max_age_hours`，每会话最新恢复点仍保留；summary 计数（files/
  bytes/protected/candidate/source-gone/skip_reasons）冷启可见；dry-run 零改树，apply 字节与
  清单一致且二次 apply 幂等。
- `make test-session-git-next`（或 `python3 deploy/test_session_git_next_acceptance.py`）：
  session-git 最小上线切片的红先行验收：现网形态（所有 repo path 已随租约消失）在旧代码上
  全部 `uncertain-repo-missing` 永不回收 → 首个用例失败；修复后要求冷启 dry-run 的
  `summary.session_git` 计数非零、候选字节与实际 apply 一致、最新恢复点与 `history_max_bytes`
  大小门保留、168h 年龄宽限、逃生开关零写、二次 apply 幂等。设置 `SG_REAL_ROOT=<真实
  session-git 目录>` 时额外跑只读真行证据（打印 `REAL_ROWS_EVIDENCE` 并断言树 digest 不变）。
- `make test-disk-retention-wiring`（或 `python3 deploy/test_disk_retention_wiring.py`）：
  从 `bridge-disk-retention.service` 的 `ExecStart` 与 cron 活跃行取出真实入口，断言两者
  指向同一工具且都带 `--apply --apply-ack keeper-reviewed-dryrun --heartbeat`；测试把
  apply 参数剥离后作为 dry-run 隔离启动一轮（rc=0、`mode=dry-run`、`tier=critical`、
  `reclaimed_bytes=0`、告警事件恰好 1 个），并对两个真实 apply 入口用电开关
  `BRIDGE_DISK_RETENTION_DISABLED=1` 真启动证明 `escape=on/halted=true` 且零写入。
- `make test-disk-retention-cron`（或 `python3 deploy/test_disk_retention_cron_install.py`）：
  校验 cron 源仅 1 条 apply 调度行（带 ack 门 + heartbeat，另有注释 dry-run 预览行）、
  `--enable` 默认渲染 dry-run 并幂等/原子覆盖陈旧/重复/`--apply` 行、`--dry-run` 零写入、
  `--check` 校验期望内容+dry-run smoke（含告警落盘）、`--disable/--uninstall` 只删受管目标、
  部署脚本与 Makefile 接线；并覆盖 `--systemd-dir` 的零写入预览、双次幂等安装（活跃
  `ExecStart` 无 `--apply`）、drift/`--apply` 拒绝、status/disable，以及 lifecycle registry
  的 shadow 登记。
- `make test-disk-retention-apply-gate`（或 `python3 deploy/test_disk_retention_apply_gate.py`）：
  红先行合同夹具：policy shadow `exit_date=2026-12-28` 与 registry hard expiry 一致且
  cutover 含 `≤24h` 出口、checkout cron/systemd 与部署脚本 apply 接线可达、CLI/安装器默认
  dry-run + 缺 ack rc=2 零写入、逃生开关零写入、旧 archive/backups/transcript 定时
  `--apply` 退役、watermark governor 不直接 archive/tmp 删除（delegated）。
- `make test-retention-apply-r2`（或 `python3 deploy/test_disk_retention_apply_r2.py`）：
  R2 红先行回归：安装器 `--check --apply --require-fresh` 拒绝新鲜 dry-run/blocked
  heartbeat、接受真实 apply heartbeat；shadow 到期后直跑/包装 `--apply` 均 rc=2 严格零写入
  （锁/状态/heartbeat/evidence/调度/树全不变），逃生仍优先零写；`--exit-schedule` 只删受管
  目标且保留无关文件/日志、与 `--apply` 冲突拒绝；隔离树真实 apply 回收字节 >0、归档+删除、
  备份裁到 3 份、evidence 0600 且 df before/after/delta 齐全。
- `make test-disk-retention-apply-manifest`（或
  `python3 deploy/test_disk_retention_apply_manifest.py`）：
  fail-first 清单安全切片：dry-run 写 0600 `phase=planned` 清单（含每项 recovery/rollback），
  同一路径 apply 对账 `plan_sha256`/候选集合后 `phase=completed` 且 applied 字节等于
  planned；dry-run 后新增候选导致漂移时 apply rc=2 零改树、清单保持 dry-run；round cap
  超限时只执行帽内候选并记录 `safety.round_cap`；保留期/在飞/不确定候选不进 items 且
  保留；逃生开关默认关、命中时全停零写且不写清单。
- 关联 PASS_TO_PASS 回归：`make test-session-backups-retention`、
  `make test-session-archive-retention`、`make test-disk-watermark-governor`、
  `make test-transcript-retention`、`make test-disk-memory-governance`、
  `make test-image-retention`、`make test-provider-status-retention`、
  `make test-collect-cron`。

## 7. 已知欠账（PLAN 记录）

1. 生产控制面 `hcss-ecs-47d5` 的真实 dry-run 审核与首次 `--apply` 启用仍须主会话/keeper
   执行；本仓只固化代码、安装器、部署接线与隔离 smoke，不把执行器侧通过当成控制面已生效。
2. `deploy/retention-converge.sh` 已固化旧 archive/backups/watermark/transcript timer/cron 与
   crontab 行的停用并由部署脚本步骤 `1b` 强制执行，但实际控制面停用仍需在部署时现场执行并
   核对无残留；旧手装 `~/bin/session-backups-retention.py` cron 若不在上述路径也须现场清理。
3. `collect-dash` 手装 cron 已由 `deploy/collect-dash-cron/install.sh` 与两个部署脚本固化，
   控制面实际文件需现场 `install.sh --check` 核对（本执行器无 /etc/cron.d 宿主视图）。
4. 周期镜像保留仍由既有 `deploy/image-retention.py` 负责（部署成功链已通过
   `deploy/deploy-cleanup.py` 复用其规划/删除；独立 timer/cron 仍需现场核对）。codeg DB
   的 `prune-events` 定时维护仍为独立欠账；`bridge.db` 的 `lane_events`/`lane_inbox`
   行回收与 WAL checkpoint 已纳入本工具（low/critical tier，默认 dry-run），生产控制面
   仍需现场 dry-run 审核后再启用 apply。
5. `PLAN` 正文不在本仓（`rg/find` 未定位独立 PLAN 文件）；以上欠账已写入本报告/文档，
   待 keeper 同步至 Muse 侧 PLAN。
6. session-backups 的迁移门 `SETTLED-SESSIONS-MIGRATED` 若在控制面缺失，备份清理会
   fail-closed 全部 `gate-blocked`；由主会话/keeper 现场核对该 marker 后才会释放该数据类，
   本工具不绕过迁移门。
