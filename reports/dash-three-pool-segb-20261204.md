# Dash 三池页面段 B 报告

日期：2026-12-04  
分支：`feat/dash-three-pool-20261203`  
功能分支基线：`23f477d`  
main 基线：`9098aa2`  
远端：`https://github.com/stickland1101/bridge.git`

## 改动

- [internal/dash/three_pool.go](../internal/dash/three_pool.go)：从只读 `lease-params.json` 接入 24h 有效运行分钟、完成率、有效启动 p95、中断损失，并保留 RUL；指标缺失时保持空指针，由页面显示「暂无数据」。未指定参数路径时使用默认 `BRIDGE_LEASE_PARAMS` / `~/.config/bridge/lease-params.json`。
- [internal/dash/page.go](../internal/dash/page.go)：加入启用门三态文案：策略不可读时显示「启用门状态未知」，策略明确关闭时显示「S5 启用门未开启」和「未启用储备池，当前 floor 仅计 Colab」，开启时显示「S5 启用门已开启」。三池租约表增加「有效状态」人话列，覆盖可服务、排空、降级、过期、停止和失联状态。
- [internal/dash/three_pool_test.go](../internal/dash/three_pool_test.go)：覆盖指标字段接线、储备池不改变默认 floor 口径，以及页面段 B 关键文案。

本段没有改动启用门策略或 floor 计算逻辑；Kaggle、ModelScope 国内和 ModelScope 国际继续作为只读影子来源，未启用时不计入 floor。

## 检查点

1. `f8bb13f feat(dash): wire three-pool runtime metrics`，已推送；`ls-remote` 证明远端头为 `f8bb13f06ab4c98db95438f0ad7e77dc58ddb3e3`。
2. `4637ae4 feat(dash): clarify three-pool gate and lease status`，已推送；`ls-remote` 证明远端头为 `4637ae4d73d0e60a9e77077c871917726f4d9ef0`。

## 测试

- `go test ./internal/dash/... -count=1`：通过，`internal/dash` 1 个包 `ok`。
- `go test ./... -count=1`：通过，47 个有测试包 `ok`，4 个包显示 `[no test files]`，0 个失败；与段 A 的 47 pass / 0 fail 基线相比新增失败为 0。
- `go vet ./...`：通过，退出码 0。
- `go test -race ./internal/dash/...`：通过，`internal/dash` 1 个包 `ok`。

Go 工具链使用 `/work/go/bin/go`；依赖下载完成后各检查均通过。没有本地 Docker 打包。

## 页面证据

在本机回环地址启动只读 Dash 服务，使用 `curl` 抓取 HTML 和 `/api/three-pool`：

| 请求 | HTTP 状态 | 断言 |
| --- | ---: | --- |
| `GET /` | 200 | `gate_assert=1`：HTML 包含启用门状态区和启用门文案 |
| `GET /` | 200 | `lease_table_assert=1`：HTML 包含三池租约区、`有效状态` 列和空表降级文案 |
| `GET /` | 200 | `metrics_assert=1`：HTML 包含有效运行指标区和指标字段 |
| `GET /api/three-pool` | 200 | `api_shape_assert=1`：JSON 包含 `sources`、`metrics`、`leases`、`gate` |

本次抓取页面大小为 163307 字节。测试夹具没有租约和 `lease-params.json`，API 返回四个来源的 `samples: 0` 和「暂无 24h 有效运行数据」，页面指标显示「暂无数据」，没有编造数值。未安装浏览器截图工具，因此没有保存截图；HTML 与 API curl 证据已记录。

## 未启用口径

当前策略为 `floor.include_leased_pools=false` 时，启用门显示「S5 启用门未开启」。Colab 活租约可以计入当前 floor；Kaggle 与 ModelScope 只展示真实观测到的供给和租约明细，属于储备/影子池，不计入 floor。策略文件不可读时显示「启用门状态未知」，不推断为已关闭或已开启。

DASH-SEGB-DONE
