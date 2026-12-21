# Bridge beta/main 分叉核对与三供 PR 支定版报告（BRIDGE-BETA-MAIN-RECONCILE-DONE）

- 任务分支：`fix/bridge-beta-main-reconcile-20261219`
- Marker：`BRIDGE-BETA-MAIN-RECONCILE-DONE`
- 性质：**纯报告任务；无构建、无单测、无冒烟、无部署、无 main 合并/推送**。
- 核对时点：`2026-12-18T20:28Z`（`2026-12-19 04:28 +0800`）；`4316cc9` 提交时间 `2026-12-18T16:59:17Z`（`2026-12-19 00:59:17 +0800`），核对时已超 3 小时。
- 作用域：仅推本报告分支；未改共享 `/work/bridge`，未推 `main`/`beta`，未部署，未删任何远端分支。

## 0. Gate0 与隔离环境

- `hostname` = `587089a52fa1`；控制面核对 `control_host=hcss-ecs-47d5`、`control_bash=true`、`remote_root=/work/bridge`，路径映射 `/home/collin` → `/work`。
- 已正向核对 `/work` 下目标仓 checkout 存在：`/work/bridge` 为 git checkout（`/home/collin/bridge` 亦指向 `/work/bridge`）。该共享 checkout 为 shallow clone，仅用于确认存在性；本报告**未**用它做全量历史比对，也未修改它。
- 隔离克隆：`/work/bridge-beta-main-reconcile-20261219-82a6ddd6`（唯一后缀 `82a6ddd6`，对应 `BRIDGE_TRACE_ID`/`BRIDGE_TASK_ID`）；临时目录：`/tmp/lane-reconcile-20261219`。
- 远端凭据走 broker capability：全局 git 配置已存在 `code.stickland.top` 的 `insteadOf` 重写与 `cred-git-helper`，隔离克隆经 broker 拉取；未匿名直连 github，未将任何 token/凭据值写入本报告或任务记录。
- 已完整 fetch 比对所需对象（`origin/main` 与 `refs/pull/36..39/head`），比对均在本地对象库完成；未在共享 `/work/bridge` 上写入。

## 1. 现 main / beta 精确拓扑

### 1.1 端点与分叉

| 引用 | 完整 SHA | 说明 |
|---|---|---|
| `origin/beta`（工作基线） | `e9097eda1836376325a7268ca07b00fd39875928` | 现 beta 头 |
| `origin/main` | `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` | 现 main 头（Merge PR #38） |
| merge-base（`git merge-base` 默认） | `b9a5a8d88174b85485e80ffb2959cf1d2df5c82a` | 单基输出 |
| merge-base（`--all`，**两个**） | `b9a5a8d88174b85485e80ffb2959cf1d2df5c82a`、`9e5fba8638b73503afca37e5c48ae944168c5c5c` | **criss-cross 多 merge-base（新发现）** |

- `git rev-list --left-right --count beta...main` = **`33 22`**：beta 独有 **33** 提交、main 独有 **22** 提交。
- 以单一 `b9a5a8d` 为基数的可计数为 `b9a5a8d..main=30`、`b9a5a8d..beta=41`；因第二个共同祖先 `9e5fba8` 也存在，基数不同计数会变化，审计应使用 reachability 的独有集合并保留 `--all` 结果。
- `9e5fba8`（PR #37 合并提交）与 `b9a5a8d` 同时是 main 与 beta 的祖先；两者分别沿不同合并路径进入 beta，形成交叉基。

### 1.2 main 独有 22 提交的构成

main 独有链覆盖 PR #39 与 PR #38 两批（按第一父链摘要）：

```text
9e5fba8 → 9db4f7a (merge beta b9a5a8d into main 9e5fba8)
        → 4316cc9 (PR #39 report)
        → 3300bdc (Merge PR #39)
        → 95ff937 (P0 merge main into quarantine/zombie)
        → 19d9483 (P0 merge origin/main 3300bdc)
        → b4b9d08 (PR #38 report, P0-CONFLICT-RESOLVE-DONE)
        → 7d80b3e (Merge PR #38 = current main)
```

其余 main 独有提交为 quarantine/cooldown autoclear、zombie session close、terminal cooldown backoff、夹具与报告提交（`354c7f6`、`ce73aa4`、`e76a787`、`8ed8ace`、`bcdce52`、`049c06b`、`b0163d9`、`4ff0744`、`7bf8c9b`、`e299b5c`、`7c99e18`、`0e34d79`、`409ff0c`、`c2a6397`、`3d4b886` 等）。

### 1.3 beta 独有 33 提交的构成

beta 独有包含：channel-health failover（`d5c11e4`、`5aa2352`、`5af4f8b` 等）、laneq auto-settle/dispatch sink/inflight（`577775e`、`179b0d0`、`43b1627`、`24912bf`、`861315f`、`de4e0db`、`17114f5`、`5f3e9c0` 等）、relay stream drop 修复（`c1f9349`、`f64d9a6`）、checkout probe 分类（`f73a18c`）、cred unified DB keystore（`15f4dfd`、`baefcd4`）、dash unified/recheck（`f276624`、`5613346`、`cbfc6b4`、`b29d9c2`、`a1f680e`）及对应 merge/report 提交（`31c3ed1`、`7c64fde`、`f096a22`、`8ad9fc8`、`1c94fec`、`81c4031`、`10e13dc`、`fb6c64b`、`e9097ed`）。

结论：现分叉是“main 已收 PR39+PR38 的 P0/隔离/僵尸收口，beta 后续又收 channel-health/laneq/cred/dash”的双向分叉；不是简单 main 领先或 beta 领先。

## 2. 三供 PR 支与现 main/beta 核对

### 2.1 任务号到远端支的映射

| 任务号 | 供 PR 支 / head | 映射证据 | 置信 |
|---|---|---|---|
| `6244` | PR #39 `fix/bridge-beta-promote-integrate-20261219` @ `4316cc91fc0ae08cc8e41a8b2ab5ba5fd9ee32cf` | 任务给定 SHA 与 `refs/pull/39/head` 一致；main 经 `3300bdc` 合并 | 确定 |
| `6255` | PR #38 `fix/p0-integrate-quarantine-zombie-20261219` @ `b4b9d08de6f57cee10df422884a9e33372b1a3f2` | 任务给定 SHA 与 `refs/pull/38/head` 一致；main 经 `7d80b3e` 合并 | 确定 |
| `6242` | 任务未给 SHA；**推断** PR #37 `fix/session-p0-integrate-20261218` @ `d51f809be42766b5cdf9eba2f5e1013f19d64d33` | 远端 heads/PR 命名无 `6242`；按相邻供 PR 时序与唯一未映射的近期 PR #37 推断；该支已双含，故“作废”结论不受映射选择影响 | **推断/待补 SHA** |

### 2.2 祖先、独有提交与 merge-tree 结果

（`merge-tree` 均在隔离 clone 内只读模拟，rc=0 表示无文本冲突，不代表语义/测试通过。）

| 供 PR / head | main 祖先 | beta 祖先 | 支独有 vs main | 支独有 vs beta | merge-tree → main | merge-tree → beta | 定版建议 |
|---|---|---|---|---|---|---:|---|
| `6242` 推断 PR#37 @ `d51f809` | **是** | **是** | 0 | 0 | rc=0（无操作） | rc=0（无操作） | **作废/无需合入** |
| `6244` PR#39 @ `4316cc9` | **是** | **否** | 0 | **2**（`9db4f7a`、`4316cc9`） | rc=0（已包含） | **rc=0 无冲突**；结果仅比 beta 多 3 文件 | **不单独合并；由 6255 整提覆盖**（若单独合仅取 `test/regress.sh` 增量） |
| `6255` PR#38 @ `b4b9d08` | **是** | **否** | 0 | **21**（PR39 + P0 全链，不含 main 的合并提交 `7d80b3e`） | rc=0（已包含） | **rc=0 无冲突**；结果比 beta 多 14 文件，且分支树 == main 树 | **整提（首选）** |

补充实测：

- `git diff --quiet origin/main b4b9d08` → `0`：PR #38 head 与现 main `7d80b3e` **树完全一致**（仅差 main 的合并提交对象）。因此整提 `b4b9d08` 到 beta 等价于把现 main 内容并入 beta，同时保留 beta 独有 33 提交的树内容。
- PR #39 @ `4316cc9` 相对 beta：`beta..4316cc9=2`、`4316cc9..beta=33`，merge-base=`b9a5a8d`。并入 beta 的增量只有：
  - `test/regress.sh`（12 行：新增 `strip_exec_diag` 及回归断言，修 merge commit `9db4f7a` 的冲突解决接缝）；
  - `reports/bridge-beta-promote-integrate-20261219.md`（262 行）；
  - `reports/bridge-beta-promote-integrate-20261219-manifest.json`（32 行）。
  其余 main.go/colab_pool.go 等差异在 merge-tree 结果中由 beta 新侧保留，无冲突。
- PR #38 @ `b4b9d08` 并入 beta 的 14 个文件增量：
  - 代码：`cmd/acp-remote/migrate.go`（+81 行）、`internal/sched/colab.go`（+6 行）——加入 `maxMigrationTerminalBackoffs`/`ledger.thaw`/`rearm`/`tryTerminalResume` 有界终局退避与 cooldown 过期后失败计数重置；
  - 测试/夹具：`cmd/acp-remote/cooldown_terminal_resume_test.go`、`internal/sched/cooldown_reprobe_test.go`、2 个 acceptance fixture、`scripts/acceptance-quarantine-integrate-20261218.sh`；
  - 文档：PR #38 冲突解决报告 + quarantine/zombie 历史报告；
  - `test/regress.sh`（同 PR #39 的修复，已包含在其祖先中）。
- 实际临时 worktree 演练（隔离 clone 内，未改远端、已清理）：
  - `git merge --no-ff --no-commit b4b9d08` 到 beta：`rc=0`，日志 `Auto-merging cmd/acp-remote/migrate.go` 后 `Automatic merge went well`，14 个暂存文件，无冲突标记；
  - 先 `merge 4316cc9` 再 `merge b4b9d08`：两步均 `rc=0`，最终文件集合与直接合并一致（3 + 11 = 14）；
  - PR #37/38/39 的 merge-tree 对 main/beta 均 `rc=0`。

## 3. 定版建议与执行顺序

### 3.1 逐支定版

1. **`6242`（推断 PR#37 @ `d51f809`）：作废 / 无需操作。**
   - 已是 main 与 beta 的共同祖先，支独有提交 0；无代码增量可合。若远端仍存在该源支，由授权清理 lane 关闭/删除即可（本任务未执行）。

2. **`6244`（PR#39 @ `4316cc9`）：不单独整提；由 `6255` 整提覆盖。**
   - 其 2 个 beta 独有提交中，`4316cc9` 纯报告/manifest，`9db4f7a` 是历史 beta→main 合并提交；**不推荐**把历史合并提交整体 cherry-pick 到 beta（会重复历史并带入已过期的 `integrate-beta-9db4f7a` 候选 manifest）。
   - 唯一需要保留的代码增量是 `test/regress.sh` 的 `strip_exec_diag` 接缝修复，该增量已完整包含在 `6255` 支内；整提 `6255` 时一并带入。
   - 若流程强制逐支合 beta：可先 `merge --no-ff 4316cc9`（无冲突），仅带入 test/regress.sh + 报告/manifest；随后再合 `6255`。但这只是流程冗余，非必要。

3. **`6255`（PR#38 @ `b4b9d08`）：整提（首选且一次覆盖）。**
   - 分支树与现 main `7d80b3e` 相同，含 PR#39 合并结果和 PR#39 head 祖先；整提会把现 main 独有 21 提交内容（及 22 提交中的合并落点）并入 beta，并保留 beta 独有 33 提交改动。
   - 实测 merge-tree 与临时真实 merge 均无冲突；`migrate.go` 自动合并成功，无 `<<<<<<<`/`>>>>>>>` 标记。
   - 整提是唯一一个同时补齐 P0 quarantine/zombie/terminal-backoff 与 `test/regress.sh` 修复、且不丢 beta 新特性的动作。

### 3.2 推荐顺序

```text
0) 冻结/记录当前 pin：main=7d80b3e、beta=e9097ed（本报告仅记录，不改远端）
1) 6242：作废/无需合并（0 独有提交）
2) 6244：不单独合并（由 6255 整提覆盖；若强制逐支则先 6244 后 6255，均无冲突）
3) 6255：整提 b4b9d08 到 beta（merge --no-ff，无冲突）
4) 合并后由集成/验证 lane 重新执行 build、Go/Python 测试、regress 与语义复核（本纯报告未执行）
5) 重新生成并补齐部署 manifest，preflight PASS 后再由部署 lane 评估 canary；当前仍 NO-GO/HOLD
```

> 以上均为报告建议；本任务未执行任何 merge、未推 main/beta、未部署。

## 4. Manifest 缺口报告

现有唯一候选 manifest：`reports/bridge-beta-promote-integrate-20261219-manifest.json`（`release_id=integrate-beta-9db4f7a`，`created_at=2026-12-18T16:54:26Z`）。PR #38 head `b4b9d08` 支本身没有独立 manifest，只有报告。

| 字段 | 现值 | 判定 / 缺口 |
|---|---|---|
| `components.bridge_image.tag` / `.sha256` | `UNKNOWN` / `UNKNOWN` | **UNKNOWN**：缺真实镜像 tag 与 digest |
| `components.colab_harness.tag` / `.sha256` | `UNKNOWN` / `UNKNOWN` | **UNKNOWN**：缺真实 harness 制品 tag/目录摘要 |
| `components.acp_remote` | `version=9db4f7a` + 本地 sha256 | 有本地产物哈希，但 **pin 已过期**（当前 beta 为 `e9097ed`，整提 6255 后还会前进） |
| `components.lease_bin` | `version=9db4f7a` + 本地 sha256 | 同上，需按最终合并头重建 |
| `components.local_bin` | `version=integrate-9db4f7a` + 本地 sha256 | 同上，需按最终合并头重建 |
| `config.keys` | `[]` | **缺口**：未采集生产 config env 文件/键及逐键哈希 |
| `known_good` | `UNKNOWN` | **缺口**：未采集生产 known-good 指针 |
| `rollback` | `{}` | **缺口**：未生成 previous manifest/rollback point，`previous_manifest_sha256` 缺失 |
| `deploy/deploy-atomic.py preflight` | `status=UNKNOWN`，`rc=2` | **禁止视作 PASS**：readback `PASS=3, FAIL=0, UNKNOWN=2`；reason 为 `bridge_image`/`colab_harness` 的 tag/sha256 missing or UNKNOWN |

补齐要求（部署 lane 执行，禁止用 UNKNOWN 或伪造值放行）：

1. 传入真实 `--image-ref` / 镜像产物，填 `bridge_image` 的 tag 与 sha256；
2. 传入真实 `colab-lab` harness 制品/目录（`--colab-harness`/`COLAB_HARNESS_PATH`）生成真实 tag 与 sha256；
3. 采集生产 config env 键生成逐键 hash（只记 hash，不记凭据值）；
4. 采集生产当前 known-good/previous manifest 生成 rollback JSON，确保 `previous_manifest_sha256` 为真实 64 位 sha256；
5. 在最终合并后的 beta 头上重新生成 manifest（更新 `release_id`/组件版本与哈希），重跑 preflight 至 `status=PASS`、`UNKNOWN=0`（rc=0）后再执行 canary/切换。

## 5. 冲突与语义接缝

- 文本冲突：6242/6244/6255 对现 main/beta 的 merge-tree 均为 `rc=0`；6255 实际临时 merge 亦无冲突。`cmd/acp-remote/migrate.go` 自动合并成功。
- **无文本冲突 ≠ 语义已验证**：本任务纯报告，明确**未执行** `go build`、`go test`、Python 测试、`test/regress.sh` 或任何冒烟，因此不能给出 PASS/GO 结论。
- 既有报告记录的未解语义 UNKNOWN 仍在，应在整提后的验证 lane 补测：
  - 活跃 cooldown 与过期 quarantine 同时存在时 cooldown 优先拦截；过期隔离复探不会绕过 cooldown（PR #38 报告 §2.1）；
  - suspend TTL 大于 zombie 停长阈值且失去活连接时的 zombie 收口边界（§2.2）；
  - 会话快照周期/节流与迁移最后重试并发时无法证明“最后一次 diff 必含最新改动”，失败时保留 recovery bundle 并明确告警（§2.3）；
  - PR #39 报告记载的旧候选 manifest/preflight UNKNOWN 与回滚点口径仍属未闭合。

## 6. 新问题、风险与 UNKNOWN

1. **新发现：criss-cross 双 merge-base。** 现 main/beta 的 `git merge-base --all` 返回 `b9a5a8d` 与 `9e5fba8` 两个基；此前 `6310` 与 PR #39 报告的单一 merge-base 口径已不适用于当前拓扑。后续审计/重放必须用 `--all` 并保留双基，不能只引用默认单基。
2. **任务 `6242` 缺 SHA。** 远端无 `6242` 名称 ref，本报告按 PR #37 `d51f809` 推断；需任务方补 SHA 才能把映射从推断升为确定（不影响该支已双含、应作废的结论）。
3. **Manifest 过期且缺件。** 现有候选 manifest 针对 `integrate-beta-9db4f7a`，不是当前 beta `e9097ed`，更不是未来整提后的头；`bridge_image`/`colab_harness` 为 UNKNOWN，config/known_good/rollback 全缺，preflight `UNKNOWN rc=2`。6255 支无独立 manifest。
4. **PR #39 报告的回滚/排序口径已过时。** 其所述 main 基线 `9e5fba8`、beta pin `b9a5a8d`、P0 源支 `3d4b886` 已被现 main `7d80b3e`/PR#38 head `b4b9d08` 取代；只能作为历史证据引用，不能作为当前 pin。
5. **纯报告边界。** 未构建/测试/冒烟；任何整提后仍需重新跑完整验证和 manifest preflight，当前部署结论保持 **NO-GO / HOLD**。

## 7. 证据摘要（本地只读命令）

```text
beta = e9097eda1836376325a7268ca07b00fd39875928
main = 7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a
merge-base default = b9a5a8d88174b85485e80ffb2959cf1d2df5c82a
merge-base --all   = b9a5a8d88174b85485e80ffb2959cf1d2df5c82a
                     9e5fba8638b73503afca37e5c48ae944168c5c5c
rev-list --left-right --count beta...main = 33  22
pr37=d51f809  pr38=b4b9d08  pr39=4316cc9
pr38 tree diff vs origin/main = 0
pr39 merge-tree(beta, pr39) = 7c395eba092fd813469f52cb949893f6f7b9fe09 (rc=0)
pr38 merge-tree(beta, pr38) = bda67b24ee5f735ce043ed9ac7d40e808804d54a (rc=0)
temp merge --no-commit pr39 into beta: rc=0, 3 files
temp merge --no-commit pr38 into beta: rc=0, 14 files, no conflict markers
```

BRIDGE-BETA-MAIN-RECONCILE-DONE
