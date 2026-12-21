# dash 列表体验改造（默认折叠 / 分页 / 窄屏表格 / 按需渲染）— 20261205

合入分支 `merge/dash-list-ux-20261205`（rebase 到 `main@03bed615f9874932484693282587ff6d538d8796`，最终检查点 `0f726da5a80af491e197fd2ca57f0e4d3039928a`）。
改动面只有 `internal/dash/page.go`（内联页面 CSS/JS）与新增 `internal/dash/dash_listux_test.go`，
不碰 Go 后端逻辑、不改 `/api/*` 契约。分段提交（每段独立 commit + push）：

| commit | 内容 |
| --- | --- |
| `6dccca8` | 恢复继承的移动端触控基线（≤640px，44px 目标） |
| `acd0fd2` | 执行端卡片默认折叠 + 可见窗口按需渲染 |
| `637b560` | 三池租约表 + 任务历史行分页按需渲染 |
| `2223c91` | 窄屏表格一行一卡叠行（`data-label`） |
| `60a6ee1` | 新增控件在窄屏补齐 44px |
| `f161a42` | 锚点测试 `dash_listux_test.go` |

## 一、默认折叠

执行端卡片（colab 租约卡 / server 卡 / legacy 卡）默认只渲染头部：

- `cardShell(b,head,body)` 在折叠态直接短路返回 `<article class="card">头部</article>`，**卡体连字符串都不拼**；
  卡体传函数（`legacyCard` 的 `systemFacts+procTable` 是最重的一段），只在展开时求值。
- 折叠态保留一行 `.card-peek`：槽位 `x/y`、会话 `x/y`、内存占用/总量、负载 `load/cpu` —— 不展开也能看出机器忙闲。
- 展开按钮 `.card-toggle`（`data-card-toggle`）→ `CARD_OPEN[name]`；重新渲染后仍保持展开态，**5s 自动刷新不会把用户踢回折叠**。

证据：`evidence/dom-before-after.txt` 同一份假 state（19 张卡、14 条租约、120 条历史）下
`card_bodies` 由 **19 → 0**；`evidence/ondemand-smoke.txt` 断言「默认 0 个 card-body」「有 card-peek」
「展开后只有 1 个 card-body」；`evidence/mobile-390-default.png` 是折叠态实拍。

## 二、分页（长表 + 历史行）

- 三池租约明细：`LEASE_PER=10`，页头显示「共 N 条 · 第 x/y 页」，只有当前页的行进 DOM；租约行带 `data-label` 列名。
- 任务历史：`TASK_PER=20`，接口一次回上百条也只留当前页 20 行。
- 分页状态放 `LAZY[key]={page,per}`，翻页走事件委托 `[data-page]`，`RERENDER[key]` 只重算切片不重新取数；
  **页码越界自动夹到最后一页**，刷新不重置页码。
- 通用件：`lazyState / pageSlice / pagerHtml`。

证据：`dom-before-after.txt` 中 `lease_rows 14 → 10`、`task_rows 120 → 20`、`pagers 0 → 4`；
`ondemand-smoke.txt` 断言「第 2 页首行是 acct10」「翻回第 1 页是 acct0」「第 2 页首行是 trace-20」；
`evidence/mobile-390-lease-page2.png` 为租约第 2 页实拍（14 条租约 → 第 2 页 4 行）。

## 三、移动端表格适配（窄屏叠行）

- 新增 `@media (max-width:760px)` 段：`table.tbl-stack` 的 `thead` 隐藏，每个 `tr` 变成一张小卡，
  `td::before` 用 `content:attr(data-label)` 显示列名且右对齐取值；取消固定列宽与 `nowrap`，
  `.tbl-wrap` / `.three-pool-table` 不再横向滚动。
- `decorateTables()` 从表头把列名写进每个 `td` 的 `data-label` 并给表打 `tbl-stack`：
  卡片进程表、租约表、设置页后端表、agents 表统一处理，静态表不用改各自构造器；
  卡片展开、翻页重渲染后立即补标，不等下一轮刷新。
- ≤640px 下新增控件也补足 44px（`.card-toggle`/`.grid-more`/`.pager-btns .btn`），
  保持上一轮移动端触控基线不回退；只剩原生 checkbox 绘制框本身 <44px（外层 label 已是 44px，与既有报告一致）。

证据：`metrics.json` 390×844 下 `scrollWidth=390`（页面级无横向溢出）、`stack_tables=3`、`labels=121`；
`targets-mobile-390.txt` 列出窄屏下仍 <44px 的可交互元素，只剩原生 checkbox；
实拍 `mobile-390-default/expanded/lease-page2.png` 与桌面 `desktop-1280-default.png`（1280 无回归，`scrollWidth=1280`）。

## 四、按需加载（附加项）

需求是「不要一次渲染全部租约卡与历史行」，两条腿：

1. **卡片可见窗口**：`CARD_BATCH=6`，首屏只渲染 6 张；滚动到底部哨兵
   （`IntersectionObserver`，`rootMargin:240px`）或点「加载更多 · 还有 N 张」再补一批，
   全部显示后给「已显示全部 N 张」。窗口大小只在 `renderGrid()` 一处算，5s 刷新沿用当前窗口。
2. **分页**（第二节）：租约/历史只渲染当前页。

实测（`evidence/metrics.json`）：390×844 首屏 `cards=6 / card_bodies=0`；
1280×900 点击展开后哨兵进入视口自动补载，`cards 6 → 12`，说明滚动按需加载生效，
而不是一次性把 19 张卡全渲染。DOM 元素总数同 state 下 **3375 → 953（−72%）**（`dom-before-after.txt`）。

## 五、测试对账（双侧）

`evidence/test-reconcile.txt` 与本次持久日志 `/work/dash-list-ux-tests/main.log`、`/work/dash-list-ux-tests/checkpoint-rerun.log`：

- `main@03bed615f9874932484693282587ff6d538d8796`：`go test ./...` → **47 ok / 0 FAIL / 4 no-test**
- 检查点 `0f726da5a80af491e197fd2ca57f0e4d3039928a`：`go test ./...` → **47 ok / 0 FAIL / 4 no-test**
- 失败集逐名对账：两侧均为空；失败集对称差：**0**，ok 包集合对称差：**0**
- Go 工具链：临时 `/work/go/bin/go`，`go1.27.1 linux/amd64`，`GOTOOLCHAIN=local`；主机：`3ebc443334e1`

过程记录：首轮全量在分支侧跑出一次 `internal/server/TestOrphanScanMaxKillsTruncates`；
该用例在 base 与分支单跑各 3 次均 ok、两包级重跑（27s）均 ok，随后分支全量重跑 0 FAIL，
判定为全量并发下的既有 flake，与本分支改动（仅 `page.go` 字符串常量 + 新增测试）无关。

定向测试：`internal/dash/dash_listux_test.go`（`TestDashPageListUXMarkers`、
`TestDashPageCollapsedCardsSkipBody`）锁住折叠短路、`card-peek`、`data-card-toggle`、
`CARD_BATCH/LEASE_PER/TASK_PER`、`pageSlice/pagerHtml`、`data-label`+`tbl-stack`、760px 媒体查询；
`go test ./internal/dash/` 全绿。

前端行为验证：jsdom 跑内联脚本 + 同一份假 state（19 卡 / 14 租约 / 120 历史），21 项断言全 PASS
（`evidence/ondemand-smoke.txt`）；实拍用 playwright chromium headless shell 159（390×844、
1280×900，`is_mobile`+`has_touch`），console 无报错（`evidence/mobile-390-console.txt` 为 `(empty)`）。

## 合入前收尾

- Gate0：显式远端 `https://github.com/stickland1101/bridge.git` 的 `git ls-remote HEAD` 成功；凭据只记录 source/copied mode `600`、size `397`。
- `main` 推进检查：测试前后远端 `main` 均为 `03bed615f9874932484693282587ff6d538d8796`。
- 冲突解法：`internal/dash/page.go` 保留数据面启用门、sentinel、survival/RUL、floor 语义，并合并列表分页、按需渲染、窄屏 `data-label`；随后删除合并后遗留的孤立脚本 `}`。
- 五项自检：启用门、sentinel、survival/RUL、floor 字段、列表分页/按需加载/移动端 `data-label` 均通过。
- 移动端仅预检：`merge/dash-mobile-mergeprep-20261205` 与 `origin/main` 的 `git merge-tree` 无冲突（tree `fabb8241371d3eaaa91e4102f6699a38552bca72`）；移动端分支未合入。

## 仍未做 / 风险

- 卡片窗口是「可见窗口 + 加载更多」，不是虚拟滚动：极长列表（数百卡）下 DOM 仍会线性增长，但已有分批节流。
- 租约表的 10 行/页、历史 20 行/页是硬编码常量，没有做用户可调。
- 窄屏叠行依赖 `data-label`，若以后有表格用 `role=table` 的 div 结构，需要自己补 `data-label`。
