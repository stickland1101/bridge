# merge bridge batch 1230 -> beta（2026-12-22）

Marker: `MERGE-BRIDGE-BATCH-1230-DONE`

- Task branch: `fix/merge-bridge-batch-20261222-1230`
- 目标: 仅合入 `beta`，不合 `main`，不部署。
- Beta baseline (`ls-remote` at start): `9b9a9b96732606662017731c29099b5b43fe1ffd`
- Beta new head (`ls-remote` after single push): `5b00853fdad984a7f59050650d58a02a8170c3cb`
- 结论: **PASS**（5 支均已进入 beta 新头；整树 build/vet、registry validator、retention dry-run 与模块真跑冒烟全绿；源支删除均 rc=0，未观察到 403）。

## 1. Gate0 正面落点

```text
hostname=d5819f25998c                 # != 控制面 hcss-ecs-47d5
/work                                 # 存在，/work/bridge 为 git work tree=true
origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
insteadOf: https://github.com/ -> https://code.stickland.top/v1/cred/v1/git/git/github/
df /work/bridge: 107G available (2% used)
```

12 位 hex 主机名不单独作为沙箱证明；同时核验了 `/work/bridge` 工作树与 broker `insteadOf` 路由。
未匿名直连 github.com；凭据由 capability broker / credential helper 提供，未读取、未复制、未入日志/报告/提交。
未使用 `--unshallow` / `--no-filter` / `--find-object` / 批量 blob 比对。

## 2. 逐支 ls-remote 核头 + 祖先/独有

```text
branch                                          ls-remote head                            ancestor / exclusive vs beta
fix/registry-shadow-expiry-20261222             3aea9da27d140990939197c23060aa86479f734a  beta ancestor=yes; exclusive=2
fix/collect-dash-cron-solidify-20261222         516ad1cabaf7e0b91d09a92d0f25354341238772  beta ancestor=yes; exclusive=3
fix/disk-retention-audit1118-20261222           85452d773ef87bdb8416f9471d2eb054e7de19a6  parent bc15837 (in beta tree); exclusive=1
fix/audit-7784-7788-20261222                    cf1db1ab9a2eaaa70c9e178fe6f7a29d37538b7a  base af26006a ancestor=yes; exclusive=2
fix/pi-rpc-probe-20261222                       b507e37ba3b35ca8ed0963613c59e692b27d7676  base main 616fa1ca tree==beta; unique commit b507e37b
beta baseline                                   9b9a9b96732606662017731c29099b5b43fe1ffd
```

- 7800、7799 直接以 beta 为基线。
- 7796 parent=`bc15837c8fb5ba3995c4b1a2d9a943719715fea5`，已确认其非 registry 改动文件的父内容与 beta 对应文件 blob 一致；
  本地 shallow graft 在 deepen main 后令 merge-base 被截到更旧点，因此 7796 冲突按语义取 7796 最终文件（见 §3）。
- 7793 仅新增 `reports/audit-7784-7788-20261222.md`；7798 仅新增 `probes/pi-rpc-probe-20261222/*`（报告/probe 资产），不改生产代码。
- main `616fa1ca` 树与 beta baseline `9b9a9b96` 树完全一致（`git diff origin/main origin/beta` 为空），且 beta 是 main 的祖先。

## 3. 合序、冲突语义解决与合并提交

合序按任务书 `7800 -> 7799 -> 7796 -> 7793 -> 7798`：

```text
merges:
  7800 106a0fdfd736d06ddc5e39d81b596146fff6d88f  MERGE_7800_RC=0
  7799 23c46908ded8357edae9b040a38478ac3c856eef  MERGE_7799_RC=0
  7796 97b2ef7001e9acbbeecec0493e7e777049e175f9  MERGE_7796_RC=0
  7793 2204e653e19069e7df6d7041c1262edcd0a11ddd  MERGE_7793_RC=0
  7798 5b00853fdad984a7f59050650d58a02a8170c3cb  MERGE_7798_RC=0
```

- 7800 与 7799 均仍改 `docs/lifecycle-registry.md` 不同行：Git 自动合并，语义上保留 7800 的
  `disk-retention-dryrun-owner` 7 天 hard expiry（`2026-12-28`）行，同时保留 7799 新增
  `BRIDGE_COLLECT_DASH_CRON_DISABLED` env 行与 `collect-dash-cron-disabled` kill-switch 行。
- 7796 因浅仓 graft 产生 6 个文件冲突（`cmd/bridge/db.go`、`deploy/disk-retention.py`、
  `deploy/test_disk_retention.py`、`docs/disk-retention.md`、`docs/lifecycle-registry.md`、
  `internal/bridgedb/retention_test.go`）。逐文件核对 HEAD 与 7796 parent 内容后：
  - 非 registry 5 个文件取 7796 最终版（保留 beta 既有 7779/7781 内容并加入 7796 的 WAL snapshot、
    lane-inbox TOCTOU、`-wal-mode` fail-closed 修复）；`internal/bridgedb/store.go` 自动合并后与 7796 一致。
  - `docs/lifecycle-registry.md` 取 HEAD（7800 已修 expiry + 7799 新登记行），不退回旧 2026-12-29 行。
  - 核对：上述 6 文件无冲突标记；非 registry 文件逐一 `MATCH_7796`；validator 复验 GREEN（§5）。
- 7796 `-wal-mode` 非法值即使 DB 缺失也 fail-closed；dry-run 使用 WAL 一致快照而非忽略 WAL 的只读打开。
- 7799 的 `--enable -> --ensure` 接线本批已含：`Makefile:58` 改为 `install.sh --ensure`，
  `install.sh` 实现 `--ensure` 三态与默认开的 escape env；未自行扩大范围。
  仍残留的接线欠账在 `deploy/docker/run-control-compose.sh:113` 与
  `deploy/docker/run-control-docker.sh:134`（仍 `--enable`），已在 §7 点名入 PLAN，不改。
- 无新 schema/新表、无 migration 变更。

## 4. beta 推送与远端自核

```text
git push origin fix/merge-bridge-batch-20261222-1230
   9b9a9b96..5b00853f  fix/merge-bridge-batch-20261222-1230 -> fix/merge-bridge-batch-20261222-1230
PUSH_TASK_CHECKPOINT_RC=0

git push origin HEAD:refs/heads/beta
   9b9a9b96..5b00853f  HEAD -> beta
PUSH_BETA_RC=0

git ls-remote origin refs/heads/beta
5b00853fdad984a7f59050650d58a02a8170c3cb  refs/heads/beta

ANCESTOR_BASELINE_RC=0
ANCESTOR_85452d77=0 ANCESTOR_3aea9da2=0 ANCESTOR_516ad1ca=0 ANCESTOR_cf1db1ab=0 ANCESTOR_b507e37b=0
EXCLUSIVE_BASELINE_TO_BETA=27
```

beta 仅 push 一次；checkpoint 分支在 15 分钟窗口内先推了基线（04:22:36Z）、合后又推了合并头（04:29:10Z）。

## 5. 整树门与 validator / smoke rc 原文

```text
cd /work/bridge
go build ./...                                          BUILD_RC=0
go vet ./...                                            VET_RC=0

python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=105 cap=42 dead-code=7 dual-write=13 kill-switch=21 shadow=14 workaround=8
VALIDATOR_RC=0

python3 scripts/validate-lifecycle-registry.py --self-test
RED  missing-field: line 4: expected 9 fields, got 8
RED  expired-over-14d: mini-cap: Expires 2027-01-05 is 15d after 2026-12-21, max for cap is 14d
RED  no-owner: mini-cap: missing Owner (use keeper when unowned)
RED  cap-no-source: mini-cap: cap Evidence missing source=<estimate|external|measured|none|taskbook|user>
GREEN positive fixture: 3 rows valid
VALIDATOR_SELFTEST_RC=0

python3 deploy/test_disk_retention.py
Ran 19 tests in 9.105s / OK                        RETENTION_TEST_RC=0
python3 deploy/test_collect_dash_cron_install.py
Ran 11 tests in 0.284s / OK                        COLLECT_TEST_RC=0
go test ./cmd/bridge ./internal/bridgedb -count=1
ok cmd/bridge; ok internal/bridgedb                 GO_TARGET_TEST_RC=0
```

### 5.1 修改模块真冒烟 A：disk-retention dry-run（真实 bridge 二进制 + 真实 DB/WAL）

夹具：临时目录真实 `bridge db migrate` 建库，插入旧 `lane_events`/`lane_inbox` 并保留 41,232 bytes 非空 WAL；
旧 settled lane 目录 + 活跃未结算 lane 目录 + 空 side roots。命令骨架：

```text
go build -o "$tmp/bridge" ./cmd/bridge                     SMOKE_BUILD_RC=0
$tmp/bridge db -db $tmp/src.db migrate -json              MIGRATE_RC=0
wal_bytes=41232
python3 deploy/disk-retention.py --root $tmp/tree --config deploy/disk-retention-policy.json \
  --index ... --lock ... --state ... --heartbeat ... --shadow-records ... \
  --bridge-db $tmp/tree/bridge.db --bridge-bin $tmp/bridge \
  --transcripts-root ... --backups-root ... --session-git-root ... \
  --lane-inbox-root ... --disk-free-gib 8.0 --now $(date +%s)
DRY_RUN_RC=0
STDERR_LEN=0
SUMMARY {'mode': 'dry-run', 'tier': 'critical', 'actions': 4, 'reclaimed_bytes': 41725, 'shadow_would_delete_count': 4, 'shadow_would_reclaim_bytes': 41725, 'errors': 0}
ITEM lane-inbox skip 0 lane-active-old unsettled-lane:last-kind=start
ITEM lane-inbox delete-lane-inbox 351 lane-old-done settled-done-lane:age=1440.00h>=72h:events=2
ITEM bridge-db-lane-events prune-lane-events 82 bridge.db lane-events:age=4:cap=0:cutoff_ms=...
ITEM bridge-db-lane-inbox prune-lane-inbox 60 bridge.db lane-inbox:age=3:cap=0:cutoff_ms=...
ITEM bridge-db-wal checkpoint-wal 41232 bridge.db wal-bytes=41232:mode=TRUNCATE
TREE_DIGEST_UNCHANGED=yes

$tmp/bridge db -db $tmp/missing.db checkpoint-wal -wal-mode BOGUS -dry-run -json
WAL_BOGUS_RC=1
{ "error": "bridgedb: invalid input: checkpoint mode \"BOGUS\"", "ok": false }
MISSING_DB_CREATED=no
```

模块：`deploy/disk-retention.py` + `cmd/bridge db` (`prune-lane-events` / `prune-lane-inbox` / `checkpoint-wal`)
+ `internal/bridgedb` WAL 一致快照；真跑 dry-run 零写源树，WAL-only 旧行进入清单，非法 wal-mode fail-closed。

### 5.2 修改模块真冒烟 B：collect-dash cron install.sh `--ensure`（真实脚本调用）

```text
make -n collect-cron-install
bash deploy/collect-dash-cron/install.sh --ensure                MAKE_DRY_RC=0

--ensure --dry-run                          [dry-run] would create: ...   RC=0; target_exists_after_dryrun=no
--ensure (create)                           已确保（新建）：...            RC=0
--ensure (second)                           空输出                         RC=0
conflict (modified target)                  冲突：... ensure 不覆盖        RC=1; conflict_unchanged=yes
--enable (explicit adopt)                   已安装（幂等覆盖，不会重复）   RC=0
BRIDGE_COLLECT_DASH_CRON_DISABLED=1 --ensure  已禁用...已移除            RC=0; present_after_disabled=no
BRIDGE_COLLECT_DASH_CRON_DISABLED=1 --ensure 第二次空输出                RC=0
unset --ensure (recreate)                   已确保（新建）：...            RC=0
--status                                    escape/cron/log 显示一致       STATUS_RC=0

python3 deploy/test_collect_dash_cron_install.py   Ran 11 tests / OK   COLLECT_TEST_RC=0
```

模块：`deploy/collect-dash-cron/install.sh` + `Makefile collect-cron-install`；三态/冲突不覆盖/escape 移除与恢复均真实执行。

### 5.3 纯报告分支说明

7793 (`reports/audit-7784-7788-20261222.md`) 与 7798 (`probes/pi-rpc-probe-20261222/*`) 仅新增报告/probe 证据文件，
不改可执行模块；作为报告支随批合入，不占代码支名额，不额外伪称模块冒烟。

## 6. 登记面清单

- **registry**：`docs/lifecycle-registry.md` 已含 7800 修复行（`disk-retention-dryrun-owner` hard expiry 2026-12-28）、
  7799 新增 env/kill-switch 行；合后复验 validator `GREEN rows=105`、`VALIDATOR_RC=0`。
- **env**：无新增部署必填 env；7799 新增 deploy-time escape `BRIDGE_COLLECT_DASH_CRON_DISABLED`（默认 unset 保持开启），
  已登记 registry，不涉及凭据值。
- **双写**：7799 collect cron 手装条目在受管 `/etc/cron.d/bridge-collect-dash` 部署后删除，owner=keeper；
  该控制面 live crontab 在执行端不可见，记为 UNKNOWN/欠账，不假装实测。
- **冲突面**：见 §3；7800 先合，registry 不同行语义合并，validator GREEN。
- **schema**：无新表、无 migration/schema 变更。

## 7. 全流程

### 碰的资源

- 本地仓 `/work/bridge`（工作分支 `fix/merge-bridge-batch-20261222-1230`）；未提交未跟踪的 `.pi/mcp.json`。
- 远端 `stickland1101/bridge`：checkpoint 任务分支、`beta`（仅 push 一次）、5 个源分支删除尝试。
- 临时验收目录 `/tmp/collect-ensure-smoke.*`、`/tmp/retention-smoke*.XXXXXX`（结束后删除）；未触碰生产 DB、生产 crontab、部署机。
- lane inbox：`merge-bridge-batch-20261222-1230` 的 start / done 事件。

### 不存在怎么办

- 临时夹具/目标 cron 文件不存在：`--ensure` 创建缺失目标与日志父目录；dry-run 只打印计划不落盘。
- selected DB 不存在：`checkpoint-wal` 仍先校验 `-wal-mode`，非法模式 fail-closed rc≠0 且不创建 DB。
- 控制面 live crontab/生产状态不可见：记 UNKNOWN，不伪造 PASS，不动生产。

### PLAN / 欠账

1. `deploy/docker/run-control-compose.sh:113`、`deploy/docker/run-control-docker.sh:134` 仍调用
   `install.sh --enable`，留待 keeper 后续切换到 `--ensure`（本批按任务书点名，不自行扩大）。
2. 控制面受管 collect-dash cron 部署后，删除手装 crontab 条目（owner=keeper）；执行端无法核验/操作 live crontab。
3. 7799 双写退出条件已在 cron/install 头部与报告登记，等待部署后执行 owner 清理。
4. 7800 registry 行中的文字仍写 `7783/7796 retention fixes in flight`（7796 已在本批落地），属文案欠账，
   不影响 validator；后续登记维护时可改为 landed。
5. 本批未合 main、未部署；beta 部署与 canary 由后续 keeper 流程执行。

## 8. 新问题

1. **源支删除预期 403 未出现**：5 个源支 `git push origin --delete` 均 `rc=0` 并已从 `ls-remote` 消失；
   如实记录 broker 接受了删除，未观察到 403。
2. **7799 残留 `--enable` 接线**：`run-control-compose.sh` / `run-control-docker.sh` 仍是 `--enable`（见 §7 欠账 1），
   本批只确认 `Makefile` + `install.sh` 的 `--ensure` 接线已含。
3. **shallow/deepen 合并基偏移**：本地浅克隆在 deepen main 后对旧基线分支产生 graft，令 7796 冲突基变旧；
   已通过 parent 内容核对与逐文件语义合并解决，未改写历史、未使用 `--unshallow`。
4. **源支删除成功后 7796/7800/7799/7793/7798 远端分支不再存在**，其提交均已包含在 beta head `5b00853f`。

## 9. 自核

```text
git ls-remote origin refs/heads/beta -> 5b00853fdad984a7f59050650d58a02a8170c3cb
baseline 9b9a9b96 != head 5b00853f
exclusive baseline..beta = 27 > 0
all 5 source heads ancestor of beta head = yes
```

`MERGE-BRIDGE-BATCH-1230-DONE`
