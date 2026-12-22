# Bridge beta b8c7 发车冻结 / 部署清单（2026-12-23）

- lane / 分支：`fix/bridge-beta-b8c7-train-20261223`
- marker：`BRIDGE-BETA-B8C7-TRAIN-DONE`
- repo：`bridge`
- 性质：**仅产出“发车冻结/部署清单”切面的纯报告 lane**。未改产品代码/配置/生产 DB/生产凭据；未合入或推送 `main`/`beta`，未删除分支；只推本 lane fix 分支。合并后才算完成，当前为**已结算待合**。
- 隔离目录：`/work/bridge-trainb8c7`（独立 clone，broker URL，`--no-checkout --filter=blob:none`；未用共享 `/work/bridge` 做历史比较）
- 会话临时目录：`/tmp/bridge-trainb8c7-tmp-dfa185e9`（`TMPDIR`/`GOTMPDIR`/日志/临时 DB/二进制品均在此）
- 核对时间：2026-12-22T22:47Z–22:58Z（CST 2026-12-23 06:47–06:58）
- 冻结目标与实测：`main=493e724629e2f02c3265e2dbcece36e639317e60`，`beta=b8c7d011f1835a916d0c04cb28c3c456a1ce99e8`
- 本报告提交只前进 lane fix 分支；不移动冻结候选 `beta=b8c7d01` 与 `main=493e724`。

## 0. Gate0 正条件

| 条件 | 实测证据（脱敏） | 结论 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；`workspace_info` 映射 control `/home/collin/bridge` -> executor `/work/bridge`；executor hostname `bce490755c2d`（12 位 hex 仅记录，不单独作为沙箱证明） | PASS |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree`→`true`；`HEAD=main@493e724...`；工作区脏且 shallow 仅用于 Gate0/remote 检查 | PASS |
| remote 经 insteadOf 指向 broker | origin `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；global `insteadOf` 覆盖 github/cnb 的 https 与 ssh -> broker；`credential.helper=!cred-git-helper` | PASS |
| `/work` 可用空间 ≥20G | `df -B1 /work`：overlay 总 115,658,190,848（108G），可用 111,422,685,184（约 104G/4% used） | PASS |
| capability 凭据卫生 | 仅走 broker；`bridge cred doctor` 报 helper+lease 存在、broker healthz HTTP 200；本报告/日志未输出 token/URL path 等凭据值 | PASS |

## 1. beta 相对 main 的领先构成（冻结载荷）

远端事实（`git ls-remote`，22:55Z 复核）：

```text
b8c7d011f1835a916d0c04cb28c3c456a1ce99e8  refs/heads/beta
493e724629e2f02c3265e2dbcece36e639317e60  refs/heads/main
```

- `git merge-base --is-ancestor origin/main beta`：`rc=0`；`beta..origin/main` = **0**，`origin/main..beta` = **24**。
- 24 = **16 个非 merge + 8 个 merge**；按 `git log --merges` 实际为 batch 0348 四支 merge、0548 基线 merge 两个（8067/8096）、batch 0548 两支 merge。
- 最老未提：`2a4dd8f2fe...` `2026-12-22T18:24:15Z` `checkpoint(retention-apply-prod): gate0 + baseline status`；22:47:25Z 时年龄 **4h23m10s**（>15m）。
- 最新：`b8c7d011...` `2026-12-22T22:23:55Z` `docs(reports): settle merge bridge batch 0548 (MERGE-BRIDGE-BATCH-0548-DONE)`；22:47:25Z 时年龄 23m30s。
- 净载荷 `origin/main..beta`：**65 files changed, +8142/−159**；相对 8142 冻结头 `418f5b65` 的树差为 25 files, +2373/−37（`418f5b6..beta` 14 commits，其中 2 个是此前 main 并行提交随 0548 基线 merge 带入）。

| 批/角色 | 源支 | 源头（ls-remote 22:55Z 仍一致） | beta 内 merge/提交 | 备注 |
|---|---|---|---|---|
| 0348 | `fix/artifact-spawn-oa-20261223`（8049 P0） | `a7c1d6a6ac5251ae0df0f7d7d34875e90900a003` | `a82f3811` | artifact spawn 失败分类/退避重排 |
| 0348 | `feat/task-tracking-state-machine-20261223` | `f67929ad34bf1ee3a6ea8dfead8d11e09ddfc694` | `156f8506` | 新增 v19 migration、tasks/task_events、owner 投影 |
| 0348 | `fix/retention-apply-prod-20261223` | `42a5ee71fd404d05b476c3f7b9bbd3d7f5784b36` | `c050802b` | retention prod apply wrapper |
| 0348 | `fix/lane-queue-enable-r2-20261223` | `5f934fe1535863f81d883e6414f4b2cf87814309` | `14ceebd2` | lane-queue 接线/验收脚本 |
| 0348 | checkpoint + settle | `e2dc4fc9`、`418f5b65` | 均在 beta 历史 | 0348 批结算报告 |
| 0548 | `fix/disk-retention-apply-r2-20261223`（8130） | `daa3e7491404ee3e4f92b2090fe211f177ec3844` | `50ce1cbe` | 严格 heartbeat/硬到期/exit-schedule；源支历史含基线 merge `f2e3c9bc`（8067）、`40c84458`（8096） |
| 0548 | `fix/cred-direct-flag-canary-20261223`（8133） | `6a5f63c739d65495fffcac98be6f36c939a976b6` | `43d4c15e` | direct-fetch flag canary spec；**生产 canary 仍 UNKNOWN，flag 默认关闭** |
| 0548 | settle | `b8c7d011` | 当前 beta 头 | 0548 批结算报告 |

**未进入 beta（源支仍在远端，均未删）**：

- `fix/branch-delete-shadow-20261223@8db81ff3d82c38d7b1ceb14c843088340c503f28`（0348 冲突跳过：registry/schema_v9_test）
- `fix/temp-key-s3-autoremove-gate-20261223@e7aaaae8dd7a35008777e1bbea0e584e51f76a3b`（0548 冲突跳过：registry/migration_ledger/schema_v9_test）
- `fix/channel-health-router-consume-20261223@faa4b0a946373587d6d1f185395b59ff353ab639`（0548 冲突跳过：migration_ledger）
- `fix/pipeline-events-retention-gate-20261223@ab5ea6c2f3149f8643e60f6df5ec8cc6746a3a89`（0548 冲突跳过：reconciler_owner/registry/compose/entrypoint/systemd/lanelledger 等；支内缺独立结算报告）

## 2. 发车前前置项（PASS / FAIL / UNKNOWN）

| # | 前置项 | 实测证据（确切命令/结果摘要，脱敏） | 判定 |
|---|---|---|---|
| 1 | Gate0 正条件 | 见 §0（lease/workspace 映射、git 仓、broker remote、空间 104G、capability 卫生） | PASS |
| 2 | SHA 与任务目标一致 | `ls-remote`：`main=493e724629e2f02c3265e2dbcece36e639317e60`，`beta=b8c7d011f1835a916d0c04cb28c3c456a1ce99e8`；与任务给定短 SHA 一致 | PASS |
| 3 | 8143 批次 0548 已在 beta | `git merge-base --is-ancestor daa3e749 beta`→`0`；`git merge-base --is-ancestor 6a5f63c7 beta`→`0`；`50ce1cbe`/`43d4c15e` 均在 beta 历史 | PASS |
| 4 | main/beta 合并预判 | `git merge-tree --write-tree origin/main beta`→`rc=0`，tree `050f72c70391d5d8eec163bdb737578d224da063`；main 是 beta 严格祖先 | PASS |
| 5 | 整树 build/vet 门 | `bash scripts/merge-gate.sh -C .`（22:50:11Z–22:53:44Z）：`BUILD_RC=0/BUILD_CLASS=PASS`，`VET_RC=0/VET_CLASS=PASS`，`MERGE_GATE=PASS` | PASS |
| 6 | registry 校验 | `python3 scripts/validate-lifecycle-registry.py`→`rc=0`，`GREEN ... rows=111 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=15 workaround=8` | PASS |
| 7 | 部署面静态检查/单测 | `generate_container_spec.py --check`→`rc=0`（13 services）；`test_reconciler_owner_deploy.py`→`rc=0`（Ran 19 tests OK）；`test_disk_retention_apply_r2.py -v`→`rc=0`（Ran 6 tests OK） | PASS |
| 8 | 迁移可在隔离 DB 成功 | beta 二进制 fresh DB + main18→beta19 升级均 `db migrate` `rc=0`，health `status=ok schema=19 binary=19`；`tasks/task_events` 存在 | PASS |
| 9 | 迁移后旧二进制回滚兼容 | main@493e724 二进制（schema 18）打开 beta 迁移后的 v19 DB：`db health` `rc=1`、`status=degraded`、`degraded_reason=schema_newer` | **FAIL（需 DB 快照恢复，见 §3）** |
| 10 | 生产 manifest / known-good 可读 | 常见状态路径 `deploy-rollback-point.json`/`known-good.json` 均不存在；本 executor 无控制面部署状态视图 | UNKNOWN |
| 11 | capability broker/doctor | `bridge cred doctor -json -capability-only`→`rc=0`，`ok=true ready=true mode=full`；env 7/7、helper+lease、gitconfig、broker-remote、broker healthz HTTP 200 均 ok | PASS |
| 12 | 当前 capability EXPIRES 余量 | 进程 env `BRIDGE_CRED_EXPIRES=2026-12-22T23:41:27Z`；22:47:25Z 观测余 **54m02s**（> deploy_agent 默认 15m） | PASS（时效性，部署时须重核） |
| 13 | 当前 capability MAX 余量 | 进程/lane.env `BRIDGE_CRED_MAX_EXPIRES=2026-12-23T04:12:01Z`；22:47:25Z 观测余 **5h24m36s**（> 默认 30m） | PASS（时效性，部署时须重核） |
| 14 | 任务描述 `10:05:52` MAX 窗口与 live 一致 | 描述按 CST(UTC+8)=`2026-12-23T02:05:52Z`；live=`2026-12-23T04:12:01Z`（12:12:01 CST），**live 晚 +2h06m09s**，proc/lane.env 同值 | **FAIL（描述值不一致；见 §4）** |
| 15 | lane.env 与进程 capability 身份一致 | 两者 lease/MAX/URL 一致，但 `TOKEN`/`ID`/`LANE` 不同，`EXPIRES` 相差 51s（file 600）；re-sign 须 fail-closed | **FAIL（re-sign HOLD；见 §4/§6）** |
| 16 | 生产控制面实际状态 | disk-retention 生产 apply 状态、cred-direct 10×60s canary/flag、生产 DB 当前 schema 均不可从本 executor 证明；cred-direct 报告明确 UNKNOWN、flag 关闭 | UNKNOWN |
| 17 | 真实容器/生产部署冒烟 | 本 executor `docker` 不存在；本 lane 禁止部署/改生产，未运行容器/生产冒烟 | UNKNOWN / NOT RUN |
| 18 | 分支删除/清理 | 按约束未尝试删除任何分支；10 个相关远端源支仍存在 | N/A（未执行） |

**冻结结论**：隔离树的代码/整树门/registry/隔离迁移/cred 活窗口满足发车技术前置；但**不是全绿无保留**：任务描述 MAX 时间和 live 不一致、lane.env 与进程能力身份不一致（仅 re-sign HOLD）、v19 迁移后旧二进制需配 DB 快照恢复、生产 manifest/控制面状态与 canary 仍 UNKNOWN。主会话部署时按 §3/§4/§5 执行与重核。

## 3. 冻结 SHA、回滚点与部署清单

| 用途 | SHA / 资源 | 说明与依据 |
|---|---|---|
| 冻结候选（发车载荷） | `b8c7d011f1835a916d0c04cb28c3c456a1ce99e8` | 实测 beta 头；冻结后不得静默移动；含 0348 + 0548 全部已合载荷 |
| 当前 main / 代码回滚点 | `493e724629e2f02c3265e2dbcece36e639317e60` | 提升前 main；任务称当前已部署 sha 且实测一致；**部署事实本身 repo 不可独立证明**，需 ops 记录 release id |
| 0548 前 beta 冻结点 | `418f5b65e99593b75a05e752d165463eb88a9ed7` | 仅用于区分 0548 增量/非生产回滚；不是当前生产回滚点 |
| 旧 beta 点 | `402746d5...` | 历史 merge-base，不是当前头，不应作为回滚/发车点 |
| 生产 manifest / 上一 known-good | UNKNOWN | executor 无控制面状态文件；发车前必须由 ops 记录当前 manifest、镜像/容器状态与 release id |
| DB 回滚资源 | 迁移前 DB 快照 | **必须**；见下方 schema 回滚实测 |

**部署清单（主会话执行/复核）**：

1. 再次 `git ls-remote` 核 `beta=b8c7d01`、`main=493e724`（或记录实际提升 SHA）；冻结期间禁止 beta 再移动；本报告 lane 不推 main/beta。
2. 在控制面记录当前 deploy manifest/release id 与容器/服务状态；本 executor 无 docker/manifest，不能代替。
3. 提升前备份统一 DB 并保留可恢复快照（当前 main 为 schema 18；beta 二进制为 schema 19）。实测：main 18->beta 19 迁移成功，但 **main 旧二进制打开 v19 DB 会 `degraded schema_newer` rc=1**；因此“换回 main 二进制”必须搭配**恢复迁移前 DB 快照**（或经批准/演练的 schema 回滚），不能只换镜像。
4. 实际部署窗口重读 `BRIDGE_CRED_EXPIRES` / `BRIDGE_CRED_MAX_EXPIRES`：按 `deploy/deploy_agent.py` 默认门限至少 `EXPIRES ≥15m` 且 `MAX remaining ≥30m`；不得按任务描述 `10:05:52` 硬钉窗口而不重核（§4）。
5. 若需 re-sign：先解决 lane.env 与进程 env 的 capability identity 冲突（§4 N2）；当前 **re-sign HOLD**；未执行任何生产 renew/issue/revoke。
6. 部署后验证 schema：`bridge db -db <db> migrate`（或部署流程内置迁移）后 `bridge db -db <db> health -json` 应 `status=ok schema=19 binary=19`；保留迁移前快照。
7. registry/env：确认 `BRIDGE_OWNER_TASKS` 默认 on（或明确按逃生开关设 `0/false/no/off`）及 compose/containers.spec/control.env.example/systemd/entrypoint/healthcheck 同步；确认未误配 retention apply 门禁/逃生产品 env。
8. retention 生产 apply 仍为 UNKNOWN（keeper/control-plane 负责核对 cron/systemd/policy；硬到期 2026-12-28；如需回滚 dry-run 用既有 `--exit-schedule`/开关）；cred-direct canary 仍 UNKNOWN 且 flag 默认 off，**不得标为 PASS**。
9. 容器/真实部署冒烟须在有 docker 的宿主机执行；本 executor 无 docker，本报告不声称已做容器/生产冒烟。
10. 禁止删除分支；本 lane 未尝试删除，所有源支保留待主会话按政策处理。

## 4. cred MAX `10:05:52` 窗口核对（脱敏）

观察时间：`2026-12-22T22:47:25Z`（`date -u`）；仅读时间戳/键名/相等性，不打印 token/URL path。CST 按 UTC+8 解释。

| 字段/比较 | 数值/结果 |
|---|---|
| 任务描述 MAX | `2026-12-23 10:05:52 CST` = `2026-12-23T02:05:52Z` |
| 进程 env `BRIDGE_CRED_MAX_EXPIRES` | `2026-12-23T04:12:01Z`（12:12:01 CST）；距观测时余 **5h24m36s** |
| `/tmp/.colab-lab/cred-broker/lane.env` MAX（mode 600） | `2026-12-23T04:12:01Z`（与进程 MAX 相同） |
| 描述 vs live MAX | live 晚 **+2h06m09s**；若按 US CST(UTC-6) 读描述=16:05:52Z 更晚且与所有 live 值不符，故按 UTC+8 仍不一致 |
| 进程 env `BRIDGE_CRED_EXPIRES` | `2026-12-22T23:41:27Z`；观测余 54m02s |
| lane.env `BRIDGE_CRED_EXPIRES` | `2026-12-22T23:42:18Z`；比进程晚 51s；观测余 54m53s |
| 身份一致性 | `LEASE/MAX/URL` 一致；`TOKEN/ID/LANE` 不一致（值未打印；token len=47，id len=12，lane 长度/前缀不记录） |
| broker 健康 | `bridge cred doctor` broker check：HTTP 200 JSON `ok=true` |
| deploy_agent 默认门限 | `min_cred_expires_min=15`、`min_cred_max_remaining_min=30`；22:47:25Z 快照两项均满足 |

**结论**：任务描述的 `10:05:52` 与当前 live MAX 不一致（live 更晚约 2h06m）；当前活窗口足够覆盖发车与默认 deploy_agent 门限，但属于动态租约窗口，**部署时必须以实时 `BRIDGE_CRED_*` 重核**。任何将 `10:05:52` 当硬过期/排程锚点的操作须先由 owner 确认时区与来源（既有 `cred-max-recheck-prep` 报告 N1 在本 lane 重新实测仍存在且差值扩大）。`bridge cred doctor` 的 `ready=true` 不检查过期/lane.env 一致性（既有 N3），不能单独作为窗口/身份证明。

## 5. 登记面清单（registry / env / 双写面 / 冲突面 / schema）

### 5.1 本 lane

| 面 | 改动/结论 | 理由/证据 |
|---|---|---|
| registry | 无 | 纯报告 lane，只新增本报告；不改 `docs/lifecycle-registry.md` / 生命周期项 |
| env | 无新增/修改 | 只读现有 `BRIDGE_CRED_*` 时间戳与 env 键名；未写生产 env，未输出凭据值 |
| 双写面 | 无 | 无 DB writer 路径改动；`trunk form` 只读计算，schema 迁测试只写会话临时 SQLite |
| 冲突面 | 只做只读预判，无写入 | `merge-tree` rc=0；未 merge/resolve/push main 或 beta |
| schema | 本 lane 无仓库 DDL 变更 | 仅在会话临时 DB 跑版本来回/升级验证，不改生产 DB |

### 5.2 beta 载荷（`493e724..b8c7d01`）登记面复核

| 面 | 载荷内容 | 证据 |
|---|---|---|
| registry | `docs/lifecycle-registry.md` 增 `BRIDGE_OWNER_TASKS` env 行与 `owner-tasks-off` kill-switch；更新 `reconciler-owner-shadow-tick` 写 tasks/task_events；更新 disk-retention 严格 heartbeat/硬到期/`--exit-schedule` | `git diff origin/main..beta -- docs/lifecycle-registry.md`；validator GREEN rows=111（§2 #6） |
| env | 新 `BRIDGE_OWNER_TASKS`（默认 on；0/false/no/off 只停 tasks/task_events），同步 compose/containers.spec/control.env.example/systemd/entrypoint/healthcheck；cred-direct 复用既有 `BRIDGE_CRED_DIRECT_FETCH`（默认 off）；retention 复用既有磁盘/应用门禁 env（`BRIDGE_DISK_RETENTION_DISABLED`、`BRIDGE_RETENTION_APPLY_DISABLED`、`BRIDGE_DISK_RETENTION_APPLY_ACK` 等） | `git diff origin/main..beta -- deploy docs/lifecycle-registry.md`；`generate_container_spec.py --check` PASS |
| 双写面 | task-tracking 由 reconciler-owner 单写者投影 `tasks/task_events`（claim fencing/append-only journal）；disk-retention 由 `deploy/disk-retention.py` 唯一破坏性写手，`retention-apply-prod.py` 仅编排/门禁/证据；cred-direct 仅 gitconfig/HTTP 路径，无新增生产 DB/keystore 双写 | `git diff --name-only origin/main..beta`；batch 0348/0548 报告 §4；本 lane 复核文件清单 |
| 冲突面 | main 是 beta 严格祖先，`merge-tree` rc=0（tree `050f72c7...`）；未合入的 4 支仍保留冲突面：branch-delete-shadow（registry/schema_v9_test）、temp-key（registry/migration_ledger/schema_v9_test）、channel-health（migration_ledger）、pipeline-events（reconciler_owner/registry/compose/entrypoint/systemd 等） | §1 跳过清单；§2 #4；`git ls-remote` 源支头仍一致 |
| schema | 新增时间戳迁移 `internal/bridgedb/migration_20261222180129_task_tracking_state_machine.go`（`tasks` 重建/迁移、`task_events`/索引/触发器，version 18->19），并同步 `migration_ledger.go`/`schema_verify.go`/`schema_v9_test.go`/task_tracking 文件；0548 两支零 DDL；跳过支的 migration（branch-delete `20261222182017`、temp-key `20261222185341`、channel-health ticker `20261222192632`）未合入 | §2 #8/#9；`git diff --name-only origin/main..beta` |

## 6. 测试与真实 CLI 冒烟（纯报告 lane 也实际执行了下列命令）

本 lane 未改产品模块，仅新增本报告；仍对冻结树 `b8c7d01` 在隔离 clone 内执行相关测试与真实 CLI。`GOCACHE` 复用共享预热缓存 `/tmp/.cache/go-build`，`TMPDIR`/`GOTMPDIR`/log/DB 在会话临时目录。**未运行 docker/生产部署/生产 retention/canary 冒烟**（无 docker、禁止改生产）。

| 模块/面 | 确切命令（cwd=`/work/bridge-trainb8c7`，除特别标注） | 脱敏结果 / rc |
|---|---|---|
| 整树门 | `TMPDIR=$SESSTMP MERGE_GATE_CACHE_DIR=/tmp/.cache/go-build MERGE_GATE_TMPDIR=$SESSTMP/gotmp bash scripts/merge-gate.sh -C .` | `BUILD_RC=0 BUILD_CLASS=PASS`、`VET_RC=0 VET_CLASS=PASS`、`MERGE_GATE=PASS`，`rc=0`（22:50:11Z–22:53:44Z） |
| 二进制品 | `TMPDIR=$SESSTMP GOCACHE=/tmp/.cache/go-build go build -o $SESSTMP/bin/bridge ./cmd/bridge` | `rc=0`，产出 31MB 临时 bridge |
| Go 相关测试 | `TMPDIR=$SESSTMP GOCACHE=/tmp/.cache/go-build go test ./internal/trunk ./internal/credtools ./internal/bridgedb -count=1 -timeout 10m` | `rc=0`：`trunk 1.257s`、`credtools 11.121s`、`bridgedb 13.936s` 均 ok |
| registry 校验 | `python3 scripts/validate-lifecycle-registry.py` | `rc=0`，`GREEN rows=111 ...` |
| 部署 spec/单测 | `python3 deploy/generate_container_spec.py --check`；`python3 deploy/test_reconciler_owner_deploy.py`；`python3 deploy/test_disk_retention_apply_r2.py -v` | 均 `rc=0`：13 services / Ran 19 OK / Ran 6 OK |
| 发车触发 CLI | `$SESSTMP/bin/bridge trunk form -change 8049=fix/artifact-spawn-oa-20261223 -change task-tracking=feat/task-tracking-state-machine-20261223 -change retention-prod=fix/retention-apply-prod-20261223 -change lane-queue-8064=fix/lane-queue-enable-r2-20261223 -change disk-retention-r2=fix/disk-retention-apply-r2-20261223 -change cred-direct-canary=fix/cred-direct-flag-canary-20261223 -batch 3 -oldest 15m -cap 0` | `rc=0`：`TRUNK_TRAIN=train:bridge:8049:6`、`REASON=batch`、`CHANGES=8049,cred-direct-canary,disk-retention-r2,lane-queue-8064,retention-prod,task-tracking` |
| 发车触发 CLI（oldest-age/cap） | 3 change + `-batch 5 -oldest 15m -cap 0`；4 change + `-batch 3 -oldest 15m -cap 2` | 均 `rc=0`：前者 `train:bridge:a:3 REASON=oldest-age`；后者 `train:bridge:a:2 REASON=batch CHANGES=a,b` |
| cred CLI | `$SESSTMP/bin/bridge cred doctor -json -capability-only` | `rc=0`，`ok=true ready=true mode=full version=dev`；checks env 7/7、helpers、gitconfig、broker-remote、broker healthz HTTP 200；不检查过期/文件一致性 |
| schema 迁移（fresh） | `$SESSTMP/bin/bridge db -db $SESSTMP/smoke/beta-b8c7-schema.db migrate -json`；`health -json`；sqlite 查表 | 均 `rc=0`：`schema=19 binary=19 status=ok`，`tasks`/`task_events` 存在各 0 行 |
| 升级/回滚兼容 | 从 `git archive origin/main` 构建 main@493e724 二进制；main migrate（schema18）→beta migrate 升级（schema19）→分别 health | main migration `rc=0 schema=18`；beta upgrade `rc=0 schema=19`；beta health `rc=0 status=ok`；**main health on v19 `rc=1 status=degraded degraded_reason=schema_newer`** |
| 冲突预判 | `git merge-tree --write-tree origin/main beta` | `rc=0`，tree `050f72c70391d5d8eec163bdb737578d224da063` |

说明：`trunk form` CLI 的 `-change` 语法无 P0 输入（继承自 8142 报告的新问题），本冒烟不证明真实 P0 优先单支行为；纯报告 lane 无“被修改模块”可测，上述为冻结树相关模块/真实 CLI 冒烟，并非生产端到端验收。

## 7. 新问题 / 复核发现

1. **N1 — 任务描述 cred MAX `10:05:52` 与 live 不一致（复核确认，非本 lane 代码问题；已 `lane_notify` milestone seq=1）**
   - 现象：描述按 CST=02:05:52Z；live proc/lane.env MAX=04:12:01Z（12:12:01 CST），晚 **+2h06m09s**。
   - 证据：§4；`bridge cred doctor` broker health 200，活窗口余量 5h24m36s/EXPIRES 54m02s（22:47:25Z）。
   - 影响：按描述排程/判过期会偏差；当前活窗口仍足够，但部署时须重核。
   - 建议：owner 确认描述时区/来源；发车以实时 env 为准并记录重核时间；不要打印凭据值。
2. **N2 — lane.env 与进程 capability 身份不一致（复核确认，既有问题；已 `lane_notify` milestone seq=1）**
   - 现象：两处 lease/MAX/URL 相同，但 `TOKEN/ID/LANE` 不同，EXPIRES 相差 51s；file mode 600。
   - 影响：任何 re-sign 若读错来源会作用到不同 lane/capability；当前 git/broker 能力仍可用，但 **re-sign HOLD**。
   - 建议：re-sign 前刷新/确认权威来源（优先由 lease watcher 原子更新，显式选源，不混用）。
3. **N3 — v19 迁移后旧二进制不可直接回滚（本 lane 新发现/部署约束；已 `lane_notify` milestone seq=2）**
   - 现象/证据：beta `binary_schema=19`；main@493e724 `binary_schema=18`；隔离 DB 升级到 19 后 main 二进制 `db health` 返回 `rc=1 status=degraded degraded_reason=schema_newer`（§6）。
   - 影响：若部署 beta 已执行迁移，仅换回 main 二进制不工作（旧二进制 fail-closed 降级）；数据回退风险。
   - 建议：发车前强制备份 DB；回滚方案写清“main 二进制 + 迁移前 DB 快照恢复”；部署后核 `schema=19/binary=19/status=ok`。
4. **N4 — 8142 train-check 报告分支未进 beta 且已落后当前 beta（发车资料陈旧；已 `lane_notify` milestone seq=1）**
   - 现象/证据：`fix/bridge-beta-train-check-20261223@0ee449236a11d5354d131aad21e7968f5bbbe981` 基于 main 分支、不在 beta 祖先；`beta...branch` 计数 `24 1`；报告冻结的是旧 beta `418f5b6`（12 commits），当前 beta 为 `b8c7d01`（24 commits vs main）。
   - 影响：直接引用 8142 报告会漏掉 0548 两支（disk-r2/cred-direct）与基线 merge；本报告为当前 b8c7 冻结清单。
   - 建议：主会话以本报告/实时 ls-remote 为准；8142 报告按流程并入或标注 superseded。

**继承/既有遗留（非本 lane 新引入，不计为本次新问题，但影响全绿判断）**：4 支源分支冲突未入 beta（见 §1/§5）；cred-direct 生产 canary 仍 UNKNOWN（flag 关闭，无 10×60s 证据）；disk-retention 生产 apply 状态 UNKNOWN；`trunk form` CLI 无 P0 输入；`cred doctor` 不检查 expiry/MAX/lane.env 一致性。

## 8. 自核与结算

- 本 lane 仅修改/新增报告文件，不修改产品代码/配置；所有测试与 CLI 均在隔离 clone/会话临时目录。
- 仅推 `fix/bridge-beta-b8c7-train-20261223`；未推/未合 `main` 或 `beta`；未删除任何分支。
- 报告/提交含 marker `BRIDGE-BETA-B8C7-TRAIN-DONE`；推送后以 `git ls-remote origin refs/heads/fix/bridge-beta-b8c7-train-20261223` 自核分支头，再发 `lane_notify(done)`。
- 当前状态：**已结算待合**；合并后才算完成。
