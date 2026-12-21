# DASH 移动端复验修复（9983e22 收尾）

- 分支：`feat/dash-mobile-20261205`；远端：`https://github.com/stickland1101/bridge.git`
- 基线：复验所指实现 `4f583a926698801f6e3aae03df663b967fbf0eb5`；新 main `24731042e1abe8365f58bc2fed6b527b94860ac3`
- 范围：仅 `internal/dash/page.go` 共享移动 CSS + 本报告/证据；未动 `three_pool.go`、`sentinel.go`、三池专属 CSS；未合 main、未部署、未打包
- 复验依据：`reports/dash-mobile-verify-20261205.md`（`DASH-MOBILE-VERIFY-FAIL`：V1/V3/V4 通过，V2 部分，V5/V6 失败）

## 1. seg0：低于 44px 的清单与最小计划

原始证据 `after-mobile-390-targets.json`（复验所指）共 30 个可见目标，**30 个全部 <44px**：`.btn`「重试」46×28、`.input` select 58×32 / 151×32 / 65×32、文本/数字 input 324×32 与 152×32、`.btn.primary.mini-btn`「添加」324×26、原生 checkbox 20×20、radio 13×13。

最小计划：只删移动端后置的降尺寸覆盖、在 ≤640px 断点补 44px，并为 checkbox/radio 的父级 label 保留 ≥44px 触控区；不改桌面 CSS 与三池文件。

## 2. 修复（提交 `9983e22`，相对 `4f583a9` 仅 3 行变更）

`internal/dash/page.go`，完整 diff 见 `dash-mobile-evidence/page-go-diff-vs-4f583a9.diff`：

- 删除 `:root[data-device=mobile] .kill{width:36px;height:36px}` —— 这条规则排在 `@media (max-width:640px)` 之后，把 `.kill` 从 44px 压回 36px，是移动端触控不达标的主因。
- 删除 `:root[data-device=mobile] .menu button{min-height:40px}` —— 同上，把菜单项压到 40px。
- 在 `@media (max-width:640px)` 内补 `.kill{width:44px;height:44px}`、`.menu button{min-height:44px}`，并把 `label:has(> input[type=radio])` 与既有 `label:has(> input[type=checkbox])` 并入 44px label 规则。

桌面未受影响的结构性依据：删除的两条选择器是**移动设备专属**（`data-device=mobile`，由 UA/touch 探测写入），新增规则全部位于 `@media (max-width:640px)` 内；`.kill` 桌面基础值仍是 28px，未变。

## 3. V6：390px 逐控件对账（**PASS**）

证据：`after-mobile-390-targets-fixed.json`（逐控件，118 项）、`after-mobile-390-targets-fixed.png`、对账表 `v6-targets-reconciliation.md` / `.json`。

| 项 | 旧证据 | 新证据 |
| --- | --- | --- |
| 可见目标数 | 30 | 118 |
| raw 盒 <44px | 30 | 19（全部是原生 checkbox/radio 绘制盒 13×13 / 20×20） |
| 有效触控区 <44px | 30 | **0** |

口径：有效触控区＝控件自身盒；checkbox/radio 取 `closest(label)` 盒（点 label 全文可切换），与复验方在 V2 注释中采用的同一口径。19 项 raw 剩余项的 label 触控区最小 `73×44`。

各类控件修复后实际尺寸（390px）：`.kill` 12 个全部 `44×44`（原 36×36）、`.icon-btn/.burger` `44×44`、`.filter-chip` `44×44`、`.btn` `44×44`、`.btn.mini-btn` `54×44`、`.btn.primary.mini-btn` `324×44`、`select.input` `66×44`、`input[number]` `203×44`、`textarea` `324×74`、导航 `a[href]` `255×44`。

页面级：`device=mobile`、`innerWidth=390`、`documentElement.scrollWidth=390`、`body.scrollWidth=390`、`clientWidth=390` → **无横向溢出**。

渲染覆盖（`after-mobile-390-coverage-fixed.json`）：overview 0 控件、backends 12、relay 0、sessions 7、failures 6、tasks 1、logs 15、admin 1、settings 60、agents 1，另 15 项位于顶栏/导航。

**覆盖范围声明**：本次以带 2 个后端（含本地与一个不可达远端）的配置启动，故后端卡片的 `.kill`/重启等按钮已真实渲染并计入。以下**不计为通过**：`queue`（无 `-queue-state` 文件，区块 `hidden=true`，nav 隐藏）、三池页 D1 面（需 placement/leases 状态，本刀不涉及）、以及任何需要真实会话/日志/任务数据的空态单元格。这些区块的触控尺寸在本轮证据中未被证明。

## 4. dark 与桌面回归（**PASS**）

| 场景 | 证据 | 结果 |
| --- | --- | --- |
| 390×844 dark | `after-mobile-390-dark-fixed.json`、`after-mobile-390-dark-fixed.png` | `theme=dark`、`device=mobile`、118 目标、有效<44px **0**、`scrollWidth=390`、console/errors 0 |
| 1280×900 桌面 | `after-desktop-1280-fixed.json`、`after-desktop-1280-layout-fixed.png`、`after-desktop-structural-fixed.json` | `device=desktop`、`scrollWidth=1280`、侧栏 `position=static` `width=232`、`grid=232px 1048px`、无横向溢出、burger 隐藏、console/errors 0 |
| 1440×900 桌面 | `after-desktop-structural-fixed.json` | 侧栏 `232`、`grid=232px 1208px`、无溢出、console/errors 0 |

桌面保留紧凑控件尺寸（1280 下 104 项有效 <44px）**是预期行为**：44px 只在 ≤640px 生效，桌面布局未被改动。四组 console/errors 全部为空（四个 JSON 内 `console`/`pageErrors` 数组均为 `[]`）。

## 5. V5 双侧测试对账（**PASS**）

详见 `dash-mobile-evidence/v5-reconciliation.md`，原始日志 `go-test-fix.log`、`go-test-main.log`。

| 侧 | 命令 | 退出码 | ok 包 | FAIL 包 |
| --- | --- | --- | --- | --- |
| feat @ `9983e22` | `GOCACHE=/tmp/gocache-fix GOTOOLCHAIN=local go test ./... -count=1` | 0 | 47 | 0 |
| main @ `24731042` | `GOCACHE=/tmp/gocache-main GOTOOLCHAIN=local go test ./... -count=1` | 0 | 47 | 0 |

失败集对称差 **0**。定向复跑（`-count=3`，双侧各一）：`sessionclient.TestPumpAbnormalCloseExhaustion` 3/3 PASS、`cmd/bridge.TestControlComposeDashTasksUsesEntrypoint` 3/3 PASS（`targeted-rerun-fix.log` / `targeted-rerun-main.log`）。

过程性假象的定性（避免误记为回归）：本刀中途曾出现 14 项 `TestEntrypoint*`/`TestDashTasksEntrypoint*`/`TestControlCompose*` FAIL，以及一次两侧同时 `[build failed]`。前者根因是 sparse checkout 未取 `deploy/`（用例读 `../../deploy/docker/*`），负对照 `go-test-sparse-artifact-control.log` 在缺 `deploy/` 时复现同样 `no such file or directory` 文案，补入 `deploy` 后全绿；后者是共享 `/tmp/.cache/go-build` 指向已删除条目的损坏索引，清理并按树隔离 GOCACHE 后全绿。两项均**非** feat 新增失败，也**非** main 基线回归。

## 6. 相对新 main 的 rebase 评估（只报不合）

merge-base = `4da252d`。main 自 merge-base 改动集中在 `cmd/acp-remote`、`internal/proto`、`internal/server/session.go`、`internal/sessionclient` 与自身 reports；**未触及 `internal/dash`**。feat 侧自 merge-base 只改 `internal/dash/page.go` 与 reports/证据。本地试合并（`git merge --no-ff --no-commit 9983e22`，scratch 分支，未推送、main 已还原至 `24731042`）：`MERGE_RC=0`，无冲突，`internal/dash/page.go` 相对 main 为 `+38/-2`。**结论：无需 rebase；按纪律不合入 main。**

## 7. 证据文件索引（`reports/dash-mobile-evidence/`）

新增（本刀，`-fixed` 后缀，不覆盖旧证据）：`after-mobile-390-targets-fixed.json/.png`、`after-mobile-390-dark-fixed.json/.png`、`after-desktop-1280-fixed.json`、`after-desktop-1280-desktop-fixed.png`、`after-desktop-1280-layout-fixed.png`、`after-desktop-structural-fixed.json`、`after-mobile-390-coverage-fixed.json`、`v6-targets-reconciliation.md/.json`、`v5-reconciliation.md`、`go-test-fix.log`、`go-test-main.log`、`go-test-sparse-artifact-control.log`、`targeted-rerun-fix.log`、`targeted-rerun-main.log`、`page-go-diff-vs-4f583a9.diff`。旧的 `after-mobile-390-targets.json` 等保留为复验所指的历史证据。

采集环境：Go `go1.27.4 linux/amd64`（官方 tarball）、Playwright 1.65.3 + Chromium 1255、`127.0.0.1:18766` 本地认证 dash（临时 `user:pass` 文件 0600，不记录值）、临时空状态路径。

结论：复验 V5、V6 的失败项已修复并给出可复核证据；V3/V4 保持通过；未合 main、未部署。

DASH-MOBILE-FIX-DONE
