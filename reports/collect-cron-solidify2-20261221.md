# collect-dash cron 固化 2（2026-12-21）

- 任务分支：`fix/collect-cron-solidify2-20261221`
- 隔离目录：`/work/bridge-collect-cron-solidify2-20261221-20261220-221628-24323`
- 会话专属临时目录：`/tmp/lane-collect-cron-solidify2-20261220-221628-24323`
- 基线：`beta@4e8dfaa`（隔离 clone 后从 `origin/beta` 建支）
- 代码提交：`6056b12`
- 结算标记：`COLLECT-CRON-SOLIDIFY2-DONE`
- 宿主机 cron：本 executor 不可见宿主 `/etc/cron.d`，未修改；仓内部署脚本现在是唯一权威安装入口。

## Gate0

- `mcp__codeg_mcp__workspace_info`：control_host=`hcss-ecs-47d5`，control root=`/home/collin/bridge`，executor root=`/work/bridge`。
- 执行端事实核对：`/work` 存在且可写，`whoami`=root，`hostname`=`30e3c7086b9f`（12 位 hex 容器 id，不单独作为沙箱凭据；按 workspace_info 的 control/executor 映射判定）。
- `df -h /work /tmp`：overlay 108G，可用约 102G（>=20G）。
- 全局 git rewrite 已存在：`https://github.com/`、`git@github.com:` -> broker `https://code.stickland.top/v1/cred/v1/git/git/github/`；本 lane 用 broker URL 隔离 clone，未匿名克隆私仓，凭据未进入日志/报告。

## 7304 verify 已结算

`abb83e38 fix(collect-cron): add read-only cron/db freshness verifier` 是基线 `beta@4e8dfaa` 的祖先（`git merge-base --is-ancestor abb83e38 HEAD` 通过）。仓内已有：

- `scripts/verify-collect-cron-freshness.py`
- `scripts/acceptance-collect-cron-solidify-20261220.sh`
- `reports/collect-cron-verify-20261221.md`

本 lane 不重复实现只读新鲜度校验，只把安装/部署接线和 dash 读 DB 检查补齐。

## 问题与实现

原问题：collect-dash 的 cron 内容已在仓内（`deploy/cron/bridge-collect-dash.cron` + `deploy/collect-dash-cron/install.sh`），但部署脚本没有调用它，宿主机上那份只能是手装；安装路径也没有验证 dash 容器能否读统一 DB。

改动：

1. `deploy/collect-dash-cron/install.sh`
   - 新增只读 `--check`：受管 cron 目标必须存在且与仓库源逐字节一致；默认再通过 `docker exec bridge-dash /usr/local/bin/bridge db health -db /home/bridge/.local/state/bridge/bridge.db -json` 验证 dash 容器能读 DB。
   - `bridge db health` 本身只读、不创建 DB；DB 缺失时检查失败而不是新建。
   - 新增 `--docker`、`--container`、`--dash-db`、`--dash-bridge`、`--no-db-check`，便于 staging/测试。
   - 安装仍只写单个受管目标，临时文件 + 原子 `mv`；重复 `--enable` 覆盖同一文件，不会叠加第二条调度。
2. `deploy/docker/run-control-compose.sh`
   - 新增 2b：部署时幂等执行 `install.sh --enable`，接管宿主机同路径手装文件。
   - 新增 4b：部署自检后执行 `install.sh --check`（失败只告警，不阻断；首次部署 DB 可能尚未建立）。
3. `deploy/docker/run-control-docker.sh`
   - dash 启动后同样幂等安装 collect-dash cron。
4. `Makefile`
   - 新增 `test-collect-cron`、`collect-cron-install`、`collect-cron-check`、`collect-cron-verify`。
5. 回归/验收
   - `deploy/test_collect_dash_cron_install.py`：新增 `--check` 成功/容器未运行/`--no-db-check`/漂移失败，以及部署脚本与 Makefile 接线断言（共 9 个测试）。
   - `scripts/acceptance-collect-cron-solidify-20261220.sh`：新增第 6 节，用 docker-exec stand-in 走真实 `--check` 路径，读取真实 collect 后的 SQLite，并断言 cron 漂移时 fail closed。

## 测试

```text
$ go test ./internal/dashcollect ./internal/dash ./cmd/bridge ./internal/bridgedb
ok  	github.com/stickland1101/bridge/internal/dashcollect	6.108s
ok  	github.com/stickland1101/bridge/internal/dash	37.608s
ok  	github.com/stickland1101/bridge/cmd/bridge	87.359s
ok  	github.com/stickland1101/bridge/internal/bridgedb	12.131s
go_test_rc=0
```

```text
$ python3 deploy/test_collect_dash_cron_install.py -v
test_check_fails_when_dash_container_is_not_running ... ok
test_check_no_db_check_skips_docker ... ok
test_check_requires_matching_cron_and_reads_dash_db ... ok
test_deploy_scripts_and_makefile_wire_collect_cron ... ok
test_dry_run_is_write_free_and_previews_enable ... ok
test_enable_is_idempotent_and_disable_removes_only_managed_file ... ok
test_enable_overwrites_stale_duplicate_lines ... ok
test_source_has_single_expected_schedule_line ... ok
test_temp_crontab_file_two_installs_disable_and_uninstall ... ok

Ran 9 tests in 1.439s

OK
```

## 冒烟测试

模块：collect-dash cron 安装/部署接线 + dash DB 只读检查 + 真实 collect 一轮（真实二进制、真实进程、真实 SQLite 文件）。

确切命令 1（生产默认路径 dry-run，必须零写入）：

```bash
$ bash deploy/collect-dash-cron/install.sh --enable --dry-run
[dry-run] would create: /etc/cron.d/bridge-collect-dash
[dry-run] would create log: /home/collin/.local/state/bridge/collect-dash.cron.log
* * * * * root /usr/bin/flock -n /tmp/bridge-collect-dash.lock /usr/bin/docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once >> /home/collin/.local/state/bridge/collect-dash.cron.log 2>&1
dry_run_rc=0
default_target_untouched=yes
```

确切命令 2（隔离 clone 内，含真实安装脚本幂等两遍 + collect 两轮 + `--check`）：

```bash
$ TMPDIR=/tmp/lane-collect-cron-solidify2-20261220-221628-24323 \
    bash scripts/acceptance-collect-cron-solidify-20261220.sh
```

结果原文（节选关键行）：

```text
== 1. cron installer idempotence ==
dry_run_rc=0
cron_files=1 sha_after_2=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505 sha_after_3=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505
temp_crontab_pass=1 sha256=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505
temp_crontab_pass=2 sha256=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505
temp_crontab_schedule_lines=1 uninstall_rc=0
PASS: installer is idempotent, dry-run is write-free, and --disable/--uninstall removes only the managed target

== 2. collect-dash reads CN + AI ModelScope leases ==
PASS: collect-dash leases=5 including CN and AI ModelScope

== 4. bridge.db row counts change across real collect passes ==
pass1_leases=5 pass2_leases=6
db_counts={'backends': 0, 'leases': 6, 'sessions': 0, 'events': 0} db_lease_kinds={'colab': 3, 'kaggle': 1, 'modelscope': 2} distinct_lease_ids=6 observations={'components': 0, 'leases': 6, 'sessions': 0, 'events': 0}
PASS: bridge.db absent->5->6 leases; per-kind 3/1/2; no duplicates; observation=6

== 6. installer --check: cron source + dash DB read ==
rc=0 == cron ==|installed: .../check-cron/bridge-collect-dash (与仓库源一致)|...|== dash db read ==|{"health": {"status": "ok", ...}, "ok": true, ...}|dash db read: ok (bridge-dash:.../rowcount/bridge.db)|
drift_check_rc=1 == cron ==|drift: .../check-cron/bridge-collect-dash 与仓库源不一致（重跑 --enable 覆盖）|
PASS: --check matched repo cron, read dash DB via docker exec, and failed closed on drift

ALL PASS
acceptance_rc=0
```

说明：本沙箱没有 docker daemon/socket，也没有 `crontab`；第 6 节用 docker-exec stand-in 调用真实 `bridge` 二进制读取真实 `bridge.db`，验证的是 `--check` 的参数、只读行为和失败路径。容器级 `docker inspect/exec` 在部署宿主上由同一命令执行。

## 新问题

无代码缺陷。环境限制：本 executor 无 docker/crontab，无法直接读取宿主 `/etc/cron.d` 或操作真实 dash 容器；已用隔离目标 + docker-exec stand-in 完成可复现冒烟，并在上面明确标注。

## 结论

- 安装幂等：默认路径 dry-run 零写入；临时目标连续安装 hash 一致，调度行恰 1 条，卸载只删受管目标。
- 部署接线：`run-control-compose.sh` 与 `run-control-docker.sh` 均调用安装器；Makefile 提供安装/检查/校验/回归入口。
- dash DB 读检查：`--check` 在 cron 与仓库一致后读取真实 DB，cron 漂移时在访问 DB 前 fail closed。
- 真实 collect：两轮写入 `bridge.db` 租约 5 -> 6 行，逐 kind 3/1/2，无重复，observation watermark 一致。
- 标记：`COLLECT-CRON-SOLIDIFY2-DONE`
