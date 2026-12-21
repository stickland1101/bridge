# 会话归档保留、磁盘水位触发与镜像保留

本文档说明 `fix/transcript-archive-disk-20261219` 新增的三个独立模块：

| 模块 | 作用 | 默认行为 |
| --- | --- | --- |
| `deploy/session-archive-retention.py` | ACP 转录（`~/.local/share/codeg/acp-transcripts/`）与 `.pi` 会话（`~/.pi/agent/sessions/`）的过期归档/删除 + JSONL 索引 | **dry-run**；`--apply` 后 archive 模式（gzip，不直删） |
| `deploy/disk-watermark-governor.py` | 可用磁盘 <9.5 GiB 自动跑一轮归档（冷却），<8.5 GiB 写 lane-inbox 告警 | 定时运行即生效；`--dry-run` 仅评估；逃生开关零写 |
| `deploy/image-retention.py` | 镜像保留：线上 + 2 个回滚，自动删更旧；部署脚本显式 `--apply` 调用 | **dry-run**；`--inventory` 仅供离线审阅/冒烟 |

## 1. 落点选择依据（main 基线 9e5fba8 与 beta 5936@5ccbf13）

- main 已有 `deploy/transcript-retention.py`（516 行）：只覆盖 ACP 转录，默认 7d 压缩 / 30d 删除，双判稳定 + 尾窗 128 KiB 判 `turn_end`，默认 dry-run；配套 `deploy/disk-memory-governance.py`（12 GiB warn / 8 GiB critical，到线只做 gzip、绝不 `--apply-delete`）。两者**均未覆盖** `.pi` 会话，也没有 7 天硬保护/归档索引/9.5G、8.5G 水位/lane-inbox 告警/镜像保留。
- beta（`5ccbf13`，5936）新增的是 `deploy/session-backups-retention.py`（keep 6/24h/1GiB）、`provider-status-retention.py`、`systemd/bridge-path-selfcheck.*`（oneshot + timer + `EnvironmentFile`）等；Go 内建只有 DB 事件 retention（`internal/bridgedb/retention.go` 的 `PruneEvents`），**没有内建转录/.pi 清理定时任务**。
- deploy/ 现有部署脚本：`deploy/docker/run-control-compose.sh` 与 `run-control-docker.sh` 会构建/运行控制面镜像，但**没有任何镜像 prune/回滚保留逻辑**。因此镜像策略新建独立模块，并在这两个部署脚本尾部追加显式 `--apply` 调用（非致命、逃生开关）。
- 本分支基线为 `origin/main`；为减少与并行分支 `fix/retention-delete-to-main-20261219` 的冲突面，**不改动** `deploy/transcript-retention.py`、`deploy/disk-memory-governance.py` 及其测试/docs，全部机制放进新文件；对共享文件的改动只有 `Makefile`（追加三条 test 目标）和两个部署脚本尾部（追加第 6 步）。

### 与 `fix/retention-delete-to-main-20261219` 的接缝与合并顺序

- 文件面：本分支新增的 `session-archive-retention.py` / `disk-watermark-governor.py` / `image-retention.py`、各自测试、systemd/cron 单元和 `docs/session-archive-retention.md` 与旧 retention 分支不重叠；语义上不替换旧 `transcript-retention.py`，旧模块继续按 7d/30d 管理 ACP，新模块按 14d archive 管理 ACP+pi；两者并存时 `.jsonl.gz` 兄弟存在会被双方跳过，不会重复压缩。
- 共享文件冲突面：`Makefile`（相邻测试目标）、`deploy/docker/run-control-compose.sh`（尾部第 6 步）、`run-control-docker.sh`（尾部第 6 步）。合并顺序建议：先合并行 retention 分支，再 rebase 本分支（或反之）；若 Makefile 冲突按 union 保留双方目标，若部署脚本冲突保留双方末尾调用（不重排旧步骤）。镜像 hook 只调用新脚本，不依赖旧 retention 分支内容。
- 本分支不触碰 codeg DB，也不改 `~/.local/share/codeg/codeg.db` 路径。

## 2. 会话归档默认值与判活契约

- 默认 `archive-after-days=14`（CLI `--archive-after-days` > env `BRIDGE_SESSION_ARCHIVE_DAYS` > 默认 14；非法值警告并回退 14）。**最近 7 天绝不触碰**：任何配置 <7 天都会被强制抬到 7 天并告警（`recent_guard_days=7`）。
- 默认 `mode=archive`：原子写 `<path>.gz`（recompress level 6，回填原 mtime），gzip 后**解压校验 size + sha256**，双判源文件 inode/size/mtime_ns 未变，先落索引再 unlink 原 `.jsonl`；存在 `.gz` 兄弟、符号链接、索引写入失败、判活不确定一律跳过。
- `mode=delete` 需显式 `--mode delete`；同样只在已过期且结算确定时先写索引再 unlink。
- 判活/结算（fail-safe，判不了就跳过）：
  - ACP `.jsonl`：最后一个可解析 JSON 记录的 `kind`/`k` 必须是 `turn_end`（与 `internal/dispatch` 的 `KindTurnEnd` 一致）；尾行半截/不可解析视为在飞。
  - `.pi` `.jsonl`：跳过尾部 `session_info`/`model_change`/`thinking_level_change` 元数据后，最后一个显著记录必须是 `type=message` 且 `message.role=="assistant"`、`message.stopReason in ("stop","end_turn")`；`toolUse`、`user`、`compaction`、元数据-only、尾行半截/损坏均不结算。**mtime 近端 + 尾事件双判**，settle 窗口默认 1s（`--settle-seconds` / `BRIDGE_SESSION_ARCHIVE_SETTLE_SECONDS`，范围 0–3600）。
  - 归档后 `.gz` 保留旧 mtime；判活只看近端 mtime 与尾事件，归档动作不会把旧文件“变新”从而影响近 7 天判活。
- 归档索引默认 `~/.local/state/bridge/session-archive-index.jsonl`（`--index` / `BRIDGE_SESSION_ARCHIVE_INDEX`），每动作追加一行、fsync；字段：`v/schema/ts/source/root/conversation_id/file_id/lane_id/marker/header{...}/original_path/archive_path/bytes_in/bytes_out/bytes_saved/mtime_ns/age_days/last_kind/reason/action`。lane/header 缺失时 `lane_id=null`，不猜测。

### 先归档压缩而非直删的依据

2026-12-19 在临时目录对真实样本实测（`gzip -6` 等价）：

- 真实 `.pi` 会话：1,883,231 → 501,263 bytes（压缩后为原文 26.62%，省 73.38%）。
- 合成 ACP 转录：12,583,056 → 374,432 bytes（压缩后 2.98%，省 97.02%；重复结构样本，代表高可压缩一端的实测值）。

两组样本均显示 gzip 能显著回收空间且可逆、可保留索引与内容；因此默认 archive 而非直删；若内容不可压缩，archive 仍至少不丢数据，直删只作为显式逃生/人工选项 `--mode delete`。

### 逃生开关

`BRIDGE_SESSION_ARCHIVE_DISABLED=1|true|yes|on` 或 `--disabled`：立即打印 `disabled=true` 摘要并退出 0，**零目录创建、零索引、零文件改动**。

## 3. 磁盘水位 governor

- 阈值：`--run-below-gib` / `BRIDGE_DISK_GOVERNOR_RUN_BELOW_GIB` 默认 **9.5**；`--alert-below-gib` / `BRIDGE_DISK_GOVERNOR_ALERT_BELOW_GIB` 默认 **8.5**（严格 `<`；非法或 alert >= run 回退默认 9.5/8.5 并告警）。为什么与现有 `disk-memory-governance.py`（12/8 GiB）不同：本机制按任务要求采用更低的 9.5/8.5 GiB 水位线，独立运行，不改旧脚本默认值。
- `<9.5 GiB`：调用 `session-archive-retention.py --apply` 跑一轮；冷却 `--cooldown-seconds` / `BRIDGE_DISK_GOVERNOR_COOLDOWN_SECONDS` 默认 3600s，冷却中只记跳过不重复触发。状态落在 `~/.local/state/bridge/disk-watermark-governor.json`（`--state` / `BRIDGE_DISK_GOVERNOR_STATE`）。
- `<8.5 GiB`：写 lane-inbox 风格事件到 `<lane-inbox-root>/disk-watermark-alerts/<seq>-blocked-<ts>.json`（`v=1, lane_id=disk-watermark-alerts, external_id=disk-watermark-governor, kind=blocked, marker=DISK-WATERMARK-CRITICAL-ALERT`，复用 `~/.local/state/bridge/lane-inbox` 约定与 flock/原子写/seq 递增；告警冷却默认 3600s，`BRIDGE_DISK_GOVERNOR_ALERT_COOLDOWN_SECONDS`）。回到 alert 水位以上时，对仍开放的 episode 写 `<seq>-done-<ts>.json`（`kind=done, marker=DISK-WATERMARK-RECOVERED`）自动关闭；done 不延长 blocked 冷却。inbox 写失败时回退：仍原子更新 status JSON 并标记 `alert_fallback=true, alert_channel="status-file", alert_error=...`（恢复写失败则 `alert_recovery_fallback=true`），避免静默丢失告警。
- 告警消费方/owner：`internal/diskalert` 只读消费上述 lane（不写事件、不推进 wake watermark），按 `external_id` 聚合每个 writer 的最新事件：一个 writer 的 done 不会掩盖另一个仍 blocked 的 writer。`bridge snapshot` 与 dash `GET /api/keeper/snapshot` 的 `disk_alert` 字段输出 `state/freshness/age_s/free_gib/unacked`。status-file 回退通道由 `bridge snapshot -disk-alert-status`（默认 `<state>/disk-watermark-governor.json`）读取并与 lane 对账：lane 中更新的观测优先；只有显式 `alert_fallback` 的 critical 或显式 recovery fallback 才会在 lane 缺证据时生效。缺失、不可读或时间不可信一律 `freshness=unknown` 且数值字段省略，绝不合成 0；critical 事件也不会被其他 lane 的更大 seq 从全局 inbox 聚合中挤掉。
- 取不到可用量/statvfs 失败（`level=unknown`）：不归档、不告警、不改状态，退出 0（fail-safe）。
- 逃生开关：`BRIDGE_DISK_GOVERNOR_DISABLED=1|true|yes|on` 或 `--disabled`：零 archive 调用、零 lane/state 写入，退出 0。
- `--dry-run` 只评估打印，不跑 archive 子进程、不写 lane/state。测试注入：`--disk-free-bytes N` 或 `--disk-free-gib X.X` 覆盖 statvfs。

## 4. 镜像保留策略（`deploy/image-retention.py`）

- 默认 **dry-run**；只有线上部署脚本显式传 `--apply` 才实际删除。`--inventory FILE` 仅离线审阅/冒烟，`--apply --inventory` 会拒绝（exit 2）。
- 策略：只处理 `--repo-prefix`（默认 `bridge-`）的仓库；每个仓库保留**线上/运行中镜像 + 最新的 2 个回滚镜像**（`--keep-rollbacks` / `BRIDGE_IMAGE_RETENTION_KEEP_ROLLBACKS`，最低 2，越界回退 2），删除更旧的非线上镜像。
- fail-safe：没有已知线上镜像的仓库整组跳过（`unknown-live-image`）；`created` 缺失/无法解析的仓库跳过（`unknown-created-time`）；候选与保留边界时间戳并列时全部保留（`keep-tied`）；同一镜像 ID 跨多个受管仓库/重复记录冲突时整组跳过；unmanaged 仓库只打印 `keep-unmanaged` 不动作；`docker` 缺失/命令失败/状态无法探测时零删除并退出 0。实际 apply 前会重新读取 `docker ps`，若失败则跳过，运行中镜像即使出现在候选也再次跳过；`docker image rm` 失败 exit 3。
- 与部署脚本同步点：`deploy/docker/run-control-compose.sh` 末尾第 6 步（构建/启动/自检/mcp-relay override 校验后，失败只 WARN 非致命）；`deploy/docker/run-control-docker.sh` 末尾第 6 步（状态汇总后，同样非致命）。部署时由脚本显式调用 `--apply`，不会在别的场景隐式删镜像。
- 逃生开关：`BRIDGE_IMAGE_RETENTION_DISABLED=1|true|yes|on` 或 `--disabled`：零 docker 调用、零删除，退出 0；部署脚本检测到 1/true 时传 `--disabled`。

## 5. 定时接线（只交付文件，不自动安装）

- `deploy/systemd/bridge-session-archive-retention.{service,timer}`（daily，`--apply`）与 `deploy/systemd/bridge-disk-watermark-governor.{service,timer}`（每 15 分钟）；对应 `deploy/cron/*.cron` 二选一。
- `deploy/systemd/bridge-image-retention.{service,timer}`（daily，默认 dry-run）与 `deploy/cron/bridge-image-retention.cron` 二选一：镜像保留原先只在两个部署脚本末尾触发，现在也有周期接线；审过 `would-delete` 清单后再给 `ExecStart`/cron 命令加 `--apply`。
- 安装示例（需人工确认后）：
  - `cp deploy/systemd/bridge-{session-archive-retention,disk-watermark-governor,image-retention}.{service,timer} ~/.config/systemd/user/`
  - `systemctl --user daemon-reload && systemctl --user enable --now bridge-session-archive-retention.timer bridge-disk-watermark-governor.timer bridge-image-retention.timer`
- 冒烟/单测：`make test-session-archive-retention test-disk-watermark-governor test-image-retention`。

## 6. codeg DB 只增不减：评估（本分支不动 DB）

- `docs/bridge-unified-db-design.md` 记录控制面为单一 SQLite WAL；`cmd/bridge/dash.go` 的 `-legacy-sqlite-reads` 说明 `mode=ro` 也可能触碰 `-wal/-shm`，不满足“纯读验收”。SQLite `VACUUM` 会重写整库、需要约 1–2 倍临时空间并阻塞写，40G 盘余量约 8G 时不要在线跑；在线清理应先做 WAL checkpoint（并监控 checkpoint 后 WAL 体积），不要直接拷贝主文件/WAL。
- 源码已有可控维护面：`internal/bridgedb/retention.go` 的 `EventRetentionPolicy`（MaxAgeMS 30d / MaxSevereAgeMS 90d / MaxRows 1e6）与显式 `PruneEvents`；文档建议 retention 档位以 events 7/30/90d、provider raw 24h、terminal sessions/dispatches 30d、receipts 90d 分批评估。
- 旧会话清理有外键/审计/回滚一致风险（session/dispatch/message 关联），且 `VACUUM` 不适合自动定时；建议下一阶段单独做“先 checkpoint、后分表保留、最后离线窗口 VACUUM/增量 auto_vacuum 评估”的迁移任务，本分支只产出评估，不执行任何 DB 写入或删除。
