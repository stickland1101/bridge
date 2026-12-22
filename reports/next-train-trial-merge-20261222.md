# 下一班载荷试合冲突预判（NEXT-TRAIN-TRIAL-MERGE）

- 日期：2026-12-22
- 分支：`fix/next-train-trial-merge-20261222`（只推本支）
- 基线：`beta176a35c` = `176a35c2306f5471f85a649a5bd854db14a2e241`
- 标记：`NEXT-TRAIN-TRIAL-MERGE-DONE`
- 背压：beta 冻结待部署；未合 beta、未合 main、未部署。

## Gate0

| 项 | 证据 | 结果 |
|---|---|---|
| hostname 非控制面 | `d1785448cde5`（12 位 hex 不单独证明沙箱，仅作主机名事实） | PASS |
| /work 存在 | `/work` 存在，`/work/bridge` 为 git 仓（`git rev-parse --show-toplevel` = `/work/bridge`） | PASS |
| remote 经 insteadOf 指向 broker | `url.https://code.stickland.top/...insteadof https://github.com/`；origin=`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| df 充足 | `overlay 108G 1.6G 107G 2% /` | PASS |

未出现 `hcss-ecs-47d5`，未触发 BLOCKED。凭据由 capability broker 注入，本报告不记录任何凭据值。

## lane → 分支/头 核对（ls-remote + fetch 后 rev-parse）

| lane | 主题 | 分支 | 头 | 结论 |
|---|---|---|---|---|
| 7714 | pipeline-batch0-wiring | `fix/pipeline-batch0-wiring-20261222` | `299c58769796` | 存在 |
| 7719 | relay-true-rows | `fix/relay-agents-true-rows-20261222` | `f0cfe50e3b57` | 存在 |
| 7720 | disk-retention | `fix/disk-retention-prod-wire-20261222` | `651737f92458` | 存在 |
| 7723 | mem-admit | 栈：`fix/mem-admit-cgroup-psi-b/c/d-20261222` | b=`449736a8cd2a` → c=`8ed7a0742f10` → d=`5e28a08bac48` | **单支名 UNKNOWN**：无唯一同名支；d 为栈顶且已验祖先关系，试合用 d（含 b/c） |
| 7724 | disk-alert-consumer | `fix/disk-watermark-alert-consumer-20261222` | `9d76a0fbfee8` | 存在 |
| 7725 | pool-watermark | `fix/pool-watermark-stale-20261222` | `83607f943533` | 存在 |
| 7727 | queue-bindings | `fix/queue-bindings-prod-rows-20261222` | `febb697fab28` | 存在 |
| 7736 | unicom | `fix/unicom-canary-next-20261222` | `114a04bbb0ca` | 存在；**base=main `2fc3e39c8f`（比 beta 前 2446 commits）** |
| 7741 | pipeline-tables-owner-b | `fix/pipeline-tables-owner-b-20261222` | `1db40fb33f6e` | 存在，与任务书 `@1db40fb` 一致 |
| 7742 | lifecycle | `fix/lifecycle-registry-env-b-20261222` | `0ef766987a98` | 存在，与任务书 `@0ef7669` 一致 |
| 7750 | canary-acceptance | `fix/canary-next-train-acceptance-20261222` | `2c287d4a0058` | 存在，与任务书 `@2c287d4` 一致；**base=main `2fc3e39c8f`** |
| 7754 | disk-alert-multiwriter | `fix/disk-alert-multiwriter-20261222` | `6535ce8a61ef` | 存在，与任务书 `@6535ce8` 一致 |
| 7734 | 基线（含于 7754） | `fix/disk-alert-recovery-20261222` | `70ed882753f8` | 存在；`git merge-base --is-ancestor 70ed8827 6535ce8` rc=0，7754 已含 7734 |

没有任何主题缺支。唯一不能唯一映射的是 7723（多支栈），按 UNKNOWN 记录，不猜单支名。

## 逐支试合（隔离 worktree，基线 beta176a35c）

工作树：`/tmp/next-train-trial-merge-20261222`；另用 `/tmp/trial-individual` 做丢弃式对照，不推送。

| 顺序 | lane | 结果 | 说明 |
|---|---|---|---|
| 1 | 7714 | MERGED `5043e24d05` | clean |
| 2 | 7719 | MERGED `f2be2aa9` | clean |
| 3 | 7720 | MERGED `91ee10db` | clean（Makefile/lifecycle 文档自动合并） |
| 4 | 7723(d) | MERGED `bfd098ac` | clean |
| 5 | 7724 | **CONFLICT** | `internal/keepersnap/keepersnap.go` |
| 6 | 7725 | **CONFLICT** | `internal/keepersnap/keepersnap.go` |
| 7 | 7727 | MERGED `a6d41408` | clean |
| 8 | 7736 | **EXCLUDED（base=main）** | 直接合 beta 文本 clean，但会把 main 2446 commits 拖进历史；改在 beta 上 cherry-pick `origin/main..branch` → **CLEAN** `9a42082a7a` |
| 9 | 7741 | **CONFLICT** | 8 个文件，见下 |
| 10 | 7742 | MERGED `0cf23e7a` | clean |
| 11 | 7750 | **EXCLUDED（base=main）** | 同上；cherry-pick 3 commits → **CLEAN**（`f73bb000`、`a2d2b188`、`346d1364`） |
| 12 | 7754 | **CONFLICT** | `internal/keepersnap/keepersnap.go` |

最终试合支 = 8 lane 的树：7714、7719、7720、7723(d)、7727、7742、7736(rebased)、7750(rebased)。

## 冲突清单与语义

1. `internal/keepersnap/keepersnap.go`
   - 触发对：7719 × 7724、7719 × 7725、7719 × 7754（7724/7725/7754 两两 clean）。
   - 语义：同一 `Snapshot` 结构体字段块与 `Collect()` 相邻代码。7719 加 `RelayAgents` 字段；7724/7725/7754 加 `DiskAlert` 字段并调整对齐/读取。属**可加性重叠**，不是逻辑互斥，但按任务书冲突支跳过、不擅自解。
2. 7727 × 7741（先 7727 后 7741，或反过来，冲突文件完全相同）
   - `cmd/bridge/reconciler_owner.go`
   - `deploy/docker/README.control-compose.md`
   - `deploy/docker/compose.control.yml`
   - `deploy/docker/control.env.example`
   - `deploy/docker/entrypoint-reconciler-owner.sh`
   - `deploy/docker/healthcheck-reconciler-owner.sh`
   - `deploy/systemd/bridge-reconciler-owner.service`
   - `deploy/test_reconciler_owner_deploy.py`
   - 语义：两 lane 都在扩 reconciler-owner 的 status/healthcheck 表集合。7727 加 `lane_queue`/`lane_bindings`；7741 加 `changes`/`trains`/`pipeline_events`。需按并集重写表清单与 healthcheck 契约，不能简单取一边。

单支对 beta 的对照：7724、7725、7754、7741、7736、7750 **各自单独合 beta 均 clean**；上述冲突全部是 lane 间交叉冲突。

## 整树门（最终试合 HEAD）

```
$ go build ./...
rc=0

$ go vet ./...
rc=0

$ go test -count=1 ./cmd/bridge ./internal/bridgedb ./internal/client ./internal/dash \
    ./internal/keepersnap ./internal/lanequeue ./internal/preflight ./internal/proto \
    ./internal/sched ./internal/server ./internal/sessionclient ./internal/supplyread \
    ./internal/sysprobe ./internal/telemetry
rc=0
ok  github.com/stickland1101/bridge/cmd/bridge          69.971s
ok  github.com/stickland1101/bridge/internal/bridgedb    5.409s
ok  github.com/stickland1101/bridge/internal/client      3.738s
ok  github.com/stickland1101/bridge/internal/dash       22.534s
ok  github.com/stickland1101/bridge/internal/keepersnap  0.416s
ok  github.com/stickland1101/bridge/internal/lanequeue  20.876s
ok  github.com/stickland1101/bridge/internal/preflight  23.570s
ok  github.com/stickland1101/bridge/internal/proto       0.005s
ok  github.com/stickland1101/bridge/internal/sched       3.968s
ok  github.com/stickland1101/bridge/internal/server     30.832s
ok  github.com/stickland1101/bridge/internal/sessionclient 10.690s
ok  github.com/stickland1101/bridge/internal/supplyread   1.002s
ok  github.com/stickland1101/bridge/internal/sysprobe     0.026s
ok  github.com/stickland1101/bridge/internal/telemetry    0.010s
```

## 修改模块冒烟（确切命令 + rc 原文）

| lane/模块 | 确切命令 | rc | 结果原文/摘要 |
|---|---|---|---|
| 7714 deploy-agent wiring | `python3 deploy/test_deploy_agent_wiring.py` | 0 | `Ran 3 tests ... OK`（真 systemd unit → 真 CLI） |
| 7714 docker 冒烟 | `bash deploy/docker/smoke-test-deploy-agent.sh` | 2 | `DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN reason=docker-binary-absent docker_bin=docker`（**UNKNOWN≠PASS**） |
| 7719 relay true rows | `bash scripts/relay-agents-realrows-coldstart-smoke.sh` | 0 | `RESULT=PASS relay_agents_realrows_coldstart`（真 binary 冷启 + 两轮幂等 + stale/prune） |
| 7720 disk-retention install | `python3 deploy/test_disk_retention_cron_install.py` | 0 | `Ran 12 tests ... OK` |
| 7720 disk-retention wiring | `python3 deploy/test_disk_retention_wiring.py` | 0 | `Ran 3 tests ... OK`（真 ExecStart/cron dry-run + 真实 lane-inbox alert） |
| 7723 mem-admit | `bash scripts/acceptance/mem-admit-cgroup-psi-20261221/smoke.sh` | 0 | `CLI_POLICY_RC=0` `CLI_WHY_RC=0` `SMOKE_RC=0`（含真 bridge binary sched policy/why） |
| 7727 queue-bindings | `bash scripts/queue-bindings-prod-rows-deploy-smoke.sh` | 0 | `RESULT=PASS queue_bindings_deploy_contract`（真 entrypoint + 真 binary，on/off/healthcheck 三种形状） |
| 7736 codeg nginx patch | `bash test/codeg_ui_nginx_patch_test.sh` | 0 | `===== codeg nginx patch cold-start: 通过 47 / 失败 0 =====`（真子进程 + stub nginx/systemctl） |
| 7750 canary acceptance | `python3 scripts/acceptance-next-train-20261222.py --self-test` | 0 | `SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0`（空夹具先 FAIL，真行夹具 PASS） |
| 7742 lifecycle | （纯报告 lane：仅文档） | - | 无模块级真启动冒烟；整树 key package test 覆盖 |

7724/7725/7741/7754 因交叉冲突未进入最终试合树，故本支不对其模块冒烟；它们的真行冒烟应在重排/重基后的下一班跑。

## 下一班发车序

**推荐（已在丢弃式 worktree 全量验证 clean）：**

1. 7714 pipeline-batch0-wiring
2. 7720 disk-retention
3. 7723 mem-admit（栈顶 d）
4. 7724 disk-alert-consumer
5. 7725 pool-watermark
6. 7727 queue-bindings
7. 7742 lifecycle
8. 7754 disk-alert-multiwriter（含 7734 基线）
9. 7736 unicom（**先 rebase 到 beta**；cherry-pick 已验证 clean）
10. 7750 canary-acceptance（**先 rebase 到 beta**；cherry-pick 已验证 clean）

**替补序（若 7741 必须进本班）：** 把 7727 换成 7741，其余同上；已验证 7714→7720→7723→7724→7725→7742→7754→7741 全 clean。

## 剔除建议

- **7719 relay-true-rows 本班剔除/后移**：它一 lane 阻塞 7724、7725、7754 三 lane；三 lane 彼此 clean。若 relay 优先级更高，则反向剔除 disk-alert 三 lane，二选一。
- **7741 pipeline-tables-owner-b 后移**：与 7727 在 8 个文件上对称冲突；且 7753 对 7741/7742 的审计在飞，本试合不预判审计结论，建议审计落定后再发。
- **7736/7750 不是剔除，而是必须 rebase**：两者 base=main，不能直接合 beta（即使文本 clean）。
- 7742 为纯文档 lane，可随班；仍受 7753 审计结论约束。

## 新问题

1. **payload 分支 base 不是 beta**：7736、7750 基于 main `2fc3e39`（领先 beta 2446 commits）。直接合 beta 文本 clean 但会把 main 历史拖入，发车门前应强制检查 `merge-base == beta176a35c` 或要求 rebase。
2. **7723 lane 无唯一分支名**：b/c/d 栈，登记表应明确 lane→单一 head，否则只能按 UNKNOWN 处理。
3. **deploy-agent docker 冒烟在无 docker 主机只能 UNKNOWN**（rc=2），需在有 docker 的宿主机补跑才算 PASS。
4. 交叉冲突均为可加性/并集型，但仍需人工重基后重跑整树门与模块冒烟。

## 全流程

- 碰的资源：`/work/bridge`（fetch refs、只读主 checkout）、`/tmp/next-train-trial-merge-20261222`（试合 worktree + 本报告）、`/tmp/trial-individual`（丢弃式对照）、broker remote（仅 push `fix/next-train-trial-merge-20261222`）。
- 不存在的资源及处理：
  - 仓库/工作区无 PLAN 文件 → 不伪造；欠账写在本报告 “PLAN/欠账” 节，建议后续建立 `docs/PLAN.md` 或根 `PLAN.md`。
  - docker 二进制不存在 → 冒烟如实 UNKNOWN rc=2，不伪造 PASS。
  - 7723 唯一分支名不存在 → 记 UNKNOWN，用已验证包含 b/c 的栈顶 d 试合。
- PLAN/欠账：
  1. 7719 与 disk-alert 三 lane 的重基（keepersnap `Snapshot`/`Collect` 并集）。
  2. 7741 与 7727 的 reconciler-owner 表集合/healthcheck 并集重写，并重跑 `deploy/test_reconciler_owner_deploy.py`。
  3. 7736/7750 rebase 到 beta 并重跑 nginx/acceptance 冒烟。
  4. 有 docker 宿主补跑 deploy-agent docker 冒烟。
  5. 统一 lane→branch 登记（7723 这类栈）。
- 约束遵守：未合 beta/main，未部署，未推其他支；未用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；未整读大文件/整仓；凭据值未入日志、报告、提交。

NEXT-TRAIN-TRIAL-MERGE-DONE
