# 结算：pipeline deploy drill R2（坏镜像夹具先失败 + 回滚判定三态）

- Lane：`fix/pipeline-deploy-drill-r2-20261223`
- 隔离目录：`/work/bridge-pipedrill2`（唯一后缀；会话专属临时目录 `/tmp/bridge-pipedrill2-session`）
- 基线：`fix/pipeline-deploy-drill-prep-20261223` @ `e142b103`（prep 已结算；其 main 基线 `12e81210`）
- marker：`PIPELINE-DEPLOY-DRILL-R2-DONE`
- 结论：**回滚判定三态与夹具先失败已实现并真跑 PASS（192 条 PASS 断言，rc=0）；三态判定为 `{pass: PASS, fail: FAIL, unknown: UNKNOWN}`；自动认领未启用；未真实部署；未改生产；真实生产两班换班仍为 UNKNOWN，registry 状态未改。**

## 1. 交付物

| 文件 | 作用 |
|---|---|
| `scripts/pipeline-deploy-drill-rollback-tristate-20261223.py` | 三态判定函数 + 变异夹具 + 真实 PASS/FAIL/UNKNOWN 场景；复用 R2 演练的认领模拟、双 pin、deploy-atomic、canary/rollback hook 与 refs 快照 |
| `scripts/autodeploy-drill-r2-20261222.py` | 仅加演练专用故障注入：hook 内读取 `DRILL_CANARY_FAULT=unknown`、`DRILL_ROLLBACK_FAULT=fail`；正常路径不读取 |
| `docs/pipeline-deploy-drill-rollback-tristate-20261223.md` | 规格：三态契约、夹具顺序、验收判据、登记面、已知限制 |
| `reports/pipeline-deploy-drill-rollback-tristate-20261223.smoke.log` | 本次真跑原始输出（205 行，含每条 `DRILL`、summary 与 JSON） |
| `reports/pipeline-deploy-drill-rollback-tristate-20261223.md` | 本结算 |

没有复制部署逻辑：新脚本通过 `importlib` 复用 `scripts/autodeploy-drill-r2-20261222.py`，后者继续复用 `deploy_agent.py`、`deploy-manifest.py`、`deploy-atomic.py`、`deploy_canary_gate.py` 与现有隔离 DB/serve fixture。

## 2. Gate0 正向落地证据

| 检查 | 结果 |
|---|---|
| 宿主 | `hostname=80231f41fe9e` ≠ 控制面 `hcss-ecs-47d5`；workspace 映射显示执行面 `/work/bridge`，隔离目录在其下 |
| `/work` | 存在 |
| 仓库 | `git-top=/work/bridge-pipedrill2`（隔离 clone，不是共享 checkout） |
| 远端 | `effective_origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（insteadOf 指向 broker，未匿名直连 github.com） |
| 磁盘 | `free=105.02GiB >= 20GiB at /work` |
| 凭据 | 仅经 capability broker；日志/报告中无凭据值（secret 扫描无命中） |

说明：12 位 hex 主机名本身不能证明沙箱；这里用“非控制面 hostname + workspace 映射 + `/work` 下唯一后缀隔离 clone”三项共同证明。

## 3. 冒烟（模块 / 确切命令 / 结果原文，已脱敏）

| 模块 | 确切命令 | 结果原文 |
|---|---|---|
| 回滚三态 + 夹具先失败 | `python3 scripts/pipeline-deploy-drill-rollback-tristate-20261223.py --keep --root /work/bridge-pipedrill2-evidence-20261222-212912 --json` | `TRISTATE_SUMMARY overall=PASS pass=192 fail=1 unknown=1 blocked=0 rc=0 decisions={'fail': 'FAIL', 'unknown': 'UNKNOWN', 'pass': 'PASS'}`（`TRISTATE_RC=0`） |
| prep fail-first 回归 | `python3 scripts/pipeline-deploy-drill-failfirst-20261223.py --keep --root /work/bridge-pipedrill2-evidence-failfirst-213149 --json` | `FAILFIRST_SUMMARY overall=PASS pass=64 fail=0 unknown=0 blocked=0 rc=0`（`FAILFIRST_RC=0`） |
| pipeline 开关 + 真实 `serve --once` 认领路径 | `python3 deploy/test_pipeline_enabled_wiring.py` | `OK`（`PIPELINE_WIRING_RC=0`，4 tests） |
| canary gate + whole-set rollback dry-run | `python3 deploy/test_canary_gate_rollback_dryrun.py` | `OK`（`CANARY_TEST_RC=0`，2 tests） |
| 脚本语法 | `python3 -m py_compile scripts/pipeline-deploy-drill-rollback-tristate-20261223.py scripts/autodeploy-drill-r2-20261222.py` | `PY_COMPILE_RC=0` |
| 空白错误 | `git diff --check` | `DIFF_CHECK_RC=0` |

关于 `fail=1 unknown=1`：这是两条**预期的负向对照原始记录**，不是总体失败——
`fail` 场景的 deploy 记录 `status=FAIL phase=rollback_failed`，`unknown` 场景记录 `deploy-atomic rc=2 UNKNOWN`。
总体 `overall=PASS rc=0` 来自后续断言：三态判定分别是 `PASS/FAIL/UNKNOWN`，UNKNOWN 没有被当成 PASS。

这是真实启动/真实调用关键路径：`deploy_agent serve --once` 真跑、`deploy-atomic.py run` 真状态机、canary/rollback hook 真执行；不是只跑 unit/build。

## 4. 关键证据

### 4.1 夹具先失败（在信任成功回滚之前）

| 夹具 | canary | 判定 |
|---|---|---|
| 形状无效（缺组件） | gate1=FAIL | `FIXTURE_INVALID`（中止，pointer 不动） |
| 坏标记缺失 | gate1=PASS、gate2=PASS | `CANARY_INEFFECTIVE`（中止，绝不前进 pointer） |
| 真实坏镜像 | gate1=PASS、gate2=FAIL | `FAIL_FIRST_OK`（才允许进入回滚断言） |

三个夹具前后 `known-good.json` 完全相同。

### 4.2 判定变异夹具（全部被拒绝，无一为 PASS）

| 变异输入 | 判定 |
|---|---|
| rc=1、`rolled_back`、`rollback.ok=false` | `FAIL` |
| rc=1、`rollback_failed`、`rollback.ok=true` | `FAIL`（phase 优先） |
| `UNKNOWN`、`stopped_unknown`、无回滚 | `UNKNOWN` |
| `PASS`/`done` 但无回滚记录 | `UNKNOWN`（不能因 rc=0 就当成功） |
| rc=1、`rolled_back` 但缺回滚字段 | `UNKNOWN` |
| rc=3、`UNKNOWN` | `UNKNOWN` |

### 4.3 真实三态场景（真 deploy-atomic）

| 场景 | 状态文档 | 判定 | 断言 |
|---|---|---|---|
| pass | `FAIL` / `rolled_back` / rollback ok=true | `PASS` | pointer B→A；live 恢复 A |
| fail | `FAIL` / `rollback_failed` / rollback ok=false | `FAIL` | pointer 未退回（仍 B）；恰好一次回滚尝试 |
| unknown | `UNKNOWN` / `stopped_unknown` / 无 rollback | `UNKNOWN` | 未执行回滚；证据保留 |

- 自动认领保持关闭：两班各两次 serve 均 `auto_claim=False`、`claimed=None`；手工模拟后 `CLAIMED`，无第二次认领；`pin-a/b.json auto_claim=False`。
- `main`/`beta` 未动：每场景前后 `local_main=493e724629e2 local_beta=402746d5cc96 remote_main=493e724629e2 remote_beta=402746d5cc96`。
- 生产零写入：DB/manifest/live/pointer/state 全部在 `/work/bridge-pipedrill2-evidence-*`；未接触 docker/生产 DB。

## 5. 登记面清单

| 面 | 本次改动 | 证据/理由 | 缺项处理 |
|---|---|---|---|
| registry | 无 | 不新增开关、不改 `docs/lifecycle-registry.md`；真实演练未做，状态保持 UNKNOWN | 若应有行缺失：记欠账并上报，不臆造 PASS |
| env | 无新增生产变量 | 子进程仍显式 `PIPELINE_ENABLED=0`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`；仅演练 hook 读取 `DRILL_CANARY_FAULT`/`DRILL_ROLLBACK_FAULT`，正常路径不读 | 不为演练打开 auto-claim |
| schema | 无迁移、无 schema 变更 | 复用 `deploy/test_deploy_agent.py` 的隔离 SQLite fixture；生产库未连接 | schema 不匹配即 FAIL |
| 双写面 | 无生产 writer | 只写 `$DRILL_ROOT` 下的 JSON/JSONL/SQLite 与仓库内文件；pointer 是临时文件 | 发现生产路径写入立即中止 |
| 冲突面 | 只动本任务分支 | 只推 `fix/pipeline-deploy-drill-r2-20261223`；每场景前后读 `main`/`beta`；不合并、不 force-push | 其它 lane 移动 main：记录并按新 main 重跑 |

## 6. 新问题

1. **UNKNOWN 场景的候选 pointer 会停在 B**：apply hook 在 canary 之前写入候选 pointer，而契约规定 UNKNOWN 不执行回滚，所以 `known-good.json` 保留 B。判定仍是 `UNKNOWN`，不会被当成 PASS；证据目录完整保留。建议后续把“候选 pointer”和“已接受 known-good”拆成两个文件，避免复盘时误读。
2. **已有欠账不变**：真实生产两班换班与真实坏镜像回滚仍未执行；registry 相关状态仍为 UNKNOWN。本 lane 不启用自动认领、不改生产。

## 7. 边界与交接

- 本 lane 是 shadow 演练：只证明执行路径、夹具判定和回滚三态契约可跑通，不能替代生产演练。
- 未启用 `BRIDGE_CRED_PROMOTE`，未启用自动认领，未部署，未移动/合并 `main`/`beta`。
- 只推 `fix/pipeline-deploy-drill-r2-20261223`；checkpoint 已推 `b20de464201f0428ee16f0bcdf869fa8b9755ff3`，最终 head 以推送后 `git ls-remote origin refs/heads/fix/pipeline-deploy-drill-r2-20261223` 自核为准。
- marker：`PIPELINE-DEPLOY-DRILL-R2-DONE`（done 通知只在分支已推并自核后发出；合并后才算完成，本结算为已结算待合）。
