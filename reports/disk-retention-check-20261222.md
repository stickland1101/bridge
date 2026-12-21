# 控制面磁盘 retention 接线核查与安全清理构成（2026-12-22）

- Lane：`fix/disk-retention-check-20261222`；marker `DISK-RETENTION-CHECK-DONE`
- 仓库：`bridge`；基线 `main @ 6e16c99`
- 本支接线头：`8a60949`（checkpoint 已推）；报告提交后以
  `origin/fix/disk-retention-check-20261222` 的 ls-remote 头为准
- 范围：只读核查 retention 接线与可安全清理构成，补齐可复用接线，隔离冒烟；
  **未合并 beta/main、未部署、未在生产路径执行 `--apply`**。

## 0. Gate0

- `hostname` = `1e48d5efc2f8`，不是控制面 `hcss-ecs-47d5`；但 12 位 hex 主机名本身
  不证明沙箱，继续正面核验落点。
- `/work` 存在；`/work/bridge` 是 git 仓；`origin` 经
  `url.*.insteadOf` 指向 `https://code.stickland.top/.../stickland1101/bridge.git`
  broker 路径，未匿名直连 `github.com`。
- `df -h /work`：`overlay 108G 1.8G 106G 2% /`，充足。
- 未接触生产目录、未读取或输出任何凭据值；git 凭据由 broker helper 提供。

## 1. 接线现状

### 1.1 main 已有

`deploy/disk-retention.py`、`deploy/disk-retention-policy.json`、cron 源、
systemd service/timer、`deploy/disk-retention-cron/install.sh`、
`deploy/test_disk_retention.py`、`deploy/test_disk_retention_cron_install.py`、
`docs/disk-retention.md`，以及 `deploy/docker/run-control-{compose,docker}.sh` 对
安装器的调用。默认 dry-run，`--apply` 未启用。

### 1.2 在飞载荷映射（只按仓库证据，不猜）

| 编号 | 仓库证据 | 结论 |
|---|---|---|
| 7554 | `reports/disk-retention-wire2-20261221.md` 称 `eaa6eb2` 为 7554 的 retention 载荷；本支在 main 上 cherry-pick `eaa6eb2` 为空 | 内容已在 main，**编号映射不等于分支已合**，UNKNOWN |
| 7470 | 同一报告指出任务书映射与仓库审计不一致；仓库审计里 `7470` 前缀对应 `fix/bridge-long-tmpdir-20261218@747030e3...`，不是 retention | **UNKNOWN，未当作已核对** |
| 7585 | 在 main/beta/wire2 报告中未找到对应 retention 载荷证据 | **UNKNOWN** |

不把“找到相似分支”当成“载荷已核对”。编号/载荷映射需 keeper 在 Muse 侧 PLAN 澄清。

### 1.3 本支补齐的接线

`fix/disk-retention-wire2-20261221 @ d874fb2`（其报告 marker
`DISK-RETENTION-WIRE2-DONE`）未在 main/beta 中。本支按不可变历史复用其提交，
未手写复制：

- `a0bd93d`：先红后绿的 alert / apply-gate 夹具；
- `c7c2f63`：`--apply` 门（缺 ack 在建锁前 rc=2 零写入）、critical 水位告警
  （复用 `disk-watermark-governor.py:write_lane_alert`）、systemd owner 安装路径；
- `d874fb2`：冷启 wiring 测试、Makefile target、lifecycle registry 登记、文档与报告；
- `8a60949`（本支新增）：wiring 测试把 systemd `%h/bridge` 映射到当前 checkout，
  不再假定 checkout 必须位于 `$HOME/bridge`；修正后该测试在本沙箱 rc=0。

`eaa6eb2` 相对 main 为空，已跳过。没有重写任何已推历史。

## 2. 可安全清理构成（不盲删）

原则：不确定 = 保留；所有删除前复验；单轮 cap 2GiB；默认 dry-run；flock 互斥；
逃生开关 `BRIDGE_DISK_RETENTION_DISABLED`；`--apply` 还需 keeper ack。

| 数据类 | 只有在这些条件同时满足才候选 | 硬保护/复验 | 动作 |
|---|---|---|---|
| ACP/pi transcripts | 已结算、尾部 `turn_end`/pi `stopReason=stop`、mtime 超 14 天且不在 7 天强守卫、双 stat 稳定 | 在飞/uncertain 永不入选；gzip 后解压+sha256+索引成功才删原文件 | archive |
| 过期 `.jsonl.gz` | 仅 critical tier、超 90 天、索引有 `action=archive`、当前 gzip 可完整解压且匹配 `bytes_in` | inode/realpath/符号链接复验 | delete-expired-archive |
| session-backups | 迁移门 `SETTLED-SESSIONS-MIGRATED` 为普通文件；保留最新 6 份与 `latest`；超 24h 或总字节超 1GiB | 命名合法、realpath+inode 在根内；删除前 `_safe_candidate` 再验 | delete-backup |
| session-git 快照 | 已结算 >24h、工作树干净、仓库/head 有效、分支已验证合入 integration ref 或已推到远端 | 每会话保留最新 8 份、根级 latest 72h；dirty/缺失/未证明一律 uncertain-keep | reclaim-session-git |
| bridge.db 事件 | 另走 `bridge db prune-events --dry-run --json` | 不在本工具内删库 | 独立维护 |
| 旧镜像 | 另走 `deploy/image-retention.py` | 线上 + 最新 2 回滚受保护 | 独立维护 |
| codeg 数据 | 永不作为 retention 候选 | `~/.local/.codeg`、`~/.codeg`、`~/.config/codeg`、`~/.local/state/codeg` 保护名单 | skip |

删除点审计：`deploy/disk-retention.py` 的 `os.unlink` / `shutil.rmtree` 均位于
snapshot/inode/realpath/gate 检查之后；`session-backups-retention.py` 的 `rmtree`
在迁移门与 `_safe_candidate` 之后。未发现无守卫的转录/备份删除路径。

## 3. 冒烟（模块 + 确切命令 + 原文 rc）

模块：统一磁盘保留工具/策略、cron+systemd 安装器、部署入口冷启、lifecycle registry。
全部在 `/work/bridge` 或 `/tmp` 隔离树执行，未碰生产。

### 3.1 retention 回归

```text
$ for t in deploy/test_disk_retention.py deploy/test_disk_retention_cron_install.py \
    deploy/test_disk_retention_wiring.py deploy/test_session_backups_retention.py \
    deploy/test_session_archive_retention.py deploy/test_disk_watermark_governor.py \
    deploy/test_transcript_retention.py deploy/test_image_retention.py \
    deploy/test_provider_status_retention.py; do python3 "$t"; done
deploy/test_disk_retention.py rc=0
deploy/test_disk_retention_cron_install.py rc=0
deploy/test_disk_retention_wiring.py rc=0
deploy/test_session_backups_retention.py rc=0
deploy/test_session_archive_retention.py rc=0
deploy/test_disk_watermark_governor.py rc=0
deploy/test_transcript_retention.py rc=0
deploy/test_image_retention.py rc=0
deploy/test_provider_status_retention.py rc=0
```

### 3.2 cron 安装器

真实 `/etc/cron.d` 目标不存在（本环境没有生产接线）：

```text
$ bash deploy/disk-retention-cron/install.sh --check
rc=1
== cron ==
not installed: /etc/cron.d/bridge-disk-retention
```

用仓库源副本走同一 `--check` 接口（不写 `/etc`）：

```text
$ cp deploy/cron/bridge-disk-retention.cron /tmp/bridge-disk-retention.cron
$ bash deploy/disk-retention-cron/install.sh --check --cron-file /tmp/bridge-disk-retention.cron
rc=0
installed: /tmp/bridge-disk-retention.cron (与仓库源一致；默认 dry-run)
*/15 * * * * collin /usr/bin/python3 /home/collin/bridge/deploy/disk-retention.py >> /home/collin/.local/state/bridge/disk-retention.log 2>&1
== dry-run smoke ==
dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write)
```

### 3.3 systemd owner 路径

```text
$ bash deploy/disk-retention-cron/install.sh --enable --systemd-dir /tmp/ret-sysd --dry-run
rc=0
[dry-run] would create: /tmp/ret-sysd/bridge-disk-retention.service
[dry-run] would create: /tmp/ret-sysd/bridge-disk-retention.timer
[dry-run] would run: systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer

$ bash deploy/disk-retention-cron/install.sh --enable --systemd-dir /tmp/ret-sysd
rc=0
已安装（幂等覆盖）：/tmp/ret-sysd/bridge-disk-retention.service
已安装（幂等覆盖）：/tmp/ret-sysd/bridge-disk-retention.timer

$ bash deploy/disk-retention-cron/install.sh --check --systemd-dir /tmp/ret-sysd
rc=0
installed: /tmp/ret-sysd/bridge-disk-retention.{service,timer}（与仓库源一致；默认 dry-run）
== dry-run smoke ==
dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)

$ bash deploy/disk-retention-cron/install.sh --disable --systemd-dir /tmp/ret-sysd
rc=0
已移除：/tmp/ret-sysd/bridge-disk-retention.service
已移除：/tmp/ret-sysd/bridge-disk-retention.timer
```

### 3.4 apply 门与 dry-run summary

```text
$ python3 deploy/disk-retention.py ... --disk-free-bytes 0 --lane-inbox-root /tmp/ret-smoke/inbox
rc=0
{"alert_lane_id": "disk-watermark-alerts", "alert_marker": "DISK-WATERMARK-CRITICAL-ALERT",
 "alert_triggered": true, "alert_written": true, "apply_gate": "not-requested",
 "event": "summary", "mode": "dry-run", "reclaimed_bytes": 0, "tier": "critical",
 "missing_roots": 4, "errors": 0, ...}

$ python3 deploy/disk-retention.py ... --apply        # 无 ack
rc=2
{"env": "env:BRIDGE_DISK_RETENTION_APPLY_ACK", "event": "apply_gate", "reason": "missing-ack", "state": "blocked"}
{"apply_gate": "blocked", "apply_gate_reason": "missing-ack", "apply_requested": true,
 "halted": true, "mode": "dry-run", "reclaimed_bytes": 0, "event": "summary", ...}
lock2 exists? no state2 exists? no

$ python3 deploy/disk-retention.py ... --apply --apply-ack keeper-reviewed-dryrun
rc=0
{"apply_gate": "passed", "apply_gate_source": "cli:--apply-ack",
 "mode": "apply", "reclaimed_bytes": 0, "event": "summary", ...}
```

## 4. 生产状态：UNKNOWN（不是 PASS）

- 本执行器不是控制面 `hcss-ecs-47d5`，没有生产数据目录、`/etc/cron.d` 宿主视图，
  也没有部署动作；生产 cron/systemd 是否安装、旧调度是否已停、实际 dry-run
  回收清单与 `--apply` 是否启用，全部 **UNKNOWN**。
- 本支只证明隔离树中的工具、安装器和冷启入口可运行；不能外推为生产已生效。
- 背压与 canary 状态 **UNKNOWN**；未合并 beta/main，未部署。

## 5. 新问题

1. **载荷编号映射不一致**：7470 在仓库审计中指向 `fix/bridge-long-tmpdir-...`，
   7554 与 `eaa6eb2` 的 retention 载荷对应但内容已在 main，7585 无证据。
   需 keeper 在 PLAN 中给出权威映射；在此之前三者均不标 PASS。
2. **wiring 测试原先假定 checkout 在 `$HOME/bridge`**：在 `/work/bridge` 沙箱会
   假失败。已由 `8a60949` 改为 `%h/bridge -> ROOT`，修后 rc=0。
3. **生产安装未验证**：本环境 `/etc/cron.d/bridge-disk-retention` 不存在，
   `install.sh --check` rc=1；控制面实际状态需现场核对。
4. **`--apply` 仍未启用**：没有经过审核的生产 dry-run 清单，不能把“工具可跑”
   当成“磁盘 P0 已缓解”。
5. **PLAN 正文不在本仓**：以下欠账需 keeper 同步到 Muse 侧 PLAN。

## 6. 全流程节

- **碰的资源**：`/work/bridge` 的 git 分支与 13 个仓库文件；临时目录
  `/tmp/ret-smoke`、`/tmp/ret-sysd`、`/tmp/wire2`、`/tmp/cp`；远端只推
  `fix/disk-retention-check-20261222`。未碰生产目录、`/etc/cron.d`、beta、main、镜像或数据库。
- **不存在怎么办**：缺失 root 计 `missing_roots` 并 rc=0；缺配置输出
  `config_missing` 不崩溃；缺迁移门则备份整类 `gate-blocked` 不删；缺索引则归档
  在索引写失败时回滚 gzip；缺 ack 则 rc=2 零写入；缺 cron 目标时 `--check`
  如实 rc=1，不伪造安装。
- **欠账入 PLAN**：① 澄清 7470/7554/7585 映射；② 控制面停旧调度并安装/核对新
  dry-run 接线；③ 审核生产 dry-run 清单后再启用 `--apply`；④ 镜像与 DB 维护仍为
  独立欠账；⑤ 现场复核告警 lane-inbox 与冷却。PLAN 不在本仓，已在本报告和
  `docs/disk-retention.md` 记录，待 keeper 同步。
