# collect-dash cron 固化复核（2026-12-21）

- 任务分支：`fix/collect-cron-solidify-20261221`
- 隔离目录：`/work/bridge-collect0205`
- 会话专属临时目录：`/tmp/lane-0205-collect`
- 基线：`beta@4dfc490`（隔离 clone 后从 `origin/beta` 建支）
- 结算标记：`COLLECT-CRON-SOLIDIFY-DONE`
- 宿主机现网 cron：未修改（只在隔离 clone 与 `/tmp` 内操作）

## Gate0

- `mcp__codeg_mcp__workspace_info`：control_host=`hcss-ecs-47d5`，control root=`/home/collin/bridge`，executor root=`/work/bridge`。
- 执行端 `hostname`=`e45883165c6d`（12 位 hex，不单独作为沙箱凭据）；正面核对 `/work` 存在且 `/work/bridge` 是 git checkout，`pwd`=`/work/bridge`，`whoami`=root。
- 隔离目录带唯一后缀：`/work/bridge-collect0205`；未使用共享 checkout。
- `df -h /work`：overlay 108G，可用 105G（>=20G），未拒绝 clone。
- 远端 rewrite 已在全局 gitconfig：`https://github.com/`、`git@github.com:` -> broker `https://code.stickland.top/v1/cred/v1/git/git/github/`；clone 走 broker 通路，未匿名克隆私仓，凭据未进入日志/报告。

## 基线核对：该能力已在 beta

任务描述的“collect-dash 手装 cron 固化进仓 + 幂等安装 + dash 读侧逐池对账”已经由 `20261220` 的 collect-cron lane 落地并合入 `beta`：

- `deploy/cron/bridge-collect-dash.cron`：单条 `/etc/cron.d` 调度行（`flock -n` + `docker exec bridge-dash ... collect-dash -once`）。
- `deploy/collect-dash-cron/install.sh`：幂等安装/状态/卸载，支持 `--dry-run`、`--cron-file`。
- `internal/dash/lease_reconcile.go`：dash 读侧对 `bridge.db` 的 colab/kaggle/modelscope 逐池 legacy-vs-DB 行数对账。
- 既有结算：`reports/collect-cron-solidify-20261220.md`（同一 marker，已在 beta）。

本 lane 不重复改生产实现，补齐该任务明确要求但既有 acceptance 未直接断言的一环：**真跑 collect 后 `bridge.db` 的行数变化**。

## 实现

改动文件：`scripts/acceptance-collect-cron-solidify-20261220.sh`

1. fixture 增加 `colab-lease-extra.json`（c1/c2/c3，复用 3b 的 3 行 colab 场景），避免 3b 内联生成。
2. 新增第 4 节：在独立 `$work/rowcount/bridge.db` 上真实执行两轮 `bridge db collect-dash -once`：
   - 第一轮：2 colab + 1 kaggle + 1 ModelScope CN + 1 AI = 5 条；
   - 第二轮：colab 源变为 3 条 = 6 条；
   - 用 Python `sqlite3` 直读 DB 断言：`leases` 5->6、`colab=3 kaggle=1 modelscope=2`、`distinct lease_id=6`（无重复）、`source_observations.leases=6`，其余域保持 0。
3. 文件头 Covers 列表补充第 4 项。

未修改生产代码、未修改 dash 读侧逻辑、未修改宿主机 cron。

## 测试

```text
$ go test ./internal/dash ./internal/dashcollect ./cmd/bridge ./internal/bridgedb
ok   github.com/stickland1101/bridge/internal/dash       14.437s
ok   github.com/stickland1101/bridge/internal/dashcollect 1.783s
ok   github.com/stickland1101/bridge/cmd/bridge          44.634s
ok   github.com/stickland1101/bridge/internal/bridgedb    4.657s
go_test_rc=0
```

```text
$ python3 deploy/test_collect_dash_cron_install.py -v
test_dry_run_is_write_free_and_previews_enable ... ok
test_enable_is_idempotent_and_disable_removes_only_managed_file ... ok
test_enable_overwrites_stale_duplicate_lines ... ok
test_source_has_single_expected_schedule_line ... ok
test_temp_crontab_file_two_installs_disable_and_uninstall ... ok

Ran 5 tests in 0.500s

OK
test_rc=0
```

## 冒烟测试

模块：collect-dash cron 安装脚本 + collect-dash 真实写库 + dash 读侧逐池对账（真实二进制、真实进程、真实 SQLite 文件）。

确切命令（隔离 clone 内）：

```bash
mkdir -p /tmp/lane-0205-collect
TMPDIR=/tmp/lane-0205-collect bash scripts/acceptance-collect-cron-solidify-20261220.sh
```

结果原文（脱敏，节选关键行）：

```text
== 1. cron installer idempotence ==
cron_files=1 sha_after_2=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505 sha_after_3=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505
temp_crontab_pass=1 sha256=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505
temp_crontab_pass=2 sha256=9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505
temp_crontab_schedule_lines=1 uninstall_rc=0
PASS: installer is idempotent, dry-run is write-free, and --disable/--uninstall removes only the managed target

== 2. collect-dash reads CN + AI ModelScope leases ==
PASS: collect-dash leases=5 including CN and AI ModelScope

== 3a. dash read-side per-pool reconcile: matching fixture ==
PASS: lease_reconcile ok; colab=2/2 kaggle=1/1 modelscope=2/2

== 3b. dash read-side per-pool reconcile: one legacy colab row missing in DB ==
PASS: mismatch detected per pool (colab legacy=3 db=2), kaggle stays ok

== 4. bridge.db row counts change across real collect passes ==
pass1_leases=5 pass2_leases=6
db_counts={'backends': 0, 'leases': 6, 'sessions': 0, 'events': 0} db_lease_kinds={'colab': 3, 'kaggle': 1, 'modelscope': 2} distinct_lease_ids=6 observations={'components': 0, 'leases': 6, 'sessions': 0, 'events': 0}
PASS: bridge.db absent->5->6 leases; per-kind 3/1/2; no duplicates; observation=6

ALL PASS
acceptance_rc=0
```

## 新问题

无。基线 `beta` 已含 `20261220` 的同名能力与结算报告；本 lane 仅补强可复现的 DB 行数冒烟断言。

## 结论

- 幂等安装：真实临时 cron 目标两遍安装 hash 一致、调度行恰 1 条、卸载只删受管目标。
- 读侧逐池对账：匹配时三池全 ok；colab legacy 多 1 行时仅 colab mismatch，其它池保持 ok。
- 写库：两轮真实 collect 后 `bridge.db` 租约行 0（文件不存在）->5->6，逐 kind 与 observation watermark 一致，无重复行。
- 标记：`COLLECT-CRON-SOLIDIFY-DONE`
