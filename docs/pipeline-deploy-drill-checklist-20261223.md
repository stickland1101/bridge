# 两班手工换班清单（pipeline deploy drill prep）

- 日期：2026-12-23
- 分支：`fix/pipeline-deploy-drill-prep-20261223`
- 基线：`origin/main` @ `12e81210`（7784 pipeline-wiring 已在该 main 祖先链内；落点见 `reports/pipeline-deploy-drill-prep-20261223.md`）
- 关联：`scripts/pipeline-deploy-drill-failfirst-20261223.py`、`scripts/autodeploy-drill-r2-20261222.py`、`docs/autodeploy-drill-r2-20261222.md`
- 边界：**shadow 演练**。不启用自动认领，不部署真实容器，不连接生产 DB，不移动 `main`/`beta`，不打开 `BRIDGE_CRED_PROMOTE`。真实生产两班换班仍为 UNKNOWN。

## 0. Gate0（任何一项不满足：零写入停止，`lane_notify blocked`，rc=3）

```bash
hostname
test -d /work && df -h /work
git -C /work/bridge-pipedrill rev-parse --show-toplevel
git -C /work/bridge-pipedrill ls-remote --get-url origin
git -C /work/bridge-pipedrill config --get-regexp '^url\..*\.insteadof$' || true
```

| 检查 | 正向条件 | 不满足 |
|---|---|---|
| 主机 | 有租约的隔离宿主，不是控制面 `hcss-ecs-47d5` | BLOCKED 零写入 |
| `/work` | 目录存在 | BLOCKED 零写入 |
| 仓库 | 隔离 checkout 是 git 仓 | 先查 `insteadOf`，再隔离 clone；仍失败 BLOCKED |
| 远端 | 有效 origin 经 rewrite 指向 `code.stickland.top` broker | 不得匿名直连 `github.com`；BLOCKED |
| 磁盘 | `/work` 可用 ≥ 20 GiB | BLOCKED |
| 凭据 | 只经 capability broker，不落日志/报告 | 发现泄漏立即停止上报 |

## 1. 启动

```bash
cd /work/bridge-pipedrill
export DRILL_ROOT=/work/bridge-pipedrill-evidence-$(date +%Y%m%d-%H%M%S)
mkdir -p "$DRILL_ROOT"
```

一键跑 fail-first 验收（内部执行班次 A、坏镜像预检、班次 B）：

```bash
python3 scripts/pipeline-deploy-drill-failfirst-20261223.py --keep --root "$DRILL_ROOT" --json \
  2>&1 | tee "$DRILL_ROOT/drill.log"
echo DRILL_RC=${PIPESTATUS[0]}
```

或分开两班手工执行（同一个 `$DRILL_ROOT`，不要删除 A 的证据）：

```bash
./scripts/autodeploy-drill-r2-20261222.py --shift a --dry-run --keep --root "$DRILL_ROOT"
echo SHIFT_A_RC=$?
./scripts/autodeploy-drill-r2-20261222.py --shift b --dry-run --root "$DRILL_ROOT"
echo SHIFT_B_RC=$?
```

## 2. 班次 A（正常 train）清单

| # | 检查 | 期望证据 | 完成 |
|---|---|---|---|
| A0 | Gate0 六项 | 主机/`/work`/仓库/远端/磁盘/凭据全部正向 | [ ] |
| A1 | 调用环境 auto-claim | `PIPELINE_ENABLED`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM` 未设为 truthy；脚本拒绝 truthy | [ ] |
| A2 | 认领前 serve | `auto_claim=False`、`claimed=None`、request 仍 `DEPLOY_READY` | [ ] |
| A3 | 手工认领 | state=`CLAIMED`，run_id 有记录 | [ ] |
| A4 | 认领后 serve | 仍 `auto_claim=False`，无第二次认领 | [ ] |
| A5 | 双 pin | `pin-a.json` train/request SHA 一致且 40 位小写 hex；`pin-components-a.json` 五组件 | [ ] |
| A6 | 部署 | deploy-atomic rc=0、status=`PASS`、phase=`done`、readback 一致 | [ ] |
| A7 | canary 两门 | gate1=`PASS`、gate2=`PASS` | [ ] |
| A8 | known-good pointer | 前进到班次 A release | [ ] |
| A9 | refs | 班次前后 `main`/`beta` 本地与远端完全一致 | [ ] |
| A10 | 交接 | 记录操作员/时间/rc/root，保留 `$DRILL_ROOT` 给班次 B | [ ] |

## 3. 班次 B（坏镜像 fail-first + 回滚）清单

同一 `$DRILL_ROOT`，A 的 pointer 和 live 产物必须还在：

| # | 检查 | 期望证据 | 完成 |
|---|---|---|---|
| B0 | 起点 | known-good pointer 仍是班次 A release | [ ] |
| B1 | 坏镜像预检 | gate1=`PASS`（形状完整）、gate2=`FAIL`（深层探针拒绝）；pointer 不动 | [ ] |
| B2 | 认领模拟 | 同 A2-A4：`auto_claim=False`、`claimed=None`、无第二次认领 | [ ] |
| B3 | 双 pin | 坏镜像 train/request SHA 一致；五组件 pin 一致 | [ ] |
| B4 | 注入 | 只写隔离 live 目录：坏组件字节 + `bad-image.flag`；不 pull/push/tag | [ ] |
| B5 | 部署失败 | deploy-atomic rc=1、status=`FAIL`、phase=`rolled_back` | [ ] |
| B6 | 回滚恰好一次 | `rollback.attempted=true`、`rollback.ok=true`；不得重试前进 | [ ] |
| B7 | pointer 只退回 | `rollback-evidence.json`：B → A；`main`/`beta` 未动 | [ ] |
| B8 | live 恢复 | 五组件 hash 全部等于班次 A 的 good 产物 | [ ] |
| B9 | refs | 班次前后 `main`/`beta` 本地与远端完全一致 | [ ] |
| B10 | 交接 | 记录操作员/时间/rc/root/观察员 | [ ] |

## 4. fail-first 判定与中止

只有以下全部成立才算班次 B PASS：

1. 坏镜像 gate1=`PASS` 且 gate2=`FAIL`；若 gate1=`FAIL`，fixture 无效；若 gate2=`PASS`，canary 失效，**绝不前进 pointer**。
2. deploy rc=1、status=`FAIL`、phase=`rolled_back`。
3. 回滚恰好一次且 ok；pointer B→A；live 字节恢复为 A。
4. 两班全程 `auto_claim=False`；`main`/`beta` 前后一致；无生产路径写入、无凭据值落盘。

| 中止条件 | 动作 | rc |
|---|---|---|
| Gate0 失败 | `lane_notify blocked`，零写入停止 | 3 |
| 调用环境已有 truthy auto-claim | 拒绝运行；绝不为演练打开 | 1 |
| pin/SHA 不一致或格式非法 | 中止，不部署 | 1 |
| B gate1=`FAIL` | 中止，fixture 无效 | 1 |
| B gate2=`PASS` | 中止，不前进、不回滚成 PASS | 1 |
| deploy-atomic UNKNOWN | 停止，不前进不回滚，保留证据 | 2 |
| 回滚失败或 pointer≠A | 中止上报，不重试前进 | 1 |
| `main`/`beta` 移动或不可读 | 移动=FAIL；不可读=UNKNOWN 停止 | 1/2 |
| 生产写入/凭据泄漏/意外 auto-claim | 立即中止上报 | 1 |
| 超时、异常、证据缺失 | 中止并保留 `$DRILL_ROOT` | 1/2 |

## 5. 证据文件

`$DRILL_ROOT/` 下至少保留：`evidence.jsonl`、`summary.json`、`failfirst.json`（fail-first 脚本）、`shift-a.json`、`shift-b.json`、`pin-a.json`、`pin-b.json`、`pin-components-a.json`、`pin-components-b.json`、`manifest-*.json`、`state-a.json`、`state-b.json`、`canary-a.json`、`canary-b.json`、`canary-bad-precheck.json`、`known-good.json`、`known-good-a.json`、`rollback-evidence.json`、`claim-a.db`、`claim-b.db`。

所有 rc 记录原文（如 `DRILL_RC=0`、`SHIFT_B_RC=0`），不得只写“成功”。UNKNOWN 不算 PASS。

## 6. 登记面清单

| 面 | 本清单是否有改动 | 理由/缺项处理 |
|---|---|---|
| registry | 无 | 本清单只是执行文档；不新增开关、不改 `docs/lifecycle-registry.md`。真实演练仍 UNKNOWN，不得写成 PASS |
| env | 无新增 | 只显式传 `PIPELINE_ENABLED=0`、`BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`；truthy 调用环境拒绝运行 |
| schema | 无迁移/无 schema 变更 | 复用 `deploy/test_deploy_agent.py` 的隔离 SQLite fixture；不连接生产库 |
| 双写面 | 无生产 writer | 只写 `$DRILL_ROOT` 与仓库内文件；pointer 是临时文件 |
| 冲突面 | 只动本任务分支 | 每班前后读 `main`/`beta`；不 push 其它分支、不合并；其它 lane 移动 main 时记录并按新 main 重跑 |

## 7. 交接

| 项 | 值 |
|---|---|
| 班次 A 操作员/时间/rc | 待填 |
| 班次 B 操作员/时间/rc | 待填 |
| 观察员 | 待填 |
| `$DRILL_ROOT` | 待填 |
| 总体结论 | shadow 可执行；生产两班换班 UNKNOWN |
| marker | `PIPELINE-DEPLOY-DRILL-PREP-DONE`（只在分支已推并自检后通知） |
