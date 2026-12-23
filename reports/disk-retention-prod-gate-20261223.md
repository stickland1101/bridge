# 磁盘 retention 生产门禁（disk-retention-prod-gate）

- 分支：`fix/disk-retention-prod-gate-20261223`
- 基线：`main @ 493e7246`
- 修复头：`91c93e58`（本报告是后续 commit；done 前用 `ls-remote` 自核最终头）
- 状态：**已结算待合（SETTLED-PENDING-MERGE）**
- marker：`DISK-RETENTION-PROD-GATE-DONE`
- 日期：2026-12-22/23 UTC

## Gate0（全部正面通过）

| 条件 | 证据 |
| --- | --- |
| 落租约宿主 | executor 宿主；会话迁移前 `hostname=a067bc0ed4c7`，迁移后 `79f708ac2154`；`root`，`HOME=/tmp`。12 位 hex 主机名不单独当沙箱证明，隔离由独立 clone + 会话专属 tmp 保证。 |
| `/work/bridge` 是 git 仓 | `git -C /work/bridge rev-parse`：`main 493e7246`（Merge PR #68 from beta）。 |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*\.insteadof'` 有 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 四条 rewrite。 |
| `df >= 20G` | `df -h /work`：overlay 108G total，2.7G used，**106G available（3%）**。 |
| 隔离目录/凭据 | `/work/bridge-diskgate-cont-9f81f877`（唯一后缀；迁移前的 `/work/bridge-diskgate` 在网关错误后只剩 `.bridge-preserve`，分支从 broker 重新 clone 恢复）。会话 tmp：`/tmp/disk-retention-prod-gate-20261223`。只用 broker URL clone，未打印任何凭据。 |

说明：本 lane 的 executor 不是控制面 `hcss-ecs-47d5`；控制面只通过 `codeg` workspace MCP 的 `/home/collin -> /work` 只读映射观察，未向控制面文件写任何内容。`lane_notify` 是任务规定的 lane 生命周期通知，写的是控制面 lane-inbox。

## 生产启用状态：UNKNOWN（不判 PASS）

结论：**生产 apply 是否启用 = UNKNOWN**。没有可证明启用的 heartbeat/日志/状态，也看不到调度面；因此不能判 PASS，也不能判“已关闭”。运行时证据表明 apply 没有可证明地真跑过。

| 只读探针 | 结果 |
| --- | --- |
| `workspace_info` | control host `hcss-ecs-47d5`，local root `/home/collin/bridge`，remote root `/work/bridge`，path map `/home/collin -> /work/`、`/data -> /work/data/`。 |
| `workspace_read /home/collin/.local/state/bridge/disk-retention-heartbeat.json` | `FileNotFoundError: [Errno 2] No such file or directory` |
| `workspace_read .../disk-retention-shadow.json` | 同上 |
| `workspace_read .../disk-retention-state.json` | 同上 |
| `workspace_read .../disk-retention.log` | 同上 |
| `workspace_read .../disk-watermark-governor.json` | 同上（reader 的 status-file fallback 没有生产数据；lane-inbox 主通道也无告警事件） |
| `workspace_read /home/collin/.config/systemd/user` | `FileNotFoundError` |
| `workspace_read /home/collin/.local/share`、`/home/collin/.pi`、`/home/collin/.local/state/colab-lab` | 均 `FileNotFoundError` |
| `workspace_grep 'BRIDGE_DISK\|RETENTION' /home/collin/.config/bridge/acp-remote.env` | 无匹配（没有生产 env 覆盖） |
| `workspace_read ~/.local/state/bridge/crontab.bak-2026-11-23` | 旧行含 `~/.pi/agent/sessions` 双向 rsync、`colab-lab/harness/session_backup_cron.sh`、`bridge-reaper sched reap`；**没有 disk-retention 行**。当前 crontab 不可见。 |
| `workspace_list ~/.local/state/bridge` | 存在 `bridge.db` 683,573,248 B、`bridge.db-wal` 58,784,192 B、`bridge.db.bak-pre493e724-20261223` 656,105,472 B、`lane-inbox/`、`session-git/` 等；无 disk-retention 产物。 |
| `docs/lifecycle-registry.md:97` | 登记行 `disk-retention-dryrun-owner` 写的是 “production apply enabled as of 2026-12-22 ...”。 |

`/etc/cron.d`、当前 user/root crontab、systemd system units、docker 不可从本 executor 观察，因此**调度文件是否存在仍是 UNKNOWN**；但上述四个运行产物全部缺失，足以说明“不能证明已启用”，且与 registry 的 enabled 声明矛盾。任务给定的控制面磁盘压力（`df 4.8G/88%`，05:35 核）在本 lane 不可直接复测，保留为任务输入而非本 lane 实测。

## 接线全链只读核对

| 链元素 | 仓内接线 | 只读结论 |
| --- | --- | --- |
| writer | `deploy/disk-retention.py` 是唯一破坏性写入者；默认 dry-run，`--apply` 需 `--apply-ack`/`BRIDGE_DISK_RETENTION_APPLY_ACK`；单轮 cap（policy 2GiB / env / CLI）；统一策略覆盖 transcripts/session-backups/session-git/lane-inbox/bridge.db(WAL)；迁移门 `SETTLED-SESSIONS-MIGRATED` fail-closed。 | **已接线**。缺根时只记 `missing_roots`，不是致命错误（见新问题）。 |
| reader | `internal/keepersnap/keepersnap.go:253` -> `internal/diskalert`；diskalert 以 lane-inbox 为 single source of truth（`LaneID=disk-watermark-alerts`），`disk-watermark-governor.json` 只是 fallback/recovery。 | **已接线**。生产 lane 无告警事件，因为 retention/governor 都没跑。 |
| timer/cron | `deploy/cron/bridge-disk-retention.cron:22`（`*/15`，apply + ack + heartbeat + log）；`deploy/systemd/bridge-disk-retention.service:14`（ExecStart 同上）；`deploy/systemd/bridge-disk-retention.timer:5`（`OnCalendar=*:0/15`）。 | 仓内**已接线**；生产是否安装 UNKNOWN。 |
| entrypoint | `deploy/docker/run-control-compose.sh:96,146,184` 与 `deploy/docker/run-control-docker.sh:40,170,179` 先跑 `deploy/retention-converge.sh`，再 `install.sh --enable`，最后 `install.sh --check`。 | 仓内**已接线**。 |
| 逃生开关 | 原先只有 env：`BRIDGE_DISK_RETENTION_DISABLED`（policy `escape_env`）。已安装的 cron/systemd 不 source env 文件，操作员无法在不改受管调度的前提下停机。 | **发现缺口，本 lane 已修**：`deploy/disk-retention.py` 读取 marker 文件（见下节）。 |
| retention 出口 | `deploy/disk-retention-policy.json:141` `shadow.exit_date=2026-12-28`；main 的代码只在 summary/shadow metadata 写 `exit_date`（`disk-retention.py:1305,1467,1899`），**不阻断 apply**。`origin/fix/disk-retention-apply-r2-20261223`（`daa3e74`）已加重硬退出，但尚未合入 main。 | main 上**未硬退出**；r2 已覆盖，本 lane 不重复修。 |

## 本 lane 的最小修复：可落地的逃生 marker 文件

- 现象：逃生开关只有 env 入口；生产 cron/systemd 行不加载 env 文件。
- 修复：`deploy/disk-retention.py` 在 lock/state/heartbeat/tree 写入之前检查 `~/.local/state/bridge/disk-retention.disabled`（`--disabled-file` 或 `BRIDGE_DISK_RETENTION_DISABLED_FILE` 可覆盖）。命中时输出 `event=escape reason=escape-switch:file escape_file=...`，summary `escape=on halted=true`，零写入，rc=0。
- 变更面：`deploy/disk-retention.py`、`deploy/test_disk_retention.py`、`deploy/cron/bridge-disk-retention.cron`（注释）、`docs/disk-retention.md`（安全轨一行）。共 4 文件，+48/-6。

### fail-first

```text
$ python3 deploy/test_disk_retention.py DiskRetentionTest.test_tiers_normal_low_critical_and_escape_logged
# 先把 disk-retention.py 退回 HEAD（保留新测试）：
- ('off', False)
+ ('on', True)
FAILED (failures=1)
fail-first rc=1
# 恢复修复后：
Ran 1 test in 2.917s
OK
```

### 测试

```text
$ make test-disk-retention test-disk-retention-cron test-disk-retention-wiring
Ran 19 tests in 186.226s   OK      # deploy/test_disk_retention.py
Ran 12 tests in 3.817s     OK      # deploy/test_disk_retention_cron_install.py
Ran 4 tests in 2.085s      OK      # deploy/test_disk_retention_wiring.py
make rc=0
```

### 冒烟（disposable-root，真跑 CLI 关键路径）

模块：`deploy/disk-retention.py`（apply 路径 + escape 分支）。未在生产根上跑；生产约束只读。

```text
$ HOME=$SMOKE/home python3 deploy/disk-retention.py \
    --config deploy/disk-retention-policy.json --root $SMOKE/root \
    --index $SMOKE/index.jsonl --lock $SMOKE/lock --state $SMOKE/state.json \
    --heartbeat $SMOKE/hb.json --disk-free-bytes 0 --no-alert \
    --apply --apply-ack keeper-reviewed-dryrun
# marker 存在：$SMOKE/home/.local/state/bridge/disk-retention.disabled
escape reason=escape-switch:file escape=on halted=None reclaimed=None escape_file=<SMOKE>/home/.local/state/bridge/disk-retention.disabled
summary reason=None escape=on halted=True reclaimed=0 escape_file=None
escape rc=0 tree_unchanged=yes backups=6 heartbeat=no

$ rm $SMOKE/home/.local/state/bridge/disk-retention.disabled
$ HOME=$SMOKE/home python3 deploy/disk-retention.py ...（同参数）
summary mode=apply apply_gate=passed escape=off halted=False actions=4 reclaimed=102400
apply rc=0 backups=2 heartbeat=yes
```

`backups=6` 是 `session-backups` 父目录 + 5 个条目；marker 命中时树摘要前后一致、无 heartbeat。移除 marker 后同一棵树真实回收 102400 B 并写 apply heartbeat。

## 登记面清单

- **registry**：`docs/lifecycle-registry.md:97` 的 `disk-retention-dryrun-owner` 行。本 lane **未改**；它声称 production apply enabled，与实测缺失的 heartbeat/log/state/shadow 矛盾，作为新问题上报（lane-notify seq 1）。
- **env**：既有 `BRIDGE_DISK_RETENTION_DISABLED`、`BRIDGE_DISK_RETENTION_APPLY_ACK`、`BRIDGE_DISK_RETENTION_MAX_RECLAIM_BYTES`；本 lane 新增可选 `BRIDGE_DISK_RETENTION_DISABLED_FILE` 与 CLI `--disabled-file`，默认值 `~/.local/state/bridge/disk-retention.disabled`。不新增配置文件。
- **双写面**：旧 archive/backups/watermark/transcript 调度由 `deploy/retention-converge.sh` 收敛；观察到的旧 `session_backup_cron.sh` 与 `~/.pi` rsync 行**不在**其退役模式内（见新问题，lane-notify seq 2）。
- **冲突面**：`r2 daa3e74` 修改 `install.sh`、`disk-retention.py`、`docs/disk-retention.md`、registry 等；本 lane 最终净改动在 `disk-retention.py` 的 escape 段、`test_disk_retention.py`、cron 注释、docs 安全轨一行，与 r2 的 expiry/heartbeat 段不同区域。`enable-gate 41fe011e` 另支。**过程更正**：首个 checkpoint `6e89d753` 误重复了 r2 已有的 “apply 心跳必须 mode=apply” 门；发现后已 `57cfbc7d` 完整 revert，最终修复为 `91c93e58` 的 marker 文件，净 diff 不含该重复门。
- **schema**：无 schema 变更。heartbeat 仍为 `bridge-disk-retention-heartbeat/v1`（`mode`/`apply_gate` 字段原本就有）；shadow 与 policy 版本不变。escape 事件只新增可选字段 `escape_file` 与 reason 后缀 `:file`。

## 新问题（已 lane_notify）

1. **registry 声称已启用，生产却无任何运行产物**（seq 1）：heartbeat/shadow/state/log 全部 FileNotFoundError，systemd user 目录不存在，env 无覆盖。影响：无法证明磁盘 P0 被 retention 覆盖。建议：先改 registry 为 pending/UNKNOWN，再按真实 dry-run 证据启用。
2. **policy 根与控制面实际目录不匹配**（seq 1）：`~/.pi`、`~/.local/share`、`~/.local/state/colab-lab` 均不存在；即使 apply 启用，transcripts 与 session-backups 段也会 `missing_roots` 静默 no-op。建议：启用前加根预检并核对真实数据路径。
3. **旧双写手未完全收敛**（seq 2）：`retention-converge.sh` 只退役 `session-backups-retention.py` 行；旧 crontab 备份还有 `session_backup_cron.sh` 和 `~/.pi` 双向 rsync。当前 crontab UNKNOWN。建议：keeper 核对并扩展退役模式。
4. **main 无硬退出执行**：`exit_date` 只写 metadata；r2 已实现硬退出但待合。合并 r2 前，2026-12-28 后 main 的 apply 不会自动停。
5. **磁盘压力归因不完整**：本 lane 只读可见 `bridge.db` 652MB + WAL 56MB + 一个 626MB 的 `.bak`，以及 session-git/lane-inbox 等目录；无法从只读 workspace 跑 `du`，不能把 P0 归因到单一目录。

## 分支自核

修复头推送后：

```text
$ git ls-remote --heads origin fix/disk-retention-prod-gate-20261223
91c93e5824fd66df2383f1954f24acdfa1c4289a	refs/heads/fix/disk-retention-prod-gate-20261223
$ git rev-parse HEAD
91c93e5824fd66df2383f1954f24acdfa1c4289a
```

本报告 commit 推送后再对最终头做一次 `ls-remote`，然后才发 `lane_notify done`。合并前状态为“已结算待合”。

DISK-RETENTION-PROD-GATE-DONE
