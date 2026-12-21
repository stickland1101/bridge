# relay 热加载 backends / 新 relay 端口（RELAY-HOT-RELOAD-DONE）

- 分支：`fix/relay-hot-reload-backends-20261218`
- 实现提交：`5912f9a193a87bbf86e2e880f4d89aa60f0d656f`（报告随后单独提交）
- 范围：只改本分支；未部署、未重启、未改运行配置。

## Gate0

- 当前主机名：`f5d503d1d7cd`（非控制面 `hcss-ecs-47d5`；12 位 hex 不作为单独证明）。
- `/work` 存在且可用空间 106G（≥20G），开工检查通过。
- 隔离目录：`/tmp/lane-8104-relay-hot-reload-backends-1797525631`（仓库在 `repo/`，会话临时文件仅在 `tmp/`，`TMPDIR` 已指向该目录）。
- 克隆走已有 `insteadOf` 重写 + capability broker 凭据 helper，无匿名克隆/无直连 github 认证重试。

## 根因

生产 relay 容器运行 `executor relay -all -dir <executors>`（策略目录多 group 模式）。旧实现：

1. `newRelayGroupWithLocksTuned` 在启动时判断“全组是否共用一个 token_file”，若共用则把 `BackendsSource` 固定为按启动时 `token_file` 过滤，并且只配共享 `TokenSource`。后续 enroll 新设备（自己的 `token_file`）虽已写进策略目录/`backends.json`，仍被过滤掉；同时验签也只用旧共享密钥，最终 `REGISTER reject not in backend list`。
2. `relayGroupSet` 在进程启动时确定 group 集合，策略目录新增 `listen.relay` 端口不会热建 group。
3. `executor apply` 的端口检查无条件拒绝同一 relay 端口下不同 `token_file`，策略目录模式下也会挡住 enroll。

## 修复（单机制：策略目录是真相源 + 既有热加载源）

- `cmd/bridge/relaygroups.go`：
  - 策略目录模式一律按注册名取 token（`TokenSourceFor`），后端源不再按启动时 `token_file` 过滤；静态 `-backend`（无 `-policy-dir`）保留共享 token 行为。
  - 引入 `relayGroupSet`，在 `-policy-refresh` 周期与 SIGHUP 重扫策略目录，为新 `listen.relay` 端口热建 group；读目录失败/半写坏策略保持现有 group。
  - 同一 group 内新增/删除后端与 token 轮换继续由 `SyncBackends` 热加载。
- `internal/executor/apply.go`：策略目录模式（`SourceDir != ""`）允许共用 relay 端口的多设备各自 `token_file`；静态模式仍拒。
- `cmd/bridge/relay.go`：更新 `policyBackendsFor` 注释语义。
- 文档同步：`docs/relay-groups.md`、`docs/runtime-policy.md`。
- 测试租约文件改放 `<policyDir>/leases/`，避免 `executor.LoadDir` 把租约当坏策略解析。

## FAIL_TO_PASS

测试：`cmd/bridge/relay_hot_reload_backends_test.go::TestRelayHotReloadNewBackendFromEnroll`
（运行中 relay group 追加 device-b 策略 + 写入 `backends.json`，要求热加载 added 包含 device-b 且用 device-b 自己的 token 真能 REGISTER；随后删除策略验证 removed 与拒绝注册）。

修前失败原文（脱敏，来自 `<LANE>/tmp/fail_to_pass_pre_fix.log`）：

```text
=== RUN   TestRelayHotReloadNewBackendFromEnroll
... relay backend device-a -> 127.0.0.1:<port>（热加载）
... 初始同步: +[device-a] -[]
... group 就绪 listen=127.0.0.1:<port> backends=[device-a] enabled=true
... REGISTER reject name="device-b" not in backend list
{"level":"error","provider":"device-a","backend":"device-b","kind":"resident","event":"error","msg":"registration rejected: backend not in allowlist"}
    relay_hot_reload_backends_test.go:110: 运行中新增 backend（已在 backends.json）应热加载并可 REGISTER: added=[] removed=[] registerErr=register deregistered: device removed from control plane: ERR deregistered reject="不在后端白名单（策略里没有这个执行端）"
--- FAIL: TestRelayHotReloadNewBackendFromEnroll (0.01s)
FAIL	github.com/stickland1101/bridge/cmd/bridge
```

修后 PASS（来自 `<LANE>/tmp/fail_to_pass_post_fix.log`）：

```text
--- PASS: TestRelayHotReloadNewBackendFromEnroll (0.02s)
--- PASS: TestRelayGroupSetReconcileAddsEnrolledDevice (0.01s)
--- PASS: TestRelayGroupNewDeviceJoinsExistingGroupWithOwnToken (0.01s)
--- PASS: TestRelayGroupSetReconcileKeepsGroupsOnBadPolicy (0.01s)
PASS	github.com/stickland1101/bridge/cmd/bridge
```

## 坏配置 / 删除条目语义

- 策略目录多 group：坏/半写策略时 `relayGroupSet.reconcile` 保持现有 group，不关在线会话；修复后下一轮继续补建（`TestRelayGroupSetReconcileKeepsGroupsOnBadPolicy` 通过）。
- 策略目录同 group：删除策略文件后 `SyncBackends` 返回 `removed` 包含该后端并从白名单移除，旧连接被有计划关闭（`TestRelayHotReloadNewBackendFromEnroll` 通过）。
- `backends.json` 单 relay 源：沿用已在 main 的 `BackendsFileSource`；坏配置保留 last-known-good、删除条目移除后端、同文件并发安全均有既有测试覆盖并通过：
  - `TestBackendsFileSourceInvalidKeepsOldTable`
  - `TestBackendsFileSourceDeleteAndSkipLocal`
  - `TestBackendsFileHotloadRegisterPath`
  - `TestBackendsFileSourceDebounceAndLoad` / `TestBackendsFileSourceStats` / `TestBackendsFileSourceConcurrent`
- `executor apply`：策略目录模式允许同 relay 端口多 token；静态模式仍拒绝（`TestMultiAccountSharedRelayWithDifferentSecret` 通过）。

## PASS_TO_PASS 回归

`go test ./internal/relay ./cmd/bridge ./internal/executor -count=1`：

```text
ok  	github.com/stickland1101/bridge/internal/relay	2.235s
ok  	github.com/stickland1101/bridge/cmd/bridge	32.974s
ok  	github.com/stickland1101/bridge/internal/executor	0.213s
```

## 新问题

无产品侧新问题。

运维事件记录：上一会话租约传输中断后迁移，旧主机 `/tmp/lane-*` 未提交工作无法确认保留（实际在新主机不存在、且当时未推送远端分支）。已在新隔离目录从 `main@4c29f40` 重建并重新完成红→绿验证；最终代码与测试结果即本报告所述。
