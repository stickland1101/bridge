# Spawn P0 train D8BAE 发车清单（20261223）

- Lane/分支：`fix/spawn-p0-train-d8bae-20261223`
- Marker：`SPAWN-P0-TRAIN-D8BAE-DONE`
- 状态：**已结算待合（settled pending merge）**。纯报告切片；合并不由本 lane 执行，合并后才算完成。
- 冻结时刻（UTC）：`2026-12-22T23:51:54Z`（`git ls-remote` 原始头见 §3）
- 范围：只备发车清单一个切面（冻结 SHA 候选 / 载荷清单 / 回滚点 / Canary 四项 / 20 路零 cancelled 计数口径），供主会话做 PR/部署。**本 lane 不部署、不合并、不推 main/beta。**
- 隔离目录：`/work/bridge-spawnp0train`（唯一后缀，broker URL clone）
- 会话临时目录：`/tmp/spawn-p0-train-d8bae.4OjXhl`

## 1. Gate0（正面条件）

| 条件 | 证据 | 结果 |
|---|---|---|
| 落租约宿主 | workspace MCP `control_host=hcss-ecs-47d5`，`remote_root=/work/bridge`，`remote_home=/tmp`；执行端 `hostname=53873d5bd4f2`（12 位 hex 只作记录，不单独证明沙箱） | PASS |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` → `true`；共享 checkout 未写入 | PASS |
| remote 经 `insteadOf` 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` → `code.stickland.top` broker | PASS |
| `df >= 20G` | `df -BG /work` → `overlay 108G 4G 105G 4% /`（可用 105G） | PASS |
| 隔离目录 | `/work/bridge-spawnp0train` 从 broker URL clone；所有编辑/测试只在此目录与会话 tmp，不使用共享 checkout | PASS |

凭据由 capability broker 提供，未写入日志或本报告。

## 2. 先核已结算 / 在飞边界

| 项 | 事实 | 结论 |
|---|---|---|
| `spawn-count-gate-r2`（先核） | 分支 `fix/spawn-count-gate-r2-20261223@9220d320`；报告 `reports/spawn-count-gate-r2-20261223.md` 写 `Status: settled pending merge`、marker `SPAWN-COUNT-GATE-R2-DONE`；本 lane 在 `9220d32` 真跑 `canary_count.py --self-test` → `cases=8 failed=0` rc=0（§8） | **已结算待合，头/报告/marker 一致** |
| P0 8049 | `beta` 报告 `reports/merge-bridge-batch-20261223-0348.md` 第 44 行明写 `fix/artifact-spawn-oa-20261223`（P0 8049 优先）；该支 `a7c1d6a6` 已是 `beta@d8bae8d` 祖先 | **已入 beta，不再双修、不列入载荷** |
| P0 8172 merge-next 在飞 | 仓内没有 8172 的可靠 ticket 映射；在飞 merge/integration 头见 §3.3。按规则 **不合 beta、不双修**；任何 merge-next 分支都不作为本清单载荷 | **排除，等其结算后再核** |
| main / beta 拓扑 | 冻结时 `main=493e724`、`beta=d8bae8d`；`git rev-list --count origin/main..origin/beta=29`，`origin/beta..origin/main=0` → **main 是 beta 祖先** | 只作事实记录，不据此合 beta |

## 3. 冻结 SHA 候选

### 3.1 发车锚点

| 角色 | ref | 冻结 SHA（40 位） | 说明 |
|---|---|---|---|
| main / PR 目标基线 | `refs/heads/main` | `493e724629e2f02c3265e2dbcece36e639317e60` | 本 lane 分支基线；也是 main 侧回滚点 |
| beta 当前头 | `refs/heads/beta` | `d8bae8d26546fe53a5fedae41e4f0a721c48da0f` | 仅记录；**不得合入 fix 支** |
| 上次记录的已部署对 | deploy state（历史报告） | `new=493e724`，`old=12e812104f1e00832acfe241538cec5ff22c8363` | 来自 `spawn-p0-canary-count-prep` 20:10Z 证据；发车时必须重读 deploy journal，不假定仍是当前值 |
| 0633 批次回滚参考 | beta 前一头 | `b8c7d011f1835a916d0c04cb28c3c456a1ce99e8` | 若回滚 0633 批次则用它；不是当前部署状态证明 |

### 3.2 载荷候选（只含 settled、非 merge/integration 的 spawn P0 内容支）

| 单元 | ref | 冻结 SHA（40 位） | 头报告 marker | 决定 |
|---|---|---|---|---|
| U1 canary 计数栈 | `fix/spawn-count-gate-r2-20261223` | `9220d320904382ce52287033775659fb07003b49` | `SPAWN-COUNT-GATE-R2-DONE` | **候选主载荷**（单头交付，内含下两层） |
| U1 下层 | `fix/spawn-p0-canary-smoke-recheck-20261223` | `9f4cf56d3c6492c883e1c6824ead82313ddf220e` | `SPAWN-P0-CANARY-SMOKE-RECHECK-DONE` | 只作为 `9220d32` 的祖先，不单独合 |
| U1 底层 | `fix/spawn-p0-canary-count-prep-20261223` | `7037e1eb2f0c8c5da27f4d76fb693a85857b8e65` | `SPAWN-P0-CANARY-COUNT-PREP-DONE` | 只作为 `9220d32` 的祖先，不单独合 |
| U2 orphan-rate S0 | `fix/spawn-orphan-rate-s0-20261223` | `856358a046d6168cf6304746414794903a26fef6` | `SPAWN-ORPHAN-RATE-S0-DONE` | **候选独立载荷**（与 U1 文件不相交） |
| 已入 beta，排除 | `fix/artifact-spawn-oa-20261223` | `a7c1d6a6ac5251ae0df0f7d7d34875e90900a003` | `artifact-spawn-oa` 报告 | 8049 已在 beta，**不重复** |

### 3.3 在飞 merge / integration 头（全部排除，不作载荷）

`8172` 在仓内无可证映射；以下是冻结时存在的 merge/next-train 头，统一按“在飞、只可读不可合”处理：

```text
c4eb18fd4afab18fbf6450380e14b544a4de14b6  fix/next-train-trial-merge-20261222
4924ed163ec237035f3969a48a730276834cc7cd  fix/next-train-merge-batch1-20261222
193f55a6023c9b12de4142b4149730f526516ddc  fix/next-train-merge-batch2-20261222
ca060e45c7b4c9dfe5d44d9a4402fdc59f8bad28  fix/next-train-merge-7773-beta-20261222
f5b66bd84cdb27be4bc69febc3461f5d37ad6544  fix/merge-train-next11-20261221
59a93b99879190c43e42485eb7a047d72236e0ff  fix/bridge-beta-b8c7-train-20261223
0ee449236a11d5354d131aad21e7968f5bbbe981  fix/bridge-beta-train-check-20261223
```

### 3.4 冻结原文（脱敏）

```text
d8bae8d26546fe53a5fedae41e4f0a721c48da0f	refs/heads/beta
a7c1d6a6ac5251ae0df0f7d7d34875e90900a003	refs/heads/fix/artifact-spawn-oa-20261223
9220d320904382ce52287033775659fb07003b49	refs/heads/fix/spawn-count-gate-r2-20261223
856358a046d6168cf6304746414794903a26fef6	refs/heads/fix/spawn-orphan-rate-s0-20261223
7037e1eb2f0c8c5da27f4d76fb693a85857b8e65	refs/heads/fix/spawn-p0-canary-count-prep-20261223
9f4cf56d3c6492c883e1c6824ead82313ddf220e	refs/heads/fix/spawn-p0-canary-smoke-recheck-20261223
493e724629e2f02c3265e2dbcece36e639317e60	refs/heads/main
```

## 4. 载荷清单

### 4.1 U1：canary 计数栈（推荐以 `9220d32` 单头开 PR）

- 相对 `main@493e724`：**3 commits / 6 files / +1400**，无 merge commit。
- 提交（按序）：`7037e1eb` → `9f4cf56d` → `9220d320`。
- 文件（全为新增）：

```text
A reports/spawn-count-gate-r2-20261223.md
A reports/spawn-p0-canary-count-prep-20261223.md
A reports/spawn-p0-canary-smoke-recheck-20261223.md
A scripts/acceptance/spawn-p0-canary-count-prep-20261223/README.md
A scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py
A scripts/acceptance/spawn-p0-canary-count-prep-20261223/run.sh
```

- 依赖：只交付栈顶；不要先合 `7037e1e`/`9f4cf56` 再合 `9220d32`（同一脚本路径，重复合会制造无意义冲突/双重身份）。
- `git merge-tree --write-tree origin/main 9220d32` → rc=0，tree `da58e94767080cc640a154681acd94b7cfbf97c7`。

### 4.2 U2：orphan-rate S0（独立载荷）

- 相对 merge-base `main@12e8121`（比冻结 main 落后 6 个提交）：**2 commits / 4 files / +822**，无 merge commit。
- 文件（全为新增）：

```text
A reports/spawn-orphan-rate-s0-20261223.md
A scripts/acceptance/spawn-orphan-rate-s0-20261223/README.md
A scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh
A scripts/acceptance/spawn-orphan-rate-s0-20261223/three_rates.py
```

- `git merge-tree --write-tree origin/main 856358a` → rc=0，tree `8b51904aab8c0d2fec4bd8bb81445491528dd8bb`。
- 基线漂移不构成冲突；发车前仍应在新 main 上重跑其自检（其报告口径为真 `cmd/bridge` 二进制 + 真 SQL）。

### 4.3 组合检查

在临时 worktree（`main@493e724`）执行 `git merge --no-ff --no-commit 9220d320 856358a0`：

```text
COMBINED_MERGE_RC=0
10 files changed, 2222 insertions(+)
Fast-forwarding to: 9220d320
Trying simple merge with 856358a0
Automatic merge went well; stopped before committing as requested
```

即 U1+U2 同树无冲突；若主会话只发一列车，可在 main 侧建集成头后整提，但不要把该集成头推成 main/beta（本 lane 不执行）。

## 5. 回滚点

| 回滚点 | SHA | 用途 | 注意 |
|---|---|---|---|
| 发车前 main | `493e724629e2f02c3265e2dbcece36e639317e60` | PR 合入后的 main 回滚基准 | `git revert -m 1 <merge_commit>` 或重新部署旧二进制；**禁 force-push** |
| 上次记录的旧部署二进制 | `12e812104f1e00832acfe241538cec5ff22c8363` | 部署回滚候选 | 仅历史记录；发车时重读 deploy journal / 当前二进制版本 |
| 当前 beta 头 | `d8bae8d26546fe53a5fedae41e4f0a721c48da0f` | beta 侧参照，不是要合入的分支 | 本 lane 不触 beta |
| 0633 批次前 beta | `b8c7d011f1835a916d0c04cb28c3c456a1ce99e8` | 若回滚 0633 批次 | 由 merge lane 执行，不在此 lane |

回滚规则：Canary 任一硬失败 → 停止、保留 trace/日志、`lane_notify(blocked)`、回滚到已证实可用的二进制/配置；源 fix 分支保留，不删分支。回滚后必须从第 1 路重新累计完整 20 路，不得拼接。

## 6. Canary 四项

| 项 | 放行内容 | 证据/门槛 |
|---|---|---|
| **C1 发车前置** | 重跑 `ls-remote` 冻结部署提交；部署二进制必须来自已合入 main 的已审提交（记录 `git rev-parse`）；旧二进制/配置/凭据备份与可执行回滚步骤就绪；8172 等在飞 merge 支不入包、不把 beta 合进 fix 支 | §3 冻结头；deploy journal；回滚点 §5 |
| **C2 Canary 样本** | 真实派发 **20 路连续新 spawn**（非 unit/fixture 代替），覆盖受影响后端与路径：正常、显式 `checkout_not_ready` 换端、`agent_probe_failed` 换端、全候选失败回排队、UNKNOWN origin/probe 由真实 clone 兜底 | 每路记录 trace/task、后端、checkout/probe、switch、session/external、cancelled、capability/inbox、inflight 残留 |
| **C3 判定口径** | 用 `canary_count.py` 对 post-deploy 窗口计数（§7）；PASS 必须同时满足 20/20 已 finalize、`cancelled=0`、`missing_external=0`、terminal spawn failures=0、stale unfinished=0、OA-shaped 全在分母且无坏项；`UNKNOWN` 不算 PASS | rc=0 才算 PASS；rc=1 FAIL；rc=2 UNKNOWN |
| **C4 失败处置** | 任一路无 external、静默 cancelled、错误隔离、凭据/能力异常、或计数 FAIL/UNKNOWN → 立即停 canary、`lane_notify(blocked)`、保留证据并回滚/维持旧二进制；修复后从第 1 路重跑完整 20 路 | 不得跳过/拼凑；只有连续 20 路可审计通过才解除 HOLD |

## 7. 20 路零 cancelled 计数口径（R2 语义）

工具：`scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py`（只读，不写输入）。

### 7.1 窗口与分类

- 窗口 = `--since` 之后按 start 顺序的**最近 `--count`（默认 20）个 spawn attempt**；不是“最近 20 个 completed”。**更新的 pending attempt 属于该 run 并会打断它**（R2 修复点）。
- `--since` 必填，由部署 journal 给出；`/tmp/bridge-deploy-state.json` 没有部署时间戳，不允许猜。
- finalize 条件：非空 `external_id`、终态 decision/error、显式 cancellation、`exit=0`，或 decision-only 终态超过 grace。candidate 级 `end` 无 external 后同 trace failover 视为 pending，不算 missing-external。
- `cancelled` 只来自显式取消/fatal 证据；**codeg conversation 状态只作诊断**（`codeg_diagnostic INFO ... gating=no`），不供样本、不判 cancelled（R2 修复点）。
- `missing_external` = finalize 时 trace 无非空 `external_id`。
- terminal spawn failure = `outcome=fatal/fail`。
- `stale_unfinished` = 未完成且超过 `--stall-seconds`（默认 1800s）；提供 `--sessions` 时用最后活动时间，且 live external id 可 finalize trace。
- OA-shaped（`artifact_failed` / `checkout_not_ready` / `agent_probe_failed` / artifact `exit=3` / `oa-*` backend）是一等公民：进入分母，并按同一失败条件检查。
- 判定：PASS 需 sample ≥ 20 且以上坏项全为 0；缺源/空源/坏行/不足 20 个 finalized → **UNKNOWN（rc=2）**，绝不空窗 PASS。退出码：0 PASS、1 FAIL、2 UNKNOWN/setup error。

### 7.2 发车窗口执行命令（模板）

```sh
python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py \
  --since <deploy-cutoff-Z> \
  --tasks <snapshot>/tasks.jsonl \
  --decisions <snapshot>/dispatch-decision.log \
  --sessions <snapshot>/sessions-live.jsonl \
  --count 20 --json
```

- `--sessions` 在实战中必须提供（或至少提供窗口内 trace 的 liveness 行），否则长跑 live spawn 会被误报 stale；完整 `sessions.jsonl` 可能超过只读读取上限，可按 trace 截取。
- `--codeg-db` 只能作诊断，不能改变 gating/分类。

## 8. 冒烟（模块 / 确切命令 / 结果原文脱敏 rc）

模块：`canary_count.py`（U1 栈顶 `9220d320`，只读计数 CLI；真实子进程 CLI + disposable fixtures，无生产写入）。

隔离 worktree：`git worktree add --detach /tmp/spawn-p0-train-d8bae.4OjXhl/gate-r2 9220d320`。

```sh
cd /tmp/spawn-p0-train-d8bae.4OjXhl/gate-r2
TMPDIR=/tmp/spawn-p0-train-d8bae.4OjXhl \
  python3 scripts/acceptance/spawn-p0-canary-count-prep-20261223/canary_count.py --self-test
```

原始输出（脱敏）：

```text
SELFTEST clean20_with_oa PASS got_rc=0 want_rc=0 SUMMARY verdict=PASS count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST insufficient_5 PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=5 completed=0 window=5 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST oa_missing_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=1 oa_shaped=4
SELFTEST cancelled_with_external_fail PASS got_rc=1 want_rc=1 SUMMARY verdict=FAIL count=20 attempts=21 completed=21 window=20 cancelled=1 missing_external=0 oa_shaped=3
SELFTEST codeg_cancelled_external_not_classified PASS got_rc=0 want_rc=0 SUMMARY verdict=PASS count=20 attempts=20 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST missing_source_unknown PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=0 completed=0 window=0 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST live_session_not_stale PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=2 completed=1 window=2 cancelled=0 missing_external=0 oa_shaped=0
SELFTEST pending_breaks_consecutive PASS got_rc=2 want_rc=2 SUMMARY verdict=UNKNOWN count=20 attempts=21 completed=20 window=20 cancelled=0 missing_external=0 oa_shaped=3
SELFTEST_SUMMARY cases=8 failed=0
SELFTEST_RC=0
```

补充：同一候选头 `canary_count.py --help` rc=0（用法含 `--since/--tasks/--decisions/--sessions/--codeg-db/--count`）。

未跑 Go 测试/构建：本清单及载荷均为 `scripts/acceptance/*` 与 `reports/*` 的新增文件，不改生产 Go 代码；U2 自身的真二进制冒烟见其报告，本 lane 不重复。本 lane 无生产模块可启动。

## 9. 登记面清单

| 面 | 本清单/载荷 | 理由与证据 |
|---|---|---|
| registry | **无** | 未新增生产命令、路由、指标或生命周期登记项；纯验收脚本 + 报告 |
| env | **无** | 未新增环境变量；`--sessions`/`--codeg-db` 是验收 CLI 可选参数，不是运行时开关 |
| 双写面 | **无** | `canary_count.py` 只读打开 tasks/decisions/sessions/codeg；`three_rates.py` 只读统一 DB，fixture 只写一次性 temp DB |
| 冲突面 | **载荷内无冲突**：U1 栈共用同一脚本路径（必须单头交付）；U2 路径不相交；组合 merge rc=0（§4.3）。本报告支只新增本文件 | `git merge-tree` rc=0；`git diff --name-only` 文件集 |
| schema | **无** | 无迁移/DDL/schema 版本变更；只读消费现有统一 schema |

## 10. 新问题

| # | 现象 | 证据 | 影响 | 建议 |
|---|---|---|---|---|
| 1 | `8169`/`8172` 在仓内无可靠 ticket 映射 | 仅 `8049` 在 beta 报告中有明文映射；`git log --all -G` 对 8169/8172 无整词命中 | 无法用 ticket ID 独立证明列车成员，只能按分支/marker 事实 | 主会话在任务元数据中确认映射；不要推断或把同名分支当 ticket |
| 2 | `canary_count.py --count` 帮助仍写 “consecutive completed spawns” | `--help` 原文 vs R2 报告/实现“attempt window，pending 会打断” | 操作者可能误解窗口语义；无行为 bug | 后续小补丁改 help 文案，并加一条窗口语义断言 |
| 3 | beta 是移动目标（8172 merge-next 在飞） | 冻结时 `beta=d8bae8d`；merge/next-train 头多个 | 发车前 beta 可能前进，旧计数/旧头失效 | 发车时重新 `ls-remote` 冻结；**不合 beta 进 fix 支**，不在本 lane 双修 |
| 4 | deploy state 无时间戳（沿袭已知） | `/tmp/bridge-deploy-state.json` 只有 new/old | `--since` 无法自动推导 | 从 deploy journal 取值；缺失则 UNKNOWN，不猜 |

第 1、2 项已随 milestone 通知；均不阻塞本清单。

## 11. 自检与结论

- 只推 `fix/spawn-p0-train-d8bae-20261223`；未推 `main`/`beta`，未删分支，未部署，未合并。
- 未使用 `--no-filter` / `--unshallow` / `--find-object` 全量比对；只做浅层祖先/计数、`merge-tree` 与定点文件检查。
- 本清单的冻结头只对 `2026-12-22T23:51:54Z` 有效；发车前必须重核。
- 结论：U1（`9220d32`）与 U2（`856358a`）可作发车候选；8049 已在 beta 不重复；8172 在飞不并入。Canary 以 §7 的 20 路零 cancelled 口径为准，UNKNOWN 不是 PASS。

SPAWN-P0-TRAIN-D8BAE-DONE
