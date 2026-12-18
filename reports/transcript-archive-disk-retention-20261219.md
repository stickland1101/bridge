# 会话归档保留 + 磁盘水位 governor + 镜像保留结算报告

- 任务：Lane `fix/transcript-archive-disk-20261219`（repo=bridge，隔离 clone `/work/transcript-archive-disk-44565`）
- 基线：`origin/main` = `9e5fba8638b73503afca37e5c48ae944168c5c5c`
- 分支：`fix/transcript-archive-disk-20261219`
- 代码 checkpoint 头：`ca810f2ae77954153b42a942edbb6f87fea39c1c`（报告入库后的最终头见 lane_notify `done` 的 commit 字段）
- 判定：**交付完成**（源码机制 + 单测 + 临时目录冒烟全过；真实控制面/真实 docker 未在本容器执行，见 UNKNOWN）
- marker：`TRANSCRIPT-ARCHIVE-DISK-20261219-DONE`

## 0. Gate0（先行核验）

- `hostname`：`afa54bd423cc`
- `pwd`：`/work/bridge`
- `ls -la .git`：存在（本地 HEAD idx 在分支 `main`，commit `b4ce142` 左右；本次隔离 clone 后切 `9e5fba8`）
- `git remote -v` origin：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- `git config --get-regexp 'url\..*\.insteadOf'`：有 4 条（值已脱敏，未读取任何凭据）
- 起始 `git ls-remote origin refs/heads/main refs/heads/beta` 原文：
  - `main = 9e5fba8638b73503afca37e5c48ae944168c5c5c`
  - `beta = b9a5a8d88174b85485e80ffb2959cf1d2df5c82a`
- 隔离 clone：`/work/transcript-archive-disk-44565`，`--no-checkout` + 显式 refspec fetch main/beta（`--depth=1 --no-tags`），未做全量 fetch/`--unshallow`；TMPDIR 使用会话专属 `/work/.tmp-transcript-archive-44565`；未在共享 `/work/bridge` 改代码。
- 推分支后 `git ls-remote origin refs/heads/main refs/heads/beta refs/heads/fix/transcript-archive-disk-20261219` 原文（代码 checkpoint 时刻）：
  - `b9a5a8d88174b85485e80ffb2959cf1d2df5c82a	refs/heads/beta`
  - `ca810f2ae77954153b42a942edbb6f87fea39c1c	refs/heads/fix/transcript-archive-disk-20261219`
  - `9e5fba8638b73503afca37e5c48ae944168c5c5c	refs/heads/main`
- 环境限制：本容器无 `docker`/`ctr` 命令；控制面 `~/.local/share/codeg/acp-transcripts`、`/home/collin/...` 目录在租约容器内不存在，因此真实控制面路径与真实 docker 镜像仅做静态/注入冒烟，UNKNOWN 如实列出。

## 1. 落点选择依据（main + beta 盘点）

- main 既有：
  - `deploy/transcript-retention.py`（516 行）：只处理 ACP 转录，默认 compress-after 7d / delete-after 30d，双判稳定 + 尾窗 128 KiB 判 `turn_end`，默认 dry-run，`--apply` / `--apply-delete` 分离；未覆盖 `.pi` 会话，没有 7 天硬保护、没有归档索引、没有 9.5/8.5 GiB 水位、没有 lane-inbox 告警。
  - `deploy/disk-memory-governance.py`（326 行）：默认磁盘 warn 12 GiB / critical 8 GiB，到线只做 gzip / provider-status 清理，绝不 `--apply-delete`；未覆盖本任务要求的 9.5/8.5 GiB 水位与 `.pi`。
  - `deploy/systemd/bridge-transcript-retention.{service,timer}`、`deploy/cron/bridge-transcript-retention.cron`、`docs/transcript-retention.md`、`deploy/test_transcript_retention.py` 提供了 systemd timer 与 dry-run 先例。
- beta（`5936 @ 5ccbf13`）相对 main 额外有：`deploy/session-backups-retention.py`（keep 6/24h/1GiB、最新永不删、`SETTLED-SESSIONS-MIGRATED` marker gate）、`deploy/provider-status-retention.py`、`deploy/systemd/bridge-path-selfcheck.{service,timer}`（oneshot + timer + EnvironmentFile）等；Go 内建仅 DB 事件 retention（`internal/bridgedb/retention.go` 的 `PruneEvents`），没有内建转录/.pi 定时任务。故不整份搬 beta。
- 镜像：deploy/ 有 `deploy/docker/run-control-compose.sh`、`run-control-docker.sh`、`apply-v2.sh`、`apply-runner.sh`、`install-binary.sh`、`safe-change.sh` 等，但**没有任何镜像 prune/回滚保留逻辑**；因此新建独立 `deploy/image-retention.py`，并在两个会构建/运行控制面镜像的脚本尾部追加显式 `--apply` 调用（非致命），未改二进制安装脚本。
- 为最小化与并行分支冲突：**不修改**现有 `transcript-retention.py` / `disk-memory-governance.py`；新增独立模块/文档/单测/systemd/cron；共享文件只在 `Makefile` 追加 3 个 test 目标、在两个部署脚本末尾追加第 6 步镜像保留 hook。

## 2. 改动文件清单（分支 `fix/transcript-archive-disk-20261219`）

新增：
- `deploy/session-archive-retention.py`（755）：ACP + `.pi` 过期归档/删除 + 索引；默认 archive，默认 dry-run，7 天硬保护。
- `deploy/disk-watermark-governor.py`（755）：9.5 GiB 触发归档（冷却）/ 8.5 GiB lane-inbox 告警 + status 回退；注入可用量用于冒烟。
- `deploy/image-retention.py`（755）：线上 + 2 回滚，删更旧；默认 dry-run；`--inventory` 离线审阅/冒烟；`--apply` 仅真实 docker 模式。
- `deploy/test_session_archive_retention.py`、`deploy/test_disk_watermark_governor.py`、`deploy/test_image_retention.py`。
- `deploy/systemd/bridge-session-archive-retention.{service,timer}`、`deploy/systemd/bridge-disk-watermark-governor.{service,timer}`。
- `deploy/cron/bridge-session-archive-retention.cron`、`deploy/cron/bridge-disk-watermark-governor.cron`。
- `docs/session-archive-retention.md`。

修改（最小共享面）：
- `Makefile`：PHONY + `test-session-archive-retention` / `test-disk-watermark-governor` / `test-image-retention`。
- `deploy/docker/run-control-compose.sh`：末尾第 6 步调用 `image-retention.py --apply`（失败仅 WARN；检测 `BRIDGE_IMAGE_RETENTION_DISABLED=1|true|yes|on` 传 `--disabled`）。
- `deploy/docker/run-control-docker.sh`：末尾第 6 步同上。

本报告：`reports/transcript-archive-disk-retention-20261219.md`。

## 3. 实现要点与默认值

### 3.1 会话归档（`session-archive-retention.py`）

- 默认 `archive-after-days=14`（CLI > `BRIDGE_SESSION_ARCHIVE_DAYS` > 14；非法回退 14；`<7` 强制抬到 7 并告警）；最近 7 天绝不触碰。
- 覆盖根：默认 `~/.local/share/codeg/acp-transcripts` 与 `~/.pi/agent/sessions`（均可用参数/env 覆盖）；递归只处理普通 `.jsonl`，跳过 symlink、已有 `.gz` 兄弟。
- 判活（fail-safe）：
  - ACP 最后可解析记录 `kind/k == "turn_end"`；尾行半截/解析失败跳过。
  - `.pi` 跳过尾部元数据（`session_info`/`model_change`/`thinking_level_change`）后，最后显著记录为 `type=message`、`message.role=assistant`、`stopReason in {stop,end_turn}`；`toolUse/user/compaction/元数据-only/半截尾行` 全部跳过。
  - mtime 近端 + 尾事件双判；settle 窗默认 1s；动作前二次 stat 稳定性检查。
- 模式：默认 `archive`（原子 gzip-6，回填 mtime，解压校验 size+sha256，先写索引再 unlink 原 `.jsonl`）；`delete` 仅显式 `--mode delete` 且同样先写索引。
- 索引默认 `~/.local/state/bridge/session-archive-index.jsonl`（每动作追加一行并 fsync）：`action/archive_path/original_path/bytes_in/bytes_out/bytes_saved/conversation_id/lane_id/marker/header/source/mtime_ns/last_kind/reason/ts`。
- 压缩比实测依据（/tmp 临时样本，gzip -6）：真实 `.pi` 会话 `1,883,231 -> 501,263`（压缩后 26.62%，省 73.38%）；合成 ACP 转录 `12,583,056 -> 374,432`（压缩后 2.98%，省 97.02%）。两组均显著压缩且 archive 可逆、保留内容与索引，故默认 archive 不直删。
- 逃生开关：`BRIDGE_SESSION_ARCHIVE_DISABLED=1|true|yes|on` 或 `--disabled` → 打印 `disabled=true`，零写入退出 0。

### 3.2 磁盘水位 governor（`disk-watermark-governor.py`）

- 阈值：`<9.5 GiB` 触发 `session-archive-retention.py --apply` 一轮，冷却默认 3600s；`<8.5 GiB` 写 lane-inbox 风格 `blocked` 事件（`lane_id=disk-watermark-alerts`, `external_id=disk-watermark-governor`, `marker=DISK-WATERMARK-CRITICAL-ALERT`，复用 `<lane-root>/<lane>/<seq>-<kind>-<ts>.json`、flock、原子写、seq 递增），告警冷却默认 3600s；环境变量 `BRIDGE_DISK_GOVERNOR_*` 可配。
- `<8.5 GiB` 的 lane-inbox 写失败时回退 status JSON 通道并标 `alert_fallback=true/alert_channel=status-file/alert_error`；`statvfs` 失败/未知水位不归档不告警（fail-safe）；`--dry-run` 零写入；`--disk-free-bytes` / `--disk-free-gib` 用于注入测试。
- 说明：与 main 既有 `disk-memory-governance.py` 的 12/8 GiB 默认值不同，本模块按要求采用更低 9.5/8.5 GiB，独立运行、不改旧脚本。
- 逃生开关：`BRIDGE_DISK_GOVERNOR_DISABLED=1|true|yes|on` 或 `--disabled` → 不调用归档、不写 state/lane，退出 0。

### 3.3 镜像保留（`image-retention.py`）

- 每受管 repo（`repo-prefix` 默认 `bridge-`）：保留线上/运行中镜像 + 最新 2 个非线上回滚（`keep_rollbacks` 最低 2），删除更旧。
- fail-safe 跳过整组：无已知线上镜像、created 时间不可解析、候选与保留边界时间戳并列（`keep-tied`）、同一 ID 跨多个受管仓库或重复冲突、inventory 结构错误；unmanaged repo 只打印不动作；docker 探测失败/不存在零删除。
- 默认 dry-run；`--inventory FILE` 仅离线审阅/冒烟，`--apply --inventory` 拒绝（exit 2）；真实 docker `--apply` 前会重新读取运行镜像，运行中镜像再次跳过；`docker image rm` 失败 exit 3。
- 逃生开关：`BRIDGE_IMAGE_RETENTION_DISABLED=1|true|yes|on` 或 `--disabled` → 零 docker 调用/零删除，退出 0。
- 部署同步点：`deploy/docker/run-control-compose.sh`（`--apply` 第 6 步，非致命）、`deploy/docker/run-control-docker.sh`（`--apply` 第 6 步，非致命）；仅部署时显式调用，不在其他场景隐式删镜像。

### 3.4 与并行分支 `fix/retention-delete-to-main-20261219` 的接缝/合并顺序

- 文件重叠面小：本分支不修改旧 `transcript-retention.py` / `disk-memory-governance.py` / 其 docs/test；共享修改只有 `Makefile`、两个部署脚本尾部。
- 建议合并顺序：任一先合，另一分支 rebase 后合并即可；Makefile 冲突按 union 保留双方测试目标；部署脚本冲突保留双方末尾调用（不要重排旧步骤 1–5）。新模块与旧模块可并存：旧模块的 `.jsonl.gz` 兄弟存在判断会让双方跳过同一归档，避免重复压缩。
- **需人工留意的语义接缝（新问题）**：若并行/线上同时启用了旧 `transcript-retention.py --apply-delete`，其 30 天删除可能删掉本模块 14 天生成的 `.jsonl.gz`，导致归档索引中的 `archive_path` 指向已删文件。启用新模块后建议先不启用旧 `--apply-delete`，或另开任务把旧删除逻辑接入新索引保留期；本分支未改动旧模块，避免冲突。

## 4. codeg DB 只增不减评估（本分支不动 DB）

- `docs/bridge-unified-db-design.md`：控制面单一 SQLite WAL；`cmd/bridge/dash.go` 的 `-legacy-sqlite-reads` 明确 `mode=ro` 也可能触碰 WAL/SHM，不满足纯读验收；在线 `VACUUM` 会重写整库、需要额外空间并阻塞写，40G 盘余约 8G 时**不要在线跑 VACUUM**；也不要直接拷主文件+WAL。
- 现有可控维护面：`internal/bridgedb/retention.go` `EventRetentionPolicy`（MaxAgeMS=30d / MaxSevereAgeMS=90d / MaxRows=1e6）与显式 `PruneEvents`；文档建议 retention 档位：events 7/30/90d、provider raw 24h、terminal sessions/dispatches 30d、receipts 90d。
- 建议下一步（另 lane）：先做 WAL checkpoint 与体积监控，再分表评估旧 session/dispatch 清理的外键/审计/回滚一致性，最后选离线维护窗评估 VACUUM 或增量 auto_vacuum；本分支未读未写 `~/.local/share/codeg/codeg.db`，未执行任何 DB 变更。

## 5. 冒烟（临时目录 + `touch -d` + 注入假可用量/假镜像清单，真跑脚本）

说明：下列结果均为实际命令输出原文摘录（已脱敏：不含凭据/密钥；仅保留临时路径、hostname、trace）。所有样本位于会话专属临时目录 `/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K`。

### 5.1 会话归档：旧/新/在飞 + apply + 索引 + 逃生开关

命令（节选实际执行）：
```bash
# 构造：tr/agent/old.jsonl(20d,尾 turn_end)、new.jsonl(3d,尾 turn_end)、inflight.jsonl(20d,尾 usage_update)、
#       pi/pi-old.jsonl(20d,最后显著记录 assistant stopReason=stop，后跟 session_info)、
#       pi/pi-inflight.jsonl(20d,assistant toolUse)；touch -d 改 mtime
python3 deploy/session-archive-retention.py --transcripts-root "$P1/tr" --pi-root "$P1/pi" --index "$P1/index.jsonl" --settle-seconds 0 --apply
# 断言：old/pi-old -> .gz 且原文件消失；new/inflight/pi-inflight 原样；index 2 行且字段完整
BRIDGE_SESSION_ARCHIVE_DISABLED=1 python3 deploy/session-archive-retention.py --transcripts-root "$P1/tr" --pi-root "$P1/pi" --index "$P1/index.jsonl" --settle-seconds 0 --apply
# 断言：escape 的旧文件保留、无 .gz、index 行数不变
```
结果原文：
```text
skip-inflight source=transcripts path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr/agent/inflight.jsonl reason=tail-not-turn_end:usage_update
skip-recent-guard source=transcripts path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr/agent/new.jsonl reason=age=3.00d<7d
candidate source=transcripts path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr/agent/old.jsonl age_days=20.00 bytes=130 last_kind=turn_end
archived source=transcripts path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr/agent/old.jsonl archive=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr/agent/old.jsonl.gz bytes=130->153 conversation_id=old-conv
skip-inflight source=pi path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/pi/pi-inflight.jsonl reason=pi-not-settled:pi:message:assistant:toolUse
candidate source=pi path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/pi/pi-old.jsonl age_days=20.00 bytes=158 last_kind=pi:message:assistant:stop
archived source=pi path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/pi/pi-old.jsonl archive=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/pi/pi-old.jsonl.gz bytes=158->153 conversation_id=pi-old
summary mode=apply disabled=false scanned=5 candidates=2 archived=2 deleted=0 skipped=3 bytes_in=288 bytes_out=306 bytes_saved=5 archive_after_days=14 recent_guard_days=7 index=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/index.jsonl
ASSERT_S1_APPLY_OK only_old_settled_archived=yes index_lines=2
{"action": "archive", "age_days": 20.0, "archive_path": "/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr/agent/old.jsonl.gz", "bytes_in": 130, "bytes_out": 153, "bytes_saved": 0, "conversation_id": "old-conv", "file_id": "old", "header": {"lane_id": "lane-smoke", "sessionId": "old-conv", "v": 1}, "lane_id": "lane-smoke", "last_kind": "turn_end", "marker": "SMOKE-OLD-DONE", "mtime_ns": 1795884238710064970, "original_path": "/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr/agent/old.jsonl", "reason": "settled-tail-turn_end", "root": "/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/tr", "schema": "bridge-session-archive-index/v1", "source": "transcripts", "ts": "2026-12-18T16:43:58Z", "v": 1}
{"action": "archive", "age_days": 20.0, "archive_path": "/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/pi/pi-old.jsonl.gz", "bytes_in": 158, "bytes_out": 153, "bytes_saved": 5, "conversation_id": "pi-old", "file_id": "pi-old", "header": {"id": "pi-old", "type": "session", "version": 3}, "lane_id": null, "last_kind": "pi:message:assistant:stop", "marker": null, "mtime_ns": 1795884238710064970, "original_path": "/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/pi/pi-old.jsonl", "reason": "settled-pi-assistant-stop", "root": "/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/pi", "schema": "bridge-session-archive-index/v1", "source": "pi", "ts": "2026-12-18T16:43:58Z", "v": 1}
summary mode=apply disabled=true scanned=0 archived=0 deleted=0 skipped=0 bytes_in=0 bytes_out=0 bytes_saved=0 archive_after_days=14 recent_guard_days=7 index=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p1/index.jsonl
ASSERT_S1_ESCAPE_OK escaped_file=kept index_lines=2
```
（注：这是 47–218 字节的合成小样本，gzip 头部开销导致单个文件 `bytes_out` 可略大于 `bytes_in`；真实大样本压缩比见 3.1 实测。）

### 5.2 磁盘水位：9.0 GiB 触发 + 冷却 + 8.0 GiB 告警 + 逃生开关

命令（节选实际执行）：
```bash
python3 deploy/disk-watermark-governor.py "${GOV[@]}" --disk-free-gib 9.0 --cooldown-seconds 3600 --alert-cooldown-seconds 3600
# 断言旧转录归档、lane-inbox 不存在
python3 deploy/disk-watermark-governor.py "${GOV[@]}" --disk-free-gib 9.0
# 断言冷却跳过、第二次样本文件未动
python3 deploy/disk-watermark-governor.py "${GOV[@]}" --disk-free-gib 8.0
# 断言 lane-inbox/disk-watermark-alerts/1-blocked-*.json 生成且 marker/kind 正确
BRIDGE_DISK_GOVERNOR_DISABLED=1 python3 deploy/disk-watermark-governor.py ... --disk-free-gib 7.0
# 断言文件保留、state/lane/index 均未创建
```
结果原文：
```text
disk-watermark free_gib=9.000 run_below_gib=9.5 alert_below_gib=8.5 level=run
retention triggered=true ran=true skipped=- rc=0
  archive: candidate source=transcripts path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/tr/agent/gov-old.jsonl age_days=20.00 bytes=47 last_kind=turn_end
  archive: archived source=transcripts path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/tr/agent/gov-old.jsonl archive=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/tr/agent/gov-old.jsonl.gz bytes=47->90 conversation_id=gov-old
  archive: summary mode=apply disabled=false scanned=1 candidates=1 archived=1 deleted=0 skipped=0 bytes_in=47 bytes_out=90 bytes_saved=0 archive_after_days=14 recent_guard_days=7 index=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/index.jsonl
alert triggered=false written=false skipped=above-alert-threshold channel=- path=-
summary mode=apply disabled=false free_bytes=9663676416 level=run retention_triggered=true retention_ran=true retention_skipped=- alert_written=false alert_fallback=false state=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/state.json
ASSERT_S2_RUN_OK old_archived=yes alert_absent=yes
disk-watermark free_gib=9.000 run_below_gib=9.5 alert_below_gib=8.5 level=run
retention triggered=true ran=false skipped=cooldown rc=none
alert triggered=false written=false skipped=above-alert-threshold channel=- path=-
summary mode=apply disabled=false free_bytes=9663676416 level=run retention_triggered=true retention_ran=false retention_skipped=cooldown alert_written=false alert_fallback=false state=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/state.json
ASSERT_S2_COOLDOWN_OK second_run_retention_skipped=yes file_kept=yes
disk-watermark free_gib=8.000 run_below_gib=9.5 alert_below_gib=8.5 level=critical
retention triggered=true ran=false skipped=cooldown rc=none
alert triggered=true written=true skipped=- channel=lane-inbox path=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/lane-inbox/disk-watermark-alerts/1-blocked-20261218T164359Z.json
summary mode=apply disabled=false free_bytes=8589934592 level=critical retention_triggered=true retention_ran=false retention_skipped=cooldown alert_written=true alert_fallback=false state=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/state.json
{
  "alert_below_gib": 8.5,
  "alert_cooldown_seconds": 3600,
  "cooldown_seconds": 3600,
  "disk_total_bytes": null,
  "external_id": "disk-watermark-governor",
  "free_bytes": 8589934592,
  "free_gib": 8.0,
  "host": "afa54bd423cc",
  "kind": "blocked",
  "lane_id": "disk-watermark-alerts",
  "marker": "DISK-WATERMARK-CRITICAL-ALERT",
  "retention_ran": false,
  "retention_rc": null,
  "retention_skipped": "cooldown",
  "retention_triggered": true,
  "run_below_gib": 9.5,
  "schema": "disk-watermark-alert/v1",
  "seq": 1,
  "summary": "disk watermark critical: free=8.00GiB < alert=8.50GiB (run_below=9.50GiB); retention_ran=false rc=None",
  "summary_truncated": false,
  "trace": "c29be5a5",
  "ts": "2026-12-18T16:43:59Z",
  "ts_compact": "20261218T164359Z",
  "v": 1
}
ASSERT_S2_ALERT_OK lane_event_written=yes
summary mode=apply disabled=true free_bytes=0 level=disabled retention_triggered=false retention_ran=false retention_skipped=disabled alert_written=false state=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p2/esc-state.json
ASSERT_S2_ESCAPE_OK file=kept state_absent=yes lane_absent=yes index_absent=yes
```

### 5.3 镜像策略：假清单 dry-run（保留线上 + 2 回滚）+ 逃生开关

命令（节选实际执行）：
```bash
python3 deploy/image-retention.py --inventory "$P3/images.json"
# 清单：bridge-control live + r1/r2/old1/old2 共 5 个；running_images=["sha256:live"]；另含 nginx:latest
# 断言 keep-live=live、keep-rollback=r1/r2、would-delete=old1/old2，nginx keep-unmanaged；无写操作
BRIDGE_IMAGE_RETENTION_DISABLED=1 python3 deploy/image-retention.py --inventory "$P3/images.json" --apply
```
结果原文：
```text
keep-unmanaged image=sha256:nginx repo=nginx
keep-live image=sha256:live repo=bridge-control created_ts=1797552000.0
keep-rollback image=sha256:r1 repo=bridge-control created_ts=1797465600.0
keep-rollback image=sha256:r2 repo=bridge-control created_ts=1797379200.0
would-delete image=sha256:old1 repo=bridge-control created_ts=1797292800.0
would-delete image=sha256:old2 repo=bridge-control created_ts=1797206400.0
summary mode=dry-run disabled=false managed_groups=1 kept_live=1 kept_rollbacks=2 kept_tied=0 candidates=2 deleted=0 skipped_groups=0 unmanaged=1 keep_rollbacks=2 inventory=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p3/images.json
ASSERT_S3_DRYRUN_OK live_and_2_rollbacks_kept=yes candidates=old1,old2
summary mode=dry-run disabled=true managed_groups=0 kept_live=0 kept_rollbacks=0 candidates=0 deleted=0 skipped_groups=0 unmanaged=0 keep_rollbacks=2 inventory=/work/.tmp-transcript-archive-44565/smoke-clean.GSuY8K/p3/images.json
ASSERT_S3_ESCAPE_OK disabled=true zero_action=yes
```
冒烟总结：`ALL_CLEAN_SMOKE_ASSERTIONS_PASSED`。

### 5.4 单测

命令与结果（`make test-session-archive-retention test-disk-watermark-governor test-image-retention`）：
```text
test_session_archive_retention.py: Ran 5 tests in 0.048s -- OK
test_disk_watermark_governor.py: Ran 6 tests in 0.485s -- OK
test_image_retention.py: Ran 5 tests in 0.613s -- OK
```
（另有 `bash -n` 两个部署脚本通过；`python3 -m py_compile` 新增脚本通过；镜像 `--apply` 路径用临时 fake docker 单测验证只删 `sha256:old1`、保留 live 与 r1/r2。）

## 6. 新问题与 UNKNOWN

新问题：
1. 旧 `disk-memory-governance.py` 默认 12/8 GiB 与本模块 9.5/8.5 GiB 并存，运维需明确两者接线与主次（本分支未改旧模块）。
2. 旧 `transcript-retention.py --apply-delete` 若同时启用，30 天删除可能移除新模块 14 天归档的 `.jsonl.gz`，使索引 `archive_path` 失效；建议先不启用旧删除或后续联动。
3. 索引 JSONL 只追加不轮转；长期运行后索引本身会增长（每归档文件一行），后续可纳入独立轮转/按年 gzip。
4. 部署脚本 hook 依赖以仓库根目录运行（与既有 `deploy/check_mcp_relay_override.py` 等相对路径一致）；若部署改从其他 cwd 调用需同步改绝对路径。

UNKNOWN（如实标注）：
- 未在真实控制面主机/真实 40G 盘上运行；本容器无 `docker`、无控制面转录目录，所有冒烟为临时目录 + 注入假可用量/假清单/假 docker。
- 未真实安装/启用 systemd timer 或 cron；单元文件仅交付并人工核对语法，未执行 `systemctl`。
- 未在真实 docker daemon 上执行镜像删除；真实运行镜像列表、tag 形态、权限（sudo docker）与删除失败路径仅由脚本逻辑 + fake docker 单测覆盖。
- 未测量真实全量转录目录压缩比；3.1 的 26.62% 与 2.98% 是两个临时样本的实测值，不等同于线上整体比例。
- 未验证现有 lane watcher 是否会把 `disk-watermark-alerts` 的 blocked 事件展示到 UI；事件格式按现有 `lane_inbox` v1 约定与冒烟校验。
- 未在线查询 codeg DB 实际大小、WAL 体积、表行数与 `VACUUM` 实测，仅按仓库文档/源码做只增不减评估；本分支未写入或删除任何 DB 内容。

TRANSCRIPT-ARCHIVE-DISK-20261219-DONE
