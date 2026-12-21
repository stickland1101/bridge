# retention 启用/dry-run 固化（2026-12-21）

- 任务分支：`fix/retention-enable-dryrun-20261221`
- 目标仓：`bridge`
- 隔离会话目录：`/tmp/lane-retention-1833/`
- 隔离 clone：`/tmp/lane-retention-1833/bridge-retention-1833`
- 基线：`origin/main @ 53f7c50`
- 完成标记：`RETENTION-ENABLE-DRYRUN-DONE`
- 性质：代码 + 部署接线 + 报告；**未在控制面执行，未删除任何生产文件，未启用生产 `--apply`**。

## Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 宿主机 | `hostname = a7e3a9da0565`，不是控制面 `hcss-ecs-47d5`；12 位 hex 不单独作为沙箱证据 | PASS（结合 workspace_info） |
| `/work` 与目标仓 | `/work` 存在；`/work/bridge` 是 git worktree（`rev-parse --is-inside-work-tree` = `true`）；`pwd = /work/bridge` | PASS |
| 控制面/执行器映射 | `workspace_info`: control_host=`hcss-ecs-47d5`, local_root=`/home/collin/bridge`, remote_root=`/work/bridge` | PASS |
| 磁盘 | `df -h /work /tmp`: overlay 108G，1.6G used，107G avail，2% | PASS（充足） |
| 远端 | `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（fetch/push）；`insteadOf` 已把 `https://github.com/`、`git@github.com:`、cnb 改写为 broker 路径 | PASS（未匿名直连私仓，未记录任何凭据） |
| 隔离 clone | `/tmp/lane-retention-1833` 新建，broker URL `--filter=blob:none --no-checkout` clone 后从 `origin/main` 建分支；HEAD=`53f7c50`，status clean | PASS |

## 1. 现状核验（代码 / 开关 / 默认值）

- `deploy/disk-retention.py`：统一分级保留编排器，默认 dry-run；`--apply` 才执行同一份计划。
  `summary` 现带水位、保留量来源、水位/触限计数、保护名单：
  - `watermark`：`tier/free_bytes/source/measure_path/low_below_gib=9.5/`
    `critical_below_gib=8.5/thresholds_source=policy:<path>:watermark`；
  - `retention`：`source=policy:<path>`、`schema`、实际 4 个 roots、各类保留值、
    `max_reclaim_bytes` 及来源（CLI/env/policy）；
  - `threshold_hits`：low/critical 是否命中 + tier；
  - `limit_hits`：`round_cap`、`protected_paths`、`total`；
  - `protection`：codeg 数据保护路径 + 回滚镜像保护（live + 最新 2 回滚，由
    `deploy/image-retention.py` 负责）。
- 默认/开关：策略 `defaults.dry_run=true`；逃生 `BRIDGE_DISK_RETENTION_DISABLED`；
  单轮 cap `max_reclaim_bytes_per_round=2147483648`（env `BRIDGE_DISK_RETENTION_MAX_RECLAIM_BYTES`）；
  flock 互斥；in-flight/uncertain 永不压缩/删除；过期归档删除仅在 critical 且索引+解压校验通过后。
- 保护名单：`deploy/disk-retention-policy.json` 新增 `protection.codeg_data_paths`
  （`~/.local/.codeg`、`~/.codeg`、`~/.config/codeg`、`~/.local/state/codeg`）与
  `protection.rollback_images`（`keep_live=true`、`keep_rollbacks=2`、
  `handled_by=deploy/image-retention.py`）。运行时任何命中 codeg 保护路径的候选强制转
  `skip`（`protected-path:*`）并计入 `limit_hits.protected_paths`。
- 既有 collect-dash cron 已在基线固化：`deploy/collect-dash-cron/install.sh` +
  `deploy/cron/bridge-collect-dash.cron`，且 `run-control-compose.sh` /
  `run-control-docker.sh` 已接线；本轮复核 `make test-collect-cron` = rc 0，并实跑安装器
  默认 dry-run 零写入（rc=0，目标目录未创建）。

## 2. 本轮改动

1. `deploy/disk-retention-policy.json`：新增 `protection` 段（codeg 数据路径、回滚镜像
   keep_live/keep_rollbacks=2/handled_by）。仍为单一真相源。
2. `deploy/disk-retention.py`：
   - `summary` 增加 `watermark`、`retention`（带 source/roots/limits）、
     `threshold_hits`、`limit_hits`、`protection`；
   - `_protected_allowlist`/`_is_protected_path` 运行时 fail-closed 跳过受保护 codeg 路径；
   - `_apply_cap` 返回被 cap 截断的条目数，供 `limit_hits.round_cap` 统计；
   - 逃生/锁占用/缺配置分支也附带 metadata。
3. `deploy/disk-retention-cron/install.sh`（新增）：幂等管理单目标
   `/etc/cron.d/bridge-disk-retention`（或 `--cron-file`），支持 `--enable/--dry-run/
   --status/--check/--disable/--uninstall`；只原子覆盖受管目标，`--dry-run` 零写入；
   `--check` 校验目标与仓库源逐字节一致、活跃行不含 `--apply`，并在临时缺失根上执行
   `--disk-free-bytes 0` 的只读 dry-run smoke（校验 rc=0、tier=critical、metadata 字段）。
   安装日志时在 root 下尝试 chown 给 cron 用户 `collin`。
4. `deploy/docker/run-control-compose.sh`、`deploy/docker/run-control-docker.sh`：部署时
   幂等调用 `deploy/disk-retention-cron/install.sh --enable`（默认 dry-run）；compose
   自检增加 `install.sh --check`（失败告警不阻断，不删除任何文件）。
5. `Makefile`：新增 `test-disk-retention-cron`、`disk-retention-cron-install`、
   `disk-retention-cron-check`。
6. `deploy/test_disk_retention.py`：新增 5 个夹具测试（超水位 dry-run 清单 rc=0 零删除
   + 来源/保护/计数、disk-full 注入 free=0、缺失目录、round-cap 触限计数、受保护 codeg
   路径强制 skip）。
7. `deploy/test_disk_retention_cron_install.py`（新增，8 例）：cron 源单行 dry-run、
   干跑零写入、幂等覆盖陈旧/`--apply` 行、`--check` 源一致+smoke、漂移/不安全行 fail
   closed、部署脚本+Makefile 接线、临时 crontab 两次安装/禁用/卸载。
8. `docs/disk-retention.md`：补充 metadata 字段、安装器/部署接线说明、测试覆盖与
   PLAN 欠账。

## 3. 夹具 / 验收

- 超水位 dry-run：`--disk-free-bytes 8GiB` 命中 critical，清单列出候选，`rc=0`，
  `tree_digest` 前后一致、零删除；断言水位来源、保留量来源、水位命中、保护名单、
  codeg 路径保护与回滚镜像保留 2。
- disk-full：`--disk-free-bytes 0` => critical、dry-run、rc=0、零改树。
- 缺失目录：空根 => `missing_roots=4`、`roots_scanned=0`、`errors=0`、`rc=0`、零改树。
- round-cap：`--max-reclaim-bytes 1` => `limit_hits.round_cap>0`、总回收 0、零改树。
- 保护名单：临时 `HOME` 下 `.local/.codeg/...` 的过期已结算转录候选被转
  `protected-path:*`、`limit_hits.protected_paths=1`、文件保留。
- 原有 in-flight/uncertain/apply/idempotent/escape/lock/缺失配置/过期归档验证全部保留。

## 4. 冒烟测试（模块 + 确切命令 + 原文 rc）

模块：统一磁盘保留脚本、cron 安装器/部署接线、collect-dash cron 接线回归。
全部在隔离 clone / `/tmp/lane-retention-1833` 内执行，未触碰生产目录或 `/etc/cron.d`。

```text
$ cd /tmp/lane-retention-1833/bridge-retention-1833
$ TMPDIR=/tmp/lane-retention-1833 make test-disk-retention
...
Ran 10 tests in 20.451s
OK
MAKE_TEST_DISK_RETENTION_RC=0

$ TMPDIR=/tmp/lane-retention-1833 make test-disk-retention-cron
...
Ran 8 tests in 0.802s
OK
MAKE_TEST_DISK_RETENTION_CRON_RC=0

$ TMPDIR=/tmp/lane-retention-1833 make test-collect-cron
...
Ran 9 tests in 0.293s
OK
MAKE_TEST_COLLECT_CRON_RC=0

$ TMPDIR=/tmp/lane-retention-1833 make test-image-retention
...
Ran 5 tests in 0.364s
OK
MAKE_TEST_IMAGE_RETENTION_RC=0
```

真实脚本 dry-run（隔离 fixture：一条 30 天前 settled 转录 + 一条新 in-flight 转录；
`--disk-free-bytes 0`）：

```text
$ python3 deploy/disk-retention.py \
  --root /tmp/lane-retention-1833/smoke \
  --config deploy/disk-retention-policy.json \
  --index /tmp/lane-retention-1833/smoke-index.jsonl \
  --lock /tmp/lane-retention-1833/smoke.lock \
  --state /tmp/lane-retention-1833/smoke-state.json \
  --disk-free-bytes 0
smoke_rc=0 before=5146f3e5... after=5146f3e5... tree_unchanged=yes
items=2 candidates=1 skips=1 mode=dry-run tier=critical reclaimed=18988
watermark={"critical_below_gib": 8.5, "free_bytes": 0, "low_below_gib": 9.5,
  "measure_path": "/", "source": "injected-bytes",
  "thresholds_source": "policy:deploy/disk-retention-policy.json:watermark",
  "tier": "critical"}
threshold_hits={"tier": "critical", "watermark_critical": true, "watermark_low": true}
limit_hits={"protected_paths": 0, "round_cap": 0, "total": 0}
retention_source=policy:deploy/disk-retention-policy.json
schema=bridge-disk-retention-policy/v1
protection={... "rollback_images": {"handled_by": "deploy/image-retention.py",
  "keep_live": true, "keep_rollbacks": 2, ...}}
item action=skip class=transcripts reason=in-flight-recent-mtime:age=0.00d<7d
item action=archive class=transcripts reason=settled-expired-archive
SMOKE_SCRIPT_RC=0
```

真实安装器（默认 dry-run 零写入 + 临时目标两次安装/检查/禁用）：

```text
$ bash deploy/disk-retention-cron/install.sh --enable --dry-run \
    --cron-dir /tmp/lane-retention-1833/default-cron.d \
    --log /tmp/lane-retention-1833/default-log-unused
[dry-run] would create: .../bridge-disk-retention
*/15 * * * * collin /usr/bin/python3 /home/collin/bridge/deploy/disk-retention.py >> /home/collin/.local/state/bridge/disk-retention.log 2>&1
install_default_dryrun_rc=0 target_dir_exists=no

$ bash deploy/disk-retention-cron/install.sh --enable --cron-file "$TMP/crontab.tmp" --log "$TMP/disk-retention.log"
$ bash deploy/disk-retention-cron/install.sh --enable --cron-file "$TMP/crontab.tmp" --log "$TMP/disk-retention.log"
$ bash deploy/disk-retention-cron/install.sh --check --cron-file "$TMP/crontab.tmp" --log "$TMP/disk-retention.log"
$ bash deploy/disk-retention-cron/install.sh --disable --cron-file "$TMP/crontab.tmp" --log "$TMP/disk-retention.log"
dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write)
rc_en1=0 rc_en2=0 h1=a4b866fb... h2=a4b866fb... rc_check=0 rc_disable=0
target_exists_after_disable=no log_exists=yes

$ bash deploy/collect-dash-cron/install.sh --enable --dry-run --cron-dir /tmp/lane-retention-1833/collect-cron-dir --log /tmp/lane-retention-1833/collect-cron.log
collect_default_dryrun_rc=0 target_dir_exists=no
```

## 5. 全流程（资源触点 / 不存在时的行为 / 欠账）

| 资源 | 本 lane 触点 | 不存在/失败时行为 |
|---|---|---|
| `deploy/disk-retention.py` | 读取 policy、四个保留根、索引；运行期 lock/state；dry-run 仅写 lock 文件 | 根缺失 -> 计入 `missing_roots` 继续 rc=0；配置缺失 -> `config_missing` 零动作 rc=0；配置非法 -> rc=2 零动作；受保护路径强制 skip |
| `deploy/disk-retention-policy.json` | 水位/保留量/保护名单唯一来源 | 缺失/非法时脚本 fail-closed 不动作；保护路径通过 `~` 按运行用户 HOME 展开 |
| `deploy/disk-retention-cron/install.sh` | 写 `--cron-file` 或 `<cron-dir>/bridge-disk-retention` 及日志（日志保留） | 目标不存在 -> create；父目录不存在 -> `install -d`；`--dry-run` 不建目录/日志；`--check` 目标缺失/漂移/活跃行含 `--apply` -> rc=1；工具/策略缺失 -> smoke 失败 rc=1 |
| `deploy/cron/bridge-disk-retention.cron` | 仓内 dry-run 调度源（活跃行无 `--apply`，apply 行注释） | 未被本执行器安装；生产由 keeper 通过安装器落到 `/etc/cron.d/bridge-disk-retention`；旧手装 cron 不由本 lane 删除 |
| `deploy/docker/run-control-compose.sh` / `run-control-docker.sh` | 部署时调用安装器 `--enable`（默认 dry-run）；compose 追加非阻断 `--check` | 安装器失败按 `set -e` 使部署失败；`--check` 失败仅 WARN；不删除任何文件 |
| `Makefile` | 新增 cron 安装/检查/回归入口 | 目标缺文件时直接失败（标准 make fail） |
| `docs/disk-retention.md` / 本报告 | 记录接线、字段、测试与欠账 | 无运行时影响 |
| 生产 `/home/collin/...`、`/etc/cron.d`、systemd、Docker | **未触碰** | 控制面实际状态见“新问题”，不伪报 PASS |

## 6. 新问题

1. 本执行器无控制面 shell / `crontab` / systemd user bus / Docker，无法现场读取
   `hcss-ecs-47d5` 的 `/etc/cron.d`、旧手装 `~/bin/session-backups-retention.py` cron
   和旧 timer 是否仍存在；**控制面实际接线状态仍为 UNKNOWN**，本报告只证明仓内已固化、
   安装器 dry-run/check/幂等与隔离 smoke 通过。需主会话/keeper 在控制面按
   `docs/disk-retention.md` §4 停旧调度、安装 dry-run、审核后再启用 `--apply`。
2. `docs/disk-retention.md` §7 的欠账（生产 dry-run 审核、旧调度停用、collect cron
   现场 `--check`、周期镜像保留与 codeg DB 维护独立欠账、PLAN 正文不在本仓）需同步到
   Muse 侧 PLAN；本仓无独立 PLAN 文件可写。
3. 未发现本轮改动引入的代码缺陷；保护名单只覆盖 codeg 数据路径与回滚镜像保留声明，
   不会自动触发镜像删除（`deploy/image-retention.py` 仍由既有部署 hook 调用）。

RETENTION-ENABLE-DRYRUN-DONE
