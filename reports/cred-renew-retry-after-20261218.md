# cred renew retry_after + 单 watcher 所有权（2026-12-18）

分支：`fix/cred-renew-retry-after-20261218`
基线：`main` @ `4c29f40`（旧支 `@2a23300` 已核）
marker：`CRED-RENEW-RETRY-AFTER-DONE`

## 背景与现状核查

任务要求：`dispatch_client` 的 `renewLease` 解析 broker 返回的
`retry_after` 并按其退避；双 watcher 单飞/唯一所有权，避免耗 `MaxRenews`；
补现网形态回归（renew-too-soon 响应原样夹具）。

核查当前 `main`（`4c29f40`）与旧支基线 `@2a23300`：

- `renewLease` 已解析 `retry_after_s` → `retry_after` 别名 →
  `Retry-After` 头，并按 hint 有界退避重试（`a087a1e` 等已在 main）。
- `KeepAlive` 已有进程内 `lease|lane` 资源级单飞、too-soon 不撤销、
  `credtools` 同输出路径 flock（`2a23300`、`9bf9682`、`00680bd`）。
- 真正未落地的缺口是 `reports/cred-renew-heartbeat-20261216.md` 的「新问题」：
  **跨进程/跨主机 rival watcher 对 broker 不可见**。同 lease/lane 不同宿主
  各自 bootstrap 出 rival capability 后，双方仍可继续续期并共同消耗同一
  `MaxRenews`；进程内注册表和本地文件锁都覆盖不到跨主机。

因此本 lane 只修这一剩余缺口，不重复改已修复的客户端退避逻辑；同时补一条
现网 wire 形态的 renew-too-soon 夹具回归，锁住已有关键路径。

## 本 lane 改动

1. **broker 侧 lease+lane watcher 槽位与 epoch**
   - 新增 `POST /v1/lease/watch`，动作 `claim` / `refresh` / `release`。
   - 槽位键为大小写不敏感的 `lease|lane`；仅内存持有，不属于 `Capability`
     持久化凭据状态。
   - `claim`：首个 watcher 获得递增 `epoch` 与 `expires_at`；活跃槽位被
     另一 owner 抢占时返回 HTTP 429 `duplicate-watcher` + `retry_after_s`
     + `Retry-After`；同一 owner 重复 claim 幂等延长；过期槽位可被新 owner
     接管且 epoch 递增。
   - `refresh` / `release` 校验 owner+epoch，旧 watcher 不能刷新或释放新
     owner 的槽位；已撤销 token 的 `release` 仍允许清理。
   - `POST /v1/lease/renew` 支持可选 `watch_epoch`：携带旧 epoch 的
     superseded watcher 返回 HTTP 429 `watcher-superseded`（含退避提示），
     **不消耗 `RenewCount`**；不带 epoch 的旧一次性 host renew 路径保持不变。
   - `duplicate-watcher` / `watcher-superseded` 均映射 HTTP 429，沿用
     `writeDenial` 的 `Retry-After` + `retry_after_s` 响应形态。

2. **KeepAlive 客户端接入**
   - 启动时先向 broker claim lease+lane watcher 槽位；renew 自动携带当前
     `watch_epoch`；成功续期同时延长槽位；退出时 release。
   - broker 返回 `duplicate-watcher` 时立即以 `ErrDuplicateLeaseWatcher`
     结束，不 renew、不调用 `/v1/lease/end`，日志含 `duplicate watcher` 与
     `retry_after`；broker 返回 `watcher-superseded` 时同样停止且不撤销
     owner 租约。
   - 旧 broker 没有 `/v1/lease/watch`（404/405）时回退到原有本地单飞，
     兼容混合部署。

3. **现网形态回归夹具**
   - `TestAdminClientRenewLeaseProductionRenewTooSoonFixture` 使用与 broker
     `writeDenial` 一致的原始 429 响应（`Content-Type`、`Cache-Control`、
     `Retry-After` 头 + 排序 JSON body、`retry_after_s: 29.84`），验证
     `parseLeaseDenial` 以 body 毫秒精度优先于整秒头、`renewLease` 按
     29.84s 开始退避且不撤销。

## 改动文件

| 文件 | 改动 |
|---|---|
| `internal/credbroker/capability.go` | 新增 `duplicate-watcher` / `watcher-superseded` denial code |
| `internal/credbroker/gitrelay.go` | 两个新 code 映射 HTTP 429 |
| `internal/credbroker/store.go` | Store 增加内存 watcher 槽位表与单调 epoch |
| `internal/credbroker/leasebootstrap.go` | claim/refresh/release/renew-with-epoch 逻辑；superseded 不计续期 |
| `internal/credbroker/leasebootstrap_http.go` | `/v1/lease/watch` handler；renew 透传 `watch_epoch` |
| `internal/credbroker/server.go` | 注册 `/v1/lease/watch` 路由 |
| `internal/credbroker/leasebootstrap_client.go` | KeepAlive broker 槽位 claim/epoch/release 与 duplicate/superseded 退出 |
| `internal/credbroker/lease_watch_test.go` | FAIL_TO_PASS 验收：槽位/epoch/接管/客户端拒绝与 superseded 不撤销 |
| `internal/credbroker/dispatch_client_test.go` | 现网形态 renew-too-soon 原样夹具回归 |

## 测试

FAIL_TO_PASS（先写测试在 `main` @ `4c29f40` 上观察失败，输出保留于
`/tmp/cred-renew-retry-after-2-fail.txt`）：

- `TestLeaseWatchSlotSingleOwnerAndRenewEpoch`：
  旧 main 失败 `owner claim status = 404 ... want 200`。
- `TestKeepAliveBrokerDuplicateWatcherRefused`：
  旧 main 失败 `broker duplicate watcher err = <nil>, want ErrDuplicateLeaseWatcher`。
- `TestKeepAliveWatcherSupersededStopsWithoutRevoking`：
  旧 main 失败 `superseded watcher err = ... want ErrDuplicateLeaseWatcher`。

修复后定向：

```text
go test ./internal/credbroker/ -run \
 'TestLeaseWatchSlotSingleOwnerAndRenewEpoch|TestKeepAliveBrokerDuplicateWatcherRefused|TestKeepAliveWatcherSupersededStopsWithoutRevoking|TestAdminClientRenewLeaseProductionRenewTooSoonFixture|TestKeepAlive|TestAdminClientRenewLease|TestLeaseWatcherKey|TestLeaseRenewTooSoonRetryAfter' \
 -count=1 -v
PASS
```

PASS_TO_PASS 相关包全量：

```text
go test ./internal/credbroker/ ./internal/credtools/ ./cmd/cred-lease/ ./cmd/acp-remote/ -count=1
ok github.com/stickland1101/bridge/internal/credbroker
ok github.com/stickland1101/bridge/internal/credtools
ok github.com/stickland1101/bridge/cmd/cred-lease
ok github.com/stickland1101/bridge/cmd/acp-remote
```

补充：

- `go build ./...`、`go vet ./internal/credbroker/ ./internal/credtools/ ./cmd/cred-lease/ ./cmd/acp-remote/` 通过。
- 新用例 `-race` 通过。

## 新问题

- **槽位仅在单 broker 进程内存中**：broker 重启后槽位表清空、epoch 计数
  归零；重启前已在运行的 watcher 下次带旧 epoch renew 会收到
  `watcher-superseded` 并以重复 watcher 退出（不撤销租约），需要其守护进程
  重启/重新 claim 才会拿到新 epoch；若部署多个 broker 实例，槽位不跨实例共享。
- **旧 broker 兼容回退**：对没有 `/v1/lease/watch` 的旧 broker，KeepAlive
  回退到本地单飞；在滚动升级完成前，跨主机 rival watcher 仍不可见。
- **本次未改 `KeepAlive` 入口的进程内重复 watcher 日志/清理语义**：仍沿用
  既有 `ErrDuplicateLeaseWatcher` 行为，未扩大到其他 `cmd` 的退出清理逻辑。
