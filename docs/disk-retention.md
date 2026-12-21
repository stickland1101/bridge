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
| tier 动作 | `normal`：仅归档；`low`：归档 + 备份清理 + 已结算且已推/已合 session-git 回收；`critical`：再加“最旧已归档且过保留期的 `.jsonl.gz`”删除 | 每轮都显式输出 `actions_log`（含各动作布尔值与 escape 状态） |
| 转录 | `archive_after_days=14`、`archive_retention_days=90`、`settle_seconds=1.0` | 在飞（近期 mtime 守卫或尾部未结算）绝不压缩/删除；已结算且过期先归档压缩、校验解压+sha256、写 JSONL 索引后才删原文件 |
| session-backups | `max_count=6`、`max_age_hours=24`、`max_total_bytes=1GiB`、`migration_gate=SETTLED-SESSIONS-MIGRATED` | 保留最新 N 份与 `latest`；迁移门缺失/空/符号链接时 fail-closed 不删 |
| session-git | `keep_per_session=8`、`settled_after_hours=24`、`latest_max_age_hours=72`、`integration_refs` 含 origin/main、origin/beta 等 | 仅当快照已结算、工作树干净、仓库/head 存在且分支可验证已合入 integration ref 或已推到远端时才可回收；任一不确定项保留 |
| 安全轨 | 默认 dry-run；`escape_env=BRIDGE_DISK_RETENTION_DISABLED`；`max_reclaim_bytes_per_round=2GiB`；flock 锁 | 逃生开关命中时输出 `event=escape` + `summary.escape=on/halted=true`，零写入；锁被占输出 `summary.skipped=lock-held` 并零写入返回 0 |
| 水位告警 | `alerts.enabled=true`、`tiers=[critical]`、`cooldown_seconds=3600`、`lane_inbox_root=~/.local/state/bridge/lane-inbox`、`lane_id=disk-watermark-alerts` | 复用 `deploy/disk-watermark-governor.py:write_lane_alert` 的 v1 lane-inbox 格式（不写第二套）；critical 时写 `kind=blocked`、`marker=DISK-WATERMARK-CRITICAL-ALERT`、`source=disk-retention` 事件，冷却期内不重复写；写失败只在 summary 记 `alert_error`，不影响保留动作 |
| apply 门 | `apply_gate.enabled=true`、`ack=keeper-reviewed-dryrun`、`ack_env=BRIDGE_DISK_RETENTION_APPLY_ACK` | `--apply` 必须同时给 `--apply-ack keeper-reviewed-dryrun` 或该 env；缺失/不匹配时 `event=apply_gate state=blocked`、summary `mode=dry-run/apply_gate=blocked/reclaimed_bytes=0`、rc=2，且在创建锁之前返回，保证零写入 |
| 保护名单 | `protection.codeg_data_paths`（`~/.local/.codeg`、`~/.codeg`、`~/.config/codeg`、`~/.local/state/codeg`）+ `protection.rollback_images`（线上 + 最新 2 回滚，由 `deploy/image-retention.py` 负责） | 任何命中的候选强制转 `skip`（`protected-path:*`）并计入 `limit_hits.protected_paths`；回滚镜像语义不在本工具内重写 |
| 旧镜像 | 仅点名，不在本工具范围 | 由既有 `deploy/image-retention.py` 负责，本路不改其逻辑 |

阈值是策略配置，不是事故期估算值；事故证据（2026-12-21 控制面剩余约 5.3G、
acp-transcripts 约 4.2G、session-backups 约 3.0G、session-git 约 1.4G、bridge.db 约
192M）只用于排序优先级，不写进代码或策略阈值。

## 2. 三类数据假设表（生产者 / 消费者 / 在飞口径）

| 数据类 | 生产者 | 消费者/恢复路径 | 在飞或不确定判定（保守：不确定=保留） |
|---|---|---|---|
| 转录 `acp-transcripts` / `.pi` sessions | codeg / pi 会话写入；路径解析见 `cmd/bridge/laneq.go:defaultSettleTranscriptsDir` 与 `internal/keepersnap/keepersnap.go` | `session-archive-retention.py` 归档索引查询、`cmd/bridge` transcript 分析、`laneq --settle-transcripts` | mtime 落在 7 天强守卫内；或尾部最后事件不是 ACP `turn_end` / pi assistant `stopReason=stop`；或双 stat 稳定窗内仍在变化；分类跳过原因显式含 `in-flight`/`skip-inflight`/`uncertain` |
| session-backups | 仓外 colab-lab `session_backup_cron.sh` 写入带 `YYYYMMDD-HHMMSS` 目录到 `~/.local/state/colab-lab/session-backups` | 会话恢复 / 已结算会话迁移 | 最新一份与 `latest` 目标永远保护；迁移门 `SETTLED-SESSIONS-MIGRATED` 缺失/空/非普通文件时整类不删（`gate-blocked`）；只处理命名合法且 realpath+inode 复验通过的根内目录 |
| session-git 快照 | `cmd/acp-remote/session_git_snapshot.go` 每 90s 写 `~/.local/state/bridge/session-git/<key>.json` 与 `<sid-or-key>/snapshot-<unixnano>.json`，自身只保留最近 8 份 | lane 追踪/重连恢复读取快照 | 每会话保留最新 8 份、根级 latest 保留 72h；快照年龄 <24h、dirty、仓库/head 缺失、分支未验证已合入 integration ref 且未验证推到 origin 远端，均为 `uncertain-*` 跳过 |
| 6242 retention 部署载荷 | 当前 beta 分支未找到 6242 payload 文件；部署状态 UNKNOWN | 不假设其存在或已部署 | 本路复用仓内现有 retention 模块，不新增第二套 payload，不把 UNKNOWN 当 PASS；生产实际启用由主会话/keeper 在现场核对 |
| bridge.db 事件 | `internal/bridgedb/retention.go:PruneEvents`、`cmd/bridge/db.go db prune-events` | 控制面查询/审计 | 已存在 CLI 与 `--dry-run --json`，本路只点名复用，不在本工具内直接删库；由既有 DB maintenance 接线独立治理 |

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

输出为 stdout JSON lines：

- `event=item`：`data_class`、`path`、`action`（候选：`archive` /
  `delete-backup` / `reclaim-session-git` / `delete-expired-archive`；跳过：
  `skip`）、`bytes`（可回收字节）、`reason`（如 `in-flight-recent-mtime`、
  `skip-inflight`、`uncertain-*`、`keep-newest-per-session`、
  `archive-index-missing`、`archive-verify-failed`、`gate-blocked`、
  `defer-tier-normal-*`、`round-cap`）、`mode`，apply 时附 `applied`。
- `event=summary`：`mode`（`dry-run`/`apply`）、`tier`、`escape`、`halted`、
  `actions_log`、`reclaimed_bytes`、`actions`、`skipped`、`free_bytes`、
  `free_source`、`max_reclaim_bytes`、`missing_roots`、`errors` 等，并带：
  - `watermark`：`tier/free_bytes/source/measure_path/low_below_gib/`
    `critical_below_gib/thresholds_source`（水位值 + 来源）；
  - `retention`：`source`（策略文件）、`schema`、实际四个 `roots`、
    `transcripts/session_backups/session_git` 保留量配置、
    `max_reclaim_bytes` 与其 `max_reclaim_bytes_source`（CLI/env/policy）；
  - `threshold_hits`：水位 low/critical 是否命中与当前 tier；
  - `limit_hits`：`round_cap`、`protected_paths` 与 `total` 触限计数；
  - `protection`：codeg 数据保护路径、回滚镜像保留策略与来源。
  - `apply_gate`：`not-requested`/`passed`/`blocked`（含 `apply_gate_reason`）与确认来源；
  - 告警：`alert_triggered`、`alert_written`、`alert_skipped`（`cooldown`/`disabled`/
    `above-alert-threshold`/`lane-inbox-failed`）、`alert_marker`、`alert_lane_id`、
    `alert_path` 或 `alert_error`。
- 逃生：`event=escape` + summary `halted=true`；锁冲突：`event=lock state=held` +
  summary `skipped=lock-held`；缺配置：`event=config_missing` + 空结果 summary 且不崩溃。

关键安全规则：在飞/不确定转录零入选；归档只有解压+sha256+索引成功后才会删原文件；
过期 `.jsonl.gz` 删除必须同时满足 critical tier、超过 `archive_retention_days`、索引中
存在对应 `action=archive` 记录、且当前 gzip 能完整解压并匹配 `bytes_in`；单轮 cap
按计划顺序截断，剩余条目以 `round-cap` 跳过；所有删除前复验 inode/realpath/符号链接。

## 4. 定时接线与迁移序（替代手装 cron，不双跑）

交付的定时接线默认 **dry-run**：

- systemd：`deploy/systemd/bridge-disk-retention.service`（ExecStart 无 `--apply`）+
  `bridge-disk-retention.timer`（每 15 分钟）；
- cron：`deploy/cron/bridge-disk-retention.cron`（`/etc/cron.d` 形式，活跃行为 dry-run，
  `--apply` 行注释保留）。两者二选一，不要同时安装。
- 安装器/部署接线：`deploy/disk-retention-cron/install.sh` 幂等管理单目标
  `/etc/cron.d/bridge-disk-retention`（`--enable` / `--dry-run` / `--status` / `--check` /
  `--disable` / `--uninstall`，`--cron-file` 可测临时目标）。同一安装器加
  `--systemd-dir DIR` 时改为管理 owner 单元 `bridge-disk-retention.service` +
  `.timer`（同样的 enable/check/status/disable 语义，原子覆盖、零重复）。
  `--enable --apply --apply-ack <policy ack>` 安装**唯一一条** apply 调度行（默认仍是
  dry-run；缺 ack 或 ack 与 `apply_gate.ack` 不一致时 rc=2 零写入）。`--check` 必须带上
  与目标一致的 `--apply`/`--apply-ack`（默认按 dry-run 校验，看到 apply 行即 `unsafe`），
  要求受管文件与期望内容逐字节一致，并在临时缺失根上用 `--disk-free-bytes 0` 实跑一轮
  dry-run smoke 校验 `mode=dry-run/tier=critical/rc=0`、metadata 字段，以及水位告警确实
  写成 `alert_triggered=true/alert_written=true`（告警写隔离的临时 lane-inbox，不碰生产）。
- **运行证据/新鲜度**：每次运行（含 dry-run）都把
  `mode/tier/watermark/reclaimed_bytes/alert_written` 原子写入
  `~/.local/state/bridge/disk-retention-heartbeat.json`。`--check --require-fresh`
  （`--max-heartbeat-age-minutes`，默认 45）在 heartbeat 缺失（从未真跑）或过旧
  （已停跑）时 rc=1；`--status` 打印 heartbeat 年龄与日志尾部。这样“已安装但从未运行”
  不再显示为 OK。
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
- `deploy/docker/run-control-compose.sh` 与 `deploy/docker/run-control-docker.sh` 均调用
  `install.sh --enable`；只有显式设置 `BRIDGE_DISK_RETENTION_APPLY_ACK` 才同时安装
  `--apply`，且 ack 必须与 policy 一致。安装后的 `--check` 失败现在会**中止部署**（不再
  只告警）；heartbeat 已存在时追加 `--require-fresh`。
  collect-dash cron 同理已由 `deploy/collect-dash-cron/install.sh` 与两个部署脚本固化，
  两个安装器都只原子覆盖各自受管目标，不叠加调度行。

迁移序（避免旧调度器与新工具双跑/互相抢删）：

1. **先停旧调度**（只停会压缩/删除这三类数据的旧任务）：
   - 宿主机 `~/bin/session-backups-retention.py` 手装 cron（每 30 分钟）删/注释；
   - 旧 `bridge-session-archive-retention.timer`、`bridge-session-backups-retention.timer`、
     `bridge-disk-watermark-governor.timer`、`bridge-transcript-retention.timer` 及对应的
     `deploy/cron/bridge-*.cron` 中旧 archive/backups/watermark/transcript 条目
     `systemctl disable --now` / 移除 `/etc/cron.d/` 文件；
   - 若 `bridge-disk-memory-governance` 仍会压缩同目录转录，也先停用以免与新工具竞争；
     镜像保留 `bridge-image-retention`、telemetry 60MB 封顶、DB prune 可保持原样。
2. **确认旧任务无残留**：`systemctl list-timers | grep -E 'session-archive|session-backups|disk-watermark|transcript-retention'`
   为空；`crontab -l` / `/etc/cron.d` 无 `session-backups-retention.py`。旧任务残留时不要启用新
   `--apply`。
3. **安装新接线（dry-run）**：systemd 安装上述 service+timer（`daemon-reload && enable --now
   bridge-disk-retention.timer`）或安装 cron 文件；手动跑一轮确认输出 JSON lines，检查
   `summary.tier`、候选/跳过原因与 `reclaimed_bytes`（此时树零变更）。
4. **首次生产启用（由主会话/keeper 执行）**：先审核 dry-run 清单与 critical 告警事件；
   确认后用安装器**替换为单条 apply 调度**（不是手工启第二行）：
   `sudo bash deploy/disk-retention-cron/install.sh --enable --apply --apply-ack keeper-reviewed-dryrun`
   （或部署时设 `BRIDGE_DISK_RETENTION_APPLY_ACK=keeper-reviewed-dryrun`；systemd 用户
   单元用 drop-in，见 service 注释）。随后
   `sudo bash deploy/disk-retention-cron/install.sh --check --apply --apply-ack keeper-reviewed-dryrun --require-fresh`
   应 rc=0；观察首轮 `summary.reclaimed_bytes` / `actions` 与日志无 `apply-failed`；
   再跑一轮验证接近幂等（无新候选时 `reclaimed_bytes=0`）。
5. **回滚**：设置 `BRIDGE_DISK_RETENTION_DISABLED=1` 或撤掉 `--apply` 即全停（`escape=on`、
   `halted=true`、零写入）；如需回到旧调度，先停新 timer/cron 再恢复旧任务，避免双跑。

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
  - `session-backups`：`plan()` 按最新 6 份/24h/总字节淘汰的候选目录字节总和（迁移门打开时）；
  - `session-git`：每会话最新 8 份之外且结算+已推/已合的快照字节总和。
- 如果现场空闲空间处于 low/critical，单轮首轮回收还受 `max_reclaim_bytes_per_round`
  （默认 2 GiB）限制；多轮总回收需要按每轮 cap 递推，并扣除期间新写入量，因此只能标注为
  **ESTIMATE**。以 2026-12-21 证据（约 4.2G 转录 / 3.0G 备份 / 1.4G session-git）为例，
  若全部满足候选条件，首轮预计可回收量级为 GiB 级并受 cap 截断，但精确值必须以控制面
  dry-run summary 为准，不能把事故数字当作工具阈值或保证值。
- 生产第一轮实际值（`reclaimed_bytes`）用于校准估算；第二轮幂等值验证没有重复回收或误删。

## 6. 测试与验收

- `make test-disk-retention`（或 `python3 deploy/test_disk_retention.py`）：
  FAIL_TO_PASS 夹具覆盖 in-flight 近期 mtime / 未结算旧转录零入选且跳过原因明确、
  已结算旧转录归档可解压且索引可查、excess backups 保留最新 6 份、session-git 只回收已合并
  分支最旧 2 份且未合分支 uncertain 保留、dry-run 零改树、apply 回收字节与清单一致、二次
  apply 幂等、normal/low/critical 分级动作与日志、逃生开关零变更、锁占用让行、缺配置/空树
  不崩溃、过期归档删除需索引+解压校验；并新增超水位 dry-run 清单 rc=0 且零删除（含水位
  来源、保留量来源、水位命中/触限计数、codeg 数据/回滚镜像保护名单）、disk-full（注入
  free=0）、缺失目录（missing_roots=4/errors=0）、round-cap 触限计数、受保护 codeg 路径
  强制 skip 的夹具；另有水位告警首次落盘、冷却期不重复、normal 不告警且告警不改树，
  以及缺 apply 确认时 rc=2 零写入的夹具。
- `make test-disk-retention-wiring`（或 `python3 deploy/test_disk_retention_wiring.py`）：
  从 `bridge-disk-retention.service` 的 `ExecStart` 与 cron 活跃行取出真实入口，断言两者
  指向同一工具且均无 `--apply`，然后在隔离 HOME/state 下分别真正执行一轮：rc=0、
  `mode=dry-run`、`tier=critical`、`reclaimed_bytes=0`、告警事件恰好 1 个。
- `make test-disk-retention-cron`（或 `python3 deploy/test_disk_retention_cron_install.py`）：
  校验 cron 源仅 1 条 dry-run 调度行、`--enable` 幂等/原子覆盖陈旧或 `--apply` 行、
  `--dry-run` 零写入、`--check` 校验源一致+dry-run smoke（含告警落盘）、
  `--disable/--uninstall` 只删受管目标、部署脚本与 Makefile 接线；并覆盖
  `--systemd-dir` 的零写入预览、双次幂等安装、drift/`--apply` 拒绝、status/disable，
  以及 lifecycle registry 的 shadow 登记。
- 关联 PASS_TO_PASS 回归：`make test-session-backups-retention`、
  `make test-session-archive-retention`、`make test-disk-watermark-governor`、
  `make test-transcript-retention`、`make test-disk-memory-governance`、
  `make test-image-retention`、`make test-provider-status-retention`、
  `make test-collect-cron`。

## 7. 已知欠账（PLAN 记录）

1. 生产控制面 `hcss-ecs-47d5` 的真实 dry-run 审核与首次 `--apply` 启用仍须主会话/keeper
   执行；本仓只固化代码、安装器、部署接线与隔离 smoke，不把执行器侧通过当成控制面已生效。
2. 旧手装 `~/bin/session-backups-retention.py` cron 与旧 archive/backups/watermark/transcript
   timer/cron 的停用属于控制面操作，仓库不代为删除/停用；启用新 `--apply` 前必须现场确认无残留。
3. `collect-dash` 手装 cron 已由 `deploy/collect-dash-cron/install.sh` 与两个部署脚本固化，
   控制面实际文件需现场 `install.sh --check` 核对（本执行器无 /etc/cron.d 宿主视图）。
4. 周期镜像保留（旁路 `image-retention.py` timer/cron）与 codeg DB 定时维护（`prune-events` /
   WAL checkpoint）仍为独立欠账，不在本工具范围；不得把本次保护名单当成已自动执行镜像清理。
5. `PLAN` 正文不在本仓（`rg/find` 未定位独立 PLAN 文件）；以上欠账已写入本报告/文档，
   待 keeper 同步至 Muse 侧 PLAN。
