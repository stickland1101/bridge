# Retention apply 确认与 enable 包（2026-12-22）

- Lane/branch: `fix/retention-apply-confirm-20261222`
- Marker: `RETENTION-APPLY-CONFIRM-DONE`
- Repo: `bridge`; base `origin/beta @ d025e693`
- Scope: 只读核查生产 retention 现状、定位 expiry 矛盾、给出 enable 确切步骤并做 shadow
  dry-run 真跑；**不真删生产数据、不改生产配置、不部署、不合并 beta/main**。

## 0. Gate0

- `hostname` = `33ee565762f4`，不是控制面 `hcss-ecs-47d5`。
- `/work` 存在；`/work/bridge` 是 git 仓；隔离 worktree `/work/retention-apply-confirm-20261222`。
- `origin` = broker URL；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof`
  覆盖 `https://github.com/` 与 `git@github.com:`。未匿名直连 github.com。
- `df -h /work`：overlay 108G，Avail 103G（5%），充足。
- 未读取/输出任何凭据值。

## 1. 生产现状（控制面只读核查 via workspace MCP）

控制面 workspace root `/home/collin`，只读访问，本 lane 未写入。

| 项 | 观测 | 结论 |
|---|---|---|
| `disk-retention-heartbeat.json` | FileNotFoundError | 无执行心跳 |
| `disk-retention-shadow.json` | FileNotFoundError | 无 shadow 清单 |
| `disk-retention-state.json` | 未发现 | 无状态 |
| `disk-retention.log` | FileNotFoundError | 无执行日志 |
| `~/.config/systemd/user/` | FileNotFoundError | 无 systemd user 单元 |
| `~/.config/bridge/acp-remote*.env` | 无 `BRIDGE_DISK*`/`RETENTION*` 行 | 无 env 覆盖 |
| `~/.local/state/bridge/` | 无任何 `disk-*` 文件 | 按默认路径无任何落地运行证据 |
| `~/.local/state/bridge/crontab.bak-2026-11-23` | 仍有旧 `session_backup_cron.sh` 行与 `/home/collin/.pi/agent/sessions` rsync | 旧接线曾存在；当前 crontab 不可见 |

结论：**生产 unified retention 未生效（无 heartbeat/shadow/log/state；调度文件存在性 UNKNOWN），且没有 dry-run 运行证据**。
`/etc/cron.d`、系统级 unit、当前 crontab 不在 workspace root 内，无法只读确认，
标 UNKNOWN，不当作 PASS。仓库中 checked-in 的 cron 活跃行本身是 apply 接线，
因此**必须用 `install.sh` 安装，禁止手工 `cp deploy/cron/bridge-disk-retention.cron`**。

## 2. 三源占用（控制面，实测/未知分开）

| 源 | 观测 | 结论 |
|---|---|---|
| df | MCP 无 statvfs 执行面 | **UNKNOWN**；keeper 在控制面跑 `df -h / /home/collin` |
| session-git | 存在；1406 个 session 目录 + 1417 个 json 条目 | 结构存在；字节 **UNKNOWN**，需 `du -sh` |
| transcripts | `/home/collin/.pi`、`/home/collin/.local/share` 均不存在 | 策略默认 root 缺失；实际转录位置 **UNKNOWN** |
| session-backups | `~/.local/state/colab-lab/session-backups` 不存在 | 策略默认 root 缺失 |
| bridge.db | `457138176` B；`-wal` `8684992` B；`-shm` `32768` B | 实测字节 |
| bridge.db 备份 | `390053888` + `366698496` + `342802432` = `1099554816` B | 实测；已超 policy `max_total_bytes=1GiB` |
| lane-inbox | 2597 个 lane 条目 | 字节 **UNKNOWN**，需 `du -sh` |

keeper 补数命令：

```bash
df -h / /home/collin
sudo -u collin -H sh -c 'du -sh \
  ~/.local/state/bridge/session-git \
  ~/.local/state/bridge/lane-inbox \
  ~/.local/state/bridge/bridge.db* \
  ~/.pi/agent/sessions \
  ~/.local/share/codeg/acp-transcripts \
  ~/.local/state/colab-lab/session-backups' 2>&1
```

## 3. Expiry 矛盾定位

- 引入：`fbccf349`（retention shadow exit）写入 `2026-12-29`。
- 修正：`f5205c0b checkpoint(collect-install-fail-loud): ... shadow date single truth`
  把 policy/tool/docs/registry 统一改为 `2026-12-28`。
- 落地：`7875` rebase 分支经 `483c5fbc merge(beta): fix/disk-retention-rebase-20261222`
  进入 beta；三者均为 `origin/beta d025e693` 祖先。

当前 beta 值：

- `deploy/disk-retention-policy.json:141` = `2026-12-28`
- `deploy/disk-retention.py:1341` 缺省 = `2026-12-28`
- `docs/disk-retention.md:26` = `2026-12-28`
- `docs/lifecycle-registry.md:82` Expires = `2026-12-28`

全树 `2026-12-29` 仅剩不可变历史报告和
`deploy/test_disk_retention_apply_gate.py` 的负向断言/docstring。**现行单一真相已一致。**
历史报告不回写（不可变历史）。

残余（UNKNOWN，不当作 PASS）：`exit_date` 只写进 shadow/summary 元数据，
代码没有到期后强制停机；2026-12-28 之后必须由 keeper 删除 cron/units 或重新登记。

## 4. Enable 包（控制面 keeper 执行；按顺序）

### 4.1 前置检查

```bash
hostname                                   # 必须是 hcss-ecs-47d5
df -h / /home/collin
git -C /home/collin/bridge rev-parse --abbrev-ref HEAD HEAD
git -C /home/collin/bridge status --porcelain
git -C /home/collin/bridge merge-base --is-ancestor 483c5fbc origin/beta && echo 7875-in-beta=yes

# 关键：cron 以 collin 运行，root 必须真实存在
sudo -u collin -H sh -c 'echo HOME=$HOME; ls -ld \
  ~/.pi/agent/sessions ~/.local/share/codeg/acp-transcripts \
  ~/.local/state/colab-lab/session-backups \
  ~/.local/state/bridge/session-git ~/.local/state/bridge/lane-inbox \
  ~/.local/state/bridge/bridge.db'

# 旧调度无残留
sudo systemctl list-timers --all | grep -E \
  'session-archive|session-backups|disk-watermark|transcript-retention' || echo no-legacy-timers
sudo crontab -u collin -l 2>/dev/null | grep -vE '^\s*#' | grep -E \
  'session-backups-retention|session-archive|disk-watermark|transcript-retention' || echo no-legacy-crontab
sudo grep -lE 'session-backups-retention|disk-watermark|transcript-retention' \
  /etc/cron.d/* 2>/dev/null || echo no-legacy-cron-d
```

当前控制面观测：`.pi`、`.local/share`、`colab-lab/session-backups` 都缺失。
若不先解决 root，多数 transcripts/backups 会静默 no-op（`missing_roots`），
**不得把这种 shadow 当作覆盖 PASS**。可先用
`--transcripts-root/--pi-root/--backups-root` 显式指定真实 root 做 dry-run；
但安装的 cron 行不带这些参数，需同步调整 policy 或安装器。

### 4.2 先装 dry-run 预览并审阅（不是 apply）

```bash
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh --enable
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh --status

# 手动立即跑一轮（等价于注释的 dry-run 预览行；会写 shadow/heartbeat，
# critical 时还会写一条 lane-inbox 告警，但绝不删除数据）
sudo -u collin -H /usr/bin/python3 /home/collin/bridge/deploy/disk-retention.py \
  --heartbeat /home/collin/.local/state/bridge/disk-retention-heartbeat.json \
  --shadow-records /home/collin/.local/state/bridge/disk-retention-shadow.json

sudo -u collin -H python3 - <<'PY'
import json
d = json.load(open('/home/collin/.local/state/bridge/disk-retention-shadow.json'))
print('exit_date', d['exit_date'], 'mode', d['mode'], 'tier', d['tier'])
print('would_delete_count', d['would_delete_count'],
      'would_reclaim_bytes', d['would_reclaim_bytes'])
for it in d['would_delete']:
    print(it['data_class'], it['action'], it['bytes'], it['reason'], it['path'])
PY
```

审阅 shadow 清单 + critical 告警，并确认旧 archive/backups/watermark/transcript 调度已停。

### 4.3 切到 apply（单条调度替换，不是加第二行）

```bash
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh \
  --enable --apply --apply-ack keeper-reviewed-dryrun
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh \
  --check --apply --apply-ack keeper-reviewed-dryrun --require-fresh   # 必须 rc=0
```

systemd 方案（与 cron 二选一）：
`install.sh ... --systemd-dir ~/.config/systemd/user` +
`systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer`。

### 4.4 ≤24h 出口、幂等与回滚

```bash
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh \
  --check --apply --apply-ack keeper-reviewed-dryrun --require-fresh
sudo tail -n 200 /home/collin/.local/state/bridge/disk-retention.log
# 核对最后一轮 summary 的 reclaimed_bytes/actions，且无 apply-failed/error
# 15 分钟后再跑第二轮：无新候选时 reclaimed_bytes 应接近 0（幂等）
```

任何 apply-failed/error/不一致：

```bash
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh --disable  # 立即停
# 或工具逃生开关（零写入，escape=on/halted=true）：
#   BRIDGE_DISK_RETENTION_DISABLED=1 ... 或 --disabled
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh --enable   # 回滚 dry-run
```

2026-12-28 hard expiry：完成切流，或删除 cron/units 并重新登记，禁止开放式 shadow。

## 5. 冒烟（真实 CLI，非 unit）

### 5.1 真实本地数据 dry-run（executor，零删除）

```bash
env -u BRIDGE_DISK_RETENTION_DISABLED -u BRIDGE_DISK_RETENTION_APPLY_ACK python3 deploy/disk-retention.py \
  --index /tmp/retention-confirm-smoke/index.jsonl \
  --lock /tmp/retention-confirm-smoke/lock \
  --state /tmp/retention-confirm-smoke/state.json \
  --heartbeat /tmp/retention-confirm-smoke/heartbeat.json \
  --shadow-records /tmp/retention-confirm-smoke/shadow.json \
  --disk-free-gib 8.0 --lane-inbox-root /tmp/retention-confirm-smoke/lane-inbox
DRY_RC=0
```

summary 原文关键字段（逐字）：

```
"mode": "dry-run"   "tier": "critical"
"items": 150   "skipped": 150
"roots_scanned": 1   "missing_roots": 3
"reclaimed_bytes": 0
"shadow_would_delete_count": 0   "shadow_would_reclaim_bytes": 0
```

说明：真实 `/tmp/.pi/agent/sessions` 只有近期会话，全部 in-flight/不满足
settled 条件，所以 0 候选。此跑证明接口真调用、rc=0、不进入 apply。

### 5.2 完整三源 fixture dry-run（复用现有 test fixture；树零变更）

命令：`python3 /tmp/retention-confirm-smoke/fixture_dryrun.py`
（内部真实调用 `deploy/disk-retention.py --shadow-records ... --disk-free-gib 8.0`，
fixture 由 `deploy/test_disk_retention.py:DiskRetentionTest.setUp` 构建，未复制代码。）

逐字输出：

```
FIXTURE_DRY_RC=0
FIXTURE_TREE_BEFORE=f64bfd73ee16d9cc6c61b5ce78098a1c9e7439f96d264ddaa5792bff9eadd702
FIXTURE_TREE_AFTER=f64bfd73ee16d9cc6c61b5ce78098a1c9e7439f96d264ddaa5792bff9eadd702
FIXTURE_TREE_UNCHANGED=True
SHADOW_EXIT_DATE=2026-12-28 WOULD_DELETE_COUNT=10 WOULD_RECLAIM_BYTES=35486
WOULD_DELETE {"action": "archive", "bytes": 6268, "data_class": "transcripts", "path": ".../acp-transcripts/agent/settled-old.jsonl", "reason": "settled-expired-archive"}
WOULD_DELETE {"action": "delete-backup", "bytes": 4096, "data_class": "session-backups", "path": ".../session-backups/20261210-000000", "reason": "count>max_count=3"}
WOULD_DELETE {"action": "delete-backup", "bytes": 4096, "data_class": "session-backups", "path": ".../session-backups/20261211-000000", "reason": "count>max_count=3"}
WOULD_DELETE {"action": "delete-backup", "bytes": 4096, "data_class": "session-backups", "path": ".../session-backups/20261212-000000", "reason": "count>max_count=3"}
WOULD_DELETE {"action": "delete-backup", "bytes": 4096, "data_class": "session-backups", "path": ".../session-backups/20261213-000000", "reason": "count>max_count=3"}
WOULD_DELETE {"action": "delete-backup", "bytes": 4096, "data_class": "session-backups", "path": ".../session-backups/20261214-000000", "reason": "count>max_count=3"}
WOULD_DELETE {"action": "delete-backup", "bytes": 4096, "data_class": "session-backups", "path": ".../session-backups/20261215-000000", "reason": "count>max_count=3"}
WOULD_DELETE {"action": "delete-backup", "bytes": 4096, "data_class": "session-backups", "path": ".../session-backups/20261216-000000", "reason": "count>max_count=3"}
WOULD_DELETE {"action": "reclaim-session-git", "bytes": 273, "data_class": "session-git", "path": ".../session-git/sid-merged/snapshot-00000000000000000000.json", "reason": "settled-clean-pushed-or-merged"}
WOULD_DELETE {"action": "reclaim-session-git", "bytes": 273, "data_class": "session-git", "path": ".../session-git/sid-merged/snapshot-00000000000000000001.json", "reason": "settled-clean-pushed-or-merged"}
```

（上面 `...` 仅为报告排版省略公共临时前缀；shadow 文件中的 path 是完整路径。）
summary 原文同时含 `"actions": 10, ... "missing_roots": 1, "mode": "dry-run",
"reclaimed_bytes": 35486, ... "shadow_would_delete_count": 10,
"shadow_would_reclaim_bytes": 35486`。dry-run 的 `actions/reclaimed_bytes` 是
**计划量**，不是已执行量；`FIXTURE_TREE_UNCHANGED=True` 证明零删除。

### 5.3 apply 门（ack 门真调用）

```
CASE=noack_apply  RC=2  {"env":"env:BRIDGE_DISK_RETENTION_APPLY_ACK","event":"apply_gate","reason":"missing-ack","state":"blocked"}
                  "apply_gate": "blocked"  "mode": "dry-run"  "reclaimed_bytes": 0  （只写 out/err，无 lock/heartbeat/state）
CASE=wrongack     RC=2  {"env":"cli:--apply-ack","event":"apply_gate","reason":"ack-mismatch","state":"blocked"}
                  "apply_gate": "blocked"  "mode": "dry-run"  "reclaimed_bytes": 0  （零写入）
CASE=ack          RC=0  "apply_gate": "passed"  "mode": "apply"  "reclaimed_bytes": 0  （空树，无删除）
```

## 6. 登记面清单（registry / env / schema / 双写 / 冲突）

- **registry**：`docs/lifecycle-registry.md` Shadow 行 Expires `2026-12-28`；
  本 lane 不改登记，enable 后仍需按 registry 在到期前退出。
- **env/开关**：`BRIDGE_DISK_RETENTION_APPLY_ACK`（必须 `keeper-reviewed-dryrun`）、
  `BRIDGE_DISK_RETENTION_DISABLED`（逃生）、`BRIDGE_BIN`（DB 维护）。
  生产当前无任何 retention env 覆盖。
- **schema**：policy `bridge-disk-retention-policy/v1`；shadow
  `bridge-disk-retention-shadow/v1`；另有 heartbeat/state JSON。本 lane 无 schema 迁移。
- **双写面**：旧 `session-archive` / `session-backups` / `disk-watermark` /
  `transcript-retention` 调度与统一工具。apply 前必须由 `retention-converge.sh`
  退役并核对；`deploy/image-retention.py` 保持独立。
- **冲突面**：`bridge-disk-memory-governance` 若仍压缩同目录转录，先停；
  cron 与 systemd 只能选一个 owner；apply 行与 dry-run 行不得同时活跃；
  控制面 checkout 必须是干净、已审阅的部署提交（经 workspace 映射看到的
  `/work/bridge` 当前在 `fix/merge-bridge-batch-20261222-1648` 且有未提交改动，
  启用 apply 前必须核对/钉住；映射是否等同 cron 使用的 checkout 标 UNKNOWN）。

## 7. 全流程

- **碰的资源**：新建 worktree `/work/retention-apply-confirm-20261222`；lane 分支
  push；lane-inbox 生命周期事件；`/tmp` 冒烟目录。生产数据/配置/调度未改，
  未合并 beta/main，未部署。
- **资源不存在怎么办**：shadow/heartbeat 缺失 → 先跑 dry-run；root 缺失 →
  该类 no-op，必须显式接受或修 root；bridge bin 缺失 → DB 维护报错；
  `/etc/cron.d` 不可见 → keeper 现场核对，不猜 PASS；df 不可见 → keeper 补测。
- **欠账入 PLAN**：
  1. `exit_date` 仅元数据，代码不强制到期停机。
  2. 生产 `collin` HOME 下 transcripts/pi/backups 默认 root 缺失，存在静默漏保风险。
  3. 生产无 shadow/heartbeat/日志，apply 前必须先 dry-run 审阅。
  4. 控制面 df、session-git/lane-inbox 字节数、当前 crontab/systemd 状态未测（UNKNOWN）。
  5. `bridge.db` 备份合计 `1099554816` B > 1GiB，首轮 apply 预计会裁掉一个。
  6. 控制面 checkout 的 branch/dirty 状态需在启用前钉住。

## 8. 结论

- 7875 已入 beta（`483c5fbc` 为 `origin/beta d025e693` 祖先），无需再 merge。
- Expiry 矛盾已定位并确认由 `f5205c0b` 统一为 `2026-12-28`。
- 生产 apply **未生效**（无运行证据；调度文件存在性 UNKNOWN），且没有 dry-run 证据；enable 包与回滚路径已给出。
- 真 dry-run 冒烟 rc=0，完整 fixture 将删量级原文 `10` 项 / `35486` 字节，
  树摘要前后一致；apply 门缺/错 ack 均 rc=2 零写入。

RETENTION-APPLY-CONFIRM-DONE
