# THREE-POOL-UI-REMOVE：移除仪表盘“三池调度”UI（branch-only）

## Gate0 / 落点

- 主机 hostname：`72cb0069a267`，**不是**控制面主机 `hcss-ecs-47d5`。
- `/work` 存在（`drwxr-xr-x /work`），工作目录 `/work/bridge`。
- Gate0 通过，按约束零生产写操作；未部署、未重启、未改生产配置与凭据。

## 分支基点

- 新分支：`fix/three-pool-ui-remove-20261210`，基点 `origin/main` = `5151419d62933d09dfca3bcc1176d82abe0387ab`。
- 未推 main；本 lane 只做到推分支为止（后续由合入 lane 合 main、删分支，再由 CNB 构建与控制面拉镜像）。

## 删除清单

### 文件

- `internal/dash/three_pool_nodata_fix_test.go`（整文件删除，466 行）：随三池 UI 呈现失效的字段契约/页面文案/租约排序/空态等测试。

### UI 入口与页面组件（`internal/dash/page.go`）

- 删除 overview 页的 `<section class="three-pool">` 整段入口：标题「三池供给与租约观测」、常驻供给、三池租约明细、floor 贡献段，以及其下全部 DOM 节点（`threePoolGate`、`threePoolSources`、`threePoolMetrics`、`threePoolResidents`、`threePoolLeases`、`threePoolFloor`）。
- 删除对应 CSS：`.three-pool*`、`.three-pool-source*`、`.three-pool-metric*`、`.floor-*`、`.sentinel-badge` 及窄屏媒体查询；删除 `.three-pool-table .pager` 与窄屏 `.three-pool-table` 叠行覆盖；修正窄屏表格注释。
- 删除 JS：`renderThreePool()`、`renderFloorSeg()`、租约表渲染链（`leaseRow`/`renderLeases`/`LEASE_PER`/`leaseRows`/`RERENDER.leases`）及其专用 helper（`metricValue`/`percentValue`/`survivalValue`/`leaseTime`/`leaseValidity`/`leaseTier`/`leaseCompare`）；删除 `render(st)` 中的 `renderThreePool(st&&st.three_pool)` 调用与 DOM 引用变量。通用分页（`pageSlice`/`pagerHtml`/`RERENDER`）与任务历史、执行端卡片渲染保留。
- `page.go` 现对 `三池|threePool|three-pool|ThreePool` grep 计数为 0。

### HTTP 入口（`internal/dash/dash.go`）

- 删除 `GET /api/three-pool` 路由分支（原返回 `ThreePoolState` JSON）。`/api/state` 与其他路由不变。

### 随之失效的测试更新

- `internal/dash/page_script_test.go`：删除 renderThreePool/floor 赋值契约断言及 `functionBodyContainsAssignment` helper，保留脚本分隔符平衡测试（`TestPageScriptsAreBalanced`）。
- `internal/dash/dash_listux_test.go`：移除「租约表每页条数 / 租约表渲染函数」两个页面锚点；任务历史分页与窄屏叠行锚点保留。
- `internal/dash/leaseparams_producer_test.go`：移除页面 `survivalValue` 文案断言（数据层 producer→collect 断言保留）。
- `internal/dash/three_pool_test.go`：删除两条页面文案契约测试（`TestThreePoolPageContainsSegmentBLabels`、`TestThreePoolPageContainsSentinelAndFloorSeg`）；缓存/采集数据层测试保留。

## 明确保留（未动）

- `internal/dash/three_pool.go`、`internal/dash/three_pool_sessions.go`：池供给采集、租约指标、缓存、类型与数据文案保留；`Snapshot.ThreePool` 字段、刷新赋值与深拷贝保留，只读数据层不删。
- `internal/dash/provider_status.go`、`sentinel.go`、`leaseparams_writer.go`：discovery/哨兵/预算/lease-params 生产者数据链路保留。
- `internal/sched/leaseparams.go`：核实为 **sched 层 producer 逻辑**（写 `lease-params.json`，不改调度打分/准入），其注释中的「dash 三池视图」只是历史背景说明，按要求不动调度逻辑、不碰 Kaggle/Colab 后端。
- 生产配置、凭据、部署与重启：全部未触碰。

## 验证

环境：`/work/toolchain/go/bin/go`，go1.27.4；按要求使用**全新** GOCACHE（`/tmp/gocache-three-pool-ui-remove-m2Y211`），未共享已有 Go cache。

| 命令 | 结果 |
| --- | --- |
| `go build ./...` | rc=0，零输出 |
| `go test ./internal/dash/...` | `ok github.com/stickland1101/bridge/internal/dash 6.660s`，rc=0 |
| `go test ./...` | rc=1；仅 `cmd/bridge`（`TestNewRelayGroup`/`TestNewRelayGroupRefreshLoop`：本地 18991/18992 端口 `address already in use`）与 `internal/relay`（`TestRelayDisconnectLogsLiveStreams`）失败；dash 及其余包 ok |
| `go test ./internal/relay` 重试 | ok，确认上项为偶发 |
| `go test ./cmd/bridge` 复现 | 仍为 18991/18992 端口占用，属本机环境冲突，与本分支改动无关 |
| `grep -E 'three.pool\|threePool\|ThreePool\|三池' internal/dash/page.go` | 0 命中 |

`go test ./...` 的非 dash 失败未做任何掩盖或绕过；本 lane 的通过口径为任务要求的 `go build ./...` + dash 包测试。

## 交付边界

- 仅 branch-only：分支推送后由合入 lane 合入 main 并删分支；CNB 构建与控制面拉取镜像不在本 lane 范围。
- 核实以 `ls-remote` 为准，不以 transcript 中的 DONE 字样为准。
