# Bridge beta 提升 DB 快照/回滚根治结算报告（FIX-BETA-PROMOTE-SCHEMA-ROLLBACK-20261221-DONE）

- 任务分支：`fix/beta-promote-schema-rollback-20261221`
- 仓库：`bridge`（`stickland1101/bridge`）
- 隔离目录：`/work/bridge-schemarb-1133`（独立 clone；`/work/bridge` 未改；未共用共享 checkout）
- 会话临时目录：`/tmp/lane-1133-schemarb/`（合成库、双二进制、全链路冒烟日志 `smoke-full.out`）
- 会话/trace/lane：`01a296ae-ebb2-7705-a15f-1011b2e2fdaf` / `1a370b1d`
- 基线：`origin/beta = fc3d00a57b5a718309681c3d25dc4727112b8afa`；`origin/main = f3d96344f2c4161f9efa5454f066d4bbc948657c`
- 性质：**代码修复 + 测试 + 报告**；未触碰生产/线上 `bridge.db`；未部署、未重启、未改生产配置；未推 `main`、未改 `beta`。
- Marker：`FIX-BETA-PROMOTE-SCHEMA-ROLLBACK-20261221-DONE`

## 0. Gate0 与隔离环境

- `pwd=/work/bridge`、`uid=0`；`/work` 存在且 `/work/bridge` 为 git 仓；隔离 clone `/work/bridge-schemarb-1133` HEAD 起始于 `fc3d00a5`。
- 磁盘：overlay 总 108G、可用约 106G（≥20G）。
- remote：`credential.helper=!cred-git-helper`；`insteadOf` 将 `https://github.com/`、`git@github.com:` 重写到 broker `https://code.stickland.top/v1/cred/v1/git/git/github/`；未匿名直连 GitHub 私仓；凭据值未入日志/报告。
- `ls-remote` 复核源码支头：开工时 `beta=fc3d00a57b5a718309681c3d25dc4727112b8afa`、`main=f3d96344f2c4161f9efa5454f066d4bbc948657c`；旧决策/预检支头 `fix/bridge-beta-promote-decision-20261221=3d9473a`、`precheck=7b11584`。
- 并行进展说明：本支提交推送时 `ls-remote` 观测到 beta 已前进到 `f821718ad6425071b312e941acb3a5929064dd3c`（含 dynconc schema v11 合并）；本支仍以开工基线 `fc3d00a5` 为父，`git merge-tree --write-tree origin/beta HEAD` rc=0（无冲突）；快照 schema 版本取自 `MAX(schema_migrations)`，不硬编码 v10，因此同样覆盖 v11。原任务复现的失败原文基于 `fc3d00a5`（v10）实测，未把 v11 冒充已实测。
- 只使用隔离目录和 `/tmp/lane-1133-schemarb` 下的合成 SQLite 库；未打开线上数据库文件。

## 1. 失败用例原文（先复现）

用 main 旧二进制（`f3d9634`，`CurrentSchemaVersion=8`）打开已由 beta 二进制迁移到 schema v10 的合成库 `failure-fixture/bridge.db`（复检 `user_version=0 / journal_mode=wal / max(version)=10 / integrity_check=ok`）：

```text
# bridge-main db health -json  -> rc=1
"status": "degraded",
"degraded_reason": "schema_newer",
"schema_version": 10,
"binary_schema_version": 8

# bridge-main db deploy-canary-list -json  -> rc=1
"error": "bridgedb: database schema is newer than this binary",

# bridge-main db migrate -json  -> rc=1（同样 degraded/schema_newer）
# bridge-main db serve -> rc=1
db serve: state owner: socket directory must be private and owned by the service UID
```

根因位置：`internal/bridgedb/schema.go:873/874/941`（v8/v9/v10 迁移）、`internal/bridgedb/store.go:40/55/56/285/317/334/444-454`（`CurrentSchemaVersion`、`ErrSchemaTooNew`、健康降级）。部署回滚如果只换回旧容器/旧二进制而不回退 DB，旧 main 将无法正常打开库。

缺口盘点（修复前）：
- `cmd/bridge/db.go:71/83/89/163` 只有 serve/health/migrate/import/canary 等子命令，**无 snapshot/restore**；
- `deploy/deploy_chain/snapshot.py` 原先只采容器/文件哈希，不采 `bridge.db`；
- `deploy/deploy_chain/switch.py` 回滚原先只逆序重建容器，不恢复 DB；
- `deploy/deploy-atomic.py` 回滚前无 DB 快照与恢复；
- `internal/deployorder/manifest.go:15/25-54` 固定 `SchemaVersion=1` 五件套（`bridge_image/acp_remote/lease_bin/local_bin/colab_harness`），无 DB 组件；本轮保持该契约不变，在 rollback 指针/manifest 副本中以 `rollback.db_snapshot` 承载快照元数据，不破坏已部署 Go 二进制的 manifest 校验。

## 2. 修改点（文件:行）

### 2.1 核心实现

- `deploy/deploy_chain/dbsnap.py`（新增）
  - `:69` `snapshot_sqlite_db`：SQLite SDK `Connection.backup(pages=-1)` 在线备份未 checkpoint 的 WAL 帧，随后 `PRAGMA journal_mode=DELETE` 去掉 `-wal/-shm` 边车；校验 `integrity_check`；文件 0600、目录 0700、临时文件 fsync + `os.replace` 原子落盘；只返回路径/hash/schema/元数据，不记录任何 DB 行。
  - `:130` `verify_db_snapshot`：校验存在、size、sha256、integrity、schema_version，失败 fail-closed（错误前缀 `db snapshot ...`）。
  - `:179` `load_manifest_context`；`:199` `write_rollback_manifest`：只新增 `rollback.db_snapshot`，若 `known_good` 或五件套 components 被改动立即拒写（`:229`/`:231`）。
  - `:259` `read_db_snapshot_meta`；`:274` `_check_writer_lock`（`<db>.writer.lock` flock，写者活跃时拒绝恢复）。
  - `:297` `restore_db_snapshot`：dry-run 返回 `would_restore`；execute 先校验快照/写者锁，拷贝到 tmp+fsync 并自校验 sha，当前库及 `-wal/-shm` 改名为 `bridge.db.pre-restore-<stamp>-<pid>*`，再 `os.replace`，复验 integrity + schema；返回 `restored/restored_sha256/restored_schema_version/restored_integrity/pre_restore_path/moved_aside`。
- `deploy/db-snapshot.py`（新增，0755）
  - `:36` `snapshot` CLI（输出 `DB_SNAPSHOT_OK` / `ROLLBACK_MANIFEST_OK` 或 `--json`）；
  - `:59` `restore|rollback` CLI；`:61` `--execute` 无 `--yes` 退出码 2（`restore --execute requires --yes in non-interactive mode`）；`:89` argparse。
- `deploy/deploy_chain/snapshot.py`
  - `:81` `collect_snapshot` 新增 `db_path/db_snapshot_path/manifest_path/manifest_out` 并写入 `db_snapshot`；`:130` `run_snapshot` 透传参数、`:141` 按实际容器子集生成 `switch_order`、`:181/:188` 新增 `db-snapshot` / `db-snapshot-manifest` 检查项。
- `deploy/deploy_chain/switch.py`
  - `:49` 控制面默认 DB 路径 `DEFAULT_CONTROL_DB = /home/collin/.local/state/bridge/bridge.db`；
  - `:198` `rollback_containers`：先校验 DB 快照；execute 时先 `docker compose stop` 待切换服务，再原子恢复 DB（打印 `DB_ROLLBACK_OK`），**之后**才逆序 `up` 旧容器；dry-run 打印 `DRY-RUN: restore-db ...`；
  - `:289` `run_switch` 自动快照 DB（显式 `--db` 缺失 fatal；控制面默认路径；`--no-db-snapshot` 逃生开关）；`:430-443` 记录 `db-snapshot`（含 `wal_consistent=true`）/跳过原因；
  - `:491` `run_rollback` 传递 DB 目标并记录 `db-snapshot` 检查；`:513-518` 修复 dry-run 时 `execute` 检查项误 fatal 导致 rc=1（详见 §5）。
- `deploy/deploy_chain/cli.py`
  - `:85-88` snapshot 增加 `--db/--db-snapshot/--manifest/--manifest-out`；`:117-120` switch 增加 `--db/--no-db-snapshot/--manifest/--manifest-out`；`:135` rollback 增加 `--db`。
- `deploy/deploy-atomic.py`
  - `:68-74` 引入 dbsnap；
  - `:379` `capture_rollback_point` 新增 DB 快照参数；`:429-445` 在 rollback point 挂 `db_snapshot`（含 manifest_context），失败整点置 `UNKNOWN` + `db snapshot failed: ...`（fail-closed）；
  - `:449` `execute_rollback` 先校验/恢复 DB，失败直接返回 `db-rollback` 失败（`:469`），不执行后续 hook；`:709/:845/:881/:916` 调用点传递 rollback_point；
  - `:802-819` `cmd_run` 自动快照并记录 `db_snapshot=skipped(escape_hatch)`；`:959-960` rollback CLI `--db-path/--db-snapshot-meta`；`:985-987` run CLI `--db-path/--db-snapshot/--no-db-snapshot`。
- `deploy/deploy_chain/README.md`：`:64` 不变量/逃生开关；`:263/:268` 独立 CLI 用法；`:282` 文件布局。
- 测试：`deploy/test_db_snapshot_rollback.py:56/128/210/330`；`deploy/test_deploy_atomic.py:214/396`。

### 2.2 Go 侧不改动的说明

`cmd/deploy-order/main.go:37-38,72-73`、`internal/deployorder/order.go:113-114,297-307` 已有 `--escape-hatch` + 必填 `--escape-reason` 的实际逃生开关；`internal/deployorder/manifest.go:15/25-54` 固定五件套 schema v1。本轮不扩 Go manifest schema，避免要求重新发布/部署 Go 二进制；DB 快照/恢复接入实际执行提升的 Python deploy 链路（`deploy_chain` 与 `deploy-atomic`），快照元数据作为 rollback 指针随 manifest 副本保存，保持五件套与 known_good 契约不变。

## 3. 冒烟节（合成库真跑，确切的命令 / rc / 结果原文；已脱敏）

全部在 `/work/bridge-schemarb-1133` 与 `/tmp/lane-1133-schemarb/smoke-chain` 执行，使用实测构建的旧 main 二进制 `bridge-main`（schema 8）和 beta 二进制 `bridge-beta`（schema 10），未碰生产 DB。完整日志：`/tmp/lane-1133-schemarb/smoke-full.out`。

### 3.1 独立快照→迁移→旧版失败→回滚→旧版打开

1) 旧版建 v8 合成库：

```text
$ /tmp/lane-1133-schemarb/bridge-main db migrate -db /tmp/lane-1133-schemarb/smoke-chain/bridge.db -json
crucial fields: "status":"ok","schema_version":8,"binary_schema_version":8,"ok":true
RC=0
```

2) 保持一个未 checkpoint 的 WAL 写连接，快照前 WAL 实况：

```text
writer_ready=True
wal_size=16512
bridge.db-wal / bridge.db-shm present (mode 0600)
```

3) 预部署快照（带候选 manifest 五件套占位与 known_good）：

```text
$ python3 deploy/db-snapshot.py snapshot \
  --db /tmp/lane-1133-schemarb/smoke-chain/bridge.db \
  --out /tmp/lane-1133-schemarb/smoke-chain/snap/bridge.db.snapshot \
  --manifest /tmp/lane-1133-schemarb/smoke-chain/candidate-manifest.json \
  --manifest-out /tmp/lane-1133-schemarb/smoke-chain/snap/rollback-manifest.json --json
status=PASS, schema_version=8, integrity=ok, journal_mode=delete, wal_consistent=true
snapshot_mode=0o600
manifest_known_good_preserved=True (rel-known-good-v8-fixture)
manifest_fivepiece_keys=['acp_remote','bridge_image','colab_harness','lease_bin','local_bin'] equal_orig=True
rollback_db_snapshot_schema=8
snapshot_contains_wal_marker=True (未 checkpoint 的已提交 WAL 帧已进入快照，不打印行值)
RC=0
```

4) beta 正向迁移到 v10，再复现旧 main 失败原文：

```text
$ /tmp/lane-1133-schemarb/bridge-beta db migrate -db /tmp/lane-1133-schemarb/smoke-chain/bridge.db -json
"status":"ok","schema_version":10,"binary_schema_version":10,"ok":true
RC=0

$ /tmp/lane-1133-schemarb/bridge-main db health -db /tmp/lane-1133-schemarb/smoke-chain/bridge.db -json
"status":"degraded","degraded_reason":"schema_newer","schema_version":10,"binary_schema_version":8,"ok":false
RC=1

$ /tmp/lane-1133-schemarb/bridge-main db deploy-canary-list -db /tmp/lane-1133-schemarb/smoke-chain/bridge.db -json
"error":"bridgedb: database schema is newer than this binary","ok":false
RC=1
```

5) dry-run 与真实恢复：

```text
$ python3 deploy/db-snapshot.py restore --meta .../snap/bridge.db.snapshot.json --db .../bridge.db --json
status=PASS, dry_run=true, would_restore=true, schema_version=8, integrity=ok
RC=0

$ python3 deploy/db-snapshot.py restore --meta .../snap/bridge.db.snapshot.json --db .../bridge.db --execute --yes --json
status=PASS, restored=true, restored_schema_version=8, restored_integrity=ok,
restored_sha256=61a469cf... (与快照一致), moved_aside 含 bridge.db.pre-restore-20261221T...(-wal/-shm)
RC=0
```

6) 旧 main 打开恢复后的库：

```text
$ /tmp/lane-1133-schemarb/bridge-main db health -db /tmp/lane-1133-schemarb/smoke-chain/bridge.db -json
"status":"ok","schema_version":8,"binary_schema_version":8,"ok":true
RC=0

$ /tmp/lane-1133-schemarb/bridge-main db deploy-canary-list -db /tmp/lane-1133-schemarb/smoke-chain/bridge.db -json
"ok":true,"results":[]
RC=0

SQLite 复核：restored_max_schema=8；restored_wal_marker=True（未 checkpoint 行仍在）；restored_v10_table_present=False
```

### 3.2 deploy-chain 部署链路快照/回滚 CLI 集成（合成 DB2，fake docker）

```text
$ PATH="$W2/bin:$PATH" python3 deploy/deploy-chain.py snapshot \
  --repo-root /work/bridge-schemarb-1133 --compose deploy/docker/compose.control.yml \
  --containers bridge-relay --file deploy/docker/compose.control.yml \
  --db .../chain2/bridge.db --db-snapshot .../chain2/snap/bridge.db.snapshot \
  --manifest .../candidate-manifest.json --manifest-out .../chain2/snap/rollback-manifest.json \
  --out .../chain2/snap/snapshot.json --json
checks: snapshot-written ok, db-snapshot ok (schema=8 integrity=ok), db-snapshot-manifest ok
ok=true
RC=0

$ bridge-beta db migrate -db .../chain2/bridge.db -json     # schema_version=10, RC=0
$ bridge-main db health -db .../chain2/bridge.db -json       # degraded schema_newer, RC=1

$ PATH="$W2/bin:$PATH" python3 deploy/deploy-chain.py rollback \
  --repo-root /work/bridge-schemarb-1133 --compose deploy/docker/compose.control.yml \
  --control-env .../chain2/control.env --snapshot .../chain2/snap/snapshot.json --json
[deploy-chain] DRY-RUN: restore-db target=.../chain2/bridge.db snapshot=.../bridge.db.snapshot schema=8 sha256=...
ok=true
RC=0

$ PATH="$W2/bin:$PATH" python3 deploy/deploy-chain.py rollback ... --execute --yes --json
[deploy-chain] DB_ROLLBACK_OK target=.../chain2/bridge.db schema_version=8 integrity=ok sha256=...
checks: rollback ok detail="restored ['relay']", ok=true
RC=0

$ bridge-main db health -db .../chain2/bridge.db -json       # status ok, schema 8, RC=0
docker ops log:
1: compose ... stop relay
2: compose ... up -d --no-deps --force-recreate relay
chain2_stop_line=1 first_up_line=2 stop_before_up=1
chain2_db_snapshot_schema=8
chain2_manifest_known_good_preserved=True rel-known-good-v8-fixture
chain2_manifest_fivepiece=True
chain2_db_max_schema=8
```

### 3.3 逃生开关实测

1) `deploy-order --escape-hatch` 真实二进制（原有 Go 开关）：

```text
$ /tmp/lane-1133-schemarb/deploy-order --manifest .../escape/manifest.json \
  --state .../escape/state-denied.json --escape-hatch --json
stderr: deploy-order: escape hatch requires a non-empty reason
RC=1
escape_no_reason_no_state=True

$ /tmp/lane-1133-schemarb/deploy-order --manifest .../escape/manifest.json \
  --state .../escape/state-escaped.json --escape-hatch \
  --escape-reason "smoke emergency bypass" --json
{"status":"ESCAPED","phase":"escaped","release_id":"rel-escape-smoke",
 "steps":["stage_lease_volume","escape_replace_container_and_acp_remote"],"escaped":true}
RC=0
escape_state_phase=escaped escaped=True reason=smoke emergency bypass mode=0o600
```

2) 新增 DB 快照逃生开关 `--no-db-snapshot`：`deploy-atomic.py` 实际 CLI 测试 `test_no_db_snapshot_escape_hatch_skips_db_and_records_warning` 通过（缺 DB 文件仍继续到 apply/canary FAIL→rollback 一次；steps 记录 `db_snapshot=skipped(escape_hatch)`，rollback_point 无 `db_snapshot`，`deploy/deploy_chain/switch.py:440-441` 记录 `skipped by --no-db-snapshot (escape hatch)` 非 fatal 检查项）。

### 3.4 自动化测试

```text
$ python3 -m unittest deploy.test_db_snapshot_rollback deploy.test_deploy_chain deploy.test_deploy_atomic -v
Ran 36 tests in 10.727s
OK (skipped=1)
py_tests_final_rc=0
（skip 仅为既有 test_preflight_four_fixtures：pre fixtures from lane baseline not present）
$ git diff --check
diff_check_rc=0
```

测试覆盖：WAL 未 checkpoint 帧快照+恢复；hash 不符与写者锁 fail-closed；manifest 保留 known_good/五件套占位且拒改；collect_snapshot/snapshot CLI/rollback CLI（含无 `--yes` rc=2）；回滚顺序 stop→DB restore→逆序 up（dash 先于 relay）；deploy-chain snapshot 仅按请求容器生成 switch_order；deploy-atomic apply/canary 失败后先恢复 DB 再执行 rollback hook；`--no-db-snapshot` 逃生路径。

## 4. 判定（整提 GO ≠ 部署 GO）

- **修复分支合并候选：GO。** 本支基于 `fc3d00a5`（推送时 beta 已并行前进到 `f821718a`，merge-tree 对本支无冲突），改动限于 `deploy/` 与报告/测试，未改 Go schema/二进制；可按主会话流程作为修复 PR 合并（本 lane 未推 `main`、未合 beta）。
- **部署执行：NO-GO / 未执行（本轮禁止部署）。** 本轮只做合成库全链路冒烟，未部署、未重启、未改生产配置、未打开生产 DB。原 7422 对 beta→main 的整提预检结论不变；7422 的部署 HOLD 中“schema forward-only 无 DB 回滚保护”缺口已由本支补齐，但实际提升部署仍需运维在合并后按新链路执行预部署快照并另批放行。
- `UNKNOWN` 均未冒充 PASS：五件套生产制品/manifest 中的 `UNKNOWN` 不在本轮被改写。

## 5. 新问题节

本轮冒烟发现并已在本支修复的既有问题：
1. `deploy/deploy_chain/switch.py:513-518` 原 `rollback` dry-run 把 `execute` 检查项记为 fatal=false 的 ok=true 前，旧实现用 `ok=args.execute=false` 导致 dry-run CLI 误返回 rc=1；已改为 dry-run 检查通过但标注 `no DB/container mutation`，实测 dry-run rc=0。
2. `deploy/deploy_chain/snapshot.py:135-143` 原 `run_snapshot` 即使 `--containers bridge-relay` 也把全部 11 个服务塞进 `switch_order`，导致默认 rollback 对未快照容器走 `rm -sf`；已改为只按请求容器集合生成 `switch_order`（新增回归测试并端到端验证默认 rollback 仅 stop/up `relay`）。

未发现其他阻塞本修复的新问题；生产 DB 未被触碰。
