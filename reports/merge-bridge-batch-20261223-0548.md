# Merge bridge batch 0548 → beta（MERGE-BRIDGE-BATCH-0548-DONE）

- lane / 分支：`fix/merge-bridge-batch-20261223-0548`
- marker：`MERGE-BRIDGE-BATCH-0548-DONE`
- repo：`bridge`
- 隔离目录：`/work/bridge-merge0548-0f0b8cca`（独立 clone，带会话唯一后缀；未共享既有 checkout）
- 会话临时目录：`/tmp/bridge-merge0548-0f0b8cca`（TMPDIR / GOCACHE / GOTMPDIR / 日志 / 冒烟夹具）
- 初始 beta 头：`418f5b65e99593b75a05e752d165463eb88a9ed7`
- 合后 beta 头（合并完成后源码树，本报告父提交）：`43d4c15ed532389b22dd7d3c2d61dfbfed4ff822`
- 日期：2026-12-22（UTC）

## 0. Gate0

| 条件 | 实测 | 结论 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；当前 hostname `65c39ba10189`（12 位 hex 仅记录，不单独作为沙箱证明） | PASS |
| `/work/bridge` 是 git 仓 | `git -C /work/bridge rev-parse HEAD` → `493e724629e2f02c3265e2dbcece36e639317e60`，`git branch` 可读 | PASS |
| remote 经 insteadOf 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；git config 中 github/cnb 的 https 与 ssh 均改写至 `https://code.stickland.top/v1/cred/v1/git/git/...` | PASS |
| 磁盘 | `df -h /work`：overlay 108G，Avail 103G（≥20G） | PASS |
| 凭据 | `credential.helper=!cred-git-helper`（capability broker）；按 broker URL 隔离 clone；未匿名直连 github.com，凭据值未入日志/报告 | PASS |

隔离 clone 前先核对 `/work/bridge` 的 remote 与 `git config --get-regexp insteadOf`，
随后以 broker URL 独立 clone 并用明确 refspec 拉取 beta/main/5 支。未使用
`--no-filter`、`--unshallow`、`--find-object`；fetch 使用 `--filter=blob:none`。

## 1. 逐支合前核验、冲突判定与合并结果

```text
初始 ls-remote（与任务给定头一致）：
418f5b65e99593b75a05e752d165463eb88a9ed7  refs/heads/beta
daa3e7491404ee3e4f92b2090fe211f177ec3844  refs/heads/fix/disk-retention-apply-r2-20261223
e7aaaae8dd7a35008777e1bbea0e584e51f76a3b  refs/heads/fix/temp-key-s3-autoremove-gate-20261223
faa4b0a946373587d6d1f185395b59ff353ab639  refs/heads/fix/channel-health-router-consume-20261223
ab5ea6c2f3149f8643e60f6df5ec8cc6746a3a89  refs/heads/fix/pipeline-events-retention-gate-20261223
6a5f63c739d65495fffcac98be6f36c939a976b6  refs/heads/fix/cred-direct-flag-canary-20261223
493e724629e2f02c3265e2dbcece36e639317e60  refs/heads/main
```

| 候选（按任务顺序） | ls-remote 头 | merge-base | 独有提交 | 合前报告冒烟节 | 顺序合并结果 |
|---|---|---|---|---|---|
| `fix/disk-retention-apply-r2-20261223`（8130） | `daa3e749`（匹配 @daa3e74） | `402746d5` | 9 | 有真 wrapper/CLI + retention-round smoke 节 | 干净并入 `50ce1cbe` |
| `fix/temp-key-s3-autoremove-gate-20261223`（8124） | `e7aaaae8`（匹配 @e7aaaae） | `62c645ad` | 9 | 有真 dash API/keystore smoke 节 | **冲突跳过**：`docs/lifecycle-registry.md`、`internal/bridgedb/migration_ledger.go`、`internal/bridgedb/schema_v9_test.go`；`git merge --abort` 干净退出，未手解 |
| `fix/channel-health-router-consume-20261223`（8125） | `faa4b0a9`（匹配 @faa4b0a） | `62c645ad` | 4 | 有真 bridge CLI/fake upstream smoke 节 | **冲突跳过**：`internal/bridgedb/migration_ledger.go`；`git merge --abort` 干净退出，未手解 |
| `fix/pipeline-events-retention-gate-20261223`（8118） | `ab5ea6c2`（匹配 @ab5ea6c） | `402746d5` | 3 | 支内 `scripts/pipeline-events-retention-smoke.sh`，无独立结算报告文件 | **冲突跳过**：`cmd/bridge/reconciler_owner.go`、`deploy/docker/README.control-compose.md`、`deploy/docker/compose.control.yml`、`deploy/docker/entrypoint-reconciler-owner.sh`、`deploy/systemd/bridge-reconciler-owner.service`、`deploy/test_reconciler_owner_deploy.py`、`docs/lifecycle-registry.md`、`internal/lanelledger/reconcile.go`；`git merge --abort` 干净退出，未手解 |
| `fix/cred-direct-flag-canary-20261223`（8133） | `6a5f63c7`（匹配 @6a5f63c） | `402746d5` | 4 | 有真 broker/cred-key/loopback GitHub smoke 节 | 干净并入 `43d4c15e` |

- 每支均确认 `ls-remote` 头与任务给定一致、merge-base 存在于本地历史、`beta..branch` 独有提交 > 0；
  按任务顺序逐支合并。3 支与当前 beta（含 0348 已合 task-tracking/registry 改动）内容冲突，按指令跳过，
  未手解、未改源码、未删除源支。
- 检查点：`43d4c15ed532389b22dd7d3c2d61dfbfed4ff822` 已推至本 lane 分支
  `fix/merge-bridge-batch-20261223-0548`（仅本 lane fix 分支，beta 未推）。

## 2. 合后整树门

命令（位于 `/work/bridge-merge0548-0f0b8cca`，`TMPDIR=/tmp/bridge-merge0548-0f0b8cca`）：

```text
bash scripts/merge-gate.sh -C .
```

结果：

```text
MERGE_GATE_RC=0
MERGE_GATE_TREE=/work/bridge-merge0548-0f0b8cca
MERGE_GATE_BUILD_RC=0
MERGE_GATE_BUILD_CLASS=PASS
MERGE_GATE_VET_RC=0
MERGE_GATE_VET_CLASS=PASS
MERGE_GATE=PASS
```

执行时间：2026-12-22T21:56:29Z 起（GOCACHE/GOTMPDIR 均在会话临时目录下）。

## 3. 受影响模块冒烟（模块 / 确切命令 / 结果原文脱敏 rc）

### 3.1 disk-retention（8130，真实 apply wrapper / 调度安装 / 真实回收 smoke）

相关测试与验收（均在合后树执行，`TMPDIR=/tmp/bridge-merge0548-0f0b8cca`）：

```text
python3 deploy/test_disk_retention_apply_r2.py -v            → rc=0  Ran 6 tests ... OK
python3 deploy/test_disk_retention.py -v                     → rc=0  Ran 19 tests ... OK (166.343s)
python3 deploy/test_retention_apply_prod.py -v              → rc=0  Ran 8 tests ... OK
python3 deploy/test_disk_retention_apply_gate.py -v          → rc=0  Ran 5 tests ... OK
python3 deploy/test_disk_retention_cron_install.py -v        → rc=0  Ran 12 tests ... OK
python3 deploy/test_disk_retention_wiring.py -v              → rc=0  Ran 4 tests ... OK
make test-retention-apply-r2                                 → rc=0  Ran 6 tests ... OK
go test ./internal/telemetry -count=1                        → rc=0  ok ... 0.036s
go test ./cmd/acp-remote -run 'Snapshot|PruneSnapshotHistory' -count=1 → rc=0  ok ... 13.668s
```

真实 8096 启用门验收（含真实 telemetry rotation 真调用与 watermark true-line）：

```text
$ bash scripts/acceptance/disk-retention-enable-gate-20261223/run.sh
CASE telemetry-rotation-real-call   PASS rc=0 record-order-ok corruption=detected
TEST internal/telemetry rc=0 ok  	github.com/stickland1101/bridge/internal/telemetry	0.020s
CASE watermark-true-line            PASS retention_rc=0 alert_written=true true_line_rc=0 snapshot_rc=0 state=critical source=lane-inbox
SMOKE true-line TRUE_LINE=ok lane=disk-watermark-alerts external_id=disk-retention marker=DISK-WATERMARK-CRITICAL-ALERT count=1 seq=1
ACCEPT_RC=0
```

真实 retention-round smoke（隔离可丢弃根，apply 模式，真删/归档并写 0600 evidence）：

```text
$ SMOKE_DIR=/tmp/bridge-merge0548-0f0b8cca/smoke/disk-r2 TMPDIR=/tmp/bridge-merge0548-0f0b8cca \
  bash scripts/acceptance/disk-retention-apply-r2-20261223/run.sh
SMOKE_RC=0 SMOKE_DIR=/tmp/bridge-merge0548-0f0b8cca/smoke/disk-r2
SMOKE_JSON={"actions": 3, "apply_gate": "passed", "command_rc": 0, "evidence_mode": "0o600",
"heartbeat_mode": "apply", "mode": "apply", "reclaimed_bytes": 16843,
"retention_exit": {"exit_date": "2026-12-28", "expired": false},
"session_backups_remaining": ["20261220-000000", "20261221-000000", "20261222-000000"],
"transcript_gz_bytes": 218, "transcript_plain_removed": true}
```

### 3.2 cred-direct（8133，真实 broker/cred-key/loopback GitHub）

```text
$ go test ./internal/credbroker -run 'TestDirectFetch' -count=1 -timeout 300s
ok  	github.com/stickland1101/bridge/internal/credbroker	0.912s        (rc=0)
$ go test ./internal/credtools -run 'DirectFetch|RollbackRemovesDirectOnlyKeys|BrokerRemoteRewrite' -count=1 -timeout 300s
ok  	github.com/stickland1101/bridge/internal/credtools	1.771s        (rc=0)
$ go test ./internal/credgate -run 'DirectFetch' -count=1 -timeout 300s
ok  	github.com/stickland1101/bridge/internal/credgate	0.181s        (rc=0)
$ go test ./internal/credbroker ./internal/credtools ./internal/credgate -count=1 -timeout 300s
ok  	github.com/stickland1101/bridge/internal/credbroker	124.629s
ok  	github.com/stickland1101/bridge/internal/credtools	13.358s
ok  	github.com/stickland1101/bridge/internal/credgate	1.747s       (rc=0)
$ python3 scripts/test-cred-direct-traffic-evidence.py
TRAFFIC_TEST_PASS cases=8                                          (rc=0)
$ python3 -m py_compile scripts/cred-direct-traffic-evidence.py scripts/test-cred-direct-traffic-evidence.py
（无输出，rc=0）
$ git diff --check
（无输出，rc=0）
```

真实 broker 冒烟（真启动 `cred-broker`/`cred-key`、真实 unix admin socket、ephemeral fake RSA key、
loopback fake GitHub；无生产 key/凭据）：

```text
$ bash scripts/smoke-cred-direct-fetch.sh
smoke mint1 http_code=200
smoke mint2 cache_hit http_code=200
smoke cross_repo http_code=403
smoke revoke http_code=200
smoke revoked_token http_code=401
smoke fake_upstream mints=1 deletes=1 narrowed_body={"permissions": {"contents": "read", "metadata": "read"}, "repository_ids": [1463997650]}
smoke audit_rows=9 direct_fetch_mint=4 no_secret_values=true
SMOKE_RC=0
```

### 3.3 冲突跳过支

`fix/temp-key-s3-autoremove-gate-20261223`、`fix/channel-health-router-consume-20261223`、
`fix/pipeline-events-retention-gate-20261223` 因与合后 beta 冲突未合入，未重跑其冒烟；
其源支报告/脚本中记录的冒烟节已查收（temp-key：真 dash API/keystore；channel-health：真 bridge CLI +
本地 fake upstream；pipeline-events：支内真 Docker entrypoint smoke 脚本，但支内缺独立结算报告）。
源支全部保留。

## 4. 登记面清单

| 面 | 本次改动 / 结论 | 证据 |
|---|---|---|
| registry | disk-retention 更新 `docs/lifecycle-registry.md` 的 `disk-retention-dryrun-owner` 行：补严格 apply heartbeat、代码/wrapper 硬到期、`--exit-schedule`；cred-direct 无新 registry 条目（仅文档补充既有 `direct_fetch`/`BRIDGE_CRED_DIRECT_FETCH` 契约）。合后 `validate-lifecycle-registry.py` rc=0 GREEN（rows=111 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=15 workaround=8） | `git diff 418f5b6..HEAD -- docs/lifecycle-registry.md`；§2/§3 |
| env | 无新增环境变量。disk-retention 复用既有 `BRIDGE_RETENTION_APPLY_DISABLED` / `BRIDGE_DISK_RETENTION_DISABLED` / `BRIDGE_IMAGE_RETENTION_DISABLED` / `BRIDGE_DISK_RETENTION_APPLY_ACK`；cred-direct 复用既有 `BRIDGE_CRED_DIRECT_FETCH`；未改生产 env | `git diff 418f5b6..HEAD` + 既有 registry 行 |
| 双写面 | 无新增双写。disk-retention 仍由 `deploy/disk-retention.py` 作为唯一破坏性写手，`deploy/retention-apply-prod.py` 仅编排/门禁/证据；cred-direct 仅改 gitconfig rewrite 与 broker HTTP 路径，不做生产 DB/keystore/config/audit 写入 | §3.1/§3.2；合入 diff 文件列表 |
| 冲突面 | 实际合入的 2 支（disk-retention 与 cred-direct）文件集不相交，合入无冲突；`git diff --check` rc=0。3 支与 beta 冲突按规则跳过（见 §1/§6），未合入其 registry/schema/deploy 改动 | §1 冲突文件清单；`git diff --check` |
| schema | 无 DB migration / schema 变更：`git diff --name-only 418f5b6..HEAD \| rg 'migration\|schema'` 无匹配。cred-direct 零 schema；disk-retention 只改 telemetry 轮转文件格式与 retention 脚本/证据，无 DB DDL。跳过支中的 migration（temp-key `20261222185341`、channel-health ticker `20261222192632`）未合入 | `git diff --name-only 418f5b6..HEAD` |

## 5. 源支删除尝试（一次，403 如实清单）

仅对本次实际合入的 2 支各尝试一次（在 beta 推送前）；因冲突跳过的 3 支保留，不尝试删除。

| 源支 | 命令 | 结果原文（脱敏） | 尝试后 ls-remote 头 |
|---|---|---|---|
| `fix/disk-retention-apply-r2-20261223` | `git push origin --delete fix/disk-retention-apply-r2-20261223` | `DELETE_RC=1`；`error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`；`send-pack: unexpected disconnect while reading sideband packet`；`fatal: the remote end hung up unexpectedly` | 仍为 `daa3e7491404ee3e4f92b2090fe211f177ec3844` |
| `fix/cred-direct-flag-canary-20261223` | `git push origin --delete fix/cred-direct-flag-canary-20261223` | `DELETE_RC=1`；同上 HTTP 403 | 仍为 `6a5f63c739d65495fffcac98be6f36c939a976b6` |

broker/push 凭据拒绝删除（403）；未重试、未扩权、未绕过。跳过支源头复核仍为：
temp-key `e7aaaae8dd7a35008777e1bbea0e584e51f76a3b`、channel-health
`faa4b0a946373587d6d1f185395b59ff353ab639`、pipeline-events
`ab5ea6c2f3149f8643e60f6df5ec8cc6746a3a89`。

## 6. 新问题

1. **3 支源分支与合后 beta 冲突，本批按规则跳过（已 `lane_notify` milestone seq=1）**
   - 现象：顺序合并时 8124 temp-key、8125 channel-health-router、8118 pipeline-events 自动合并失败；
     `git merge --abort` 均干净退出，未手解、未合入。
   - 证据：冲突文件分别为
     temp-key：`docs/lifecycle-registry.md`、`internal/bridgedb/migration_ledger.go`、`internal/bridgedb/schema_v9_test.go`；
     channel-health-router：`internal/bridgedb/migration_ledger.go`；
     pipeline-events：`cmd/bridge/reconciler_owner.go`、`deploy/docker/README.control-compose.md`、
     `deploy/docker/compose.control.yml`、`deploy/docker/entrypoint-reconciler-owner.sh`、
     `deploy/systemd/bridge-reconciler-owner.service`、`deploy/test_reconciler_owner_deploy.py`、
     `docs/lifecycle-registry.md`、`internal/lanelledger/reconcile.go`。
     冲突根因是这些分支的 merge-base 早于 beta 上已合的 task-tracking/registry/migration 改动，
     双方修改了相邻的 migration ledger/schema 测试、registry 行与 reconciler-owner 接线。
   - 影响：本批仅 2 支进入 beta；temp-key S3、channel-health router 消费、pipeline-events retention
     功能未进入 beta，源支仍在。
   - 建议：三支各自以当前新 beta 为基线 rebase/重做冲突文件（保留 task-tracking v19 migration、
     registry 现有行与 reconciler-owner 现有接线），验证后入下一 merge 批。
2. **`fix/pipeline-events-retention-gate-20261223` 支内缺独立结算报告/登记面节**
   - 现象：该支仅 1 个提交 `ab5ea6c`（代码 + `scripts/pipeline-events-retention-smoke.sh`），
     diff 中无 `reports/*` 结算报告，也无分支报告里的冒烟/登记面/新问题节。
   - 证据：`git ls-tree -r --name-only ab5ea6c reports` 无该支报告；提交信息无结算 marker。
   - 影响：即使未来 rebase 消冲突，merge 批无法查收支内“模块/确切命令/结果原文 rc”冒烟节与
     登记面清单；本批因冲突跳过未合入。
   - 建议：由该 lane 补 settlement 报告（含真实 entrypoint smoke 结果与 registry/env/双写/schema
     登记面及 marker）后再入下一批。
3. 既有非本批新发现的遗留（继承自源支报告）：disk-retention 生产控制面 apply 实际状态仍为
   UNKNOWN（需 keeper 在控制面验证）；cred-direct 生产 canary 仍为 UNKNOWN（flag 仍关闭，未跑
   10×60s eth0 证据），且 canary-gate 单对流量口径问题待后续接线。本批仅验证隔离树代码/测试/冒烟，
   未声称生产已执行。

## 7. 目标 beta 与自核

- 初始 beta：`418f5b65e99593b75a05e752d165463eb88a9ed7`。
- 合后 beta 头（合并完成后源码树，本报告父提交）：`43d4c15ed532389b22dd7d3c2d61dfbfed4ff822`。
- 本报告提交后单次推送 `HEAD:refs/heads/beta`；推送后用
  `git ls-remote origin refs/heads/beta refs/heads/fix/merge-bridge-batch-20261223-0548`
  自核最终 beta 头与 lane 分支头，再写入 `lane_notify(done)` 收据与最终回执。
- 未推送 `main`；仅推本 lane fix 分支 checkpoint 与 beta 一次（含本报告）。
