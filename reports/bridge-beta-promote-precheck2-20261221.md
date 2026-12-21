# bridge beta 整提定版复核（PRECHECK2）

- 任务分支：`fix/bridge-beta-promote-precheck2-20261221`（repo `bridge`）
- Marker：`BETA-PROMOTE-PRECHECK2-DONE`
- 隔离目录：`/work/bridge-precheck2-1203b`（唯一后缀 `1203b`，独立 clone，未使用共享 checkout）
- 会话临时目录：`/tmp/lane-1203b-precheck2/`
- 复核时间：`2026-12-21T04:32Z`（以下远端头均以该次 `ls-remote` 为准）
- 性质：**纯调查报告分支，无代码改动、无冒烟**（见 §8）

## 0. 结论摘要（给主会话的定版建议）

1. **当前 `beta@f821718a` 的合 main 机械条件 GO，但整提定版放行更新为 HOLD。**
   - `main=f3d96344` 是 `beta=f821718a` 的**严格祖先**，`main` 相对 `beta` **领先 0 / 落后 192**，`merge-tree --write-tree origin/main origin/beta` **rc=0 无冲突**。
   - 但 keeper 12:03 所说的 `beta=dc9ed49f` 已是旧头；beta 已前进到 `f821718a`，并入 dynconc（schema **v12**，不是 v11）。
   - **7433 schema-rollback 载荷未入 beta（待合）**；**7435 zombie 修复支未入 beta（待合）**；**7437 dash-collect 未入 beta（待合）**。三者对当前 beta 的 `merge-tree` 均 rc=0，可合但尚未合。
   - `beta@f821718a` 实测 `go build ./...` **rc=1**（zombie 混包仍红）；zombie 审计的 F1/F2 运行时代码也仍未修。
   - 7434 FI 的**代码合并结果 `dc9ed49f` 已在 beta 祖先链**，但 FI 的**报告支 `eebde91b` 未入 beta**（纯报告待合）。
   - 当前远端未见 `fix/merge-bridge-batch-fj-20261221` 引用；7446 FJ 的合并状态标 **UNKNOWN/未可证**，不把“在飞”当已合。
2. **建议顺序**：先在主会话流程合入 7433/7435/7437（以及按需合 FI 报告支）到 beta，保持一次合并推送规则并复验新 beta 头；再跑 `go build ./...`、关键测试/schema v12 实际 dry-run 冒烟与 canary；之后重新 pin 新 beta 头再给整提 GO。**部署继续 HOLD**，本轮不部署、不推 main/beta。
3. **不自行设置槽位帽**：本报告只承认外部硬限制与实测失败，不估算并发/槽位上限。

## 1. Gate0 与会话约束核对

| 检查 | 实测 |
| --- | --- |
| `/work` / 仓库 | `pwd=/work/bridge`，`/work` 存在，`git rev-parse --is-inside-work-tree` 输出 `true`。 |
| 隔离目录 | 重新 clone 到 `/work/bridge-precheck2-1203b`（唯一后缀 `1203b`）；会话临时目录 `/tmp/lane-1203b-precheck2/`；未共用 checkout。 |
| remote / insteadOf | `credential.helper=!cred-git-helper`；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 覆盖 `https://github.com/` 与 `git@github.com:`（cnb 同理由 broker 重写）；origin 为 broker 地址，未匿名直连 GitHub 私仓。 |
| 磁盘 | `df -h /work`：`overlay 108G 3.3G 105G 4% /`，可用 105G ≥ 20G。 |
| 凭据 | 只经 capability broker/helper；报告与命令未写入任何 token。观测到 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`、`BRIDGE_CRED_EXPIRES=2026-12-21T05:25:00Z`（仅元数据，无凭据值）。 |
| 主机名 | 12 位十六进制主机名未作为沙箱判据；正面证据是 `/work`、隔离 clone、broker remote 与磁盘。 |
| 范围 | 只读 git/静态核对与 beta 树只读构建失败复现；未部署、未重启、未改生产配置、未打开生产 DB、未删分支、未推 `main`/`beta`。 |

## 2. 冻结头与祖先关系（ls-remote 实测）

| 引用 | 实测 head | 说明 |
| --- | --- | --- |
| `refs/heads/main` | `f3d96344f2c4161f9efa5454f066d4bbc948657c` | 与开工一致 |
| `refs/heads/beta` | `f821718ad6425071b312e941acb3a5929064dd3c` | 已前进；merge dynconc（lanes 7427，shadow only），schema v12 |
| `fix/beta-promote-schema-rollback-20261221` | `976056051cb892fc6def97441b41d5f057a92faf` | 7433；2 个独有提交（`da584276` + 报告注记 `97605605`），**未入 beta** |
| `fix/merge-bridge-batch-fi-20261221` | `eebde91b3e7ce89400edc08612d39be9d35de9ee` | 7434；仅 1 个报告文件提交，**未入 beta**；其 merge 结果 `dc9ed49f` 在 beta 祖先链 |
| `fix/zombie-freeze-pkg-20261221` | `5a2531bcc96dc07ff2c46aed435ddd9455fb47bf` | 7435；仅将混包 overlay 测试移入 `testdata/`，**未入 beta** |
| `fix/dash-collect-verify-20261221` | `c27996254643c74e94fbb320ab45220d8050eb43` | 7437；`dash/supply` 口径修复 + 报告/脚本，**未入 beta** |
| `feat/dynamic-concurrency-controller-20261221` | `e14c5fbc…` | 已在 beta 祖先链（`branch_in_beta rc=0`） |
| `fix/merge-bridge-batch-fj-20261221` | 无远端引用 | 7446 FJ 在飞状态无法从远端证实，标 UNKNOWN |

### 2.1 main ↔ beta

- `git merge-base --is-ancestor origin/main origin/beta` → **rc=0**（main 是严格祖先）。
- `git merge-base --is-ancestor origin/beta origin/main` → **rc=1**。
- merge-base = `f3d96344f2c4161f9efa5454f066d4bbc948657c`（即 main 头）。
- `git rev-list --left-right --count origin/main...origin/beta` = `0 192`：**main 领先 0 / 落后 192；beta 领先 main 192 个提交**。
- `git merge-tree --write-tree origin/main origin/beta` → **rc=0**，无冲突；输出树 `b3511bb89cc867dc16c7e6ad4daf32b9ac662e5c` 等于 beta 树（main 树 `c023910e…`）。
- `git diff --shortstat origin/main..origin/beta`：`247 files changed, 31018 insertions(+), 463 deletions(-)`。

### 2.2 各待合/报告支相对当前 beta

| 分支 | merge-base | 计数（beta 独有 / 分支独有） | 是否在 beta | `merge-tree --write-tree origin/beta <branch>` |
| --- | --- | --- | --- | --- |
| 7433 schema-rollback `9760560` | `fc3d00a5` | `20 / 2` | 否（rc=1） | **rc=0** 无冲突，树 `239ebb6f…` |
| 7435 zombie-pkg `5a2531b` | `fc3d00a5` | `20 / 1` | 否（rc=1） | **rc=0** 无冲突，树 `11dfb97f…` |
| 7437 dash-collect `c279962` | `fc3d00a5` | `20 / 1` | 否（rc=1） | **rc=0** 无冲突，树 `bcca3ede…` |
| 7434 FI 报告支 `eebde91` | `dc9ed49f` | `5 / 1` | 否（rc=1） | **rc=0** 无冲突，树 `6d1c4139…` |
| 7427 dynconc `e14c5fb` | `e14c5fbc` | `1 / 0` | **是（rc=0）** | 已合入 beta |

## 3. GO / HOLD 判定表

| 判断项 | 实测/证据 | 判定 |
| --- | --- | --- |
| main 是否 beta 严格祖先 | `main_in_beta rc=0`、`beta_in_main rc=1` | **PASS** |
| main 领先/落后 | main 领先 0、落后 192（beta 超前 192） | **PASS** |
| main↔beta `merge-tree` | rc=0，无冲突，结果树=beta 树 | **PASS** |
| schema 回滚载荷是否已入 beta | 7433 支 `9760560` 不在 beta 祖先链；分支基于旧 beta `fc3d00a5`，落后 20、独有 2 提交；merge-tree rc=0 | **FAIL/HOLD（待合）**；分支自身为可合候选 GO |
| schema v11/v12 回滚与快照序 | 当前 beta `CurrentSchemaVersion=12`（v8 lane queue、v9 supply watermark、v10 sched telemetry、v11 executor heartbeat、v12 dynconc）；beta `TestSchemaV9MigrationAndRollbackOrder` 源码按 v12→v11→v10→v9 删除/回退到 v8 后再启旧二进制；7433 的 `dbsnap.py` 用 `MAX(schema_migrations)` 动态取快照版本，`switch.py` 恢复顺序为停旧服务→校验快照→恢复 DB（WAL/SHM 一并移开并校验 integrity/schema）→再启旧容器 | **合同/源码核对 PASS；v12 运行实证 UNKNOWN**（7433 分支报告只实测合成 v10；报告误标 dynconc 为 v11，见 §6） |
| zombie 是否已修 | **否**：beta 树 `go build ./...` 实测 rc=1（混包失败）；7435 修复支未入 beta；F1/F2 运行时代码在 beta 仍存在（`attach` 仅 `wasFrozen` 才 `thaw`、心跳读循环直接 `a.write`；无 `BRIDGE_ACP_MAX_SILENCE`/`lastDataAt`），F3/F4 也未见修复提交 | **FAIL/HOLD** |
| dash-collect 7437 | 分支未入 beta，合并候选 merge-tree rc=0；报告自述目标包测试/脚本通过，但 beta 构建仍红 | **待合（HOLD）**；分支合入候选 GO |
| 7434 FI 报告支 | 代码合并结果 `dc9ed49f` 已在 beta；报告支 `eebde91b` 未入 beta，仅新增 1 个报告文件，merge-tree rc=0 | 代码合入 **已闭环**；报告若要求随 beta 需另合（可合） |
| 7446 FJ 合并批 | ls-remote 无 FJ 分支；7427 已在 beta，7435/7437 不在 beta | **UNKNOWN/未完成**，不冒充已合 |
| 整提定版（当前 beta@f821718a） | 机械合并条件 PASS；但已结算载荷 7433/7435/7437 未入 beta，构建红、F1/F2 未修、v12 回滚未实跑 | **HOLD（条件性：先合待合支并复验后重 pin）** |
| 部署 | 本 lane 禁止部署 | **HOLD** |

## 4. schema 回滚与快照顺序复核

1. **版本现状**：`internal/bridgedb/schema.go` 常量实测为 `laneAuthoritySchemaVersion=8`、`supplyWatermarkSchemaVersion=9`、`schedTelemetrySchemaVersion=10`、`executorHeartbeatSchemaVersion=11`、`dynconcSchemaVersion=12`。当前 beta 实际是 **v12**；keeper 状态与 7433 报告里提到的 v11 已过时/误标。
2. **回滚顺序合同（beta 测试源码）**：`TestSchemaV9MigrationAndRollbackOrder` 明确先停 writer，再按新→旧删除：v12 `dynconc_*` 与 `schema_migrations=12` → v11 `executor_heartbeat_state`/11 → v10 telemetry/10 → v9 watermark/9，验证 `MAX(version)=8` 且 v9 表消失，再从 v8 前向重放 v9 不漂移。顺序符合“新表先删、旧二进制最后启动”。
3. **7433 快照/恢复实现（代码核对）**：
   - `deploy/deploy_chain/dbsnap.py:55` 快照 schema 版本来自 `SELECT COALESCE(MAX(version),0) FROM schema_migrations`，不硬编码 v10，因此对 v12 会记录 12。
   - `deploy/deploy_chain/switch.py:220-242`：有 `db_snapshot` 时先 `verify_db_snapshot`，`execute` 路径先停止待替换服务，再 `restore_db_snapshot`，打印 `DB_ROLLBACK_OK`；之后循环启动旧容器/恢复文件。
   - `restore_db_snapshot` 复制快照、校验 sha256、把当前 DB 与 `-wal/-shm` sidecar 移开、原子替换、校验 `integrity_check=ok` 与恢复后 `schema_version` 等于快照值。
4. **证据缺口**：7433 分支测试只模拟 v10 迁移后恢复 v8，未在真实 v12 合成库上跑过；报告注记把 `f821718` 的 dynconc 写成 “schema v11”，实际是 v12。机制上动态 `MAX` 应覆盖 v12，但**部署前必须用 v12 实际 DB/快照做一次 dry-run/回滚实跑**，否则 v12 生产路径保持 UNKNOWN，不能拿 v10 结果冒充 v12 PASS。

## 5. 构建实测与 zombie 状态

在独立 worktree（`/tmp/lane-1203b-precheck2/beta`，`origin/beta@f821718a`）只读复现：

```text
$ TMPDIR=/tmp/lane-1203b-precheck2 go build ./...
found packages server (attach_revive_test.go) and sessionclient (pump_no_progress_test.go) in scripts/acceptance/zombie-freeze-20261221
rc=1
```

- beta 树中 `scripts/acceptance/zombie-freeze-20261221/` 仍直接放着 `attach_revive_test.go`、`pump_no_progress_test.go`、`sync_stop_test.go`，与 shell 同目录导致混包。
- 7435 分支 `5a2531bc` 只把 3 个 `_test.go` 移到 `testdata/` 并改 `acceptance.sh`；**不是 beta 祖先**，merge-tree rc=0，待合。
- 运行时代码复核：beta 的 `internal/server/session.go` 仍是 `attach` 仅在 `wasFrozen` 时 `thaw()`、`TypeHeartbeat` 在读循环直接 `a.write(...)`；未出现 `BRIDGE_ACP_MAX_SILENCE`/`lastDataAt`/pump no-progress 修复。故 zombie-freeze 审计的 **F1/F2 未修**，F3/F4 亦未见修复提交。
- keeper 外部状态“7430 complete119 zombie 已停 39min”不是本仓只读可验证项，标外部运维态/UNKNOWN；它与 F1/F2 未修叠加，不支持现在放行部署。
- keeper 外部状态“leases colab active4/kaggle2、relay_agents 表为空”同样未在本环境独立验证；报告不据此推算槽位上限，只把它作为外部硬限制/实测态参考。

## 6. 新问题（本轮复核发现/更新）

1. **beta 已前进且 schema 版本变了**：`beta` 从 keeper 的 `dc9ed49f` 前进到 `f821718a`（合入 7427 dynconc），schema 由 v11 升到 **v12**。旧报告/旧决策若按 `dc9ed49f` 或 v11 定版会过期。
2. **7433 报告文字误标 v12 为 v11**：`97605605` 的 diff 写“含 dynconc schema v11 合并……因此同样覆盖 v11”，但 beta 实际常量 `dynconcSchemaVersion=12`、beta 测试删除顺序也从 v12 开始。机制动态 `MAX` 仍成立，但报告版本/实测矩阵需更正，且 v12 快照回滚尚无运行实证。
3. **7433/7435/7437 均未入 beta**：三者各自 merge-tree 无冲突，但都基于旧 beta `fc3d00a5`、落后 20；需要主会话/FJ 一次性或按批合入并复验；本 lane 只推报告支，未代为合并。
4. **7446 FJ 远端不可证**：ls-remote 无 `fix/merge-bridge-batch-fj-20261221`；7427 已入 beta，7435/7437 未入 beta；FJ 状态保持 UNKNOWN，不能按 keeper“在飞”当作已完成。
5. **7434 FI 报告支仍悬空**：代码合并 `dc9ed49f` 已在 beta，但报告提交 `eebde91b` 不在 beta；若要求报告随 beta，需再合此报告支（merge-tree rc=0，仅 1 个报告文件）。
6. **zombie 构建仍红、运行时 F1/F2 仍存在**：`go build ./...` rc=1；7435 只解决测试混包且未合；F1/F2 未见修复。部署 F1/F2 风险不能被“7435 已结算”掩盖。
7. **外部并行状态未在本仓复验**：7438 oa-d/7444 newapi 等跨仓状态、cred resign 约 16:14 复查、生产 leases/relay_agents/僵尸停时均为 keeper 外部上下文，本报告不冒充实测。

## 7. 更新后的 Canary / 放行清单（本 lane 未执行）

> 以下交主会话/部署 lane；纯报告不执行部署。**不设估算槽位帽，只按外部硬限制与实测失败判定。**

- [ ] **冻结头**：重新 `ls-remote` 冻结部署 beta/main 头；重核 main 严格祖先、领先/落后、`merge-tree`；确认目标树与报告 pin 一致。
- [ ] **待合载荷闭环**：7433 schema-rollback、7435 zombie-pkg、7437 dash-collect 合入 beta（及按需 FI 报告支）；确认 FJ 结算/目标头；合后 `go build ./...` 必须 **rc=0**（当前 rc=1），关键包测试与接口/启动冒烟再跑。
- [ ] **schema v12 快照回滚真跑**：在真实 v12 数据库副本/隔离环境执行预部署快照（记录 `schema_version=12`、integrity、sha256），再执行停 writer→恢复快照（含 WAL 安全处理/校验）→启旧二进制；确认无 `schema_newer/degraded`，并更正 7433 报告 v11→v12 标注；v10 结果不得替代 v12 证据。
- [ ] **zombie/僵尸风险门**：部署前明确 F1/F2（及 F3/F4）修复状态或隔离策略；确认无 7430 complete119 类长期停住会话/假活连接；不得用“测试混包支已合”冒充运行时 F1/F2 修复已验。
- [ ] **部署 canary gate**：真实运行 `deploy_canary_gate.py`，使用真实 `--tag/--sha256/--image-before/--image-after/--rollback-manifest/--rollback-dry-run`、真实 broker gitconfig、四仓（bridge/colab-lab/one-agent/newapi）独立 exact capability 正向读 + 越权负向拒绝（含 delete/merge 形状检查不得越权成功）、spawn/transcript 真实增长、DB 记录与 alarm。三态：rc=0 PASS；rc=1 FAIL 触发自动回滚+报警+DB；rc=3 UNKNOWN 停放不推进不回滚+报警+DB。
- [ ] **spawn 连续 20 路 canary**：连续 20/20 真实新 spawn 均有 external 结算、零无 external、零静默 cancelled/capability_unavailable；覆盖正常、checkout_not_ready 换端、agent_probe_failed 换端、全候选失败回排队、UNKNOWN 由真实 clone 兜底；任一路失败停止并回滚，修复后从第 1 路重计，禁止拼凑 20 路。
- [ ] **dash/collect 部署后验收**：合入 7437 后跑 `scripts/acceptance-dash-collect-postdeploy-20261221.sh`（只读核对 cron 与仓库源一致、各域 observation 新鲜度、逐池 relay 口径、`local/resident→resident`、未观测保持 UNKNOWN 不给 0、device no_data 且无 relay_agents）；生产 `/api/state` 与 `bridge.db` 交叉核对，UNKNOWN 不冒充 PASS。
- [ ] **dynconc shadow 边界**：确认仅 shadow/不真实派发；观测 shadow 记账与 pause/resume/清理；不启用未放行的 real 模式，不自行估算槽位/容量。
- [ ] **凭据/清单/回滚点**：确认 capability broker/cred lease（含 keeper 约 16:14 的 resign 复查）、生产 manifest 五件套/config diff/known-good/回滚点不再是 UNKNOWN；确认 pi-acp artifacts 403/consumer pin 等既有 HOLD 已闭合或被隔离，否则继续 HOLD。
- [ ] **生产运维态核对**：`relay_agents` 空、leases 数量、长期停住 zombie 等以生产只读查询/外部观测为准；任何实测失败即阻断，不猜数。

## 8. 冒烟

**纯报告分支，无冒烟。** 本分支仅新增本报告文件，无代码改动；未执行启动、关键路径或接口冒烟，未跑本支构建/单测。§5 的 `go build ./...` rc=1 是对 beta 树的只读失败复现，不是本支冒烟，也未计作 PASS。

## 9. 结算

- 仅推送本报告分支 `fix/bridge-beta-promote-precheck2-20261221` 到 origin；**未推 main/beta、未删除任何分支、未部署/重启/改生产配置**。
- 推支后以 `git ls-remote refs/heads/fix/bridge-beta-promote-precheck2-20261221` 与本地 `HEAD` 一致为准；`lane_notify` start（seq=1）、milestone（seq=2）已发，推支后 done（marker=`BETA-PROMOTE-PRECHECK2-DONE`）。
- 本报告纯报告无冒烟，不按 DONE 冒烟门槛主张模块冒烟 PASS。

BETA-PROMOTE-PRECHECK2-DONE
