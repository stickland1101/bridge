# 结算：pipeline deploy drill prep（7784 落点核对 + 坏镜像 fail-first + 两班清单）

- Lane：`fix/pipeline-deploy-drill-prep-20261223`
- 隔离目录：`/work/bridge-pipedrill`（会话专属 `/tmp` 子目录：`$BRIDGE_SESSION_TMP/bridge-pipedrill-ed24c687`）
- 基线：`origin/main` @ `12e812104f1e00832acfe241538cec5ff22c8363`
- marker：`PIPELINE-DEPLOY-DRILL-PREP-DONE`
- 结论：**7784 已落在 main 祖先链；坏镜像 fail-first 脚本真实执行 PASS（64/64，rc=0）；两班清单已入仓；自动认领未启用；未改生产；真实生产两班换班仍为 UNKNOWN。**

## 1. 7784 落点核对

核对时间：2026-12-22T19:29Z 左右；远端当时 `main=12e812104f1e`、`beta=62c645ada8ea`。

| 检查 | 命令 | 结果 |
|---|---|---|
| 7784 分支头是 HEAD 祖先 | `git merge-base --is-ancestor 6e9b91e HEAD` | `rc=0` PASS |
| 7784→beta 合并是 HEAD 祖先 | `git merge-base --is-ancestor d38ee38e HEAD` | `rc=0` PASS |
| 7784 合并提交 | `git show -s d38ee38e` | `d38ee38e merge(beta): fix/pipeline-wiring-20261222 (7784)` |
| 7784 结算 | `git show -s 4de255e8` | `4de255e8 docs(merge): settlement report for 7784+7788 batch (MERGE-BRIDGE-BATCH-1133-DONE)` |
| 审计合并 | `git show -s 2204e653` | `2204e653 merge(beta): fix/audit-7784-7788-20261222 (7793)` |
| beta→main | `git show -s 12e81210` | `12e81210 Merge pull request #67 from stickland1101/beta` |
| 9 个关键接线文件 | 逐个 `test -f` | 全部 PRESENT：`cmd/bridge/reconciler_owner.go`、`internal/lanelledger/pipeline.go`、`deploy/docker/compose.control.yml`、`deploy/docker/entrypoint-reconciler-owner.sh`、`deploy/docker/healthcheck-reconciler-owner.sh`、`deploy/systemd/bridge-reconciler-owner.service`、`deploy/docker/control.env.example`、`deploy/docker/containers.spec.json`、`scripts/pipeline-tables-realrows-coldstart-smoke.sh` |
| 关键文件未被删除 | `git log --diff-filter=D 6e9b91e..HEAD -- <9 files>` | 空输出 |
| 关键接线符号仍在 HEAD | `rg 'PIPELINE_ENABLED|BRIDGE_DEPLOY_AGENT_AUTO_CLAIM' deploy/...` | `deploy/deploy_agent.py:324,333`、`deploy/docker/control.env.example` 等仍存在；7784 的 registry 行仍在 `docs/lifecycle-registry.md` |

说明：`6e9b91e..HEAD` 之间确有其它 lane 继续演进过部分同路径文件（如 `pipeline.go`、`compose.control.yml`），这是后续正常修改，不是 7784 回退；没有删除记录，且上述符号仍在。7784 的落点是 **main 已包含 beta 的 7784 合并**，不是仅存在于某个未合并分支。

## 2. 交付物

| 文件 | 作用 |
|---|---|
| `scripts/pipeline-deploy-drill-failfirst-20261223.py` | 坏镜像 fail-first 验收：复用 R2 演练的真实认领模拟、双 pin、deploy-atomic、canary 两门、回滚与 refs 快照；新增“形状门会接受、深层门必须拒绝、pointer 不动”的预检，以及班次 B 回滚断言 |
| `docs/pipeline-deploy-drill-checklist-20261223.md` | 两班手工换班清单：Gate0、班次 A/B 勾选项、fail-first 判定、中止条件、证据文件、登记面、交接 |
| `reports/pipeline-deploy-drill-failfirst-20261223.smoke.log` | 本次 fail-first 真跑原始输出（含每行 `DRILL` 与最终 summary/JSON） |
| `reports/pipeline-deploy-drill-prep-20261223.md` | 本结算 |

没有复制部署逻辑：脚本通过 `importlib` 复用 `scripts/autodeploy-drill-r2-20261222.py`，后者继续复用 `deploy_agent.py`、`deploy-manifest.py`、`deploy-atomic.py`、`deploy_canary_gate.py` 与现有隔离 DB/serve fixture。

## 3. 冒烟（模块 / 确切命令 / 结果原文，已脱敏）

| 模块 | 确切命令 | 结果原文 |
|---|---|---|
| 坏镜像 fail-first + 两班 + 回滚 | `python3 scripts/pipeline-deploy-drill-failfirst-20261223.py --keep --root /work/bridge-pipedrill-evidence-20261223 --json` | `FAILFIRST_SUMMARY overall=PASS pass=64 fail=0 unknown=0 blocked=0 rc=0`（`FAILFIRST_RC=0`） |
| pipeline 开关 + 真实 `serve --once` 认领路径 | `python3 deploy/test_pipeline_enabled_wiring.py` | `OK`（`PIPELINE_WIRING_RC=0`） |
| canary gate + whole-set rollback dry-run | `python3 deploy/test_canary_gate_rollback_dryrun.py` | `OK`（`CANARY_TEST_RC=0`） |
| 脚本语法 | `python3 -m py_compile scripts/pipeline-deploy-drill-failfirst-20261223.py` | `PY_COMPILE_RC=0` |
| 空白错误 | `git diff --check` | `DIFF_CHECK_RC=0` |

这是真实启动/真实调用关键路径：`deploy_agent serve --once` 真跑、`deploy-atomic.py run` 真状态机、canary/rollback hook 真执行；不是只跑 unit/build。

## 4. 关键证据

| 判据 | 证据 |
|---|---|
| fail-first 前提 | 坏镜像预检：`CANARY_GATE1=PASS CANARY_GATE2=FAIL`；即形状门会错误接受，深层门才拒绝；预检前后 pointer 仍是班次 A |
| 班次 B 先失败后回滚 | `shift.b.deploy_rc deploy-atomic rc=1 (bad image must be FAIL=1)`；`status=FAIL phase=rolled_back reason=canary FAIL; rollback ok` |
| 回滚恰好一次 | `attempted=True ok=True reason=rollback ok` |
| pointer 只退回 | `pointer before rollback=train-b-bbbbbbbbbbbb` → `pointer after rollback=train-a-aaaaaaaaaaaa` |
| live 恢复 | 五个组件 `bridge_image/acp_remote/lease_bin/local_bin/colab_harness` 全部等于班次 A good 字节 |
| 自动认领保持关闭 | 两班各两次 serve：`auto_claim=False`、`claimed=None`；请求 `DEPLOY_READY` 保持，手工模拟后 `CLAIMED`，无第二次认领；`pin-a/b.json auto_claim=False` |
| main/beta 未动 | 班次 A/B 前后：`local_main=12e812104f1e local_beta=62c645ada8ea remote_main=12e812104f1e remote_beta=62c645ada8ea` |
| 生产零写入 | DB/manifest/live/pointer/state 全部在 `/work/bridge-pipedrill-evidence-20261223`；未接触 docker/生产 DB |

## 5. 登记面清单

| 面 | 本次改动 | 证据/理由 | 缺项处理 |
|---|---|---|---|
| registry | 无 | 只新增脚本/文档/报告，不改 `docs/lifecycle-registry.md`；真实演练未做，状态保持 UNKNOWN | 若发现应有行缺失：记欠账并上报，不臆造 PASS |
| env | 无新增环境变量 | 复用脚本只在子进程显式传 `PIPELINE_ENABLED=0`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`；调用环境已有 truthy 值时拒绝运行 | 不为演练临时打开 auto-claim |
| schema | 无迁移、无 schema 变更 | 复用 `deploy/test_deploy_agent.py` 的隔离 SQLite fixture；生产库未连接 | schema 不匹配即 FAIL，不在生产库试 |
| 双写面 | 无生产 writer | 只写 `$DRILL_ROOT` 下的 JSON/JSONL/SQLite 和仓库内文件；pointer 为临时文件 | 发现生产路径写入立即中止 |
| 冲突面 | 只动本任务分支 | 只新增 3 个文件（脚本/清单/报告+日志）；每班前后读 `main`/`beta`；不 push 其它分支、不合并 | 其它 lane 移动 main：记录并按新 main 重跑；绝不 force-push |

## 6. 新问题

无新增问题。已有欠账保持不变：真实生产两班换班与真实坏镜像回滚仍未执行，registry 相关状态仍为 UNKNOWN；本 lane 不启用自动认领、不改生产。

## 7. 边界与交接

- 本 lane 是 drill prep：shadow 真跑只证明执行路径和回滚契约可跑通，不能替代生产演练。
- 未启用 `BRIDGE_CRED_PROMOTE`，未启用自动认领，未部署，未移动/合并 `main`/`beta`。
- 只推 `fix/pipeline-deploy-drill-prep-20261223`；分支头以推送后 `git ls-remote origin refs/heads/fix/pipeline-deploy-drill-prep-20261223` 自核为准。
- marker：`PIPELINE-DEPLOY-DRILL-PREP-DONE`（done 通知只在分支已推并自核后发出；合并后才算完成，本结算为已结算待合）。
