# ROOTFIX-DASHFIX2：dash 租约画像端口回退到 relay backend_states

日期：2026-12-02
分支：`rootfix-dashfix2-20261202`
范围：只改 `internal/dash` 的租约探测地址解析，不动 sched / relay 的调度与监听行为。

## 根因

周期 3 重部署后，dash 卡片不再出现裸 `http 503: empty body`，但 colab-f/g/h
三张卡显示 `state=no_port`「找不到租约 relay 端口（画像不可用）」；同时直接
`curl` 对应 executor 的 `/v1/health` 均为 `200`。

`internal/dash/executors.go` 的 `leaseProbeURL` 只依次查：

1. `cfg.LeaseURL` 注入的解析器；
2. 编译期静态表 `executor.ColabRelayBackends`（账号 → 固定端口，当时只有
   primary / cozzy1141 / cozzy1147 / cozzy1149 → colab-a…d）；
3. 租约里的 `Endpoint`（且必须是 http(s) URL）。

新账号 cozzy1163 / cozzy1174 / cozzy1178（分别对应 colab-f/g/h）不在静态表，
租约 `Endpoint` 为空，因此没有探测地址，卡片直接落到 `no_port`。

与此同时 `relay-status.json` 的 `groups[].backend_states` 已经包含每个
backend 的真实监听地址，例如：

```json
{"name":"colab-h","addr":"127.0.0.1:19014","listen":true}
```

`collectColabCards` 已通过 `relayBackendStates(relay)` 收集了这些状态，却只把
它用于 `applyRelayState` 的文案标注，没有作为探测地址回退。

## 改动

文件：`internal/dash/executors.go`

- `leaseProbeURL` 增加参数 `relayStates map[string]RelayBackendState`；
- 保持既有优先级：
  `LeaseURL > 静态表（先账号、后 backend/relay 名）> Endpoint > relay backend_states addr`；
- 新增 `relayProbeURL(relayStates, names...)`：
  - 只取与租约 backend / relay 同名的 backend state；
  - 仅 `listen=true` 时使用；
  - `addr` 必须是合法 `host:port`（`net.SplitHostPort`，端口 1–65535），
    合法时返回 `http://<addr>`；
  - `listen=false`、状态缺失、地址格式异常时返回空串，卡片安全回退到
    `no_port`；随后 `applyRelayState` 仍会把带 error 的 bind 失败升级成
    `bind_failed`，语义不变。
- `collectColabCards` 调用处改为传入已有的 `relayStates`。

### 为什么保持“静态表 > Endpoint > relay addr”

- `LeaseURL` 是部署/测试显式注入，最高优先级不变；
- 静态表覆盖存量账号，继续优先可以保证 colab-a…d 旧卡片的探测地址与行为
  完全不变（任务要求旧账号行为不变）；
- `Endpoint` 是租约显式声明，优先于 relay 观测值；
- relay addr 仅在所有显式来源都缺失时兜底，正好覆盖不在静态表的新账号。

## 测试

新增/调整（`internal/dash/executors_test.go`）：

- `TestLeaseProbeURLRelayFallback`
  - 新账号（colab-h / cozzy1178，无 Endpoint）→ 使用 relay 的
    `127.0.0.1:19014`；
  - `listen=false` → 不探测；
  - 非法 addr → 返回空；
  - 静态表命中（colab-a / primary）→ 仍为 `http://127.0.0.1:19002`；
  - 有 Endpoint → Endpoint 优先于 relay addr。
- `TestColabCardProbeUsesRelayAddrFallback`
  - 用真实 `/v1/health` 测试服务器验证卡片使用 relay addr 探测成功，
    `URL`、`State=online`、画像字段均正确。
- `TestColabCardRelayFallbackSkipsBindFailed`
  - relay 报 `listen=false` + bind error 时，卡片无探测 URL，
    `state=bind_failed`，且未走健康探测。

全量测试（Go 1.27.2）：

```sh
go test ./... -count=1
```

结果：退出码 0，全绿；`cmd/bridge`（含 `TestNewRelayGroupErrors`）通过，
本轮未出现该预存失败。

## 部署影响

- 仅 dash 侧探测地址解析变化，不改 relay 监听、sched 调度或租约状态；
- 新账号卡片将在 relay 上报 `listen=true` 后自动获得画像；
- relay 未监听 / 地址异常时仍显示 `no_port` 或既有 `bind_failed` 文案。

ROOTFIX-DASHFIX2-DONE
