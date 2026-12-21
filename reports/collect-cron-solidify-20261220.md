# collect-dash cron 固化结算（2026-12-20）

- 任务分支：`fix/collect-cron-solidify-20261220`
- 隔离目录：`/work/bridge-collect-cron-2118`
- 会话专属临时目录：`/tmp/lane-collect-cron-2118`
- 基线：`beta@25b119ae9a6d43730492929e2a746216f261787d`
- 结算标记：`COLLECT-CRON-SOLIDIFY-DONE`
- 宿主机现网 cron：未修改（仅操作隔离目录与 `/tmp`）

## Gate0

- `mcp__codeg_mcp__workspace_info`：control_host=`hcss-ecs-47d5`，control root=`/home/collin/bridge`，executor root=`/work/bridge`；执行端 `hostname`=`4f65618741e9`（不单独作为沙箱凭据），`whoami`=root，`pwd`=`/work/bridge`。
- `/work` 存在；`/work/bridge` 是 git 仓库；隔离 clone 目录带唯一后缀 `-2118`。
- 远端：`origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；本地 `git config --get-regexp 'url.*insteadof'` 有 4 条 rewrite，分别把 `https://github.com/`、`git@github.com:` 指向 broker `/v1/git/git/github/`，把 `https://cnb.cool/`、`git@cnb.cool:` 指向 broker `/v1/git/git/cnb/`。凭据未进入日志/报告。
- `df -h /work /tmp`：overlay 108G，可用 103G（>=20G）。
- clone 用 broker URL + `--single-branch` 只取 `beta`；`HEAD`=`25b119ae...`（`HEAD -> beta, origin/beta`），未使用 `--no-filter`/`--unshallow`/`--find-object`。

## 失败验收（先失败，再落地）

任务描述假定“仓内无幂等安装 collect cron 的部署脚本/unit”。核对隔离基线后确认该前提已过时：

```text
$ git grep -n 'Idempotent installer' 25b119ae -- deploy scripts | head -5
25b119ae:deploy/collect-dash-cron/install.sh:2:# Idempotent installer for the collect-dash cron wiring (deploy/cron/bridge-collect-dash.cron).
rc=0
```

基线 `25b119ae` 已包含此前合入 `beta` 的 `deploy/cron/bridge-collect-dash.cron`、`deploy/collect-dash-cron/install.sh` 及 `internal/dash/lease_reconcile.go`（`c2890f9`/`5b087b4` 均已在 `beta` 历史中）；远端当时也无同名 fix 分支：

```text
$ git ls-remote --heads origin refs/heads/fix/collect-cron-solidify-20261220
rc=0   # 无输出
```

因此失败验收落在本任务仍缺失的可验收能力面：基线 `install.sh` 不支持 `--dry-run`，也没有向临时 crontab 文件安装的显式目标参数：

```text
$ git grep -n -e --dry-run -e --cron-file 25b119ae -- deploy/collect-dash-cron/install.sh deploy/cron/bridge-collect-dash.cron
rc=1   # 无匹配

$ bash baseline-install.sh --enable --dry-run --cron-dir ... --log ...
未知参数: --dry-run
Idempotent installer for the collect-dash cron wiring (deploy/cron/bridge-collect-dash.cron)。
...（usage 原文）
rc=2
```

该前置差异已用 `lane_notify` milestone（seq=2）上报，未借此扩大改动范围。

## 实现

改动文件：

1. `deploy/collect-dash-cron/install.sh`
   - 选择 **`/etc/cron.d/bridge-collect-dash` 单文件 cron + 幂等安装脚本**，未改 systemd timer。理由：现网形态就是每分钟由 cron 执行 `flock -n ... docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once`；复用同一 `.cron` 源和 `/etc/cron.d` drop-in，无新增 unit/daemon-reload/enable 状态，与手动安装形态及现有 `docker exec` 挂载视图一致。
   - 幂等：`--enable` 先把仓库源写入目标目录临时文件，`chmod 0644`，与已存在目标 `cmp`：相同则保留原文件并输出“无变化”；不同则 `mv -f` 原子覆盖整个受管文件。始终只有仓库源中的一条调度行，重复执行不会追加重复行，也能清除历史上被追加的重复行。
   - 新增 `--dry-run`：打印 `would create|update|unchanged`（或 disable 的 `would remove|nothing to remove`）及调度行，不创建目标、父目录或日志；未给动作时 `--dry-run` 默认按 enable 预览，非 dry-run 缺动作仍返回 rc=2。
   - 新增 `--cron-file FILE`（别名 `--crontab-file`）作为单个受管临时 crontab 目标，便于隔离冒烟；非默认目标不要求 root。`--disable` 与 `--uninstall` 均只移除受管目标并保留日志；`--status` 对默认或显式目标做一致性检查。
   - 默认目标 `/etc/cron.d/bridge-collect-dash` 非 root 仍拒绝真实写入，dry-run 不做写入。
2. `deploy/cron/bridge-collect-dash.cron`
   - 更新头部说明，补充 `--dry-run`、`--cron-file`、`--uninstall` 用法；调度命令行未变，仍为每分钟单条 `flock + docker exec bridge-dash ... collect-dash -once`。
3. `scripts/acceptance-collect-cron-solidify-20261220.sh`
   - 第 1 节增加 dry-run 零写入断言、临时 crontab 文件两遍安装 hash 一致/调度行恰为 1/卸载断言；第 2/3 节保留真实 collect 与 dash 逐池对账。
4. `deploy/test_collect_dash_cron_install.py`
   - 新增 5 个回归用例：源仅一条调度行、dry-run 零写入、重复 enable 覆盖历史重复行且幂等、status/disable 只删受管文件、临时 crontab 两遍安装/uninstall no-op。

### dash 读侧 DB 逐池对账：只核不扩

- 仅核对既有 `internal/dash/lease_reconcile.go`、`internal/dash/dash.go` 调用点及 `internal/dash/lease_reconcile_test.go`，**未修改 dash 读侧逻辑，也未扩展缺口 1/2/4/5**。
- 真启动 dash 读取 fixture DB 验证：匹配时 `status=ok` 且 `colab=2/2 kaggle=1/1 modelscope=2/2`；legacy colab 多 1 行时仅 colab 报 `mismatch legacy=3 db=2`，kaggle 保持 `ok`。`Unmapped` 仍独立上报，不并入三池。

## 测试与验收

```text
$ go test ./internal/dash ./internal/dashcollect ./cmd/bridge
ok   github.com/stickland1101/bridge/internal/dash       23.960s
ok   github.com/stickland1101/bridge/internal/dashcollect 1.668s
ok   github.com/stickland1101/bridge/cmd/bridge          50.489s
go_test_rc=0
```

```text
$ python3 deploy/test_collect_dash_cron_install.py -v
test_dry_run_is_write_free_and_previews_enable ... ok
test_enable_is_idempotent_and_disable_removes_only_managed_file ... ok
test_enable_overwrites_stale_duplicate_lines ... ok
test_source_has_single_expected_schedule_line ... ok
test_temp_crontab_file_two_installs_disable_and_uninstall ... ok
Ran 5 tests in 0.272s
OK
test_rc=0
```

```text
$ TMPDIR=/tmp/lane-collect-cron-2118 bash scripts/acceptance-collect-cron-solidify-20261220.sh
ALL PASS
acceptance_rc=0
```

该 acceptance 脚本真实 build `cmd/bridge`，真实执行 `bridge db collect-dash -once -json`（`ok=true`、`leases.rows=5`，含 CN + AI ModelScope），并真实启动 dash 进程请求 `/api/state?full=1` 完成 3a/3b 逐池对账。

## 冒烟测试

### 1) 安装脚本 dry-run + 临时 crontab 文件两遍安装 + diff / rc 原文

确切命令（隔离 clone 内）：

```bash
go build -o /tmp/lane-collect-cron-2118/smoke/bridge ./cmd/bridge
bash deploy/collect-dash-cron/install.sh --enable --dry-run \
  --cron-file /tmp/lane-collect-cron-2118/smoke/tmp-crontab \
  --log /tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log
bash deploy/collect-dash-cron/install.sh --enable \
  --cron-file /tmp/lane-collect-cron-2118/smoke/tmp-crontab \
  --log /tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log
cp /tmp/lane-collect-cron-2118/smoke/tmp-crontab /tmp/lane-collect-cron-2118/smoke/pass1.cron
bash deploy/collect-dash-cron/install.sh --enable \
  --cron-file /tmp/lane-collect-cron-2118/smoke/tmp-crontab \
  --log /tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log
diff -u /tmp/lane-collect-cron-2118/smoke/pass1.cron /tmp/lane-collect-cron-2118/smoke/tmp-crontab; echo rc=$?
```

脱敏结果原文：

```text
--- dry-run ---
[dry-run] would create: /tmp/lane-collect-cron-2118/smoke/tmp-crontab
[dry-run] would create log: /tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log
* * * * * root /usr/bin/flock -n /tmp/bridge-collect-dash.lock /usr/bin/docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once >> /home/collin/.local/state/bridge/collect-dash.cron.log 2>&1
dry_run_rc=0
dry_run_created_cron=no dry_run_created_log=no
--- install pass 1 ---
已安装（幂等覆盖，不会重复）：/tmp/lane-collect-cron-2118/smoke/tmp-crontab
* * * * * root /usr/bin/flock -n /tmp/bridge-collect-dash.lock /usr/bin/docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once >> /home/collin/.local/state/bridge/collect-dash.cron.log 2>&1
日志：/tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log
install1_rc=0
--- install pass 2 ---
已安装（无变化，幂等）：/tmp/lane-collect-cron-2118/smoke/tmp-crontab
* * * * * root /usr/bin/flock -n /tmp/bridge-collect-dash.lock /usr/bin/docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once >> /home/collin/.local/state/bridge/collect-dash.cron.log 2>&1
日志：/tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log
install2_rc=0
--- diff pass1 pass2 ---
diff_pass1_pass2_rc=0
--- diff source installed ---
diff_source_installed_rc=0
--- schedule count / hashes ---
schedule_lines=1
9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505  /tmp/lane-collect-cron-2118/smoke/pass1.cron
9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505  /tmp/lane-collect-cron-2118/smoke/tmp-crontab
--- uninstall dry-run then actual ---
[dry-run] would remove: /tmp/lane-collect-cron-2118/smoke/tmp-crontab
[dry-run] log kept: /tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log
uninstall_dry_rc=0 exists_after_dry=yes
已移除：/tmp/lane-collect-cron-2118/smoke/tmp-crontab（日志保留：/tmp/lane-collect-cron-2118/smoke/collect-dash.cron.log）
uninstall_rc=0 exists_after_uninstall=no log_kept=yes
```

两遍安装的 diff 为 0 行（rc=0），调度行计数恒为 1，两个时间点文件 sha256 一致。

### 2) `collect-dash` 真跑一轮 + `bridge.db` 行数变化

确切关键命令：

```bash
/tmp/lane-collect-cron-2118/smoke/bridge db migrate \
  -db /tmp/lane-collect-cron-2118/smoke/fixture/bridge.db
/tmp/lane-collect-cron-2118/smoke/bridge db collect-dash -once -json \
  -db /tmp/lane-collect-cron-2118/smoke/fixture/bridge.db \
  -backends .../backends.json -leases .../leases.json \
  -colab-lease .../colab-lease.json -kaggle-lease .../kaggle-lease.json \
  -modelscope-lease .../modelscope-lease.json \
  -modelscope-ai-lease .../modelscope-ai-lease.json -sessions .../sessions.jsonl
```

脱敏结果原文（fixture 含 2 backends、1 tag lease、legacy 池 6 lease、3 条 session 事件）：

```text
migrate_rc=0 output=migrated: /tmp/lane-collect-cron-2118/smoke/fixture/bridge.db|schema: 8 (binary 8)|status: ok|
before_collect: tables=40 total_rows=9 nonzero={"instances": 1, "schema_migrations": 8}
collect_rc=0 stderr_bytes=0
collect_summary={"ok": true, "leases_rows": 6, "components_rows": 2, "sessions_rows": 1, "events_rows": 3}
after_collect: tables=40 total_rows=26 nonzero={"backends": 2, "events": 3, "instances": 2, "leases": 6, "schema_migrations": 8, "sessions": 1, "source_observations": 4}
```

结论：`bridge.db` 总行数 9 -> 26（+17）；新增/变化表为 `backends=2`、`leases=6`、`sessions=1`、`events=3`、`source_observations=4`、`instances` 1->2，collect 输出 `ok=true` 且 stderr 为空。说明：任务描述的生产库 45 表是现网存量；隔离目录 fresh `migrate`（schema=8）建立的是 40 张非内部表，上表按该隔离 DB 全部表实际计数，未触碰生产 DB。

## 新问题

无新增运行时缺陷。存在一项**前置差异**并已 `lane_notify` milestone（seq=2）：基线 `beta@25b119ae` 已包含原 6994 固化脚本/cron 文件及 dash 逐池对账代码，故“仓内 grep 无安装脚本”前提不成立；本次针对仍缺失的 `--dry-run`/临时 crontab 目标补齐并做真冒烟，未扩大功能范围。此前 `reports/dash-collect-readside-verify-20261220.md` 记录的读侧若干口径缺口仍按“只核不扩”保持未修。

COLLECT-CRON-SOLIDIFY-DONE
