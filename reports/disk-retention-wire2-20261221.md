# disk-retention 接线成部署形态并真跑（2026-12-21）

- Lane：`fix/disk-retention-wire2-20261221`，marker `DISK-RETENTION-WIRE2-DONE`
- 仓库：`bridge`；隔离 clone `/tmp/lane-retwire-1948/bridge`
- 基线：`origin/main @ 53f7c50`；载荷来源 `fix/retention-enable-dryrun-20261221 @ eaa6eb2`
- Gate0：host `19e0763c53ca`（非控制面 `hcss-ecs-47d5`），`/work/bridge` 是 git 仓库，
  origin 为 broker 路径，磁盘可用 104G。**未接触生产目录、未部署、未合并。**

## 1. 现状与缺口

`eaa6eb2`（7554 载荷）已把统一保留工具、策略、cron 源、systemd 单元、cron 安装器与文档
提交，但本路核验发现它仍是“只有 payload、没有部署形态”：

1. `deploy/disk-retention.py` 只报告水位，不写水位告警；告警只存在于另一个
   `disk-watermark-governor.py`，两条 retention 路径各自为政。
2. `--apply` 只是布尔开关；cron/systemd 里只靠“注释行 + 安装器 grep”约束，工具本身
   没有 apply 门。
3. systemd owner 单元只有文件，没有安装/检查入口；cron 安装器是唯一可执行接线。
4. 生命周期登记表里没有任何 disk-retention 行（无 shadow 出口登记）。
5. 没有证据证明“从部署定义里的真实入口冷启能跑”。本路补上可执行验收。

## 2. 本轮改动

| 文件 | 改动 |
|---|---|
| `deploy/disk-retention.py` | 复用 governor 的 lane-inbox 写入器发水位告警（`alerts` 配置、冷却、失败只记 summary 不影响保留）；新增 `apply_gate`：`--apply` 必须带 `--apply-ack` 或 `BRIDGE_DISK_RETENTION_APPLY_ACK`，缺失/不匹配在**建锁之前**返回 rc=2 零写入 |
| `deploy/disk-watermark-governor.py` | `write_lane_alert` 参数化 lane_id/external_id/marker/schema，默认值保持旧行为；单一告警写入实现 |
| `deploy/disk-retention-policy.json` | 新增 `apply_gate`（ack/env）与 `alerts`（lane、冷却、tier、marker、schema） |
| `deploy/disk-retention-cron/install.sh` | 同一安装器新增 `--systemd-dir`：owner 单元的 enable/check/status/disable，原子幂等；`--check` smoke 改用隔离 lane-inbox 并断言告警真的写成 |
| `deploy/cron/bridge-disk-retention.cron`、`deploy/systemd/bridge-disk-retention.service` | apply 注释行/ drop-in 示例带 `--apply-ack`，明确 apply 门 |
| `docs/lifecycle-registry.md` | 新增 shadow 行 `disk-retention-dryrun-owner`（owner=retention，7 天复核，明确退出/清理路径），2 条 cap，1 条 kill-switch |
| `Makefile` | 新增 `test-disk-retention-wiring`、`disk-retention-systemd-install/check` |
| `deploy/test_disk_retention.py` | 新增告警首写/冷却/正常水位静默、缺 ack 拒绝的夹具 |
| `deploy/test_disk_retention_cron_install.py` | 新增 systemd owner 路径与 registry/接线断言 |
| `deploy/test_disk_retention_wiring.py` | 新文件：从 systemd `ExecStart` 与 cron 活跃行取真实入口，隔离 HOME/state 下各真跑一轮，断言 rc=0、dry-run、critical、零回收、恰好 1 个告警 |
| `docs/disk-retention.md` | 同步告警/apply 门/systemd 安装器/冷启验收与测试 |

不删除任何转录或会话数据；本路没有在生产路径运行 `--apply`。

## 3. 夹具：先红后绿

在 checkpoint `a0bd93d`（只有新夹具、没有实现）上：

```text
$ python3 deploy/test_disk_retention.py -k alert -k ack
...
FAIL: test_apply_without_ack_gate_is_refused_with_zero_writes
FAIL: test_watermark_alert_written_then_cooldown_and_normal_silent
disk-retention.py: error: unrecognized arguments: --lane-inbox-root ... --alert-cooldown-seconds 3600
Ran 2 tests ... FAILED (failures=2)
RC=1
```

实现后（`c7c2f63` 起）同一夹具 2/2 绿；完整回归见下节。

## 4. 冒烟测试（模块 + 确切命令 + 原文 rc）

模块：统一磁盘保留工具/策略、cron+systemd 安装器、部署入口冷启、lifecycle registry。
全部在隔离 clone `/tmp/lane-retwire-1948/bridge` 内执行。

```text
$ make test-disk-retention test-disk-retention-cron test-disk-retention-wiring test-disk-watermark-governor
Ran 12 tests in 102.768s
OK
Ran 10 tests in 13.970s
OK
Ran 2 tests in 5.608s
OK
Ran 8 tests in 13.211s
OK
MAKE_RC=0

$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=87 cap=40 dead-code=7 dual-write=10 kill-switch=12 shadow=10 workaround=8
REGISTRY_RC=0

$ python3 deploy/test_disk_retention_cron_install.py   # 最后一次 Makefile 断言后复跑
Ran 10 tests in 13.567s
OK
RC=0
```

冷启（从仓内部署定义取真实入口并执行，不是直接调工具；`%h` 映射到隔离 clone 的父目录，
HOME/TMPDIR/所有可变状态都重定向到临时树）：

```text
SVC_CMD=/usr/bin/python3 /tmp/lane-retwire-1948/bridge/deploy/disk-retention.py
CRON_CMD=/usr/bin/python3 /tmp/lane-retwire-1948/bridge/deploy/disk-retention.py
systemd rc=0
cron rc=0
systemd summary {'mode': 'dry-run', 'tier': 'critical', 'free_bytes': 0,
  'free_source': 'injected-bytes', 'reclaimed_bytes': 0,
  'alert_triggered': True, 'alert_written': True, 'alert_skipped': '',
  'alert_lane_id': 'disk-watermark-alerts', 'apply_gate': 'not-requested'}
cron summary {'mode': 'dry-run', 'tier': 'critical', 'free_bytes': 0,
  'free_source': 'injected-bytes', 'reclaimed_bytes': 0,
  'alert_triggered': True, 'alert_written': True, 'alert_skipped': '',
  'alert_lane_id': 'disk-watermark-alerts', 'apply_gate': 'not-requested'}
```

实际告警文件（两个入口各 1 个）：

```text
.../cron-inbox/disk-watermark-alerts/1-blocked-20261221T122257Z.json
.../systemd-inbox/disk-watermark-alerts/1-blocked-20261221T122256Z.json
{"actions": 0, "apply_requested": false, "critical_below_gib": 8.5,
 "external_id": "disk-retention", "free_bytes": 0, "free_gib": 0.0,
 "host": "19e0763c53ca", "kind": "blocked", "lane_id": "disk-watermark-alerts",
 "low_below_gib": 9.5, "marker": "DISK-WATERMARK-CRITICAL-ALERT",
 "mode": "dry-run", "policy": "policy:/tmp/lane-retwire-1948/bridge/deploy/disk-retention-policy.json",
 "reclaimed_bytes": 0, "schema": "disk-watermark-alert/v1", "seq": 1,
 "skipped": 0, "source": "disk-retention",
 "summary": "disk watermark critical: free=0.00GiB; retention mode=dry-run apply_requested=false",
 "tier": "critical", ...}
```

apply 门（真实工具，隔离根）：

```text
$ python3 deploy/disk-retention.py ... --disk-free-bytes 0 --apply          # 无 ack
noack rc=2
apply_gate {'state': 'blocked', 'reason': 'missing-ack', 'env': 'env:BRIDGE_DISK_RETENTION_APPLY_ACK'}
summary {'mode': 'dry-run', 'apply_requested': True, 'apply_gate': 'blocked',
  'apply_gate_reason': 'missing-ack', 'reclaimed_bytes': 0, 'actions': 0}
lock_noack_exists=no          # 门在创建锁之前返回，零写入

$ python3 deploy/disk-retention.py ... --disk-free-bytes 0 --apply --apply-ack keeper-reviewed-dryrun
ack rc=0
summary {'mode': 'apply', 'apply_requested': True, 'apply_gate': 'passed',
  'apply_gate_reason': None, 'reclaimed_bytes': 0, 'actions': 0}
```

安装器文字级证据（`--check` 的 smoke 现在同时验证告警）：

```text
$ bash deploy/disk-retention-cron/install.sh --check --cron-file "$TMP/crontab" --log "$TMP/log"
installed: ... (与仓库源一致；默认 dry-run)
dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)

$ bash deploy/disk-retention-cron/install.sh --check --systemd-dir "$TMP/units"
installed: .../bridge-disk-retention.{service,timer}（与仓库源一致；默认 dry-run）
dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)
```

## 5. 全流程（资源触点 / 不存在时的行为 / 欠账）

| 资源 | 本 lane 触点 | 不存在/失败时行为 |
|---|---|---|
| `deploy/disk-retention.py` | 读 policy/四个保留根/索引；运行期 lock/state；dry-run 只写 lock 与告警 lane-inbox（树外） | 根缺失计入 `missing_roots` 继续 rc=0；配置缺失 `config_missing` 零动作 rc=0；配置非法 rc=2 零动作；告警写失败只记 `alert_error`，保留动作不受影响；apply 缺 ack -> rc=2 且在锁之前返回 |
| `deploy/disk-retention-policy.json` | 水位/保留量/保护名单/告警/apply 门唯一来源 | 缺失/非法 fail-closed；`~` 按运行用户 HOME 展开 |
| `deploy/disk-retention-cron/install.sh` | 写单个受管 cron 目标，或 `--systemd-dir` 下两个 unit；日志保留 | 目标不存在 -> create；父目录不存在 -> `install -d`；`--dry-run` 零写入；`--check` 目标缺失/漂移/活跃行或 ExecStart 含 `--apply` -> rc=1；工具/策略缺失 -> smoke rc=1 |
| `deploy/cron/bridge-disk-retention.cron` | 仓内 dry-run 调度源（活跃行无 `--apply`；apply 注释行带 ack） | 本执行器不安装；生产由 keeper 用安装器落 `/etc/cron.d`；旧手装 cron 不由本 lane 删除 |
| `deploy/systemd/bridge-disk-retention.{service,timer}` | owner 单元 + `--systemd-dir` 安装/检查 | 只交付/管理文件；不自动 `systemctl enable`；未安装 -> check rc=1 |
| `deploy/docker/run-control-compose.sh` / `run-control-docker.sh` | 部署时调用安装器 `--enable`（默认 dry-run）；compose 追加非阻断 `--check` | 安装器失败按 `set -e` 使部署失败；`--check` 失败仅 WARN；不删文件 |
| `docs/lifecycle-registry.md` | shadow/cap/kill-switch 登记；7 天复核，到期默认删/拆 | 过期由 keeper 派 lane；不阻塞构建 |
| `Makefile` / `docs/disk-retention.md` / 本报告 | 测试与运维入口、接线与欠账 | 无运行时影响 |
| 生产 `/home/collin/...`、`/etc/cron.d`、systemd、Docker | **未触碰** | 控制面实际状态 UNKNOWN，见下节 |

## 6. 新问题 / UNKNOWN（不当 PASS）

1. **控制面真实状态 UNKNOWN**：本执行器是 `19e0763c53ca`，没有控制面 `hcss-ecs-47d5`
   的 `/etc/cron.d`、systemd user bus 或 Docker；旧
   `session-backups-retention.py`/archive/backups/watermark/transcript 定时器是否已停、
   新接线是否已装，都无法证明。生产 `--apply` 未启用，也不应由本 lane 启用。
2. **任务书编号与仓库证据不一致**：任务书写“7470 disk-retention / 7554
   retention-enable-dryrun”，但仓库审计报告里 `7470` 对应
   `fix/bridge-long-tmpdir-20261218@747030e3...`；`eaa6eb2` 实际在
   `fix/retention-enable-dryrun-20261221`。本路按 7554 的 retention 载荷执行，未找到
   7470 的 retention 载荷，差异保留为 UNKNOWN，不当作已核对。
3. 告警通道与 `disk-watermark-governor` 共用 `disk-watermark-alerts` lane；两者同时运行
   时冷却按文件 mtime 生效，但极端并发下仍可能各写一个事件（最多重复告警，不会误删）。
   控制面 inbox 的真实投递/阅读未在本环境验证。
4. 安装器的 systemd 模式只管理 user unit 文件，不代替 `systemctl --user enable`；
   `--check` 的 smoke 在临时缺失根上真跑工具，不触碰生产数据。

## 7. PLAN 欠账

1. 生产控制面 dry-run 审核、旧调度停用、首个 `--apply --apply-ack` 启用仍须主会话/keeper
   在现场执行；本仓只固化代码/安装器/owner 入口/隔离 smoke。
2. `7470` 与 `7554` 的编号/载荷映射需 keeper 在 Muse 侧 PLAN 澄清。
3. 控制面 lane-inbox 告警的实际消费方与演练（每月 kill-switch/告警演练）仍为欠账。
4. 本仓无独立 PLAN 文件；以上欠账已写入本报告与 `docs/disk-retention.md` §7，待同步。

DISK-RETENTION-WIRE2-DONE
