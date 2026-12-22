# 控制面 disk retention 部署后真行核查（2026-12-22）

- Lane：`fix/disk-retention-prod-verify-20261222`；marker `DISK-RETENTION-PROD-VERIFY-DONE`
- 仓库：`bridge`；基线 `beta @ 5b00853`（`5b00853fdad984a7f59050650d58a02a8170c3cb`）
- 最终工作树（隔离 worktree）：`/work/bridge-prod-verify-20261222`
- 性质：**只读核查**。未删除任何文件，未写生产路径，未合并 main，未部署，未改
  cron/systemd/DB/镜像。仅推本报告分支。
- 冒烟性质：纯报告 lane 不改模块；冒烟为 `disk-retention.py` 的 **dry-run 真跑**
  （确切命令 + rc 原文 + 候选字节），不是 unit/build 代跑。

## 0. Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 宿主机 | `hostname = 33407aeafef5`，≠ 控制面 `hcss-ecs-47d5`；12 位 hex 本身不单独证明沙箱，继续正面核验 | PASS |
| `/work` 与目标仓 | `/work` 存在；`/work/bridge` 是 git 仓（`rev-parse --is-inside-work-tree` = `true`） | PASS |
| 控制面/执行器映射 | `workspace_info`：`control_host=hcss-ecs-47d5`、`local_root=/home/collin/bridge`、`remote_root=/work/bridge`、`path_map={"/home/collin":"/work","/data":"/work/data/"}` | PASS |
| 远端 | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`url.*.insteadOf` 已把 `https://github.com/`、`git@github.com:`、cnb 改写为 broker | PASS（未匿名直连私仓） |
| 磁盘 | `df -h /`：`overlay 108G 2.4G 106G 3% /`，充足 | PASS |
| 凭据 | 未读取/输出任何凭据值；git 凭据由 broker helper 提供 | PASS |

补充事实：`/home/collin/bridge -> /work/bridge`，但 `/home/collin/.local` 等控制面状态
目录**没有**映射到执行器；`/work` 只是 workspace 仓库集合，不是控制面整个 home。
因此生产 `~/.local/state/bridge`、`/etc/cron.d`、生产 `df/du` 在本执行器不可见。

工作树隔离：核查中途共享 checkout `/work/bridge` 被其它 lane 切到
`fix/collect-install-fail-loud-20261222`；本 lane 随后在
`/work/bridge-prod-verify-20261222`（从已推 checkpoint `6d3197c` 起的 worktree）完成，
未改写任何已推历史，也未回切干扰其它 lane。

## 1. 部署基线核验

- `origin/main = 0de6d2bce5f1d8269c5f0a3917db0638d08abcbc`（部署线），
  `origin/beta = 5b00853fdad984a7f59050650d58a02a8170c3cb`（本 lane 基线）。
- 对 retention 接线面逐文件比较 main 与 beta：

  ```text
  $ git diff --stat origin/main origin/beta -- \
      deploy/disk-retention.py deploy/disk-retention-policy.json \
      deploy/cron/bridge-disk-retention.cron deploy/systemd/bridge-disk-retention.service \
      deploy/systemd/bridge-disk-retention.timer deploy/disk-retention-cron/install.sh \
      docs/disk-retention.md docs/lifecycle-registry.md \
      deploy/collect-dash-cron/install.sh deploy/cron/bridge-collect-dash.cron
  （空输出）
  ```

  结论：**部署到 main 0de6d2b 的 retention 接线内容与本报告基线 beta 5b00853 相同**，
  本报告对基线的核查可覆盖部署内容。PASS。
- 任务书称 7796/7800 已随 beta 合入 main：与“main/beta retention 文件一致”相符。
  但 shallow clone 无法证明具体编号→分支的祖先关系；`fix/disk-retention-20261222`
  分支存在（head `ff318ee`），`7800` 无仓内可核映射。编号映射本身标 **UNKNOWN**，
  不把“找到相似分支”当作已核对。
- collect cron 的 `--ensure`：基线 `deploy/collect-dash-cron/install.sh` 已支持
  `--ensure`（`ensure)` 分支，见 §2.3）；但两个部署脚本仍调用 `--enable`。
  远端 `fix/collect-cron-ensure-wire-20261222`（7808）相对 beta 的差异正是：

  ```text
  M deploy/docker/run-control-compose.sh   # --enable -> --ensure
  M deploy/docker/run-control-docker.sh    # --enable -> --ensure
  M deploy/test_collect_dash_cron_install.py
  A reports/collect-cron-ensure-wire-20261222.md
  ```

  即 **7808 尚待合**，与任务书一致。

## 2. 仓内接线形态

### 2.1 单一真相源与安全轨

- 策略单一真相源：`deploy/disk-retention-policy.json`
  （`schema=bridge-disk-retention-policy/v1`）。
- `defaults.dry_run=true`；`--apply` 还需 `apply_gate.ack=keeper-reviewed-dryrun`
  （或 env `BRIDGE_DISK_RETENTION_APPLY_ACK`）。缺 ack 时 rc=2 且在建锁前返回零写入。
- 单轮 cap `2147483648`（2 GiB）；escape `BRIDGE_DISK_RETENTION_DISABLED`；
  flock 互斥；codeg 数据路径保护；不确定/在飞一律保留。
- 覆盖数据类：transcripts（归档/过期归档）、session-backups、session-git、
  lane-inbox、`bridge.db` 的 `lane_events`/`lane_inbox`/WAL；镜像与部署链另有
  `image-retention.py` / `deploy-cleanup.py`。

### 2.2 cron / systemd 活跃行

`deploy/cron/bridge-disk-retention.cron:19`（唯一活跃行，**无 `--apply`**）：

```text
*/15 * * * * collin /usr/bin/python3 /home/collin/bridge/deploy/disk-retention.py --heartbeat /home/collin/.local/state/bridge/disk-retention-heartbeat.json --shadow-records /home/collin/.local/state/bridge/disk-retention-shadow.json >> /home/collin/.local/state/bridge/disk-retention.log 2>&1
```

`--apply` 行在源文件内是注释。`deploy/systemd/bridge-disk-retention.service` 的
`ExecStart` 同样无 `--apply`，timer 每 15 分钟。两者二选一，不应同时安装。

### 2.3 安装器与部署入口

- `deploy/disk-retention-cron/install.sh` 幂等管理单一目标
  `/etc/cron.d/bridge-disk-retention`（或 `--cron-file`）；默认 dry-run；`--check`
  要求与仓库源一致、活跃行不含 `--apply`，并真跑一轮 smoke；
  `--require-fresh` 还会拒绝缺失/过旧 heartbeat（默认 45 分钟）。
- 两个部署脚本在部署时调用 `install.sh --enable`；**只有显式设置**
  `BRIDGE_DISK_RETENTION_APPLY_ACK` 才安装 `--apply` 行，否则只装 dry-run 并打印 NOTE。
- collect-dash：`install.sh --ensure` 已存在（一致时静默、缺失时新建、冲突时 rc=1
  不覆盖）；7808 待合的是把部署脚本从 `--enable` 改成 `--ensure`（§1）。

### 2.4 若 `--apply` 被启用，会删什么

只按策略与代码可核范围：已结算且过期的转录先 gzip+校验+写索引后删原文件；
critical tier 下删已归档且索引/解压校验通过的过期 `.jsonl.gz`；按 3 份/24h/1GiB
淘汰 session-backups（迁移门必须打开）；回收已结算、干净、已合/已推的 session-git
快照（每会话保 8 份、latest 72h）；清理已结算 >72h 的 done lane-inbox；
`bridge.db` 只经 Go CLI 双限 prune + WAL checkpoint。所有删除前复验 inode/realpath。

## 3. dry-run 真跑（确切命令 + rc 原文 + 候选字节）

### 3.1 生产 cron 活跃行原样执行（沙箱 HOME，非生产数据）

在 `/work/bridge`、`HOME=/home/collin`（沙箱 home，不是控制面）执行 §2.2 的命令部分：

```text
$ /usr/bin/python3 /home/collin/bridge/deploy/disk-retention.py \
    --heartbeat /home/collin/.local/state/bridge/disk-retention-heartbeat.json \
    --shadow-records /home/collin/.local/state/bridge/disk-retention-shadow.json \
    >> /home/collin/.local/state/bridge/disk-retention.log 2>&1
EXACT_CRON_LINE_RC=0
```

summary 关键字段（原文值）：

```text
mode=dry-run  tier=normal  apply_gate=not-requested  halted=false
items=0  actions=0  reclaimed_bytes=0  missing_roots=4  errors=0
shadow_would_delete_count=0  shadow_would_reclaim_bytes=0
free_bytes=112919154688  free_source=statvfs:/ 
```

说明：该行语法与接口真实可跑，默认 dry-run、零候选、零删除；但沙箱没有生产数据，
**不能**把 `items=0` 当成生产候选为零。

### 3.2 隔离夹具：有候选时的 dry-run 清单与字节

夹具 `/tmp/drv-verify-20261222/tree`：1 条 60 天前已结算转录（尾部 `turn_end`）、
6 份 60 天前 session-backups（迁移门已开）、1 个 60 天前合法 done lane；空索引；
`bridge.db` 缺失。

```text
$ python3 deploy/disk-retention.py \
    --root /tmp/drv-verify-20261222/tree --config deploy/disk-retention-policy.json \
    --index /tmp/drv-verify-20261222/index.jsonl --lock /tmp/drv-verify-20261222/lock \
    --state /tmp/drv-verify-20261222/state.json \
    --heartbeat /tmp/drv-verify-20261222/heartbeat.json \
    --shadow-records /tmp/drv-verify-20261222/shadow.json \
    --lane-inbox-root /tmp/drv-verify-20261222/alert-inbox \
    --bridge-db /tmp/drv-verify-20261222/tree/bridge.db \
    --disk-free-gib 8.0
DRY_RUN_RC=0
TREE_DIGEST_BEFORE=5e5aa9d89538d3fcb65741241a7a30b9f24c6c9d83a2d5251d683de32e3bf248
TREE_DIGEST_AFTER =5e5aa9d89538d3fcb65741241a7a30b9f24c6c9d83a2d5251d683de32e3bf248
```

候选清单（`event=item`，节选原始字段）：

```text
transcripts      archive            bytes=-11    settled-expired-archive
session-backups  delete-backup      bytes=4096   age=1440.00h>24h   （×5，旧 5 份）
session-backups  skip               bytes=0      protected-newest-or-latest
lane-inbox       delete-lane-inbox  bytes=165    settled-done-lane:age=1440.00h>=72h:events=2
```

summary：

```text
actions=7  skipped=1  items=8  missing_roots=1  errors=0
reclaimed_bytes=20634
shadow_would_delete_count=7  shadow_would_reclaim_bytes=20634
tier=critical  mode=dry-run  free_bytes=8589934592  free_source=injected-gib
```

候选字节构成：backups `5×4096=20480` + lane-inbox `165` + transcript `-11`
= **20634 B**。树摘要前后一致，证明 dry-run 对数据树零写入（heartbeat/shadow 写在树外）。
这是隔离夹具的真实 rc/字节，**不是生产字节**；生产候选清单从未在本执行器出现。

### 3.3 apply 门（安全性质）

```text
$ python3 deploy/disk-retention.py ... --apply        # 无 ack
APPLY_NO_ACK_RC=2
apply_gate=blocked  apply_gate_reason=missing-ack
apply_gate_source=env:BRIDGE_DISK_RETENTION_APPLY_ACK
mode=dry-run  halted=true  actions=0  reclaimed_bytes=0
```

说明：未审核确认时 `--apply` 不删除任何东西。

### 3.4 安装器真实调用

本执行器没有生产 `/etc/cron.d` 视图：

```text
$ bash deploy/disk-retention-cron/install.sh --check
== cron ==
not installed: /etc/cron.d/bridge-disk-retention
CHECK_RC=1
```

用临时目标走同一安装/检查接口（只写 `/tmp`）：

```text
$ bash deploy/disk-retention-cron/install.sh --enable \
    --cron-file /tmp/drv-verify-20261222/cron-target --log /tmp/drv-verify-20261222/cron.log
ENABLE_RC=0
已安装（幂等覆盖，不会重复）：/tmp/drv-verify-20261222/cron-target（模式 dry-run）

$ bash deploy/disk-retention-cron/install.sh --check \
    --cron-file /tmp/drv-verify-20261222/cron-target --log /tmp/drv-verify-20261222/cron.log
CHECK_RC=0
installed: /tmp/drv-verify-20261222/cron-target (与仓库源一致；默认 dry-run)
== dry-run smoke ==
dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)
```

补充回归（非本 lane 的验收主体，仅旁证）：`deploy/test_disk_retention_wiring.py`
rc=0（3 tests OK）、`deploy/test_disk_retention_cron_install.py` rc=0（12 tests OK）、
`python3 scripts/validate-lifecycle-registry.py` rc=0
（`GREEN registry=docs/lifecycle-registry.md rows=105 ...`）。

## 4. 结论：逐项 PASS / FAIL / UNKNOWN

| # | 项 | 结论 | 依据 |
|---|---|---|---|
| 1 | Gate0 落点/仓/远端/磁盘 | **PASS** | §0 |
| 2 | main 部署内容与基线一致 | **PASS** | §1 空 diff |
| 3 | 仓内 retention 策略/cron/systemd/安装器/部署入口接线 | **PASS** | §2；默认 dry-run + apply 门 |
| 4 | collect cron `--ensure` 接线 | **FAIL** | 安装器已有 `--ensure`，但部署脚本仍 `--enable`；7808 待合（§1） |
| 5 | dry-run 命令真跑（确切命令/rc） | **PASS** | §3.1 rc=0；§3.2 rc=0 |
| 6 | 候选清单与字节统计（隔离夹具） | **PASS** | §3.2 20634 B，树零写入 |
| 7 | 生产候选清单字节 | **UNKNOWN** | 执行器看不到生产树/状态；不得用夹具数字外推 |
| 8 | retention 是否真在生产运行（有 heartbeat/已安装） | **UNKNOWN** | 无控制面 `/etc/cron.d`、heartbeat、日志视图；需现场 `--status/--check --require-fresh` |
| 9 | retention 是否真在 Production 回收 | **FAIL** | registry 明示“production apply NOT enabled as of 2026-12-22”；cron/systemd 默认 dry-run；本环境无 ack env。dry-run 不删任何文件 |
| 10 | 为何 df 仍 5.6G/86% 且在降 | **UNKNOWN（直接测量）** | 生产 `df/du` 不可见；可确定的是统一 retention 未启用 apply，不会贡献统一回收。增长源证据见 §5 |
| 11 | shadow 出口日期一致性 | **FAIL** | policy `shadow.exit_date=2026-12-29` > registry hard expiry `2026-12-28`；registry 明确该日期“NOT an extension” |
| 12 | registry retention 行存在且 schema 校验 | **PASS** | `docs/lifecycle-registry.md:77`；validator rc=0 |
| 13 | env | **PASS（无改）** | 本执行器无 `BRIDGE_DISK_RETENTION*`；仓库无 env 文件改动 |
| 14 | 双写手/手装 crontab 欠账 | **FAIL（欠账未清）** | §7；旧 archive/backups cron+systemd 仍有活跃 `--apply`，水位 governor 也会调子模块 `--apply`；清理由控制面手工完成 |
| 15 | 冲突面 | **PASS（无）** | 本 lane 只加报告文件；`bridge-collect-dash` 与 `bridge-disk-retention` 是两个独立受管 cron 目标 |
| 16 | schema | **PASS（无改）** | 未改 DB/registry schema；registry validator rc=0 |

总体判定：**FAIL（“真行回收”未达成）**；生产是否至少跑 dry-run 为 **UNKNOWN**，
UNKNOWN 不算 PASS。

## 5. 为何 df 仍降：只读增长源构成

### 5.1 直接结论

- 统一 `disk-retention` 的 apply **未启用**（§4#9），所以它不会删除文件、不会让
  df 因统一 retention 而下降。
- 旧 retention 单元（archive/backups/watermark）在仓库源里仍有 `--apply`；若控制面
  仍安装它们，它们可能仍在删除。但“已安装/已停用”在本执行器不可见。
- 因而“df 仍在降”有两种可能，当前无法区分：
  1. 若指**已用空间在降**：可能是旧调度器在删（不是统一 retention）；
  2. 若指**可用空间在降**：新增写入大于任何回收。
  需要控制面现场读数才能定论。

### 5.2 仓内最近的生产只读证据（不是本次实测）

`reports/disk-rootcause-20261219b.md`（2026-12-19，控制面只读审计）记录的构成：

| 来源 | 证据字节 | 统一 retention 覆盖 |
|---|---:|---|
| `/tmp` 可再生部署二进制（21 个） | 301,911,328 B ≈ 288 MiB | 部分：tmp-build-artifact-retention（由 governor 调） |
| 控制仓 core dump `/home/collin/bridge/core` | 342,331,392 B ≈ 326 MiB | **否**（非明确可再生，需人工复核） |
| `bridge.db` + WAL | 99,041,280 + 4,420,792 B ≈ 98.6 MiB | 部分：DB prune/WAL（仅 low/critical 且 apply 才执行） |
| cred-broker 审计 `audit.jsonl` | 105,876,989 B ≈ 101 MiB | **否**（非可再生，保护） |
| cred-broker `capabilities.json` | 4,869,775 B ≈ 4.6 MiB | **否**（凭据状态，保护） |
| ACP/`.pi` 转录 | UNKNOWN（历史：12h 增 185 文件/359MB） | 是（归档/过期删除） |
| session-backups | UNKNOWN（12-21 事故参考约 3.0G） | 是（门开 + apply） |
| session-git | UNKNOWN（12-21 事故参考约 1.4G） | 是（已合/已推 + apply） |
| lane-inbox | UNKNOWN（12-19 一级项 1595 个） | 是（done >72h + apply） |
| Docker 镜像/容器 | UNKNOWN（历史单镜像约 509 MiB） | 另由 image-retention/deploy-cleanup |

`docs/disk-retention.md` 引用的 2026-12-21 事故参考：acp-transcripts 约 4.2G、
session-backups 约 3.0G、session-git 约 1.4G、bridge.db 约 192M。注意：这些是
**apparent bytes**（备份硬链接会高估），且是旧观测，不能与本次 5.6G/86% 直接相加。

### 5.3 控制面现场只读命令（不删除，供 keeper 执行）

```sh
df -h /; df -i /
du -x -h -d1 /home/collin/.local/state/bridge 2>/dev/null | sort -h
du -x -h -d1 /home/collin/.local/share/codeg/acp-transcripts \
              /home/collin/.pi/agent/sessions \
              /home/collin/.local/state/colab-lab/session-backups \
              /home/collin/.local/state/bridge/session-git \
              /home/collin/.local/state/bridge/lane-inbox 2>/dev/null | sort -h
du -x -h -d1 /tmp 2>/dev/null | sort -h | tail -20
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh --status
sudo bash /home/collin/bridge/deploy/disk-retention-cron/install.sh --check --require-fresh
```

## 6. FAIL 根治建议

1. **统一 retention 真回收未启用（#9）**
   - 根因：shadow 默认 dry-run，apply 需要 keeper ack；没有 ack 就只报告。
   - 根治：keeper 审核生产 shadow 清单与 critical 告警满 7 天后，先停旧调度，
     再 `install.sh --enable --apply --apply-ack keeper-reviewed-dryrun`，
     `install.sh --check --apply --apply-ack --require-fresh` rc=0，观察首轮
     `summary.reclaimed_bytes` 与第二轮幂等；若 2026-12-28 前不切，按 registry
     要求移除 cron/units 或带新证据重登记，不能无限 shadow。
2. **shadow 日期越界（#11）**
   - 根因：policy `exit_date=2026-12-29`，registry 从 12-21 起 7 天 hard expiry
     为 12-28；registry 明确不把 12-29 当延期。
   - 根治：把 policy 改到 `<=2026-12-28`，或在 12-28 前用新证据重登记并同步
     policy/docs；同时更新 registry 行里已过时的“7783/7796 in flight”。
3. **双写手/旧调度欠账（#14）**
   - 根因：旧 archive/backups cron+systemd 仍带 `--apply`；水位 governor 的 cron
     在低水位会直接调 archive/tmp retention 的 `--apply`；手装 crontab 清理是手工步骤。
   - 根治：控制面逐项 `systemctl disable --now` / 移除旧 `/etc/cron.d` 条目 /
     清理手装 `~/bin/session-backups-retention.py` crontab，确认
     `systemctl list-timers` 与 `crontab -l` 无残留后再启用统一 apply；保留唯一 owner。
4. **collect `--ensure` 未接线（#4）**
   - 根因：安装器已支持 `--ensure`，部署脚本仍 `--enable`（会覆盖冲突文件）。
   - 根治：合入 7808（`--enable` → `--ensure`），冲突时先审计 diff 再显式接管。
5. **生产运行证据缺失（#8）**
   - 根因：本执行器不是控制面，宿主 cron/systemd 安装状态没有暴露。
   - 根治：控制面现场跑 `--status` 与 `--check --require-fresh`；heartbeat 缺失/
     过旧即按“已安装但没跑/停跑”处理，不能当作 OK。
6. **未覆盖增长源**
   - core dump 326MB、cred-broker audit 101MB、Docker 镜像、DB 持续写入不在
     统一 retention 的删除范围（部分是有意保护）。需单独登记/人工复核，
     不要把“统一 retention 已覆盖”说成“全部增长源已覆盖”。

## 7. 登记面清单

| 登记面 | 核查 | 结论 |
|---|---|---|
| registry retention 行 | `docs/lifecycle-registry.md:77` `disk-retention-dryrun-owner`（shadow，owner keeper/main-session hcss-ecs-47d5，hard expiry 2026-12-28，明示 apply NOT enabled）；132/133 cap 行；153 dual-write 告警行；175 kill-switch 行；`validate-lifecycle-registry.py` rc=0 | 行存在、schema PASS；shadow 日期与 policy 不一致 **FAIL**（#11） |
| env | 本执行器无 `BRIDGE_DISK_RETENTION*`；未新增/修改 env 文件 | **无改** |
| 双写手装 crontab | `deploy/cron/bridge-session-archive-retention.cron:14`、`bridge-session-backups-retention.cron:33` 及对应 systemd service 仍为活跃 `--apply`；`disk-watermark-governor.cron` 会在低水位调子模块 `--apply`；collect cron 头注明“部署受管文件后删除手装 crontab，owner keeper” | **欠账注明，未关闭** |
| 冲突面 | 本 lane 只新增报告文件；collect cron 与 disk-retention cron 是两个独立受管目标，不叠加同一文件 | **无** |
| schema | 未改数据库/registry schema；validator rc=0 | **无改** |

## 8. 新问题

1. **tiny transcript 归档字节为负**：53 B 转录 gzip 后 64 B，dry-run 列出
   `archive bytes=-11` 并计入 `reclaimed_bytes`。大文件不受影响，但小文件会让
   “预计回收”变小甚至为负。建议：压缩后不省空间时 clamp 0 或跳过归档，并在
   summary 区分“已归档但无节省”；需另开代码 lane，本只读 lane 不改。
2. **共享 checkout 被并发 lane 切分支**：核查中发现 `/work/bridge` 从本 lane 分支
   被切到 `fix/collect-install-fail-loud-20261222`。已改用隔离 worktree 完成；
   这说明多 lane 共享 checkout 时必须有 worktree/隔离目录约定，否则会互相改工作树。
3. **registry 行内容滞后**：`disk-retention-dryrun-owner` 仍写“7783/7796 retention
   fixes in flight”，而 7796 已合入 beta/main。需 owner 更新，避免用旧行判断现状。
4. **policy 与 registry 的 shadow 日期冲突**：见 #11，已入根治建议。
5. **生产 heartbeat/安装状态无证据**：不能证明 dry-run 至少跑过；见 #8。

## 9. 全流程节

- **碰的资源**：
  - 远端：只推 `fix/disk-retention-prod-verify-20261222`（基线 beta 5b00853，
    checkpoint `6d3197c`，最终头见报告提交后的 `ls-remote`）。
  - 仓库：新增/更新 `reports/disk-retention-prod-verify-20261222.md`；未改代码、
    cron、systemd、policy、registry、schema。
  - 隔离目录：`/tmp/drv-verify-20261222`（fixture、日志、临时 cron 目标）；
    `/work/bridge-prod-verify-20261222`（worktree）。
  - 沙箱状态（非生产）：`/home/collin/.local/state/bridge/` 下 heartbeat/shadow/
    log/lock/state；未碰控制面 `/home/collin/.local` 的真实状态。
  - 未碰：生产数据目录、`/etc/cron.d`、bridge.db、Docker/镜像、beta/main、部署。
- **不存在怎么办**（本次实测/设计）：
  - 缺保留根 → `missing_roots` 计数，rc=0 继续（§3.1/§3.2）。
  - 缺配置 → `config_missing` 空结果 rc=0；配置非法 rc=2。
  - 缺迁移门 → session-backups 整类 `gate-blocked` 不删。
  - 缺 apply ack → rc=2、零写入（§3.3）。
  - 缺 cron 目标 → `--check` 如实 rc=1，不伪造安装（§3.4）。
  - 缺生产访问 → 标 UNKNOWN，不推成 PASS（§4）。
  - 缺 PLAN 正文 → 欠账写在本报告与 docs，待 keeper 同步。
- **欠账入 PLAN**：① 生产停旧调度并核对/安装新 dry-run 接线；② 审核 shadow 后
  启用 apply（或 12-28 前撤除/重登记）；③ 对齐 policy/registry shadow 日期并更新
  过时 registry 行；④ 合入 7808 `--ensure`；⑤ 清理手装 crontab/旧 timer 双写手；
  ⑥ core dump/cred audit/镜像/DB 等剩余增长源的独立治理；⑦ tiny transcript 负字节
  修正；⑧ 多 lane 共享 checkout 的 worktree 约定。

## 10. 通用规则对照

- 单一真相源：策略只在 `deploy/disk-retention-policy.json`，本 lane 未复制第二套。
- 0=不限：DB cap 语义由既有 Go CLI 负责，本报告未改。
- 完成=合并+部署+接线+真行：代码已合并/部署线一致，但 apply 未启用、生产运行证据
  缺失，因此**不满足“真行”**，不判 DONE 级 PASS。
- 验收先行：先核 rc/树摘要/apply 门，再下结论。
- 整树门：fixture 用树摘要前后一致证明 dry-run 零写。
- 不可变历史：未 rebase/amend 已推提交，只追加报告提交。
- shadow 有出口：有日期/owner/条件，但日期越界，需修正。
- 错误分类统一：missing root / gate blocked / apply blocked / lock held /
  uncertain-keep 均按工具既有分类。
- 复用现成模块：本 lane 只读核查，未新建 retention 实现。
