# Prized 19021 bind 占用回归诊断修复（branch-only，PRIZED-19021）

完成标记：PRIZED-19021-RELAY-REGRESSION-DONE

## 落点门

- `hostname` = `72cb0069a267`（短 hex 租约主机名，非 hcss-ecs-*）。
- `/work` = 真实租约工作区；初始 `/work/bridge` 只有 `.pi/mcp.json`，不是 git 仓，因此在租约上 `git init` + `git remote add origin https://github.com/stickland1101/bridge.git` + fetch 全部分支，`.pi/mcp.json` 保持未跟踪、未提交。
- Gate0：`git -c credential.helper='store --file=/work/gitcred-stage/.git-credentials' ls-remote https://github.com/stickland1101/bridge.git` → rc=0；`refs/heads/main = 7b8cea573e916bb34b33e42785642bccf2663121`。凭据只按给定路径使用，未从租约其他位置猎取、未写入报告。
- 分支：`fix/prized-19021-relay-bind-20261210`，基于 `origin/main` 7b8cea5 创建。`30bf976`、`134eaa8` 均为其祖先；`134eaa8` 本身只是 reports 提交，`git show --stat 134eaa8` 仅 1 个报告文件。

## 结论（证实：同进程跨 group 二次 bind）

任务给的判断成立，且精确定位为**跨 `relay.Server`（跨 group）的端口占用表不共享**：

1. `cmd/bridge/relaygroups.go` 的 `runRelayGroups` 对每个 `listen.relay` 端口建一个独立 `relay.Server`；每个 Server 的 `addrs`/`listeners`/`holderOf` 只看见**本 group**。
2. `internal/relay/relay.go` 的 `SyncBackends` 对同 group 内重复声明已有保护：`want` 以 name 去重，同址不同名走 `holderOf` 复用 listener，`ReserveAddr` 覆盖“group 注册端口被策略误写成 backend”的 19002 型双绑；SIGHUP / 2s 轮询重复调用也是幂等的。这些都不是本次 19021 的触发点。
3. 但 canonical 同步 / backends.json 若把同一个 `listen.backend=19021` 分别写进两个不同 group（不同 `listen.relay` 或不同 `token_file`），两个 Server 都认为地址空闲，各自走到 `net.Listen("tcp", "127.0.0.1:19021")`，后启动者得到 `bind: address already in use`。监听者就是同进程前一个 group —— 与 13:17 观测到 PID 2568124 自己持有 fd 23 一致，不是外部进程抢占。
4. 由于两个 group 的 token/注册路径不同，执行端经 `/v1/tunnel/register-prized` 注册到 prized group，但 19021 的 socket 被另一个 group 持有，prized group 内没有监听 → `/v1/health` 空体 503。

### 最小复现（origin/main 临时 detached worktree，临时端口，未碰生产端口）

在 `origin/main` 7b8cea5 的 `/tmp/bridge-pre19021` 临时 worktree 加一条最小单测：两个 `relay.Server` 各自持有私有 `addrs`（修复前语义），策略都声明同一临时端口。

```
$ go test ./internal/relay/ -run TestPreFixCrossGroupDoubleBindRepro -count=1 -v
=== RUN   TestPreFixCrossGroupDoubleBindRepro
    relay_pre19021_repro_test.go:31: REPRO OK (pre-fix): BACKEND prized-dup listen 127.0.0.1:43031: listen tcp 127.0.0.1:43031: bind: address already in use（30s 后重试）
--- PASS: TestPreFixCrossGroupDoubleBindRepro (0.01s)
REPRO_RC=0
```

日志逐字复现生产报错形态。临时 worktree 已在验证后 `git worktree remove --force` 清理；复现测试不进入分支。

## 修复（仅分支）

- 新增 `internal/relay/addrlocks.go`：`AddrLocks`，进程内按端口粒度的占用表。`Claim`/`Release` 以 owner 身份保护，避免误释放后声明者。
- `internal/relay/relay.go`：
  - `Config` 增加可选 `AddrLocks`/`AddrOwner`/`AddrLabel`；不传时 `New` 建私有表，单 group / 老调用方行为逐字不变。
  - `SyncBackends` 在 `net.Listen` 之前先 `Claim`：被本进程其他 group 占用则跳过，记一条 `addrConflict`（状态变化时才打日志），**不调用 net.Listen、不记 address in use、不触发 30s 退避**。
  - 绑端口失败、后端删除、地址热更新关旧监听、`CloseBackends` 时 `Release`；持有者停用/删策略后，后声明者下一轮热加载即可接管，不被退避卡住。
  - `BackendStatuses` 透出冲突：`Error = 本进程 relay[<group>] 已绑定 <addr>（跨 group 重复声明，未二次 bind）`，面板能区分“同进程重复声明”与“外部进程抢占”。
  - `ReserveAddr`（group 注册端口）也写入共享表，跨 group 同样跳过。
- `cmd/bridge/relaygroups.go`：`runRelayGroups` 创建一份 `AddrLocks` 传给所有 group（`newRelayGroupWithLocks`）；老 `newRelayGroup` 保留为私有表 wrapper，既有测试签名不变。
- 未改 `prized.json`、未改部署配置、未改凭据、未 merge main、未部署、未重启 relay、未碰 Prized Box。

## 回归测试

新增：

- `internal/relay/relay_addrlocks_test.go`
  - `TestSyncBackendsCrossGroupSharedAddrNotRebound`：两个 group 共享锁声明同一临时端口；先者绑定，后者连续 3 轮热加载不二次 bind、不刷 `address already in use`、状态透出冲突来源；先者关闭后后者下一轮接管并幂等。
  - `TestReserveAddrCrossGroupSkipsBackend`：别的 group 的注册端口被策略误写为 backend 时跨 group 跳过。
- `cmd/bridge/relaygroups_bind_test.go`
  - `TestRelayGroupsCrossGroupBackendPortNotRebound`：两份不同 `listen.relay`/`token_file` 的策略声明同一临时 `listen.backend`，走 `newRelayGroupWithLocks` 建两个真实 group；模拟 SIGHUP/轮询连续 3 轮 `SyncBackends`，断言无 `address already in use`、冲突只记一次、状态可见；持有者关闭后后者接管。

定向测试（detached + 轮询日志）：

```
$ go test ./internal/relay/... -run 'TestSyncBackends|TestReserveAddr|TestBackendStatuses' -count=1 -v
... 8 项 PASS ...
ok  github.com/stickland1101/bridge/internal/relay  0.024s
$ go test ./cmd/bridge/... -run 'TestRelayGroupsCrossGroupBackendPortNotRebound' -count=1 -v
--- PASS: TestRelayGroupsCrossGroupBackendPortNotRebound
ok  github.com/stickland1101/bridge/cmd/bridge  0.017s
TARGETED_RC=internal=0,cmd=0
```

包级 / 全仓：

```
$ go test ./internal/relay/... ./cmd/bridge/... -count=1
ok  github.com/stickland1101/bridge/internal/relay  0.344s
--- FAIL: TestNewRelayGroup / TestNewRelayGroupRefreshLoop
    bind: address already in use 127.0.0.1:18991 / 18992
FAIL github.com/stickland1101/bridge/cmd/bridge  24.822s
```

这两条固定端口用例在**改动前基线**上同样失败（`/tmp/prized19021_baseline.log`：`BASELINE_RC=1`，同一对 18991/18992 端口占用），属租约环境既有失败，失败集与基线一致，非本刀引入；新增用例及 `internal/relay` 全包通过。

```
$ go test ./... -count=1
47 包中仅 cmd/bridge 上述两条环境性固定端口失败；
internal/relay、internal/relayctl、cmd/bridge 新增用例均通过。
ALLTEST_RC=1（失败集同上，与基线一致）
```

工具链：租约 `/work/toolchain/go/bin/go`（go1.27.4，临时下载解压，未改系统 Go）。

## 提交与远端

- 功能提交：`ec189f067f69eb02bc790daa1bf6b033f48ed9bf`（`fix(relay): share process-wide backend addr locks across groups`）。
- 本报告提交后的分支头以最终 `git ls-remote ... refs/heads/fix/prized-19021-relay-bind-20261210` 为准。
- 未推送 main、未合 main。

PRIZED-19021-RELAY-REGRESSION-DONE
