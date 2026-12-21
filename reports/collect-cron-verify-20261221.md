# collect-cron 接线固化核对（2026-12-21）

- 任务分支：`fix/collect-cron-verify-20261221`
- 隔离 worktree：`/work/bridge-collect-cron-verify-20261221-1797801366-87831`
- 会话专属临时目录：`/tmp/lane-collect-cron-verify-20261221`
- 基线：`beta@93a635cf78d2b91d34f59e3a1f96d293d6404251`
- 结算标记：`COLLECT-CRON-VERIFY-DONE`

## Gate0

- `hostname`=`1da10b127e75`（12 位 hex 不单独作为沙箱凭据）。
- `/work` 存在；目标仓 checkout 为 `/work/bridge`（`## main...origin/main`），本 lane 用独立 worktree，未在共享 checkout 写入。
- `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- `git config --get-regexp 'url\..*\.insteadof'` 共 4 条：`https://github.com/`、`git@github.com:` 指向 broker `/v1/git/git/github/`；`https://cnb.cool/`、`git@cnb.cool:` 指向 `/v1/git/git/cnb/`。
- `git config --get credential.helper`=`!cred-git-helper`；凭据未进入日志/报告。
- `df -h /work`：overlay 108G，可用 102G（>=20G）。

## 只读核对：宿主机 collect 接线与 bridge.db

在本 executor 沙箱（非控制面主机）只读查看，未写宿主机 cron、未建库：

```text
$ ls /etc/cron.d
e2scrub_all
$ ls /etc/cron.d/bridge-collect-dash
ls: cannot access '/etc/cron.d/bridge-collect-dash': No such file or directory
$ ls /tmp/.local/state/bridge/bridge.db
ls: cannot access '/tmp/.local/state/bridge/bridge.db': No such file or directory
```

用新增只读核对脚本跑默认路径（`HOME=/tmp`，cron 默认 `/etc/cron.d/bridge-collect-dash`）：

```text
$ python3 scripts/verify-collect-cron-freshness.py --json
EXIT:1
{"cron": {"ok": false, "path": "/etc/cron.d/bridge-collect-dash", "source": ".../deploy/cron/bridge-collect-dash.cron", "state": "missing"},
 "db": {"path": "/tmp/.local/state/bridge/bridge.db", "state": "missing",
        "domains": {"components": {"status": "no_data"}, "leases": {"status": "no_data"},
                    "sessions": {"status": "no_data"}, "events": {"status": "no_data"}}},
 "ok": false}
```

结论：本沙箱没有安装宿主机 cron，也没有现网 `bridge.db`，因此四项域均为 `no_data`（不伪造 0/ok）。这是环境无数据，不是仓内接线缺失；脚本可在控制面主机上以默认路径直接复核。

## 仓内接线（已结算工作）

基线 `beta@93a635c` 已包含 collect-cron 固化：

- `deploy/cron/bridge-collect-dash.cron`：每分钟单条 `flock -n ... docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once`。
- `deploy/collect-dash-cron/install.sh`：幂等安装/卸载/状态，支持 `--dry-run` 与临时 crontab 目标。
- `deploy/test_collect_dash_cron_install.py`：安装脚本回归。
- `scripts/acceptance-collect-cron-solidify-20261220.sh`：安装幂等、真实 collect、dash 逐池对账、bridge.db 行数跨轮次断言。

对应 beta 历史提交包括 `c2890f9`（collect cron + lease reconcile）、`9c1db8d`（dry-run/临时 crontab）、`74d1263`（bridge.db 行数断言）。任务所述 6901/6902 已 cancelled，未在仓内发现需要“复活”的独立遗留文件。

## 缺口与实现

核对发现缺口：仓内没有对“已安装 cron 是否与仓库源一致”和“bridge.db 四域观测水位是否新鲜”的只读检查；`bridge db health` 只检查 schema/健康，不报 `source_observations` 新鲜度。

新增 `scripts/verify-collect-cron-freshness.py`（仅标准库）：

- 字节比较已安装 cron 与 `deploy/cron/bridge-collect-dash.cron`，状态 `installed|drift|missing`。
- 以 SQLite URI `mode=ro` + `PRAGMA query_only=ON` 打开 `bridge.db`，绝不创建/迁移缺失 DB。
- 逐域读 `source_observations`（components/leases/sessions/events），按 `--max-age`（默认 180s）判 `ok|stale|no_data`。
- 同时输出 `backends/leases/sessions/events` 行数与 `leases.updated_at`、`sessions.heartbeat_at`、`events.received_at` 最新值。
- 任一 cron 不一致、DB 缺失、观测缺失或过期 → rc=1；`--json` 输出单对象。

`scripts/acceptance-collect-cron-solidify-20261220.sh` 新增第 5 节：临时 cron 与仓库源一致时通过；`bridge.db` sha256 前后不变（只读）；未来时间下四域 `stale` 失败；缺失 DB 保持缺失且 `no_data` 失败；cron 漂移失败。

## 测试与验收

```text
$ TMPDIR=/tmp/lane-collect-cron-verify-20261221 go test ./internal/dashcollect ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/internal/dashcollect	8.789s
ok  	github.com/stickland1101/bridge/cmd/bridge	63.061s
EXIT:0
```

```text
$ python3 deploy/test_collect_dash_cron_install.py -v
... 5 tests ...
Ran 5 tests in 1.521s
OK
EXIT:0
```

## 冒烟测试

模块：collect cron 安装 + 真实 `collect-dash` 一轮 + dash 读侧 + 只读新鲜度核对。

确切命令：

```bash
TMPDIR=/tmp/lane-collect-cron-verify-20261221 \
  bash scripts/acceptance-collect-cron-solidify-20261220.sh
```

结果原文（节选，路径为隔离临时目录）：

```text
== 1. cron installer idempotence ==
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
== 5. read-only freshness verifier: cron source match + bridge.db observations ==
PASS: cron installed from repo; four domains observed and fresh; read-only sha256 unchanged
PASS: stale observations fail with per-domain stale status
PASS: missing DB reports no_data, exits 1, and is not created
PASS: drifted cron fails
ALL PASS
EXIT:0
```

## 新问题

无。
