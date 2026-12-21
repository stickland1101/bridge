# 磁盘根治跟进：retention / 转录归档代码与定时接线现状（20261220）

- Lane：`lane-bridge-disk-followup-20261220`
- 分支：`fix/disk-rootcause-followup-20261220`
- 基线：`origin/main` @ `b2ae06c`
- 隔离目录：`/work/bridge-disk-20261219211743`
- 会话临时目录：`/tmp/lane-bridge-disk-20261219211743/`
- 任务：磁盘根治跟进（租约侧可核部分）：核 retention/转录归档代码与定时接线现状，列未接线项与最小接线补丁
- 性质：仓库静态核对 + 最小接线补丁（新增镜像保留定时文件）；未在控制面执行任何命令，未删除任何数据

## 0. Gate0、隔离与磁盘预检

| 检查 | 结果 | 判定 |
|---|---|---|
| `hostname` | `ef216e68a7f1`（12 位 hex） | 不能单独证明沙箱 |
| `/work` 存在 | `drwxr-xr-x ... /work` | — |
| `/work/bridge` 是 git 工作树 | `git rev-parse --is-inside-work-tree` → `true`；`--show-toplevel` → `/work/bridge` | **Gate0 PASS**（正面证据） |
| `df -BG /work` | `overlay 108G 3G 106G 2% /`，可用 106G ≥ 20G | 通过 |
| `git -C /work/bridge remote -v` | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | 使用既有 remote |
| `git config --get-regexp insteadOf` | `https://github.com/` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（另有 `git@github.com:`、cnb 两条） | rewrite 已存在，无需手工补 |

说明：12 位 hex 主机名不作为沙箱判据；本 lane 以 `/work/bridge` 确为 git 工作树作为正面证据。clone 使用 `/work/bridge` 的 origin URL，未匿名直连私仓，未在控制面操作。

## 1. 结论摘要

1. **retention/转录归档代码在 `main` 和 `beta` 两头都有，不是单边分支。** `origin/main` = `b2ae06c`，`origin/beta` = `08aee0b`，且 `beta` 是 `main` 的祖先（`git merge-base --is-ancestor origin/beta origin/main` 成功）。逐文件 `git cat-file -e` 核对：transcript/session-archive/session-backups/disk-watermark/disk-memory 的脚本、cron、systemd 单元在两头均存在。
2. **cron/systemd 接线文件齐全，但只是“交付文件”，仓库不自动安装。** 现有 5 组 retention/governance 都有 `.service` + `.timer` 与 `.cron` 替代（镜像保留此前只有部署 hook，本 lane 补齐定时文件）。文档明确写“只交付文件，不自动安装”；控制面是否真安装/启用，租约侧不可见，沿用前序报告的 **UNKNOWN**。
3. **仓库侧仍存在的未接线项**见 §3：`codeg-acp-binaries-gc.sh` 无任何定时接线；`bridge db prune-events` 无维护 unit；transcript/governance 两个 service 仍是 dry-run；provider-status 只能经 governance `--apply` 间接运行；所有 timer 仍需人工安装。
4. **本 lane 的最小接线补丁**：新增 `deploy/systemd/bridge-image-retention.{service,timer}` 与 `deploy/cron/bridge-image-retention.cron`（默认 dry-run），并在 `docs/session-archive-retention.md` 补安装说明。镜像保留原先只在部署脚本末尾触发，现在具备周期接线。

## 2. 代码位置与定时接线证据

### 2.1 分支位置

| 引用 | SHA | 说明 |
|---|---|---|
| `origin/main` | `b2ae06c` | 本 lane 基线 |
| `origin/beta` | `08aee0b` | 合入目标分支；是 `main` 的祖先 |
| 归档/保留特性提交 | `ff19657`、`69e51f4`、`6ed6b74`、`b782caf`、`c6e6dc7`、`5914d8a` | 逐个 `merge-base --is-ancestor` 核对：main=yes、beta=yes |

### 2.2 接线矩阵（本 lane 修改前 → 修改后）

| 工具 | systemd | cron | 其它调用方 | 默认模式 | 接线状态 |
|---|---|---|---|---|---|
| `transcript-retention.py` | `bridge-transcript-retention.{service,timer}` | `bridge-transcript-retention.cron` | `disk-memory-governance.py`、`session-archive-retention.py` 判重、`disk_memory_audit.py` | dry-run | 已交付；**service/cron 均无 `--apply`** |
| `session-archive-retention.py` | `bridge-session-archive-retention.{service,timer}`；另被 governor service 路径引用 | `bridge-session-archive-retention.cron` | `disk-watermark-governor.py` | `--apply`（archive） | 已交付 |
| `session-backups-retention.py` | `bridge-session-backups-retention.{service,timer}` | `bridge-session-backups-retention.cron` | — | `--apply`（迁移门 fail-closed） | 已交付 |
| `disk-watermark-governor.py` | `bridge-disk-watermark-governor.{service,timer}` | `bridge-disk-watermark-governor.cron` | — | apply（含 `/tmp` 构件清理） | 已交付 |
| `disk-memory-governance.py` | `bridge-disk-memory-governance.{service,timer}` | `bridge-disk-memory-governance.cron` | `disk_memory_audit.py` | dry-run | 已交付；**无 `--apply`** |
| `provider-status-retention.py` | 无独立 unit | 无 | `disk-memory-governance.py --apply`、`disk_memory_audit.py` | dry-run | 仅间接接线 |
| `tmp-build-artifact-retention.py` | 无独立 unit | 无 | governor 在 `--tmp-artifacts-root` 时以 `--apply` 调用 | dry-run | 依赖 governor |
| `image-retention.py` | **本 lane 新增** `bridge-image-retention.{service,timer}` | **本 lane 新增** `bridge-image-retention.cron` | `deploy/docker/run-control-{docker,compose}.sh` 部署末尾 `--apply` | dry-run（新 timer/cron） | **本 lane 补齐周期接线** |
| `codeg-acp-binaries-gc.sh` | 无 | 无 | 无 | dry-run | **完全未接线** |
| `bridge db prune-events`（`cmd/bridge/db.go`） | 无 | 无 | 手工 CLI | dry-run 可选 | **无维护 unit** |
| `logrotate-bridge` | 不适用 | 不适用 | 手工 `cp` 到 `/etc/logrotate.d/bridge` | — | 交付文件，手工安装 |
| `disk_memory_audit.py` | 无 | 无 | 手工 CLI | 只读 | 无定时（审计工具） |

接线证据命令（本 lane 实跑）：

```bash
rg -n '^ExecStart=' deploy/systemd/*.service
rg -n '^[0-9*/, -]+ .*(python3|bash|/usr/bin)' deploy/cron/*.cron
for s in image-retention.py ...; do rg -l --fixed-strings "$s" deploy/systemd deploy/cron; done
```

## 3. 未接线项清单

仓库侧（租约侧可核）：

1. **所有 timer/cron 均未自动安装**：仓库只有交付文件，文档写明“只交付文件，不自动安装”。控制面安装/启用状态租约侧不可见，为 UNKNOWN。
2. **`codeg-acp-binaries-gc.sh` 无定时接线**：`rg` 在 `deploy/systemd`、`deploy/cron` 及其它脚本中均无引用；只有 `test/codeg_binaries_gc_test.sh`。旧版本二进制会持续累积。
3. **`bridge db prune-events` 无维护 unit**：`cmd/bridge/db.go` 有 CLI 和事务实现，但仓库无 DB 维护 timer/cron；WAL 体积也没有监控。
4. **`bridge-transcript-retention.service` / `.cron` 仍是 dry-run**：没有 `--apply`，即使 timer 正常运行也不回收空间。
5. **`bridge-disk-memory-governance.service` / `.cron` 仍是 dry-run**：到线只打印，不触发清理；需人工审过后加 `--apply`。
6. **`provider-status-retention.py` 无独立接线**：只在 governance `--apply` 时运行，而 governance 默认 dry-run。
7. **`%h` 在 system scope 的解析风险仍在**：system unit 未设 `User=` 时 `%h` 是 `/root`；新 unit 注释明确要求装成 user unit 或显式 `User=`。

非仓库侧（本 lane 不可核，沿用前序报告）：控制面 timer 是否安装/启用、cron 实际内容、docker 镜像清单、`df` 新鲜读数均为 UNKNOWN；本 lane 不在控制面执行命令。

## 4. 最小接线补丁

本分支改动：

| 文件 | 类型 | 内容 |
|---|---|---|
| `deploy/systemd/bridge-image-retention.service` | 新增 | `ExecStart=/usr/bin/python3 %h/bridge/deploy/image-retention.py`；默认 dry-run；注释说明 user unit / `User=` / `--apply` 两阶段 |
| `deploy/systemd/bridge-image-retention.timer` | 新增 | `OnCalendar=daily`、`RandomizedDelaySec=20min`、`Persistent=true` |
| `deploy/cron/bridge-image-retention.cron` | 新增 | 每日 04:17 dry-run，日志到 `/var/log/bridge-image-retention.log`；注释说明安装与 `--apply` |
| `docs/session-archive-retention.md` | 修改 | §5 增加镜像保留 timer/cron 与安装示例 |

未改：不安装/启用任何 unit，不改现有 `--apply` 开关，不改删除策略，不动控制面。

## 5. 冒烟

模块：`deploy/image-retention.py`（新增定时接线的实际执行体）。

```bash
# 1) 关键路径：离线 inventory，真实调用 main()
$ python3 deploy/image-retention.py --inventory /tmp/lane-bridge-disk-20261219211743/image-inventory.json
keep-unmanaged image=sha256:other repo=nginx
keep-live image=sha256:live repo=bridge-control created_ts=1797552000.0
keep-rollback image=sha256:r1 repo=bridge-control created_ts=1797465600.0
keep-rollback image=sha256:r2 repo=bridge-control created_ts=1797379200.0
would-delete image=sha256:old1 repo=bridge-control created_ts=1797292800.0
would-delete image=sha256:old2 repo=bridge-control created_ts=1797206400.0
summary mode=dry-run disabled=false managed_groups=1 kept_live=1 kept_rollbacks=2 kept_tied=0 candidates=2 deleted=0 skipped_groups=0 unmanaged=1 keep_rollbacks=2 inventory=/tmp/lane-bridge-disk-20261219211743/image-inventory.json
rc=0

# 2) 与 service ExecStart 相同的无参调用（本沙箱无 docker，验证 fail-safe）
$ python3 deploy/image-retention.py
skip-all source=docker reason=docker-image-ls-failed:[Errno 2] No such file or directory: 'docker'
summary mode=dry-run disabled=false managed_groups=0 kept_live=0 kept_rollbacks=0 candidates=0 deleted=0 skipped_groups=0 inventory=docker error=docker-image-ls-failed:[Errno 2] No such file or directory: 'docker'
rc=0

# 3) 回归单测
$ python3 deploy/test_image_retention.py
Ran 5 tests in 3.424s
OK
rc=0

# 4) 静态单元校验（附加，不计入冒烟）
$ systemd-analyze verify deploy/systemd/bridge-image-retention.service deploy/systemd/bridge-image-retention.timer
（无输出）
rc=0
```

断言：live 与 r1/r2 保留，old1/old2 只是 `would-delete`（inventory 模式零写）；无 docker 时零删除且 rc=0。

## 6. 新问题

无。（§3 的未接线项均为既有状态的仓库侧核对结果，不是本 lane 新发现；控制面运行状态仍为 UNKNOWN。）

## 7. 合并状态

- 只推本分支 `fix/disk-rootcause-followup-20261220`；**未**直推 `main`/`beta`/`crawl`。
- 合入目标 `beta` 由 merge lane / 主会话执行；本 lane 未合并。
- 基线 `origin/main` @ `b2ae06c`；clone 时 `origin/beta` @ `08aee0b`，且 `beta` 是 `main` 的祖先。

DISK-FOLLOWUP-DONE
