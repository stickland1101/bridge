# E2 第一步：gRPC / HTTP+JSON 绑定声明与接线

- 分支：`closeout-a2a-bindings-20261128`，从 `origin/main` (`a45160c15ff8fcc973da54d26bf106bec0a0b2d0`) 切出。
- 范围：只做传输绑定声明、服务端接线、验证与文档。**不做 A2**（真实 ACP host / server 落地是另一路工作）。
- SDK：`github.com/a2aproject/a2a-go/v2 v2.9.0`。线协议全部由 SDK 处理：gRPC 用 `a2agrpc/v1.NewHandler(...).RegisterWith(grpc.Server)`，HTTP+JSON 用 `a2asrv.NewRESTHandler(...)`，三者共用 `Server.RequestHandler()`。
- 新增直接依赖：`google.golang.org/grpc v1.83.2`（`go mod tidy`）。

## 开启方式与端口 / 路径

| 绑定 | 开启方式 | 地址 | AgentCard `protocolBinding` |
| --- | --- | --- | --- |
| JSON-RPC | 恒开，不可关 | `-addr`（默认 `:8080`），挂载点 `-rpc-path`（默认 `/`）；卡片 URL 为 `Runtime.URL` | `JSONRPC` |
| gRPC | 非空 `-grpc-addr` | 独立 listener，例如 `127.0.0.1:18994`；卡片 URL 由监听地址拼成 `http://127.0.0.1:18994`（`:18994` 这种通配写法也广告为 127.0.0.1） | `GRPC` |
| HTTP+JSON | 非空 `-rest-path` | 与 JSON-RPC 共用 HTTP 端口，挂在 `<rest-path>/` 下；例如 `/rest` → `POST /rest/message:send`、`GET /rest/tasks/{id}`；卡片 URL 为 `-public-url` + 前缀 | `HTTP+JSON` |

- 什么都不配时，卡片与改动前完全一致：恰好一个 `JSONRPC` 接口，URL 为 `Runtime.URL`。compose / 线上容器默认值没有改，容器仍只开 JSON-RPC。
- 全开时卡片恰好三个接口，协议集合为 `JSONRPC`、`GRPC`、`HTTP+JSON`，无重复，URL 分别对应上表。
- 校验：`-grpc-addr` 必须是 `host:port`（端口 1–65535），非法值启动即报错退出；`-rest-path` 非空必须以 `/` 开头且不能是 `/`（还要避开已有路由）。空值表示禁用。
- 启动日志会打印 `bindings=[jsonrpc grpc http+json]` 一类列表以及 `grpc_addr`、`rest_path`、`acp_runner=unwired`。

示例：

```sh
go run ./cmd/a2a-server \
  -addr 127.0.0.1:18080 \
  -grpc-addr 127.0.0.1:18081 \
  -rest-path /rest
```

## 验证命令

```sh
cd /work/e2-bindings-work
export PATH=/usr/local/go/bin:$PATH   # 本机 Go 1.27.4 在 /usr/local/go/bin

go build ./...
go vet ./...
go test ./internal/a2aserver/ ./cmd/a2a-server/ -count=1
# 只看真实 listener 的三传输互通测试：
go test ./internal/a2aserver/ -run TestBindingsLiveTransports -count=1 -v
```

手工 smoke（进程会按上面的示例监听 18080/18081）：

```sh
curl -s http://127.0.0.1:18080/.well-known/agent-card.json | jq '.supportedInterfaces'
curl -s -H 'Content-Type: application/a2a+json' -H 'A2A-Version: 1.0' \
  -d '{"message":{"kind":"message","messageId":"m1","role":"user","parts":[{"kind":"text","text":"hi"}]}}' \
  http://127.0.0.1:18080/rest/message:send
grpcurl -plaintext -H 'A2A-Version: 1.0' 127.0.0.1:18081 list lf.a2a.v1.A2AService
```

只用 JSON-RPC 的默认启动（容器现状）：

```sh
go run ./cmd/a2a-server -addr 127.0.0.1:18080 -print-card
```

## 已验证结果

- 卡片：默认 1 个接口；单开 gRPC、单开 REST、全开（恰好 3 个接口、协议集合正确、无重复、URL 正确）；非法地址/前缀被 `BuildCard` 与 `NewServer` 拒绝。
- `NewServer` 把 `a2asrv.NewRESTHandler` 挂到 `restPath`，gRPC 用同一个 `RequestHandler` 注册到独立 `grpc.Server`，listener 在 goroutine 中 `Serve`。
- live 测试（`httptest.NewServer` + 真实 localhost gRPC listener）：
  - JSON-RPC 仍通：SDK client 收到 `open ACP session: no ACP host wired into this scaffold` 的应用错误。
  - gRPC 拨通并能调方法：`SendMessage` 返回 `codes.Internal` 且消息含 `no ACP host wired`（不是传输错误）；`GetTask` 返回 `NotFound` 而不是 `Unimplemented`，证明服务确实注册。
  - HTTP+JSON：`POST /rest/message:send` 返回 500 + `{"error":{"code":500,"status":"INTERNAL",...}}` 且消息含 `no ACP host wired`；`GET /rest/tasks/does-not-exist` 返回结构化 404（google.rpc.Status + A2A ErrorInfo），不是裸 404。
- CLI smoke：`-print-card` 默认只列出 `JSONRPC`；加两个 flag 后列出三个正确 URL；非法 `-grpc-addr` / `-rest-path` 均以 exit 1 退出；启动日志包含三种绑定。

## 仍被 A2 阻塞 / 明确未做

- 在 A2 落地前，**所有 turn 都会失败**：本步仍使用 `unwiredRunner`（`acp_runner=unwired`），没有接 `ACPRunner`，也没有替换它。live 测试中的失败正是预期信号，证明请求到达了共享 handler。
- 卡片上的 bearer scheme 只是**声明**：服务端没有强制校验 bearer token。这是 A2 的范围，本步不动。
- 没有新增 `SessionStore`（沿用 executor 现有内存实现），没有改 compose 默认值，没有新增真 server / 真 ACP host。
- gRPC/REST 的传输可达性已实测；真正“成功完成一次 turn”的端到端实测要等 A2 的真 Runner 落地后才能做。
