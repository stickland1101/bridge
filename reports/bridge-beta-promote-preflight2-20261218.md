# Bridge beta 提升部署 preflight 更新审计 2（BRIDGE-BETA-PROMOTE-PREFLIGHT2-DONE）

- 任务：`fix/bridge-beta-promote-preflight2-20261218`
- 分支：`fix/bridge-beta-promote-preflight2-20261218`（仅本报告支；不推 `main`、不推 `beta`）
- 性质：**纯报告更新 / 只读 git 审计**；未部署、未重启、未改生产配置、未合并/快进/强推 `main` 或 `beta`、未删除任何远端分支
- 前序报告：`reports/bridge-beta-promote-preflight-20261218.md` @ `292d7a5`（任务 6194；当时 `beta=1353794`、`main=b4ce142`，分叉 218/14，8 个冲突文件）
- 本次基线：`beta=78d64cf`（6209 批 AG 后）、`main=b4ce142`
- 隔离 worktree：`/tmp/lane-keeper2318-preflight2/wt`（从 `292d7a5` 开新报告分支，git 对象经 `/work/bridge` 共享）
- 会话临时目录：`/tmp/lane-keeper2318-preflight2/`
- Marker：`BRIDGE-BETA-PROMOTE-PREFLIGHT2-DONE`
- 采样时间：`2026-12-18T15:42Z` 左右（UTC；推送前复核头未变）

## 结论（先看）

1. **前序 6194 报告的“分叉 218/14 + 8 冲突文件”已过时（STALE）**：beta 已前进到 `78d64cf` 后，**`main` (`b4ce142`) 已经成为 `beta` (`78d64cf`) 的祖先**（full history 下 `git merge-base --is-ancestor origin/main origin/beta` rc=0）。
   - `merge-base(main, beta)` = `b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`
   - `main-only` = **0**（`git rev-list --count origin/beta..origin/main` = `0`）
   - `beta-only` = **248**（`155` non-merge + `93` merge）
2. **与 `main` 的文本冲突文件清单 = 空（0 个）**：只读 `git merge-tree --write-tree origin/main origin/beta` rc=`0`，结果树 `b3cddc4ca623f0953b5114905b6b50b586d385c1` 与 `origin/beta^{tree}` 完全相同；反向 `origin/beta` + `origin/main` 同样 rc=0。没有需要“去冲突”的文本冲突，但**前序 8 个冲突文件在 beta 已带语义修改差异**，回归风险仍需门禁验证。
3. **批次 0 状态：已由 beta 后续合并吸收，无需再 cherry-pick / 去冲突。** 前序 main-only 14 个提交现在逐一验证均为 `in beta = YES`；`git cherry -v origin/beta origin/main` 无输出（0 行）。
   - `main` 是 `beta` 祖先，因此从 git 层看，若 owner 批准，提升方向可对 `main` 做 **fast-forward 到冻结的 beta 头**（本报告不执行、不 push `main`）。
   - **但本报告不构成部署/提升放行**：248 个提交（含 93 个 merge）是大跨度推进，本次为纯报告未跑构建/单测/真实冒烟，生产 pin 与 DB/broker 回滚仍为 UNKNOWN。
4. **完整历史核验很重要**：`/work/bridge` 初始是 shallow（`.git/shallow` 在 `b4ce142`），会污染祖先/分叉计数；已执行 `git fetch --unshallow origin`（rc=0），以下判定均基于 `is-shallow-repository=false` 的完整历史。

---

## Gate0 与只读边界

- `hostname = d753b7a0ac2f`（12 位 hex，本身**不单独**视为沙箱证明；非控制面 `hcss-ecs-47d5`）。
- 正面核对通过：
  - `/work/bridge` 为有效 git 仓库（`git rev-parse --is-inside-work-tree` → `true`）；`/work` 可写空间约 `106G`（≥20G）。
  - `credential.helper = !cred-git-helper` 存在。
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 指向 `https://github.com/`（另有 `git@github.com:`、CNB rewrite）；remote 实际访问 `code.stickland.top`，未匿名 clone 私仓。
  - 凭据走 capability/broker（仅出现 `BRIDGE_CRED_*` 变量名，不记录/回显任何 secret/token 值）。
- 隔离目录带唯一后缀 `keeper2318`：`/tmp/lane-keeper2318-preflight2/wt`，会话临时目录 `/tmp/lane-keeper2318-preflight2/`。
- 本分支仅改报告文件；未写生产、未动 `main`/`beta` refs、未删分支。

## Fresh 远端基线（命令与输出原文）

```text
$ git ls-remote origin refs/heads/beta refs/heads/main
78d64cf52c7926b8b34c5d60b1869fcdc143dc55	refs/heads/beta
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/main
```

```text
$ git rev-parse --is-shallow-repository
false

$ git merge-base origin/main origin/beta
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0

$ git merge-base --is-ancestor origin/main origin/beta; echo rc=$?
rc=0

$ git merge-base --is-ancestor origin/beta origin/main; echo rc=$?
rc=1
```

```text
$ git rev-list --count origin/main..origin/beta
248
$ git rev-list --count --no-merges origin/main..origin/beta
155
$ git rev-list --count --merges origin/main..origin/beta
93
$ git rev-list --count origin/beta..origin/main
0
$ git rev-list --count --no-merges origin/beta..origin/main
0
$ git rev-list --count --merges origin/beta..origin/main
0
```

结论：`main` 严格为 `beta` 祖先；旧 6194 报告的 `beta-only=218 / main-only=14 / merge-base=52f48a7` 已被现状取代。

## 与 main 的冲突文件清单（只读 merge-tree，不 push）

```text
$ git merge-tree --write-tree origin/main origin/beta
b3cddc4ca623f0953b5114905b6b50b586d385c1
rc=0

$ git rev-parse origin/beta^{tree}
b3cddc4ca623f0953b5114905b6b50b586d385c1

$ git merge-tree --write-tree origin/beta origin/main
b3cddc4ca623f0953b5114905b6b50b586d385c1
rc=0
```

- **冲突文件清单：`[]`（0 个文件）**。
- 原因：`main b4ce142` 已在 `beta` 历史中，`merge-tree` 无冲突且结果树就是 beta 树。
- 前序报告列出的 8 个冲突文件现在的 `main..beta` 差异（非冲突，但为语义修改/合并结果，需回归覆盖）：

| 旧冲突文件 | `git diff --shortstat origin/main origin/beta -- <file>` |
|---|---|
| `cmd/acp-remote/fatal.go` | 1 file changed, 9 insertions(+) |
| `cmd/acp-remote/main.go` | 1 file changed, 344 insertions(+), 63 deletions(-) |
| `cmd/acp-remote/migrate.go` | 1 file changed, 69 insertions(+), 13 deletions(-) |
| `cmd/acp-remote/migrate_inbox.go` | 1 file changed, 9 deletions(-) |
| `internal/dash/page.go` | 1 file changed, 42 insertions(+), 2 deletions(-) |
| `internal/sched/checkout.go` | 1 file changed, 80 insertions(+), 70 deletions(-) |
| `internal/sched/colab.go` | 1 file changed, 95 insertions(+), 12 deletions(-) |
| `internal/sched/decide.go` | 1 file changed, 77 insertions(+) |

## 批次 0：可 FF / 可 cherry-pick 清单与风险

### 已发生的变化（6194 头 `1353794` → 现 beta `78d64cf`）

- 增量共 `44` 个提交（`27` non-merge + `17` merge）。
- 其中前序 main-only 的 `14` 个提交（5 个 PR merge `#32–#36` + 9 个 non-merge）**已全部进入 beta**：它们经基于 `b4ce142` 的支线（如 `791400b`、`98d4cd3`、`0a9edac` 的父提交均为 `b4ce142`）随后合入 beta。
- 其余为 30 个 beta 侧新增/集成提交（18 non-merge + 12 merge，含批 AF/AG 合并与报告）。
- 前序 main-only 14 个提交逐项核验（全部 `YES`）：
  - PR merge：`aafccf6`、`0fbf895`、`ade3cff`、`3cc0ea3`、`b4ce142`
  - non-merge：`688dd26`、`4bd8e33`、`79ebf42`、`b4b0f72`、`5f3a820`、`87a6b1a`、`66d3726`、`08e1a0a`、`0baca74`
- 核验命令结果：每个提交 `git merge-base --is-ancestor <hash> origin/beta` rc=0；`git cherry -v origin/beta origin/main` 输出 0 行。

### FF / cherry-pick 清单

| 项目 | 当前结论 | 证据 / 风险 |
|---|---|---|
| `main -> beta` 补提交 | **0 个待 cherry-pick**；前序 14 个已在 beta 祖先中 | `origin/beta..origin/main` count=0；`git cherry` 0 行 |
| `main` 合并入 `beta` | 无需再合并；已无分叉冲突 | merge-tree rc=0；冲突文件 0 |
| `beta -> main` 提升（FF 方向） | git 层 **可 fast-forward `main` 到 `78d64cf`**（当前 `main=b4ce142` 为祖先） | **本报告未执行、未 push**；仅记录可行性，不等于部署放行 |
| cherry-pick 风险 | 前序 main-only 已通过合并吸收；无需重放，重放可能重复 patch/冲突 | 不建议再 cherry-pick；若误操作需先复核 patch-id |
| FF 风险 | 一次推进 248 提交（155 non-merge + 93 merge），且合并历史中已做多处语义解冲突 | 必须在冻结头 + 全套测试/真实冒烟/发布门禁 PASS 后由授权 merge lane 执行；禁止 force push；若 `main` 在期间前进则重新审计 |

## beta 独有提交按族分组（当前 `origin/main..origin/beta`）

说明：合并提交 `93` 个单列；以下把 `155` 个 non-merge 提交按“主路径/主题”单一归族（计数之和 = 155；路径数为族内唯一路径，不等同提交行数）。包含 2 个空 diff 提交（`68735da` merge 说明提交、`4b8a985` overflow checkpoint 说明提交）。

| 族 | non-merge 提交数 | 唯一路径数 | 代表提交（含 6194 后新增） | 主要风险 / 门禁 |
|---|---:|---:|---|---|
| dash / observability | 31 | 95 | `6f61e0b`、`0485a87`、`00cf10f`、`0af4e01`、`7d61e07`；新增 `791400b`、`0a9edac`、`c8dbb27`、`c35d293`、`031040b`、`e87ab90` | 缺池/缺数据源必须 `no_data`/UNKNOWN 而非 0/OK；dash `/api/state` 真冒烟 + dash/sched 测试 |
| docs / report-only | 31 | 28 | 各批 settlement/evidence 报告；新增 `5960c7b`、`78d64cf` | 报告可能过时误导放行；需以 fresh 头为准（如旧 beta ancestor 报告） |
| deploy / manifest / canary / ops | 25 | 70 | `a1be662`、`8ff66db`、`7d08295`、`ec21c42`、`be7e962`、`d2171aa`；新增 `c6102ea`、`e6af281` | 需要真实 tag/version/64hex sha256，preflight 必须 PASS 非 UNKNOWN；rollback dry-run；0 生产写 |
| cred / capability | 23 | 75 | `97e5bfb`、`98987d3`、`1d9321e`、`7336e3c`、`e30d841`；新增 `66d3726`、`08e1a0a`、`87a6b1a`、`0baca74`、`0261856` | 凭据/lease 越权、陈旧 shim fail-closed、pi cred:// 0600 env；cred doctor（含 broker healthz）+ credbroker/credtools 测试 |
| dispatch / lease / queue | 21 | 58 | `66a5a25`、`11fd58e`、`4d431d9`、`7129572`、`86fdfce`、`9488111`、`00dd457`、`f92baa8`、`a862fed`、`1ce8d17`；新增 `688dd26`、`79ebf42`、`b4b0f72`、`5f3a820`、`b7b7aae` | 派发重复/漏结算、quarantine/cooldown 键化、fencing、降级；sched/lanequeue/lanedger/preflight 回归 + DB 迁移回滚确认 |
| acp-remote / session / migration | 12 | 45 | `683b616`、`13388fc`、`a50439c`、`8d10ba3`、`7835c65`、`ec86c9a`；新增 `4bd8e33`、`f8f83c3`、`4d306ba` | no-alt blocked 原因、clean clone/.git 保留、base64 exec 解码、备份配额/迁移门；acp-remote/archive/server 测试 + 隔离迁移冒烟 |
| relay / stream | 11 | 33 | `5912f9a`、`5f80401`、`c7bf465`、`2c6a683`；新增 `98d4cd3`、`29f9579`、`b9558a1`、`a5341f4` | hotload 后端/组、租约旋转 drain、slot 释放、stale lease 抑制；relay/mcp-relay 测试 + 流 drop 冒烟 |
| other | 1 | 6 | `0cebd9f` | 支行清理前确认 remote tip；单列 |

### 6194→6209 delta non-merge 27 个（按族明细；含旧 main-only 9 个，其余 18 个为 beta 侧集成提交）

- dash 6：`791400b`、`0a9edac`、`c8dbb27`、`c35d293`、`031040b`、`e87ab90`
- cred 5：`87a6b1a`、`66d3726`、`08e1a0a`、`0baca74`、`0261856`
- dispatch/lease 5：`688dd26`、`79ebf42`、`b4b0f72`、`5f3a820`、`b7b7aae`
- relay 4：`98d4cd3`、`29f9579`、`b9558a1`、`a5341f4`
- acp-remote/migration 3：`4bd8e33`、`f8f83c3`、`4d306ba`
- deploy 2：`c6102ea`、`e6af281`
- docs/report 2：`5960c7b`、`78d64cf`

新增 merge 17 个：`aafccf6`、`0fbf895`、`ade3cff`、`3cc0ea3`、`b4ce142`（前 5 个为旧 main PR 合并）、`6665899`、`ad1db76`、`45f2251`、`d862f9e`、`63640c8`、`f44abd2`、`a3c9a9f`、`7fdb5ae`、`c39eb08`、`f506cd4`、`f3d3f69`、`a3f1f77`。

## 提升顺序建议（本报告不执行）

前置：**冻结 `beta=78d64cf`；任何提升前再次 `ls-remote` 核对 `main` 仍为 `b4ce142` 或仍为 beta 祖先**。若期间 beta/main 任一前进，重跑本审计。

1. **批次 0（已完成，无需再操作）**：main 已是 beta 祖先，旧 main-only 14 个全在 beta；文本冲突 0。验收点改为核对前序 8 个冲突文件的语义合并回归，而不是继续 cherry-pick。
2. **批次 1（文档/只读报告/非状态脚本）**：低风险，但仍需核对不要携带过时报告结论；可在隔离环境跑只读命令/脚本 `--help` 与 Python/Go 测试。
3. **批次 2（deploy / manifest / canary / rollback / 备份治理）**：提供真实构建 `tag`/`version`/`sha256`；`deploy-atomic.py preflight` 必须 `PASS`（UNKNOWN → 停）；真跑 canary 四探针与 rollback dry-run；0 生产写直到 PASS。
4. **批次 3（cred / capability / lease / relay 安全面）**：`bridge cred doctor` 全项（含 broker healthz，不以 `-no-broker` 代替）+ credbroker/credtools/relay 测试 + 真实 lease/流 drop 冒烟 + 四探针 canary PASS。
5. **批次 4（dispatch / lane ledger / dash / sched / acp-remote / migration）**：相关测试 + dash 缺源 `no_data` 真冒烟 + quarantine/迁移关键路径 + DB 备份与迁移回滚演练（DB/broker schema 回滚仍为 UNKNOWN）。
6. **最终提升执行（另行走授权 merge lane，不在本报告支）**：所有门禁 PASS 且头未漂移后，按策略对 `main` 做一次 `beta` 快进/受控合并（本次 git 层可 FF 到 `78d64cf`）；**禁 force push，只推一次，不推其他无关分支**；记录回滚点。源支删除若遇 403 如实记录、不重试。

## 新问题 / UNKNOWN 清单

1. **6194 报告已 STALE**：`reports/bridge-beta-promote-preflight-20261218.md` @ `292d7a5` 仍记录 `beta=1353794`、分叉 218/14、8 冲突文件；对当前 `beta=78d64cf` 不成立。已在本分支新报告更新；旧报告仅作历史快照。`reports/beta-ancestor-audit-20261218.md`（beta 内提交 `71208ca`）基于旧头（`b08e759`/`4c29f40`）的结论同样不能当作当前提升依据。
2. **Shallow 历史陷阱（新问题）**：`/work/bridge` 初始为 shallow（边界 `b4ce142`），会让 `merge-base` / 分叉计数错误；必须先确认 `git rev-parse --is-shallow-repository` 为 `false`（或 `git fetch --unshallow`）再做提升判定。
3. **无文本冲突 ≠ 语义无风险**：当前 `main` 已是 beta 祖先，merge-tree 0 冲突；但旧 8 个冲突文件存在 beta 侧差异，且跨 248 提交、93 merge，必须通过测试与真实冒烟验证。
4. **生产前置仍 UNKNOWN**：真实产物 tag/version/sha256 未在本次纯报告提供，未跑 deploy preflight/canary/rollback；DB/broker schema 回滚兼容性未验证。
5. **前序被跳过/非祖先支**：`fix/dash-envelope-missing-pool2` 等已在 AG 经冲突解决合入 beta（见 `45f2251`），其余旧报告标注的待评审支是否纳入仍为 UNKNOWN，需 owner 单独评审；本报告不扩大纳入范围。

## 测试 / 冒烟

- **纯报告更新：未修改任何代码模块，因此无模块启动/关键路径/接口冒烟，也未跑构建/单测；本报告不含“冒烟”实测结果。**
- 本次实际执行仅为只读 git 命令（`ls-remote`、`merge-base`、`rev-list`、`merge-tree --write-tree`、`show/diff` 统计、`cherry`）及 Gate0 环境检查；未写生产、未 push `beta`/`main`。

## 推送与边界声明

- 本提交仅新增/更新本报告支 `fix/bridge-beta-promote-preflight2-20261218`；**不推 `main`、不推 `beta`、不强推、不删任何远端分支**。
- 未部署、未重启、未改控制面/生产状态；未记录或复述任何凭据/密钥值。
