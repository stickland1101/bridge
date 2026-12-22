# 结算：pipeline auto-deploy 整链接线检查

- Lane：`fix/pipeline-autodeploy-wiring-check-20261223`
- 隔离目录：`/work/bridge-pipelinewire-20261223-eb5c`（唯一后缀；会话临时目录 `/tmp/pipelinewire-20261223`）
- 基线：`origin/main` @ `493e724629e2`（Merge PR #68 from beta）
- 代码 head（本报告前一个提交）：`93fa5518fc2e7745e83b2f18d1e58eda15d12bfe`
- marker：`PIPELINE-AUTODEPLOY-WIRING-CHECK-DONE`
- 结论：**owner/reconciler、host agent 认领、逃生开关四段都有真实执行证据；发现并修复 3 类接线缺口：owner shell 的 12 个 env 未登记、`train_changes` 未进入 healthcheck/两个冷启动冒烟/状态读取、两处设计文档与真实 v14 schema 矛盾。自动认领未在生产启用，未写生产库，未动 `main`/`beta`。drill-r2 结算分支仍未合并；真实生产两班换班与坏镜像回滚仍为 UNKNOWN，本 lane 未执行。**

## 1. 范围与 pinned context

| 项 | 本次事实 |
|---|---|
| `8135@9917302` | `9917302` 已定位：`fix/pipeline-deploy-drill-r2-20261223` 的远端 tip `991730219e46d0...`，subject `docs(pipeline): settle rollback tri-state drill R2`，**不是** `main` 的祖先（`merge-base --is-ancestor` = no）。`8135` 在仓库中没有直接对象；只在旧报告文本里出现，按 lane/issue 引用处理，不臆造成 commit。 |
| drill-r2 结算 | 该分支报告自称 shadow 演练 PASS、真实生产两班换班仍 UNKNOWN、待合并。本 lane 只读该分支，不合并、不改写。 |
| 真实行数 `2804 / 11966 / 222` | 来自任务书 pinned context（rows / pipeline / dash_snapshots）。本 lane 未连接生产 DB，未独立复测；不把任务书数字当成自己的测量值。 |
| 自动认领 | **未启用**。本 lane 没有 truthy 的 `PIPELINE_ENABLED`；仅在隔离 DB 的测试里分别验证 OFF 与 ON 两条路径。 |

## 2. Gate0

| 检查 | 结果 |
|---|---|
| 宿主 | `hostname=6f82c4b397a9`，不是控制面 `hcss-ecs-47d5` |
| `/work` | 存在；`overlay 108G 3.6G 105G 4% /`，`free_bytes=111859294208`（>= 20 GiB） |
| git 仓 | `git_top=/work/bridge-pipelinewire-20261223-eb5c`，是隔离 clone，不是共享 checkout |
| 远端 | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`insteadOf` 把 `https://github.com/`、`git@github.com:` 重写到 broker，未匿名直连 github.com |
| 凭据 | 只经 capability broker；日志/报告不含凭据值 |
| 临时目录 | `/tmp/pipelinewire-20261223/{logs,smoke}`，会话专属 |
| 取数限制 | 只对 pinned 分支做 depth-1 fetch；未用 `--no-filter` / `--unshallow` / `--find-object` |

## 3. 整链接线矩阵

| 环节 | 真实执行证据 | 判定 |
|---|---|---|
| owner 物化（pipeline rows） | `scripts/reconciler-owner-coldstart-smoke.sh` 真启 entrypoint + 真 `bridge` 二进制；`healthcheck_rc=0`，`changes=1 trains=1 train_changes=1 pipeline_events=2` | PASS |
| 显式 `train_changes` 关系 | 同一冒烟真读 DB：`row train_changes=('train:lane-coldstart-smoke-20261221', 'lane-coldstart-smoke-20261221', ..., 'reconciler-owner')`，join 到 `trains`/`changes` | PASS |
| reconciler kill switch | 新增 `BRIDGE_RECONCILER_ENABLED=0` + `ONCE=1`：entrypoint rc=0、不调用 bridge、healthcheck rc=0（healthy-idle） | PASS |
| pipeline 逃生开关 | 同一 DB fresh run：基线 `changes/trains/train_changes/pipeline_events=0` 且 `lanes/lane_queue/lane_bindings=1`；`escape_switch=PASS`、`escape_healthcheck_rc=0` | PASS |
| pipeline 正路径 | `RESULT=PASS pipeline_tables_realrows_coldstart`；round1/2/4 均有 `train_changes=1`，无重复增长 | PASS |
| host agent 认领 OFF | 真 `deploy_agent.py serve --once`：`PIPELINE_ENABLED=0` + `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=1` → `pipeline_enabled=false, auto_claim=false, claimed=null`，请求仍 `DEPLOY_READY` | PASS |
| host agent 认领 ON | 同一真实 CLI：`PIPELINE_ENABLED=1` → `auto_claim=true`，`claimed.sha` 命中，请求转 `CLAIMED`；Docker 不存在，故只证明认领，不证明部署 | PASS（认领）/ UNKNOWN（真实部署） |
| unset 语义 | 两者都不设：`pipeline_enabled=true` 但 `auto_claim=false`、不认领，请求保持 `DEPLOY_READY` | PASS |
| systemd 默认关闭 | 真 CLI 消费 unit 的 `ExecStart`/`Environment`：`PIPELINE_ENABLED=0`、`AUTO_CLAIM=0`，不认领 | PASS |
| deploy-agent 逃生开关 | `BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH` 的审计旁路单测：`escape_hatch.used=true`、`bypassed=['forced gate']`、meta 记录；它是审计旁路，不是 kill switch | PASS（代码路径；Docker 为 FakeDocker，不是真实部署） |
| registry | baseline 缺 12 个 owner shell env；补齐后 `validate-lifecycle-registry.py` GREEN，新增覆盖测试通过 | PASS |

## 4. 失败先行的缺口清单

| # | 先行失败证据 | 缺口 | 最小修复 | 修复后 |
|---|---|---|---|---|
| G1 | 对 `HEAD~1` 的 registry 运行 env 覆盖：`missing_count=12`（`BRIDGE_BIN`、`BRIDGE_DISPATCH_LEDGER`、`BRIDGE_LANE_INBOX`、`BRIDGE_LANE_QUEUE`、`BRIDGE_PLAN_PATH`、`BRIDGE_RECONCILER_HEALTH_MAX_AGE`、`BRIDGE_RECONCILER_INTERVAL`、`BRIDGE_RECONCILER_MODE`、`BRIDGE_TASKS`、`CODEG_ACP_TRANSCRIPTS`、`CODEG_DB`、`HOME`） | `docs/lifecycle-registry.md` 的 env 表没有覆盖 owner entrypoint/healthcheck 实际读取的变量 | 补 12 行，并给 `BRIDGE_DB` / `BRIDGE_OWNER_*` / `BRIDGE_RECONCILER_*` 补 healthcheck 行号 | env 表 32 → 44 行；`test_owner_shell_env_is_registered` 通过，missing=0 |
| G2 | 基线 healthcheck 只要求 `changes/trains/pipeline_events`；两个冷启动冒烟和状态读取也没有 `train_changes`，但 owner 实际写入 1 行 | `train_changes` 是显式关系表，health/smoke 却可能在全零时仍绿 | healthcheck 加 `train_changes`；两个冒烟加计数、关系 join、cardinality、escape=0；状态读取加该表 | 冒烟 `train_changes=1`；health `rc=0`；escape `train_changes=0` |
| G3 | `docs/bridge-unified-db-design.md:28` 与 `docs/trunk-based-design-20261222.md:23` 写 “没有/故意没有 train_changes”，但迁移 `20261222072121_train_changes` 与 `pipeline_test.go` 明确锁定该表 | schema 文档与真实 schema 矛盾，复盘时会把正常关系行当成错误 | 只改文档：说明显式 join/reconciliation 行存在，仍以 `trains.change_id` 为当前关系，历史在 `pipeline_events` | 文档与 `schema_verify.go` / `lifecycle-registry.md:86` 一致 |

## 5. 登记面清单

| 面 | 本次改动 | 证据/边界 |
|---|---|---|
| registry | env 表新增 12 行，更新 5 行 consumer 行号；生命周期行数不变 | `GREEN registry=docs/lifecycle-registry.md rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=23 shadow=15 workaround=8`；env 覆盖测试 missing=0 |
| env | 新增登记：`BRIDGE_BIN`、`BRIDGE_RECONCILER_MODE`、`BRIDGE_RECONCILER_INTERVAL`、`BRIDGE_RECONCILER_HEALTH_MAX_AGE`、`HOME`、`CODEG_ACP_TRANSCRIPTS`、`BRIDGE_LANE_INBOX`、`BRIDGE_DISPATCH_LEDGER`、`BRIDGE_TASKS`、`CODEG_DB`、`BRIDGE_LANE_QUEUE`、`BRIDGE_PLAN_PATH` | 默认值来自 entrypoint/compose；`PIPELINE_ENABLED` 语义未改：unset → pipeline_enabled=true、auto_claim=false；只有显式 truthy 才启用认领 |
| 双写面 | 无生产 writer；只写隔离 clone 与 `/tmp/pipelinewire-20261223` 下的临时 SQLite/JSONL | owner 是统一 DB 单写者；未连接生产 DB |
| 冲突面 | 只推 `fix/pipeline-autodeploy-wiring-check-20261223`；不推 `main`/`beta`，不 force，不删分支 | 冒烟只写临时目录，未写任何 git ref；pinned 分支只读 |
| schema | 未新增迁移、未改 DDL；确认 `20261222072121_train_changes` 的 13 列与 3 个索引，关系行与 `trains.change_id` 同批 reconcile | `go test ./internal/bridgedb` rc=0；文档矛盾已修正 |

## 6. 冒烟（模块 / 确切命令 / 原始结果）

`DIR=/work/bridge-pipelinewire-20261223-eb5c`；`TMPDIR=/tmp/pipelinewire-20261223`；`BRIDGE_BIN=/tmp/pipelinewire-20261223/bridge`。

| 模块 | 确切命令 | 原始结果（脱敏） |
|---|---|---|
| owner 冷启动 | `cd $DIR && TMPDIR=/tmp/pipelinewire-20261223 BRIDGE_BIN=/tmp/pipelinewire-20261223/bridge bash scripts/reconciler-owner-coldstart-smoke.sh` | `RC=0`；`healthcheck_rc=0`；`count changes=1 trains=1 train_changes=1 pipeline_events=2` |
| pipeline 真行 + escape | `cd $DIR && TMPDIR=/tmp/pipelinewire-20261223 BRIDGE_BIN=/tmp/pipelinewire-20261223/bridge bash scripts/pipeline-tables-realrows-coldstart-smoke.sh` | `RC=0`；`round1_count_train_changes=1`；`escape_count_train_changes=0`；`RESULT=PASS pipeline_tables_realrows_coldstart` |
| owner deploy wiring | `cd $DIR && python3 deploy/test_reconciler_owner_deploy.py` | `RC=0`；`Ran 20 tests ... OK` |
| pipeline enabled wiring | `cd $DIR && python3 deploy/test_pipeline_enabled_wiring.py` | `RC=0`；`Ran 4 tests ... OK` |
| deploy agent wiring | `cd $DIR && python3 deploy/test_deploy_agent_wiring.py` | `RC=0`；`Ran 3 tests ... OK` |
| systemd installer wiring | `cd $DIR && python3 deploy/test_install_deploy_agent.py` | `RC=0`；`Ran 4 tests ... OK` |
| deploy-agent escape hatch | `cd $DIR/deploy && python3 -m unittest test_deploy_agent.Layer1AndRollbackTest.test_escape_hatch_bypasses_gate_with_audit` | `RC=0`；`Ran 1 test ... OK` |
| registry validator | `cd $DIR && python3 scripts/validate-lifecycle-registry.py` | `RC=0`；`GREEN ... rows=110 cap=42 ...` |
| registry 自测 | `cd $DIR && python3 scripts/validate-lifecycle-registry.py --self-test` | `RC=0`；4 个 RED fixture + `GREEN positive fixture: 3 rows valid` |
| Go build | `cd $DIR && go build ./cmd/bridge` | `RC=0` |
| Go 关键包测试 | `cd $DIR && go test ./cmd/bridge ./internal/lanelledger ./internal/bridgedb -count=1` | `RC=0`；`ok cmd/bridge 101.188s`、`ok lanelledger 5.534s`、`ok bridgedb 21.537s` |

不是只跑 unit/build：前两项真实启动 entrypoint 与 `bridge` 二进制，host agent 两项真实启动 `deploy_agent.py serve --once`。escape hatch 一项使用 FakeDocker，只能证明审计旁路逻辑；真实 Docker 部署未执行，保持 UNKNOWN。

## 7. 新问题

1. **compose 展开变量仍未全登记**：`deploy/docker/compose.control.yml` 有 47 个 `${...}` 名，其中 34 个不在 env 表；包含 8 个 owner pass-through 别名（`BRIDGE_RECONCILER_DB`、`..._TRANSCRIPTS`、`..._INBOX`、`..._DISPATCH_LEDGER`、`..._TASKS`、`..._CODEG_DB`、`..._LEGACY_DB`、`..._MEM_LIMIT`）以及 dash/relay/mcp/memory-limit 等。它们不是本次 owner shell 缺口的同一层，但会让“所有 env 已登记”的说法不成立；本 lane 只登记了 owner 实际读取的名字，未扩大范围。
2. **真实生产演练仍 UNKNOWN**：drill-r2 只是 shadow 演练；真实两班换班和真实坏镜像回滚没有执行。自动认领继续关闭，不把 UNKNOWN 写成 PASS。
3. **drill-r2 分支待合并**：`9917302` 不在 `main`，且其基线早于当前 `493e724`；合并/重跑顺序不由本 lane 决定。
4. **`8135` 引用不可解析**：仓库中没有对应对象；若它是外部 lane/issue 号，需要在控制面留档，而不是在仓库里猜。

## 8. 边界与交接

- 未在生产启用 auto-claim；未部署；未写生产 DB；未动 `main`/`beta`；未 force-push。
- 只推 `fix/pipeline-autodeploy-wiring-check-20261223`。代码 head `93fa5518fc2e7745e83b2f18d1e58eda15d12bfe` 已由 `git ls-remote` 自核；本报告提交后的最终 head 以推送后 `git ls-remote origin refs/heads/fix/pipeline-autodeploy-wiring-check-20261223` 为准。
- 合并后才算完成；本结算为已结算待合。
- marker：`PIPELINE-AUTODEPLOY-WIRING-CHECK-DONE`
