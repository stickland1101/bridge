# 结算：pipeline bad-image drill prep（UNKNOWN 不回滚 + 回滚点，fail-first 切面）

- Lane：`fix/pipeline-badimage-drill-20261223`
- 隔离目录：`/work/bridge-badimage`（唯一任务后缀；会话专属临时目录 `/tmp/badimage-c2a7101b`）
- 基线：`origin/main` @ `493e724629e2f02c3265e2dbcece36e639317e60`
- marker：`PIPELINE-BADIMAGE-DRILL-DONE`
- 结论：**坏镜像回滚演练前置的一个切面已实现并真跑 PASS（168 条 PASS 断言，rc=0）：fail-first 负向对照全部被拒绝；canary UNKNOWN 停在 `stopped_unknown` 且零回滚；回滚点在 apply 前已捕获、指向 A、回滚后 live 字节与该回滚点一致；回滚点不可用时零 apply 零回滚。自动认领未启用；未改生产配置；未动 pipeline train 行。真实生产坏镜像回滚仍为 UNKNOWN。**

## 1. 相邻流水线先核（8171 / 8183）与 auto-claim

| 项 | 核对动作 | 结果 |
|---|---|---|
| 8171 `autoclaim-drill-prep`（已结算先核） | `git fetch --depth 1 origin fix/pipeline-autoclaim-drill-prep-20261223`；在 `/tmp/badimage-c2a7101b/verify-8171` 隔离 worktree 真跑 `python3 deploy/test_pipeline_autoclaim_drill_prep.py` | 远端头 `99abc76`；`Ran 1 test in 18.200s` / `OK`，`TEST_RC=0`。其脚本 44 项检查真实通过，不是只看分支名 |
| 8183 `train-rows`（在飞防双修） | 只读其远端头 `d646e68` 与 diff stat，未改 `internal/lanelledger/pipeline*`、`internal/bridgedb/pipeline*`、`deploy/deploy_agent.py` 等该 lane 文件 | 本 lane 只新增独立脚本/测试/报告，零重叠，不做第二次修复 |
| auto-claim | 演练子进程显式 `PIPELINE_ENABLED=0`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`；调用环境若已有 truthy 值则拒绝运行 | 未启用；`pin-a/b.json` 均 `auto_claim=False` |

## 2. Gate0 正向落地证据

| 检查 | 结果 |
|---|---|
| 宿主/租约 | 当前租约宿主：`hostname=53873d5bd4f2`，`BRIDGE_CRED_LEASE` 存在（值不落盘）。12 位 hex 本身不能证明沙箱，故同时用：非控制面 `hcss-ecs-47d5` + `/work` 隔离 clone + broker 远端三项 |
| `/work` | 存在 |
| 仓库 | `/work/bridge-badimage` 是隔离 git clone（`git-top=/work/bridge-badimage`），未复用 `/work/bridge` 共享 checkout |
| 远端 | `effective_origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`insteadOf` 已有 GitHub/CNB 映射；未匿名直连 `github.com` |
| 磁盘 | `free=102.68GiB >= 20GiB at /work` |
| 凭据 | 只经 capability broker；日志/报告无 token 值（secret 扫描无命中） |

## 3. 交付物

| 文件 | 作用 |
|---|---|
| `scripts/pipeline-badimage-drill-20261223.py` | 单一 fail-first 切面：复用 `scripts/autodeploy-drill-r2-20261222.py` 的认领模拟、双 pin、manifest、refs 与 apply/rollback hook；新增 UNKNOWN canary、回滚点判定、回滚点不可用场景 |
| `deploy/test_pipeline_badimage_drill_20261223.py` | 回归入口：临时 root 真跑演练并断言关键 check id；未 fetch `origin/beta` 时 skip（UNKNOWN 不当 PASS） |
| `reports/pipeline-badimage-drill-20261223.smoke.log` | 本次真跑原始输出（170 行，脱敏） |
| `reports/pipeline-badimage-drill-20261223.md` | 本结算 |

没有复制部署逻辑：`deploy_agent.py`、`deploy-manifest.py`、`deploy-atomic.py` 仍是被真实调用的模块；本脚本只提供演练 fixture hook。

## 4. 冒烟（模块 / 确切命令 / 结果原文，脱敏）

| 模块 | 确切命令 | 结果原文 |
|---|---|---|
| 本切面（UNKNOWN 不回滚 + 回滚点 + fail-first） | `python3 scripts/pipeline-badimage-drill-20261223.py --keep --root /tmp/badimage-c2a7101b/badimage-evidence-2 --json` | `BADIMAGE_SUMMARY overall=PASS pass=168 fail=0 unknown=0 blocked=0 rc=0`（`BADIMAGE_RC=0`） |
| 回归入口 | `python3 deploy/test_pipeline_badimage_drill_20261223.py` | `Ran 1 test in 17.259s` / `OK`（`TEST_RC=0`） |
| deploy-atomic 三态/回滚点 | `python3 deploy/test_deploy_atomic.py` | `Ran 14 tests in 4.796s` / `OK (skipped=1)`（`ATOMIC_TEST_RC=0`） |
| deploy-agent UNKNOWN/回滚 | `python3 deploy/test_deploy_agent.py -k unknown -k rollback` | `Ran 3 tests in 1.154s` / `OK`（`AGENT_TEST_RC=0`） |
| pipeline 开关接线 | `python3 deploy/test_pipeline_enabled_wiring.py` | `Ran 4 tests in 1.561s` / `OK`（`WIRING_TEST_RC=0`） |
| 脚本语法/空白 | `python3 -m py_compile ...`；`git diff --check` | `PY_COMPILE_RC=0`；`DIFF_CHECK_RC=0` |

这是真实启动/真实调用关键路径：`deploy_agent serve --once` 真跑、`deploy-atomic.py run` 真状态机、apply/canary/rollback hook 真执行；不是只跑 unit/build。

## 5. 关键证据

### 5.1 fail-first：先拒绝，再信任

| 对照 | 判定 |
|---|---|
| canary 形状无效（gate1=FAIL） | `FIXTURE_INVALID` |
| 坏标记缺失（gate1=PASS、gate2=PASS） | `CANARY_INEFFECTIVE` |
| canary gate UNKNOWN / gate 缺失 | `UNKNOWN` |
| 真实坏镜像（gate1=PASS、gate2=FAIL） | `FAIL_FIRST_OK`（唯一可信坏夹具） |
| 回滚点 none / status UNKNOWN / release UNKNOWN / manifest hash UNKNOWN / 组件缺失 / 组件 sha UNKNOWN | 全部 `UNKNOWN`，无一 `READY` |
| 状态 UNKNOWN（有无 rollback 字段）/ PASS 却无 rollback | 全部不得判成 `PASS` |

### 5.2 判据：UNKNOWN 不回滚

- 场景 `scenario-unknown`：apply 后 canary 返回 UNKNOWN，`deploy-atomic rc=2`、`status=UNKNOWN`、`phase=stopped_unknown`。
- `rollback` 记录为空，`rollback-evidence.json` 不存在，回滚 hook 从未执行；没有重试。
- 候选 pointer 因 apply 已写为 B 而保持在 B（见第 7 节），但 UNKNOWN 绝不算 PASS。
- 回滚点仍为 `status=OK`、`previous_release_id=train-a-...`，没有被 B 覆盖。

### 5.3 回滚点

- apply hook 在运行时读取 state，记录 `rollback_point_present=true`、`rollback_point_status=OK`、`previous_release_id=A`，证明回滚点在 apply **之前**已落盘。
- 真实坏镜像场景：`deploy-atomic rc=1`、`status=FAIL`、`phase=rolled_back`、`rollback.attempted=true ok=true`；pointer `B -> A`；五个组件的 live sha256 与回滚点 `previous_components[*].sha256` 逐一相等。
- 第二次对同一 state 运行是 no-op，存储的 rollback 记录未变，没有第二次回滚。
- 回滚点不可用场景（previous manifest 缺失）：`rc=2`、`status=UNKNOWN`、`phase=stopped_unknown`、回滚点 `status=UNKNOWN`；apply hook 未运行、零回滚、pointer 仍是 A。

## 6. 登记面清单

| 面 | 本次改动 | 证据/理由 | 缺项处理 |
|---|---|---|---|
| registry | 无 | 不新增开关、不改 `docs/lifecycle-registry.md`；真实生产演练未做，相关状态保持 UNKNOWN | 若发现应有行缺失：记欠账并上报，不臆造 PASS |
| env | 无新增生产变量 | 子进程仍显式 `PIPELINE_ENABLED=0`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`；演练模式只走 CLI 参数，不引入生产 env | 不为演练打开 auto-claim |
| 双写面 | 无生产 writer | 只写 `$DRILL_ROOT` 下 JSON/JSONL/SQLite 与仓库内文件；pointer/live 都是隔离临时文件 | 发现生产路径写入立即中止 |
| 冲突面 | 只动本任务分支与独立新文件 | 只推 `fix/pipeline-badimage-drill-20261223`；不碰 8183 的 train rows/pipeline 表文件；不合并、不 force-push、不删分支 | 其它 lane 移动 main：记录并按新 main 重跑 |
| schema | 无迁移、无 schema 变更 | 复用 `deploy/test_deploy_agent.py` 的隔离 SQLite fixture；生产库未连接 | schema 不匹配即 FAIL |

## 7. 新问题

1. **UNKNOWN 场景的候选 pointer 会停在 B**：apply hook 在 canary 之前写入候选 pointer，而判据规定 UNKNOWN 不执行回滚，所以 `known-good.json` 保留 B。判定仍是 UNKNOWN，不会当成 PASS，但复盘时容易误读为“已接受 B”。建议后续把“候选 pointer”和“已接受 known-good”拆成两个文件。该问题在未合并的 deploy-drill-r2 lane 也有记录，本 lane 再次实测确认。
2. **已有欠账不变**：真实生产坏镜像回滚、真实两班换班仍未执行；registry 相关状态仍为 UNKNOWN。本 lane 不启用自动认领、不改生产。

## 8. 边界与交接

- 本 lane 是 shadow 演练前置切面：只证明 UNKNOWN 不回滚、回滚点契约和 fail-first 顺序可跑通，不能替代生产演练。
- 未启用 `BRIDGE_CRED_PROMOTE`，未启用自动认领，未部署，未移动/合并 `main`/`beta`，未删除分支。
- 只推 `fix/pipeline-badimage-drill-20261223`；分支头以推送后 `git ls-remote origin refs/heads/fix/pipeline-badimage-drill-20261223` 自核为准。
- marker：`PIPELINE-BADIMAGE-DRILL-DONE`（done 通知只在分支已推并自核后发出；合并后才算完成，本结算为已结算待合）。
