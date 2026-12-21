# RELAY-STREAMDROP-ROOT-DONE（relay lease 轮换排空修复）

任务：`fix/relay-streamdrop-root-20261218`  
分支：`fix/relay-lease-rotate-drain-20261218`  
修复提交：`29f957978d36a3a672535448431b32edd66b87e5`（基于 `origin/beta` `65208da21688f136c16b04a421bf3e0fc0005288`）

## 结论

1. **祖先关系核对**：`78d730da4b9a8e43005ff56e8d314ed5d8e6be12`（close_fin 分类）在 `beta` 中已存在，但不是部署基线 `origin/main` `b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0` 的祖先；`5f80401`（lease 拒绝/轮换抑制）同样在 `beta`、不在 `main`。因此生产 `sha-b4ce142` 缺少 beta 已合入的 close_fin 分类与 lease 轮换逻辑。
2. **剩余 STREAM-DROP 根因（已在 beta 修复）**：`internal/relay/relay.go` 的租约轮换与 stale-lease 失效路径直接调用 `closeDetached(..., "lease-rotated")`，会在一次轮换中立刻关闭旧隧道并杀掉其全部在途流，制造 `class=tunnel-closed` 的 `STREAM-DROP`。
3. **最小修复**：两条路径改为复用 `retireAgent(ag)` 排空语义：标记 `retiring`、加入 `detached`、保留旧隧道等待 `mux.Stats().Streams == 0` 后再关闭；新租约注册立即被接受。日志分别变为 `REGISTER-LEASE-ROTATE ... old_streams=N action=drain` 与 `REGISTER lease invalidated ... reason=rotated action=drain`。

## 修改文件

- `internal/relay/relay.go`：`commitRegister` 轮换分支与 `invalidateStaleLeaseRegistration` 改为 drain；不再直接 `closeDetached`。
- `internal/relay/relay_lease_rotation_drain_test.go`：新增 `TestLeaseRotationDrainsActiveOldTunnel`、`TestStaleLeaseRejectDrainsActiveTunnel`，用真实 tunnel listener + 挂起中的 HTTP 请求验证轮换期间在途流存活、排空后旧隧道关闭、无 `StreamDrops`。

## FAIL_TO_PASS（先失败证据）

在隔离克隆 `/work/bridge-lane-streamdrop20261218-9f3a` 中保留新增测试，临时将生产文件还原为父提交 `origin/beta` 实现：

```sh
git show HEAD^:internal/relay/relay.go > internal/relay/relay.go
go test ./internal/relay -run 'TestLeaseRotationDrainsActiveOldTunnel|TestStaleLeaseRejectDrainsActiveTunnel' -count=1
```

结果原文（rc=1）：

```
--- FAIL: TestLeaseRotationDrainsActiveOldTunnel (0.01s)
    relay_lease_rotation_drain_test.go:42: 租约轮换直接关闭旧隧道，杀掉在途流
--- FAIL: TestStaleLeaseRejectDrainsActiveTunnel (0.00s)
    relay_lease_rotation_drain_test.go:86: 旧 lease 重试拒绝直接关闭旧隧道，杀掉在途流
FAIL
FAIL	github.com/stickland1101/bridge/internal/relay	0.026s
```

恢复修复文件后同命令通过（rc=0）：

```
ok  	github.com/stickland1101/bridge/internal/relay	0.443s
```

## 相关测试

```sh
go test ./internal/relay ./internal/tunnel ./cmd/bridge -count=1
```

rc=0：

```
ok  	github.com/stickland1101/bridge/internal/relay	3.700s
ok  	github.com/stickland1101/bridge/internal/tunnel	5.386s
ok  	github.com/stickland1101/bridge/cmd/bridge	54.931s
```

```sh
go test -race ./internal/relay -run 'TestLeaseRotationDrainsActiveOldTunnel|TestStaleLeaseRejectDrainsActiveTunnel|TestLeaseRotationInvalidatesOldRegistrationAndAcceptsNewLease|TestRegisterLeaseRejectRetrySuppressedWithExpectedActualSummary' -count=1
```

rc=0：

```
ok  	github.com/stickland1101/bridge/internal/relay	1.946s
```

## 冒烟

模块：`internal/relay`（真实编译的 `bridge` 进程，`executor relay` 多 group + leased 策略 + 真实 tunnel 注册、租约文件轮换、在途 HTTP 请求与 `/v1/stats`）。  
临时冒烟脚本位于隔离克隆 `cmd/lane-smoke`，运行后已删除，不进入提交。

确切命令（隔离目录 `$SM=/tmp/lane-lease-rotate-drain/smoke`）：

```sh
go build -o "$SM/bridge" ./cmd/bridge
"$SM/bridge" executor relay -dir "$SM/policy" \
  -control "$SM/run/control.json" -status "$SM/run/status.json" \
  -bridge-db "$SM/run/bridge.db" -bridge-db-socket "" \
  -executor-events "$SM/run/events.jsonl" -executor-dead "$SM/run/dead.json" \
  -policy-refresh 0 > "$SM/relay.log" 2>&1 &
"$SM/lane-smoke" "$SM/policy/colab.token" "$SM/lease/lease.json" \
  127.0.0.1:19902 ws://127.0.0.1:19892/v1/tunnel/register
curl -fsS http://127.0.0.1:19892/v1/stats
```

冒烟流程：L1 注册并建立挂起的 `/hold` 请求 → 租约文件切换到 L2 → L2 新隧道注册成功 → 旧隧道在请求挂起期间不得关闭 → 放行请求返回 `done` → 旧隧道在流归零后退休关闭 → `/v1/stats` 零 drop。

脱敏结果原文（rc=0，token 未输出）：

```
=== smoke run ===
SMOKE_OK stats ok=true agents=1 stream_drops_total=0
SMOKE_RC=0
=== relay log filtered (sanitized) ===
2026/12/18 14:14:37 relay[19892] REGISTER OK name=colab-smoke remote=127.0.0.1:39274 mux=v2 close_fin=true
2026/12/18 14:14:37 relay[19892] REGISTER-LEASE-ROTATE name=colab-smoke old_lease="L1" new_lease="L2" old_streams=1 action=drain
2026/12/18 14:14:37 relay[19892] REGISTER OK name=colab-smoke remote=127.0.0.1:39288 mux=v2 close_fin=true
2026/12/18 14:14:37 relay[19892] REGISTER-RETIRE name=colab-smoke old_remote=127.0.0.1:39274 streams=0（旧隧道已排空，关闭）
2026/12/18 14:14:37 relay[19892] DISCONNECT-CLASS name=colab-smoke kind=planned dead=false reason="planned: relay closed tunnel (lease-rotated)"
=== stats ===
{"ok":true,"role":"relay","pid":22519,"enabled":true,"agents":0,"backends":["colab-smoke"],"backend_states":[{"name":"colab-smoke","addr":"127.0.0.1:19902","listen":true}],"stream_drops":{"total":0},"hot_reload":{"syncs":1,"added":1,"removed":0,"last_sync_at":1797603277,"last_change_at":1797603277,"last_added":["colab-smoke"]}}
```

## 同口径复测方法（部署含修复版本后）

按既有 4h 回测口径（`scripts/relay-streamdrop-backtest.py streamdrop`，日志行计数 + 727–916/4h 基线；同时读取 `/v1/stats` 且强制要求 `stream_drops` 字段，防止计数被吞）：

```sh
docker logs --since 4h bridge-relay > /tmp/relay-4h.log
scripts/relay-streamdrop-backtest.py streamdrop \
  --log /tmp/relay-4h.log \
  --stats http://127.0.0.1:18881/v1/stats \
  --require-stats
```

同步观察 4h：

- 日志应出现 `REGISTER-LEASE-ROTATE ... action=drain` 与 `REGISTER-RETIRE ... streams=0`，不再出现轮换即断流。
- `/v1/stats` 的 `stream_drops.total` / `by_class["tunnel-closed"]` 不应随租约轮换增长。
- 脚本退出码：0=PASS，2=WARN（基线区间内），1=FAIL。本轮无生产日志/stats 访问权限，**部署后 4h 实跑结果为 UNKNOWN，未伪造通过**。

## 新问题

1. **生产部署与 beta 存在落差**：现象/证据：`78d730d`、`5f80401` 仅在 `origin/beta`（`65208da`），`origin/main` 仍为 `b4ce142`（`git ls-remote` + 本地对象祖先检查）。影响：线上仍缺 close_fin 分类与 lease 轮换排空，继续产生 `STREAM-DROP`。建议：评审合入本 fix 分支/同步 beta 并部署，再按上节口径复测。
2. **无生产观测端点**：现象/证据：`code.stickland.top` 返回 HTML、`/v1/health` 401、`/v1/agents` 404。影响：142 次事件无法进一步按 `by_class` 精确拆分，部署后 4h 复测需在生产侧执行。建议：由生产侧导出日志/stats 跑复测。
3. **会话迁移环境事件**：旧隔离目录与 `/tmp/lane-*` 临时产物在迁移后已不存在；修复提交已在远端分支 `29f9579`，本轮从远端隔离恢复并重跑全部测试、FAIL_TO_PASS 与真实启动冒烟。无未提交代码丢失影响修复分支。
