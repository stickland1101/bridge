# relay detach 集成核查（20261220）

状态：DONE（无生产代码改动；6359@2886565 已被 beta/main 取代，定版作废；新增 lane 自写并发 drain 回归）
标记：`RELAY-DETACH-INTEGRATE-DONE`

## 结论

- `6359` 分支 `fix/relay-detach-backend-stream-20261219` @ `2886565` **不再合代码、不重做补丁**。
- 调查时 `origin/beta` @ `f9a0d1b`、`origin/main` @ `b2ae06c`；两者已含独立等价修复
  `c1f9349`（`fix(relay): drain backend-removed tunnels instead of closing active streams`），
  且 `internal/relay/relay.go` 与回归测试在 main/beta 完全同哈希。
- `2886565` 相对 beta 独有提交仅 1 个；与 beta 的 `internal/relay/relay.go` 同 hunk 冲突。
  其生产 hunk 已被 beta 以更强实现覆盖，其自带测试也比 beta 现有测试弱。
- 因此按“无价值/已被取代”分支处理：**2886565 定版作废**，不重复合入其生产 hunk。
- 为守住并发 drain 语义，本 lane 自写新增 `internal/relay/relay_detach_multi_stream_test.go`
  （3 条同时在途流）：旧 main `7d80b3e` 红（3 条全被 tunnel-closed 切断），beta 绿
  （全部收齐 part2、零 DROP）。该测试是本 lane 新写，不是 2886565 自带测试。
- 本分支供 PR/合 beta 判定。
- 输入前提“beta 无 detach 代码”与当前实测不符：beta `detachBackend` 已 drain。6847 的重开报告
  `reports/relay-detach-semantic-reopen-20261220.md` 已在 beta，并已给出同一结论。

## Gate0 / 隔离环境

- workspace：control_host `hcss-ecs-47d5`；control root `/home/collin/bridge` → executor `/work/bridge`。
  本地 12-hex 主机名未单独作为沙箱证据。
- `/work` 存在；`/work/bridge` 是 git work tree（`git rev-parse --is-inside-work-tree` = `true`）。
- `df -h /work`：可用 105G（>=20G）。
- 隔离 clone：`/work/.bridge-detach-integrate-20261219T235147Z-28433`（唯一后缀，独立 checkout）。
  前一会话迁移清掉了更早的隔离目录，本报告的证据均在重建后的 clone 重新执行。
- 会话临时：`/tmp/lane-detach-integrate-20261220/`。
- 远端：clone 使用 `https://github.com/stickland1101/bridge.git`，经既有
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf https://github.com/`
  重写到 broker；未匿名直连 github.com，凭据未入日志/报告。
- 推送范围：仅 `fix/relay-detach-integrate-20261220`；未推 main/beta，未 force。

## 远端实测（2026-12-20）

`git rev-parse origin/beta origin/main origin/fix/relay-detach-backend-stream-20261219`：

```
f9a0d1beb7bc69cf8faf29d4d7d7d1978faeecc2   beta（调查时）
b2ae06c236b33b5636157762b85b4f2477aec147   main
28865652552a8a7a9d128b2aede4da7967abd740   fix/relay-detach-backend-stream-20261219
```

## 2886565 对 beta 的祖先/独有 diff 证据

```
git merge-base --is-ancestor 2886565 origin/beta    # rc=1（不是祖先）
git merge-base 2886565 origin/beta                  # 7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a
git rev-list --count origin/beta..2886565           # 1（源独有）
git rev-list --count 2886565..origin/beta           # 366（beta 领先）
git show --stat --oneline 2886565                   # 2 files, +126 -2
```

源提交改动：

```
internal/relay/relay.go                    |  28 ++++++-
internal/relay/relay_detach_stream_test.go | 100 ++++++++++++++++++++++++++++++
```

`git merge-tree --write-tree origin/beta 2886565` rc=1：

```
Auto-merging internal/relay/relay.go
CONFLICT (content): Merge conflict in internal/relay/relay.go
100644 469211cf51957b2b9ccd91c9161aafe6bb35c6f5 1	internal/relay/relay.go
100644 93d9d3af81220ee9e6c7097206aa21362c3b08da 2	internal/relay/relay.go
100644 1130bc6c711274d4475cfa1f1492dcf8cf47778d 3	internal/relay/relay.go
```

## 语义覆盖证据

```
git merge-base --is-ancestor c1f9349 origin/beta     # rc=0（等价修复已在 beta）
git rev-parse origin/main:internal/relay/relay.go     # 93d9d3af81220ee9e6c7097206aa21362c3b08da
git rev-parse origin/beta:internal/relay/relay.go     # 93d9d3af81220ee9e6c7097206aa21362c3b08da
git rev-parse origin/main:internal/relay/relay_backend_removed_drain_test.go # c0338779eb38bb7a5127780f54fdf89ed9ededa4
git rev-parse origin/beta:internal/relay/relay_backend_removed_drain_test.go # c0338779eb38bb7a5127780f54fdf89ed9ededa4
```

beta `internal/relay/relay.go:700-727` 的 `detachBackend` 在同一把 `s.mu` 内删除
`allowed/slots/agents/regs`，把旧 agent 挂入 `s.detached`、置 `retiring=true` 与
`closed="backend-removed"`，解锁后记录 `BACKEND-REMOVED ... action=drain` 并调用
`retireAgent(ag)`；`retireAgent` 等 `mux.Stats().Streams == 0` 后才 `closeDetached`。
这覆盖了 2886565 的“摘牌不杀流”意图，且消除了源实现解锁后再挂 detached 的窗口。
beta 已有更完整回归 `TestBackendRemovedDrainsActiveTunnel`（含端口立即关闭、旧 mux
不提前关闭、part2 恰一次、drain 后回收、统计全零、同名恢复后再服务）。

把源测试原样贴到 beta 上运行，亦直接通过：

```
git show 2886565:internal/relay/relay_detach_stream_test.go > internal/relay/zz_source_detach_test.go
go test ./internal/relay -run '^TestDetachBackendDrainsInFlightStream$' -count=1 -v
--- PASS: TestDetachBackendDrainsInFlightStream (0.09s)
SOURCE_TEST_ON_BETA_RC=0
```

即源测试在 beta 没有可红空间；合入只会重复覆盖。

## 先失败验收（红 -> 绿）

### lane 自写多流测试（本次新增）

绿（beta `f9a0d1b`，连跑 10 次）：

```
go test ./internal/relay -run '^TestDetachBackendDrainsAllInFlightStreams$' -count=10
ok github.com/stickland1101/bridge/internal/relay 0.350s
MULTI_COUNT10_RC=0
```

红（`7d80b3e` worktree 只贴该测试，旧生产代码不动）：

```
BASELINE_MULTI_GO_RC=1
--- FAIL: TestDetachBackendDrainsAllInFlightStreams (0.09s)
    relay_detach_multi_stream_test.go:90: 第 1 条在途流应 drain 到自然结束并收到 "part2-tail"，实际剩余 ""
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:<port> class=tunnel-closed err=tunnel: closed
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:<port> class=tunnel-closed err=tunnel: closed
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:<port> class=tunnel-closed err=tunnel: closed
    DISCONNECT-CLASS name=agent kind=planned dead=false reason="planned: relay closed tunnel (backend-removed)"
FAIL
```

### 既有 beta 回归脚本

红（旧 main `7d80b3e` 只贴 beta 回归测试，旧生产代码不动）：

```
scripts/relay-stream-drop-root2-repro.sh --baseline 7d80b3e
# 底层 go test rc=1；脚本按预期失败模式判定 rc=0
--- FAIL: TestBackendRemovedDrainsActiveTunnel
    relay_backend_removed_drain_test.go:95: part2 应恰出现 1 次（0），剩余 ""
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:<port> class=tunnel-closed err=tunnel: closed
BASELINE_FAIL_CONFIRMED rev=7d80b3e (expected: 在途流被 tunnel-closed/backend-removed 切断)
REPRO_RED_SCRIPT_RC=0
```

绿（当前 beta `f9a0d1b`）：

```
scripts/relay-stream-drop-root2-repro.sh
--- PASS: TestBackendRemovedDrainsActiveTunnel (0.03s)
ACCEPTANCE_PASS ^TestBackendRemovedDrainsActiveTunnel$
REPRO_GREEN_SCRIPT_RC=0
```

相关包回归（含新增测试）：

```
go test ./internal/relay ./internal/tunnel -count=1
ok github.com/stickland1101/bridge/internal/relay   9.819s
ok github.com/stickland1101/bridge/internal/tunnel  7.334s
RELATED_TESTS_RC=0
```

## DROP 计数阈值（按代码语义）

- 正常 drain（隧道仍活、在途流自然结束）：**零新 DROP**。beta 回归与真进程冒烟均为 0。
- 若执行端在 drain 期间异常断开：`handleConn` 按受影响流逐条记一次
  `class=tunnel-closed`，每流只记一次，无重复；阈值上界 = 断开瞬间的在途流数。
  单流现网形态实测 `Total=1 / tunnel-closed=1 / 日志行=1`，即 `<=1` 汇总。
- 本环境无生产 4h/437 条原始日志，不能证明生产计数已下降；本修复只覆盖
  `backend-removed` 计划内 detach 路径，不覆盖 `remote-rst`/1006 等其他路径。

## 冒烟（真实进程/真实调用）

模块：`scripts/relay-stream-drop-root2-smoke.sh`（真编译并启动 `bridge relay` +
`bridge serve`，真实隧道注册、真实 TCP/HTTP；延迟响应在途时从 `backends.json`
删除后端，核对请求完整收尾、监听端口立即关闭、relay 无 `RELAY-STREAM-DROP`、
另一后端 health 不受影响）。

```
cd /work/.bridge-detach-integrate-20261219T235147Z-28433
bash scripts/relay-stream-drop-root2-smoke.sh
```

结果原文（已脱敏）：

```
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
SMOKE_SCRIPT_RC=0
```

## 新问题

无。（“beta 无 detach 代码”的输入前提与实测不符，属于前提偏差，不是新的产品缺陷；
6847 报告已在 beta 记录并纠正。）

## 推送

仅推 `fix/relay-detach-integrate-20261220` 到 origin，供 PR/合 beta 判定；未直接推
`main`/`beta`。远端头以 `git ls-remote origin refs/heads/fix/relay-detach-integrate-20261220`
自核为准。
