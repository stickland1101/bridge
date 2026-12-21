# BACKEND-OFFLINE-COLLAPSE：后端页离线卡片默认折叠（branch-only）

## Gate0 / 落点

- 主机 hostname：`4d805bca856e`，**不是**控制面主机 `hcss-ecs-47d5`。
- `/work` 存在；工作目录 `/work/bridge`。
- Gate0 通过。未部署、未重启、未改生产配置与凭据；只动展示层（`internal/dash/page.go`），未动调度逻辑与后端数据。

## 分支基点

- 新分支：`fix/backend-offline-collapse-20261210`
- 基点 `origin/main` = `be0bf0cb6e4e53cf2e5bc144a4da18d4ef08aa29`（`fix(dash): remove three-pool scheduling UI (THREE-POOL-UI-REMOVE)`）
- 未推 main；本 lane 只做到推分支为止。

## 现场与问题

后端页 `/api/state` 共 12 张卡，只有 `local` 在线，11 张离线卡（`colab*`/`kaggle*`/`prized` 等动态租约卡）铺满页面，在线卡被挤到很下面。

旧规则（`render()`）：`var shown=all.filter(function(b){return b.ok||!!b.kind})` —— 只有 backends.json 的**传统卡**（`kind` 为空）离线时隐藏；**动态卡**（`kind` 非空）即使离线也全部渲染。所以离线动态卡仍占首屏。

## 改动点（`internal/dash/page.go`）

### 1. 分组：主网格只放在线卡，离线卡统一进折叠区

- `render()`：`online = all.filter(b.ok)`、`offline = all.filter(!b.ok)`，旧的 `b.ok||!!b.kind` 规则退役。
- 概览统计（`bs`）收敛为在线口径：`var bs=online;`，`/ 12`、Jobs/Sess/Mem/Load 汇总、侧栏「N / M 在线」不受折叠区影响。
- `renderGrid()` 的可见窗口分页（`CARD_BATCH=6` / 滚动哨兵 / 「加载更多」）只数在线卡；离线卡不分页（默认不进 DOM）。
- 状态列改为 `LAST_ONLINE / LAST_OFFLINE / LAST_TOTAL`。
- 小节标题补离线台数提示：`N 个在线后端 · 离线 M`（0 在线时 `暂无在线执行端 · 离线 M`）。

### 2. 折叠区：默认收起、区头报数、点击展开/收起

- 新增容器 `<div id="offlineBox"></div>`，置于 `#grid` 之后、后端小节内（`offlineBox=$('#offlineBox')`）。
- `offlineGroupHtml(offline)`：
  - `offline` 为空（全在线）→ 返回 `''`，折叠区整体消失，`patch()` 清空容器；
  - 区头 `<button class="offline-head" data-offline-toggle="1">` 含 `离线 (N)`、`默认收起 · 点击展开`（展开后 `点击收起`）与 chevron；
  - `aria-expanded` 跟随状态；`data-k="offline-toggle"` 让 `patch()` 在 5s 刷新后恢复焦点。
  - 卡体门控：`var body=open?(...offline.map(card).join('')...):''` —— **收起时离线卡片一行都不拼进 DOM**（沿用现有按需渲染思路）。
- 展开态 `var OFFLINE_OPEN=false;` 是模块级变量，只初始化一次，5s 自动刷新不会把用户手开的折叠区按回去。
- 点击委托：`if(e.target.closest('[data-offline-toggle]')){ OFFLINE_OPEN=!OFFLINE_OPEN; renderGrid(); return; }`。
- 展开后 `decorateTables(offlineBox)` 补窄屏表格列名，移动端与在线卡一致。

### 3. 边界行为

- **全在线**：`offline=[]` → 不显示折叠区（容器清空）。
- **全离线**：`online=[]` 时 `renderGrid()` 早退分支先贴空态提示再 `renderOffline()`，折叠区仍显示且可展开；空态文案由「离线的执行端会自动隐藏」改为「离线后端收在下方折叠区里，恢复连接后自动回到这里」。
- 离线卡内容不变：与在线卡共用 `card()`（`dynCard`/`legacyCard`），名称、状态、地址、槽/会话/内存、详情入口全部保留。

### 4. 样式（移动优先）

新增 `.offline-group` / `.offline-head`（`min-height:44px` 触控目标）/ `.offline-title` / `.offline-note` / `.offline-chev`（展开时 chevron 旋转）/ `.offline-grid`（`padding:0 16px 16px`）。窄屏沿用现有 `.grid` 单列规则。

## 测试（`internal/dash/backend_offline_collapse_test.go`，新增）

页面是零工具链的单个 const 字符串 + 原生 JS，测试按机制锚点固定行为：

| 测试 | 覆盖 |
| --- | --- |
| `TestDashBackendOfflineGrouping` | 在线/离线分组谓词、`LAST_ONLINE/LAST_OFFLINE` 接线、主网格只吃在线列、离线走同一 `card()`、旧 `b.ok\|\|!!b.kind` 规则已退役 |
| `TestDashBackendOfflineCollapsedByDefault` | `OFFLINE_OPEN=false` 且只初始化一次（5s 刷新不重置）、卡体按展开态门控、区头 `离线 (N)`、`aria-expanded`、无 `open`/`data-open` |
| `TestDashBackendOfflineToggle` | 点击委托翻状态 + 重渲染、`data-offline-toggle`/`data-k` 钩子、展开后 `decorateTables` |
| `TestDashBackendOfflineEdgeCases` | 全在线（`offline.length` 为 0 即不输出、容器被 patch 清空）、全离线早退分支顺序（空态 → 停观察器 → `renderOffline()`）、空态文案 |
| `TestDashBackendOfflineFoldPlacement` | `#offlineBox` 在 `#grid` 之后且在后端小节内、节点缓存、折叠区样式存在 |

## 验证结果

```
$ go test ./internal/dash/
ok  	github.com/stickland1101/bridge/internal/dash	7.370s

$ go test ./internal/dash/ -run 'TestDashBackendOffline' -v
--- PASS: TestDashBackendOfflineGrouping (0.00s)
--- PASS: TestDashBackendOfflineCollapsedByDefault (0.00s)
--- PASS: TestDashBackendOfflineToggle (0.00s)
--- PASS: TestDashBackendOfflineEdgeCases (0.00s)
--- PASS: TestDashBackendOfflineFoldPlacement (0.00s)

$ go vet ./internal/dash/     # 无输出
$ go build ./...              # 通过
$ node --check <内联脚本>      # JS_SYNTAX_OK（两个 <script> 块）
```

真实逻辑冒烟（临时 node 校验脚本，未入库；把 `offlineGroupHtml`/`renderOffline`/`renderGrid`/`emptyBackends` 源码取出，喂 1 在线 + 11 离线的桩数据）：

```
PASS 默认收起：区头显示"离线 (11)"
PASS 默认收起：不渲染任何离线卡片
PASS 默认收起：aria-expanded=false
PASS 默认收起：主网格只含 1 张在线卡
PASS 默认收起：主网格不含离线卡
PASS 展开：渲染 11 张离线卡 / aria-expanded=true / 区头仍在
PASS 收起：卡片从 DOM 移除
PASS 全在线：折叠区整体清空
PASS 全离线：主网格是空态提示 / 折叠区存在并报数 / 可展开出 11 张
PASS 窗口：首屏 6 张在线卡 / 加载更多提示按在线数算 / 折叠区仍报 11
```

反向验证（mutation）：把 `var OFFLINE_OPEN=false;` 改成 `true` 后 `TestDashBackendOfflineCollapsedByDefault` 立即失败；还原后复跑全绿。

环境说明：执行端无 Go 工具链，本 lane 用 `GOTOOLCHAIN=auto` 拉取 `go1.27.0`（与 `go.mod` 的 `go 1.27` 一致），并使用**独立** `GOCACHE=/tmp/gocache-boc`（未复用共享 Go cache）。

## 交付

- 分支：`fix/backend-offline-collapse-20261210`（只推分支，未推 main）
- 报告：本文件
- 未部署、未重启、未改生产配置/凭据、未动调度逻辑与后端数据。
