# 7264 spawn-rootfix2 P0 PR 预检与定版/部署 Canary 清单

- Lane/分支：`fix/spawn-rootfix-deploy-precheck-20261221`
- Marker：`SPAWN-ROOTFIX-DEPLOY-PRECHECK-DONE`
- 性质：**纯报告支**；未修改生产代码/配置/脚本，未合 `main`，未部署、未重启、未推 `beta`。
- 时间（UTC）：`2026-12-20T20:55:49Z` 重新执行真实 `ls-remote` 核头；本报告只推本分支。
- 目标：为 7264 `fix/okx-spawn-rootfix2-20261221@6f41c89` 的 PR/定版提供当前远端事实、整提/cherry-pick 建议、先失败验收与部署 canary（连续 20 路零无 external）清单。

## 1. 结论（先看）

| 项 | 实测/结论 |
|---|---|
| Gate0 | **PASS**：执行端 `hostname=2a415debdcec`（非 `hcss-ecs-47d5`）；未只凭 12 位 hex 判定沙箱，已正面核对 `/work` 存在且 `/work/bridge/.git` 目标仓 checkout 存在。`df -h /work /tmp` 可用 `107G`（使用 2%），>20G 下限。`workspace_info.control_host=hcss-ecs-47d5` 是控制面映射，执行端核验用 `/work` 与 checkout。 |
| 隔离/通道 | 隔离目录 `/work/bridge-spawn-rootfix-deploy-precheck-20261221`（从租约已 provision 的 `/work/bridge` 复制，未改共享 checkout）；会话专属临时目录 `/tmp/bridge-deploy-precheck-20261221`。全局 broker `insteadOf` rewrite 与 `credential.helper` 均存在；所有远端操作走 broker，未匿名克隆私仓、未直连 GitHub 认证重试。 |
| 远端头（`20:55:49Z`） | `main=d7847e40723a06cfa32e2fc6a07ec839c2d4918e`；`beta=f0cc59a8c6777d09b1623f5de038b31f46e47147`；`fix/bridge-beta-promote-decision-20261221=3d9473a069ed7eb5385f0581d326fc22223495fd`；`fix/okx-spawn-rootfix2-20261221` **远端引用未找到**（原 head 提交仍在 beta） |
| main/beta 拓扑 | `main` 是 `beta` 严格祖先（`merge-base --is-ancestor` rc=0）；`beta` 领先 `main` **93** 提交（56 非 merge + 37 merge），`main` 领先 `beta` **0** 提交 |
| 7264 是否已入 beta | **YES**：`6f41c89fe9d879bd960b201215c84947d28a3f8f` 在 `beta@f0cc59a` 祖先链中（`6f41c89..beta`=20、`beta..6f41c89`=0）；由 merge `fffa30c6a0678bc14755fadf5d0dc617dfa6d3fa`（parents `8bccf9f` + `6f41c89`）合入，代码提交 `c5b626d6` 也在 beta；`main` 尚未包含（`6f41c89-in-main=NO`，但 `main` 是 `6f41c89` 祖先） |
| 7283 结论支 | 分支 `fix/bridge-beta-promote-decision-20261221@3d9473a069ed7eb5385f0581d326fc22223495fd`，父提交 `8bccf9f`，仅新增 `reports/bridge-beta-promote-decision-20261221.md`；尚未入 `beta`/`main`（`beta..decision`=1、`decision..beta`=7）。其结论：`beta@8bccf9f` 整提 GO（代码范围），7264 以独立 PR 优先入 main（或最小 cherry-pick），**部署 HOLD/非 GO**，N1 okx `/work/okx` provisioning 403、pi-acp bundle 403/五 consumer pin、MCP live 容器、schema v9→v10、僵尸 F1/F2 未闭合 |
| 定版建议（当前事实下） | **主建议：整提 `beta→main`（`--no-ff`），不再单独 cherry-pick 7264**。因 7264 已随 7284 `merge-EO` 进入 `beta@f0cc59a`，且 `main` 为 `beta` 严格祖先，整提一次即可带上 P0 且不制造重复提交/重复合并风险。先等 7284 合 beta 收口并重新 `ls-remote` pin 头、重跑基线/候选验收与 `merge-tree`。若 P0 必须抢在 7284 收口前单独入 main，见 §4 的独立 PR/最小 cherry-pick 备选。 |
| 部署结论 | **本报告不部署、不合 main**；即使代码合入，部署仍为 **HOLD**，必须先闭合 §5 前置门并满足 §6 连续 20 路零无 external canary。 |

一句话：`main@d7847e4` 是 `beta@f0cc59a` 严格祖先，`beta` 领先 93；7264 的 `6f41c89`/`c5b626d` 已由 7284 的 `merge-EO` 合入 beta，但远端原任务分支引用已消失；建议等 7284 收口后整提 beta→main，以最小 cherry-pick 仅在变更控制强制且 P0 必须先行时使用。

## 2. 真实远端核头与拓扑证据

### 2.1 最终 `ls-remote`（真跑，未复用旧快照）

命令：

```bash
git -C /work/bridge-spawn-rootfix-deploy-precheck-20261221 ls-remote origin \
  refs/heads/main refs/heads/beta \
  refs/heads/fix/bridge-beta-promote-decision-20261221 \
  refs/heads/fix/okx-spawn-rootfix2-20261221
```

`2026-12-20T20:55:49Z` 原始输出（`refs/heads/fix/okx-spawn-rootfix2-20261221` 无返回行）：

```text
f0cc59a8c6777d09b1623f5de038b31f46e47147	refs/heads/beta
3d9473a069ed7eb5385f0581d326fc22223495fd	refs/heads/fix/bridge-beta-promote-decision-20261221
d7847e40723a06cfa32e2fc6a07ec839c2d4918e	refs/heads/main
```

说明：共享基线仓 `/work/bridge` 初始为 shallow（仅 `main@d7847e4` 边界）；在隔离副本中执行 `git fetch --unshallow --no-tags origin ...` 后重算拓扑，避免把 `d7847e4` 旧历史误计入 `main..beta`。未改共享 checkout。

### 2.2 祖先与计数（隔离副本本地对象）

```text
main=d7847e40723a06cfa32e2fc6a07ec839c2d4918e
beta=f0cc59a8c6777d09b1623f5de038b31f46e47147
decision=3d9473a069ed7eb5385f0581d326fc22223495fd

git merge-base --is-ancestor origin/main origin/beta   # rc=0 -> YES
git rev-list --left-right --count origin/main...origin/beta
# 0	93
git rev-list --count origin/main..origin/beta           # 93
git rev-list --count --no-merges origin/main..origin/beta # 56
git rev-list --count --merges origin/main..origin/beta    # 37

git merge-base --is-ancestor 6f41c89 origin/beta        # rc=0 -> YES
git merge-base --is-ancestor 6f41c89 origin/main        # rc=1 -> NO
git merge-base --is-ancestor origin/main 6f41c89        # rc=0 -> YES
git rev-list --count origin/main..6f41c89               # 73
git rev-list --count 6f41c89..origin/beta               # 20
git rev-list --count origin/beta..6f41c89               # 0
```

### 2.3 7264 / 7284 / 7283 事实

- 7264 提交链：`6f41c89`（`docs(report): settle OKX-SPAWN-ROOTFIX2-DONE`）→ `c5b626d6`（`fix(okx-spawn): fail over and short-circuit deterministic checkout/probe failures`）。报告文件 `reports/okx-spawn-rootfix2-20261221.md` 在 beta 树中，Marker `OKX-SPAWN-ROOTFIX2-DONE` 存在；报告记录基线 `pass=3 fail=3`、修复后 `pass=6 fail=0`、真实二进制 smoke `checkout_not_ready switched=unicom->colab ... cancelled=0 exit=0`，并注明未部署/需连续 20 路零无 external。
- 7284 `merge-EO` 当前可见落点：`beta@f0cc59a` 的提交信息为
  `Merge remote-tracking branch 'origin/fix/contains-unknown3-20261221' into merge/merge-bridge-eo-20261221`；
  其第一父链依次见 `f0cc59a`、`24023b4`、`fffa30c`（合入 `fix/okx-spawn-rootfix2-20261221@6f41c89`）。beta 相对 7283 结论支基线 `8bccf9f` 已前进 7 个提交：`f0cc59a`、`24023b4`、`fffa30c`、`6f41c89`、`c5b626d`、`e0a5d61`、`e01181e`。
- 7283 结论支 `3d9473a` 是 `8bccf9f` 的子提交，仅改 `reports/bridge-beta-promote-decision-20261221.md`；它**尚未合入 beta/main**。其报告基于 `beta@8bccf9f`（当时领先 main 86），当前实际 beta 已领先 93，且其中“6f41c89 不在 beta”的判断已被 7284 改变，执行合入前必须按最新 head 重核/更新，不得直接引用旧计数。

## 3. 纯报告/无冒烟声明

**无冒烟**：本 lane 为纯调查报告支，未修改任何生产模块、脚本或配置，未构建/启动服务、未执行模块冒烟或新回测。本节报告中的验收/冒烟命令与结果是**给后续合并/部署 lane 的必须执行清单**（以及引用 7264 既有报告的事实），不代表本 lane 重新跑过；本 lane 只真跑了 `ls-remote`、隔离 fetch、本地 git 祖先/计数与文件局部检查。

## 4. 整提 / cherry-pick 7264 到 main 的定版建议

### 4.1 主建议：等 7284 收口后整提 `beta→main`（推荐）

理由：

1. `6f41c89` 已由 7284 `merge-EO` 合入 `beta@f0cc59a`，不再是“beta 外待合支”；`main` 是 `beta` 严格祖先（main 独有 0），整提是纯前向增量。
2. 以 `--no-ff` 整提 `beta@<重新 pin 的最终头>` 到 `main`，一次带入 7264 P0（`c5b626d`+`6f41c89`+报告）和 7284 的其余变更及 7283 报告支（若已合 beta），避免单独 cherry-pick 造成同一改动在 main/beta 两份不同提交身份、后续双向同步审计复杂。
3. **禁止直接把 beta 树强推/覆盖 main**；保留 `main@d7847e4` PR#48 父链，不逐条 cherry-pick beta-only 历史。

执行门：7284 合 beta 完成后重新 `ls-remote` 冻结 beta 头；核对 `main` 仍为 beta 祖先、`6f41c89` 仍在 beta、`git merge-tree --write-tree main beta` 无冲突；重跑 §5 先失败验收与模块冒烟后才允许合 main。

### 4.2 备选 A：P0 必须先行时，用 `6f41c89` 独立 PR 合 main（非 cherry-pick）

- 远端 `refs/heads/fix/okx-spawn-rootfix2-20261221` 当前已不存在；若走独立 PR，需要先由有序 lane 以 `6f41c89` 重建/恢复 PR 分支（或从隔离副本推到任务分支），PR head 用 `6f41c89`、目标 `main`。
- 该提交是 `main` 的干净前向增量，但它相对 `main` 带 **73** 个提交（71 个 beta 旧提交 + `c5b626d` + `6f41c89`），不是最小内容 PR；合后 beta 仍有 20 个后续提交待整提/同步。
- 不得再把 `c5b626d` 重复 cherry-pick 到已包含它的 beta。

### 4.3 备选 B：变更控制强制最小内容 PR 时，才从 main 新支 cherry-pick

- 从隔离 `main@d7847e4` 新建独立分支，执行 `git cherry-pick -x c5b626d6 6f41c89fe`（至少包含代码 `c5b626d` 与结算报告 `6f41c89`；保留原报告 Marker）。
- 记录这是内容等价但新提交身份；随后整提 beta 前必须重跑 `merge-tree`/构建/验收，确认无冲突/重复；只允许在 main 侧新支 cherry-pick，**绝对不要把 `c5b626d` 再 cherry-pick 进 beta**。
- 若连报告都可省略，至少 cherry-pick `c5b626d`，但需由后续结算补报告并更新 `ls-remote` 头，不建议省略验收证据。

## 5. 合入前先失败验收清单（后续 lane 必跑）

> 目的：不是只看既有 PASS 文案，而是确认 main 基线确实先失败、候选修复确实转绿、真实启动路径不止 unit/build。先失败脚本/夹具来自 `scripts/acceptance-okx-spawn-rootfix2-20261221.sh` 与 `fixture`；本 lane 未执行。

1. **重核远端与血缘**：新 lane 重新执行 `git ls-remote origin refs/heads/main refs/heads/beta` 并 pin 头；确认 `main` 是 `beta` 祖先、`6f41c89` 在 beta、beta 报告 `OKX-SPAWN-ROOTFIX2-DONE` marker 存在；`git merge-tree --write-tree origin/main origin/beta` 无冲突（若 beta 已前进，刷新分类/头）。
2. **main 基线先失败（FAIL_TO_PASS）**：在 main 基线隔离 worktree/副本运行
   `./scripts/acceptance-okx-spawn-rootfix2-20261221.sh .`，期望 `SUMMARY pass=3 fail=3`（rc=1），失败项必须为 3 个 F2P：
   - `f2p_checkout_not_ready_to_colab`
   - `f2p_breaker_skips_second`
   - `f2p_all_candidates_fatal`
   3 个 P2P（`p2p_unknown_origin_dispatches`、`p2p_checkout_origin_unknown`、`p2p_spawn_breaker_unit`）通过；记录原始 rc/失败摘要。
3. **候选修复同脚本转绿**：在 `6f41c89`/含 `c5b626d` 的候选 head 运行同一脚本，期望 `SUMMARY pass=6 fail=0`（rc=0），逐 CASE 输出 `RESULT ... PASS`。
4. **全量回归**：净化会话预设环境后运行
   `env -u BRIDGE_SESSION_TMP -u TMPDIR -u PI_CODING_AGENT -u PI_CODING_AGENT_DIR -u PI_CODING_AGENT_SESSION_DIR go test ./cmd/acp-remote ./internal/sched -count=1 -timeout 180s`，要求 rc=0；失败必须定位是否与本改动相关，不得静默跳过。
5. **真实二进制冒烟**：构建 `cmd/acp-remote` 并运行 `./scripts/smoke-okx-spawn-rootfix2-20261221.sh .`，要求 rc=0 且原始结果含 `SMOKE-BINARY-OK checkout_not_ready switched=unicom->colab ... cancelled=0 exit=0`（真实启动/dispatch/checkout/probe/session 路径，不是仅单测/build）。
6. **7284 新增增量**：相对于 7283 的 7 个新提交（含 `e0a5d61` dash/supply、`e01181e` contains 报告与 `6f41c89`）须各自对应报告/验收证据入窗；beta 继续漂移时重新 pin，不得沿用旧 `8bccf9f` 86 计数。

## 6. 部署 Canary 清单（连续 20 路零无 external）

> 本报告不执行部署；以下是部署 lane 的放行/回滚门槛。代码整提 GO 不等于部署 GO。

### 6.1 部署前置门（任一未闭合则保持 HOLD/blocks）

1. 重新 `ls-remote` 并冻结部署提交；确认部署二进制来自已合入 main 的已审提交，记录精确 `git rev-parse`。
2. 闭合或显式隔离 N1：`/work/okx` checkout provisioning `auth_or_403` 未解决时，暂停 okx 真实派发或按既定探测修复/固定指向 `okx_hygiene.clone_lane()`，禁止把未修 N1 当成 canary 通过。
3. 确认 `cred-lease`/`cred-broker` watcher claim-before-write 修复与本次 `cmd/acp-remote` rootfix2 一起在目标部署包内；准备旧二进制、配置、凭据备份和可执行回滚步骤。
4. 若同窗部署完整 beta：先解决 pi-acp artifacts 403/五 consumer pin 未同步、MCP live 容器重建验证、schema v9→v10 迁移顺序（先备份/停旧 writer，v9 验证稳定后再 v10）与僵尸 F1/F2 未修风险；不满足则只做已隔离的 rootfix2 控制面窗，不顺带全量。
5. 部署前 dry-run/部署五件套预检与 UNKNOWN-stop/FAIL-rollback 流程确认；保留 state journal。

### 6.2 Canary 执行与判定（连续 20 路）

- 真实派发 **20 路连续新 spawn**（不是 unit/fixture 代替），覆盖受影响后端（unicom/colab/okx 及其它可用候选），并至少包含：正常路径、显式后端 `checkout_not_ready` 换端、`agent_probe_failed` 换端、延迟绑定全候选失败回排队路径、UNKNOWN origin/probe 由真实 clone 兜底路径。
- 每路记录：`trace_id`/task id、选定后端、`stage=checkout/probe` 结果、是否发生 `expected switch`、session id、`external` 是否结算、是否 `cancelled`、`capability_unavailable`/inbox/交付异常、残留 inflight 计数。
- 日志关键字观测：`SPAWN-BREAKER-SKIP/SWITCH/OPEN`、`DISPATCH-DEFER-ALLFAILED`、`checkout_not_ready`/`agent_probe_failed`、`capability_unavailable`、无 external 结算。
- **放行判据（必须同时满足）**：
  1. **20/20 路都有 external 结算，零无 external**；
  2. 零静默 `cancelled`、零 `capability_unavailable`、零确定性失败在同一坏后端死循环；
  3. UNKNOWN origin/probe 未被误判 confirmed damage/误隔离（由真实 clone 兜底），鉴权/凭据未放宽；
  4. 无 inflight 预留泄漏、无回排队卡死；breaker 日志符合预期且有界。
- **失败处置**：任一路无 external、静默取消、错误隔离或凭据异常，立即停止 canary、发 `lane_notify(blocked)`、保留 trace/日志并回滚或维持旧二进制；修复后重新从第 1 路累计完整 20 路，不得跳过/拼凑通过。只有实际完成连续 20 路且记录可审计后，才把“解除条件”从 HOLD 改为 PASS。

## 7. 新问题（本 lane 增量发现/复核）

1. **7264 远端原任务分支引用已消失**：最终真实 `ls-remote`（`20:55:49Z`）查不到 `refs/heads/fix/okx-spawn-rootfix2-20261221`，但提交 `6f41c89` 仍通过 `fffa30c` 合并在 `beta@f0cc59a` 且 Marker/报告在 beta 树中。若需按“原分支开 PR”必须重建分支指向 `6f41c89`；若走整提 beta→main 则不受阻。已发 `lane_notify` milestone（seq=1）。
2. **7283 结论支未合 beta 且已落后 7 个提交**：`fix/bridge-beta-promote-decision-20261221@3d9473a` 仍是基于 `8bccf9f` 的独立报告支；beta 已到 `f0cc59a`（93 领先 main），且 7264 已入 beta，旧报告“7264 不在 beta”与 86 计数/分类需刷新后再用于合入决策。
3. **7284 `merge-EO` 进行中，beta 为移动目标**：本报告所有计数按 `beta@f0cc59a` pin；合 main/部署窗开始前必须再跑 `ls-remote` 并重核，若 beta 再前进不得沿用本报告头或直接整提未复核树。

## 8. 冒烟节

**无冒烟**（理由与范围见 §3：纯报告支，无生产模块改动；仅真跑远端 `ls-remote` 与本地 git 核验）。

`SPAWN-ROOTFIX-DEPLOY-PRECHECK-DONE`
