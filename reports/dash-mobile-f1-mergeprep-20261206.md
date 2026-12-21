# dash-mobile-f1 mergeprep 2026-12-06（合入准备，branch-only）

- 任务：bridge 移动端 F1 CSS 修复合入准备（`prep/dash-mobile-f1-mergeprep-20261206`，禁写 main、禁部署）；只做 rebase/merge-tree 预演/文件交集对账/双侧复跑/串行序，不实际合入。
- 显式远端：`https://github.com/stickland1101/bridge.git`（未从任何租约/状态文件推断远端；凭据值永不打印、永不写入文件或报告）。
- 前置：移动端 F1 第 6 步独立复验接力 conv 3676 已 PASS（候选 `fix/dash-mobile-f1-20261206`，双侧 `internal/dash` PASS、全量 47 ok/0 FAIL 对称差 0；`.qrow` 裁切为双侧既有问题已披露）。
- 执行落点：executor hostname `47c331fcc1c7`（本机全部实测于此）；Go `go1.27.4`（`/tmp/goroot`）；`agent-browser 0.45.0`（`/tools/node/bin`）。
- 结论：**F1 可无条件先行合入**（`DONE`，含后合条件见 §5/§7）。

## 1. Gate0 与取仓（PASS）

- `mkdir -p ~/.config/git`；从 `/work/credstage/.git-credentials` 复制到 `~/.config/git/credentials`（0600），`credential.helper=store`；对显式远端 `git ls-remote` rc=0 后才继续（凭据仅按落位/权限经手，值从未打印）。
- 取仓：独占目录 `/work/prep-dash-mobile-f1-mergeprep-20261206/repo`，`git clone --filter=tree:0 --no-checkout`；后续仅显式 refspec fetch 指定分支（禁止 raw 全量 clone、禁止 `blob:none`、禁止 `fetch --all`）。
- 骨架检查点先行：`d59a3f4`（main `7b4adb2` + 本报告骨架），push 后 `ls-remote` 回读一致，再做实质工作。
- 远端头全程复核（起止 `ls-remote` 逐字一致，无漂移）：

| ref | 头 |
|---|---|
| `main` | `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b` |
| 候选 `fix/dash-mobile-f1-20261206` | `0181e398eff34c260815f0f1701b7733fe04e564` |
| MEM `feat/mem-d135-fix-20261206` | `2adf6cc9bed1b6b51f63a801feea7867f9a51a05` |
| SCHED 主对象 `fix/sched-why-defaultpath-20261206` | `cac49d702663803fb4dfac95f0956eae80d1673b` |
| SCHED prep（annex）`prep/sched-mergeprep-20261206` | `94f2e662c25e25df4cbf3cd4f2a4151e76efd6c6` |
| dash 列表体验原分支 `feat/dash-list-ux-20261205` | `e1a085bb170a17e30c3b6fb57d99dc9f596e8fd7` |
| dash 列表已合入面 `merge/dash-list-ux-20261205` | `0a8d521047b37fa8444c523ba6593644dd9967fd`（**已是 main 祖先**） |
| 本 prep 分支（骨架→rebase 后） | `d59a3f4` → `541f301e472fb20def2b412635eb75927ca23bd4` |

## 2. 候选 rebase 到当前 main（仅 prep 分支，干净）

- 候选基线 `f0f697a16d4da83d03f7e14d63e65c1c700774bb`，其后 main 9 提交（`f0f697a..7b4adb2`）仅触 `deploy/docker/pi-acp-mcp-patched-dist.js` + 3 份 piacp 报告（4 文件），与候选 3 文件**零交集**——rebase 干净的机理。
- 方法：以骨架提交 `d59a3f4`（现 main + 本报告骨架）为底，依次 cherry-pick 候选 4 提交（等价于 rebase 到当前 main 上，只在 prep 分支）：`9c43936→14d9b74`、`4e00ef1→f76424a`、`559c113→967f36b`、`0181e39→541f301`，每步 rc=0、无冲突标记。
- 回读：prep 树 `873adbb9…` 与 `merge-tree(main,候选)` 树 `b82d1980…` 的唯一差异是本报告骨架文件；`internal/dash/page.go` 与 `dash_mobile_f1_test.go` 与候选逐字节相同（diff 为空）。prep 相对 main 的代码面不变：`page.go` +13 行 CSS（`@media (max-width:640px)` 尾块内 `.log-tools/#logSource` 收口六条规则）+ 新测试文件。
- rebase 后检查点 `541f301` 已 push 并 `ls-remote` 回读一致；main 与候选原分支头全程未动。

## 3. merge-tree 预演（冲突面登记）

`git merge-tree --write-tree --name-only A B`（A←B 语义，rc=0 且无冲突文件行=干净）：

| 干跑 | 入选树 | rc | 冲突 |
|---|---|---|---|
| `main ← F1候选` / 反向 | `b82d19809712a5282f97c67398cf38e381f57466`（双向同树） | 0 / 0 | 无 |
| `main ← MEM` | `e1d36d055f9c06435333028bcefd17f379b6aad0` | 0 | 无 |
| `main ← SCHEDwhy(cac49d7)` | `e4a75a3c30a24505039355c96a4fd7a5cc0e0777` | 0 | 无（仅报告面） |
| `main ← SCHEDprep(94f2e66)` | `4441c4492692847ccb7d849cfdc2e89aa3b4670d` | 0 | 无（仅报告面） |
| `main ← dashlist-feat(e1a085b)` | `8af613e2…`（含冲突标记树） | **1** | **`internal/dash/page.go` 内容冲突 + `reports/dash-mobile-20261205.md`、`reports/dash-mobile-fix-20261205.md` add/add 冲突** |
| 串行模拟：`main+F1桥`(=962a582，本地未推) ← MEM / 反向 `main+MEM桥` ← F1 | `6ac684cdf479470464ce30e3c372ba77e1d6e55d`（双向同树） | 0 / 0 | 无 |
| 串行模拟：`main+F1桥` ← SCHEDwhy；`main+MEM桥` ← SCHEDwhy；`main+F1桥` ← SCHEDprep | `24accf0e…` / `8567b6b8…` / `166b55c9…` | 0 | 无 |

登记要点：dashlist `feat` 分支与当前 main 的冲突不是「待解决的合入冲突」，而是**重复合入证据**——同一体验已由 `merge/dash-list-ux-20261205`（`0a8d521`）合入 main（且为候选基线 `f0f697a` 的祖先）。该 `feat` 头不得再次合入；其冲突面仅作消歧登记。

## 4. 文件交集对账（CSS 共享面重点）

各面 = `merge-base(main,分支) → 分支` 的 `diff --name-only`：

| 面 | 基线 | 文件（n） |
|---|---|---|
| F1 `fix/dash-mobile-f1` | `f0f697a` | `internal/dash/page.go`、`internal/dash/dash_mobile_f1_test.go`、`reports/dash-mobile-f1fix-20261206.md`（3） |
| MEM `feat/mem-d135-fix` | `f0f697a` | `cmd/bridge/exec.go`、`cmd/bridge/shim.go`、`cmd/bridge/sched_why_fakehome_test.go`、`internal/sched/colab_pool.go`、`internal/sched/pin_mem_combo_test.go`、`reports/mem-d135-fix-20261206.md`（6） |
| SCHEDwhy `fix/sched-why` | `f0f697a` | `reports/sched-why-fix-20261206.md`（1，**无代码**，seg0 骨架） |
| SCHEDprep `prep/sched-mergeprep` | `7b4adb2` | `reports/sched-mergeprep-20261206.md`（1，仅 prep 报告） |
| dashlist `feat/dash-list-ux` | `2473104` | `internal/dash/page.go`、`internal/dash/dash_listux_test.go` + 32 份报告/证据（34） |

两两交集：**全部为空集，唯一例外 `F1 × dashlist-feat = {internal/dash/page.go}`**。

CSS 共享面判定：

- F1 与 dashlist 同改 `internal/dash/page.go` 一个文件，是全表唯一的文本共享面；但 dashlist 已先行合入（`0a8d521` 为 main 及 F1 基线 `f0f697a` 的祖先），F1 的收口规则位于尾部 `@media (max-width:640px)` 块、晚于 dashlist/`d18049c` 的基础规则，级联序由新增测试钉死（对照基线 `.log-tools label{…}` 与 `.src-add .input{…}` 的位置断言）。即共享面是**已合入的前序面**，不是 pending 冲突面；未来任何再改 `page.go` 的合入刀须保持收口规则在基础规则之后。
- MEM 的 SCHED 代码 annex：MEM 尾部提交 `e82d0ba`（`fix(sched-why)` D5）触 `exec.go/shim.go/sched_why_fakehome_test.go`——即「SCHED 代码」实际在 MEM 分支内（`prep/sched-mergeprep` 报告 §2.1/§3 已先行指出，本 prep 以当前头 `2adf6cc` 复核：`e82d0ba` 之后仅报告提交，代码面未再变）。
- SCHEDwhy 分支（cac49d7）与 SCHEDprep（94f2e66）均无代码面，与 F1/MEM 文件面皆空交。

## 5. 串行合入序与后合者 rebase 点（本 prep 只给序，不合入）

| 序 | 对象 | 条件 / rebase 点 |
|---|---|---|
| 0（已完成） | dash 列表体验 | 经 `merge/dash-list-ux-20261205`（0a8d521）已在 main。**禁止**再合 `feat/e1a085b`（重复，冲突见 §3）；若有人以其名义重提，按重复补丁处置，rebase 点=当时 main 并先做 patch 等价核对。 |
| **1（本次对象）** | **F1 CSS 修复** | **先行、无条件**：与 MEM/SCHED 文件面全空、combo 双向干净（§3）。合入面 = 本 prep 以 `7b4adb2` 为底的 rebase 结果（代码 blob 与候选逐字节相同）；正式合入刀须先 `ls-remote` 复核 main 头未漂移（漂移则按 §7 复跑，不得沿用树 `b82d1980`）。先冻 CSS 级联锚点，再放后续 `page.go` 变更。 |
| 2 | MEM D135（含 D1/D3/D5 代码） | **后合者 rebase 点 = F1 合入后的新 main 头**（本 prep 时点对应「main+F1」树 `b82d1980`；双向 combo 已预演同树 `6ac684cd`）。预期干净（文件面空交），但须以新 main 头重跑 `merge-tree` 双向与定向测试，不得免检沿用本报告树 oid。若 MEM 反被先合（序可互换，见下注），则 F1 的 rebase 点改为 MEM 合入后 main。 |
| 3 | SCHED（`cac49d7` 骨架分支 / `94f2e66` prep） | **不得作为独立代码合入**（其 head 无代码；D5 存在与 MEM 已实现版互不一致的双规格：`homepath` 单一实现+全缺失降级为空后端 rc 1→0 vs MEM 候选链 `$HOME→/home/collin→user.Current()`+保留 rc=1，详见 `prep/sched-mergeprep` 报告 §3.1，本 prep 认同其 PARTIAL 定性）。二选一：(a) 采 MEM 已实现版（建议，因 MEM-D135 已 DONE）→ SCHED 分支仅以「被取代/归档」标注合入报告或不合入，rebase 点=MEM 合入后 main；(b) 采 homepath 版 → 必须等其编码段落盘后先合 SCHED 代码，再把 MEM 的 D5 部分（`exec.go/shim.go` 语义面）改造/剔除后 rebase 到 SCHED 合入后 main——此时序 2/3 代码部分对调。两分支下 F1 均不受影响（面空交）。 |

注：F1 与 MEM 在文本上可任意先后（combo 双向同树 `6ac684cd` 已证）；上表选 F1 先行，是合入风险序（最小 CSS 面先冻锚点、MEM/SCHED 的 D5 规格争议不阻塞 F1），非文本依赖序。`prep/sched-mergeprep` 另记 plug→SCHED 前序条件：若 plug 车道在本 prep 之后先落地，MEM/SCHED 后合者 rebase 点改为 plug 合入后 main 并重跑其 §4/§5；F1 与 plug 面未在本 prep 射程内复核，不代签。

## 6. 双侧对账（合入树 vs main 基线，同步重跑）

- 方法（遵「长测试分段增量落盘」）：在独占仓内以 detached worktree 取 `wt-main`@`7b4adb2` 与 `wt-prep`@`541f301`，以 `go1.27.4`、`GOTOOLCHAIN=local`、`-count=1` 按包表分批跑 `go test`（批次结果逐批 append 落盘至工作区证据日志），51 个包每包恰跑一次（覆盖表与 `go list ./...` 精确一致）——失败集账目与单次 `go test ./... -count=1` 等价。
- 结果：

| 集合 | main 基线 | prep 合入树 | 对称差 |
|---|---|---|---|
| ok | 47 | 47 | **∅（0）** |
| FAIL | 0 | 0 | **∅（0）** |
| [no test files] | 4 | 4 | **∅（0）** |

- 定向：`internal/dash` 双侧 rc=0；新增 `TestDashPageMobileF1LogSourceContainment` 在 prep PASS、在 main（无此测试）no-tests 在场、将测试文件临时拷入 main 基线时 RED（6 条收口标记+级联锚点缺失，rc=1，拷入后即删除，基线树无残留）。
- 本轮无 flake：`internal/tunnel` 双侧一次通过。既往披露仍适用——F1fix seg2 首轮 main 全量曾出现 `TestV1ReferenceReallyStorms` 计时 flake（隔离/整包重跑双侧 PASS，未隐藏）；正式合入若再现，按「隔离单测+整包」协议复跑并如实披露首轮，不改写失败集结论口径。

## 7. 390px 浏览器复核（agent-browser，租约内）

- 方法：`core` skill 先读；每命令带 `--session`（prep=`dashmpf1prep-b59ae90d0f07`、main=`dashmpmainf1prep`）；`set device "iPhone 12"`（390×844 CSS px、DPR 3）。预览二进制仅以 `go build ./cmd/bridge` 在租约工作区生成（无 dist/docker 打包），回环端口 18766（prep）/18767（main），预览 HOME 植入长名自动发现日志源（选项文本 `autodiscovered-very-long-f1-log-source-name-overflow · 45 B · … [自动]`，与 F1fix seg2 同构造）；两台均经 curl 核验页内含/不含 F1 规则、日志源 8 配置+1 自动发现。测后浏览器会话已关、预览服务已杀、端口已释放。
- 390px 结果（CSS px）：

| 指标 | main 基线 | prep 候选 |
|---|---|---|
| `doc/body scrollWidth` | 390 / 390（祖先裁切，页级不报） | 390 / 390 |
| `#logs` 内溢出元素数（right>390） | **5**（`.log-tools`、其 label、`#logSource`、`#logMeta`、`#logView`，右界 564、选择器宽 513） | **0** |
| `#logSource` 宽×高（右界） | 513×44（564） | 170×44（221） |
| 触控目标（行数下拉/自动刷新 label/刷新钮） | 74×44 / 79×44 / 54×44 | 94×44 / 79×44 / 54×44（下拉本体 170×44） |

候选页 `#logs` 工具条与下拉全在视口内（工具条右界 357），触控高度全 ≥44px，页级无横向溢出（全文档可见溢出元素 0；基线同口径为 5 全在日志页）。

- 桌面 1280×900 对照：双侧 `#logSource` 442×32、`#logLines` 65×32、label/工具条/日志视图几何逐项一致（收口规则仅在 ≤640px 块内，无桌面回归）。
- console/errors：prep 会话输出为空（0 字节日志）。截图为工作区本地证据（未入 git）：prep `browser-prep-390-logs.png` sha256 `8b01126d9e0da310aa77c7b979ac5263ed2fca8157235c5274f8d833b532ba0c`，main `browser-main-390-logs.png` sha256 `69a7bd8bab6107938769543c340729b189768ea677377184149366ec3c8d654a`。
- `.qrow` 披露对账：step6 接力报告（`verify/dash-mobile-f1-step6-relay-20261206`）已记录 `failures` 页 `.qrow`（宽 388.5、右界 422.5 被 `.qlist` overflow:hidden 裁切）基线/候选逐项同值、非候选回归。本 prep 空后端预览中 `.qrow` 行数为 0（双侧同），且 F1 diff 不触任何 failures/`.qrow` CSS——沿用该披露：既有问题、建议另立修复，不计入 F1 日志页验收口径，不冒充已修复。

## 8. 合入后验证清单（派正式合入刀时照此执行）

1. **头复核**：`ls-remote` 读当前 main；若已非 `7b4adb2`（漂移），在新 main 上重跑 `merge-tree` 双向 + §4 交集（重点新提交是否触 `internal/dash/page.go`，触则重核级联锚点：收口六规则必须晚于基线 `.log-tools label{…}` 与 `.src-add .input{…}`）；未漂移才可沿用本报告结论。禁止引用旧树 oid 免检直合。
2. **合入面核对**：合入后 main 的 `internal/dash/page.go` 应含六条收口规则（blob 与 prep 相同）、`dash_mobile_f1_test.go` 在场；报告文件（f1fix/mergeprep）随车道惯例合入或归档均可，但不得以报告合并冒充代码验证。
3. **串行守卫**：合入前确认 MEM/SCHED 无 `page.go` 新面落地；若 MEM 已先合，以 MEM 合入后 main 为 rebase 点重跑双向 `merge-tree`（预期仍干净，combo 树 `6ac684cd` 仅为本时点预演证据）；**不得**合入 dashlist `feat/e1a085b`（重复面）。
4. **测试**：先定向 `go test ./internal/dash/ -count=1`（含新测试 PASS；基线拷贝 RED 为预期对照），再全量 `go test ./... -count=1`（或等价分批覆盖 51 包），失败集须与合入前 main 基线对称差 0（47 ok 基准以当时包表为准）；计时 flake 按 §6 协议隔离复跑并披露首轮。
5. **浏览器**：390px 视口（长名日志源已植入）复核日志页溢出元素 0、工具条触控 ≥44px；1280px 桌面几何与合入前一致。`.qrow`/failures 裁切仍为双侧既有项——本刀不关闭该项，另立任务跟踪。
6. **部署后**（独立授权车道，本 prep 不部署）：线上 dash 页须含 `#logSource` 收口规则且 390px 日志页无元素级溢出；JS 未被本候选触碰，无脚本回归面（若合入树外检出 `page.go` 脚本 diff，停步回报，不在本刀内顺手修复）。
7. **SCHED 后续**：本刀合入后，SCHED 仍须按 §5 二选一裁决 D5 规格再派刀；F1 的合入不构成对任一 SCHED 规格的表态。

## 9. 合规与边界

- 分支-only：仅 push `prep/dash-mobile-f1-mergeprep-20261206`（骨架 `d59a3f4` → rebase 检查点 `541f301` → 本报告终稿）；**未写 main、未部署、无本地 Docker 镜像构建**（预览 `go build` 仅供租约内测试/浏览器取证，产物留工作区并已清理进程）。
- 凭据：Gate0 按 0600 落位+`credential.helper=store` 经手，值从未打印或写入任何文件/报告；取仓全程 `--filter=tree:0` + no-checkout 起步、显式 refspec fetch，无 `blob:none`、无 `fetch --all`、无 raw 全量 clone。
- 证据落点：工作区 `/work/prep-dash-mobile-f1-mergeprep-20261206/work/evidence/`（merge-tree/交集/双侧测试/浏览器原始日志与截图，仅本地留存、未入 git）；git 内交付仅本报告与候选自带报告。
- 终局结论：rebase 干净、冲突面仅登记到已合入的 dashlist 重复面、F1 与 MEM/SCHED 文件面全空交且 combo 双向干净、双侧失败集对称差 0、390px 候选页零溢出且触控达标、桌面无回归——**F1 合入准备完成，可按 §5 序 1 派合入刀，条件全在 §8**。

DASH-MOBILE-F1-MERGEPREP-DONE
