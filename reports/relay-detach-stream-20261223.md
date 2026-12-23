# relay detachBackend drain 回归与逃生开关（20261223）

状态：DONE（已结算待合）
标记：`RELAY-DETACH-STREAM-DONE`

## 结论与根因

- 基线 `fd61be5696e6f4f74dec5a1c40e883033b999888`（`origin/main`，Merge PR #65 from beta）
  已包含 `detachBackend` 的 drain 修复：后端从热加载真相源移除时先关闭监听端口、摘牌，
  把旧 agent 挂入 `detached`，等 `mux.Stats().Streams == 0` 后才关闭旧隧道。
- 历史根因（`c1f93497^` 可复现）：旧 `detachBackend` 直接调用
  `closeDetached(ag, "backend-removed")`，把整条隧道立即关闭，在途流全部变成
  `tunnel-closed`（`RELAY-STREAM-DROP`）。
- 本 lane 在既有 drain 修复上补齐运维**逃生开关**：默认仍 drain；设置
  `BRIDGE_RELAY_DETACH_DRAIN=0`（或 `-relay-detach-drain=false`）可恢复旧的立即关闭
  行为，且日志明确标 `action=close escape=true`，在途流仍按既有分类
  `class=tunnel-closed` 记 `RELAY-STREAM-DROP`，不会与默认 drain 混淆。
- 代码改动：
  - `internal/relay/relay.go:100-104`：`Config.DetachDrain *bool`（nil 读环境变量）。
  - `internal/relay/relay.go:406-408`：`Server.detachDrain` 解析结果。
  - `internal/relay/relay.go:1429-1434`：`New` 解析 Config/环境变量，默认 `true`。
  - `internal/relay/relay.go:802-815`：`detachBackend` 按开关走 drain 或逃生立即关；
    逃生分支日志 `BACKEND-REMOVED ... action=close escape=true`。
  - `internal/relay/relay.go:2265`：`envBool`（空/非法值回落默认值，与 `cmd/bridge` 同口径）。
  - `cmd/bridge/relay.go:75,150`：新增 `-relay-detach-drain` 并传入 `relay.Config.DetachDrain`。
  - `cmd/bridge/flags.go:13`：`normalizeBoolFlags` 支持 `-relay-detach-drain false` 写法。
  - 新增失败夹具/回归：`internal/relay/relay_detach_drain_escape_test.go`、
    `cmd/bridge/relay_detach_flag_test.go`。
  - 新增真进程逃生开关冒烟脚本：`scripts/relay-detach-drain-escape-smoke.sh`。

## 逃生开关说明

- 环境变量：`BRIDGE_RELAY_DETACH_DRAIN`
  - 默认/空/非法值：`true`（保持 drain）。
  - `0`/`false`（`strconv.ParseBool` 可识别值）：逃生模式，后端移除立即关闭旧隧道。
- CLI：`bridge relay -relay-detach-drain=false`（也支持空格写法
  `-relay-detach-drain false`；默认取环境变量）。
- 配置：`relay.Config.DetachDrain *bool`；显式值优先于环境变量。
- 作用范围：仅 `detachBackend`（热加载真相源删除后端）；不改同名顶替/租约轮换的
  drain 语义，也不影响 `/v1/health` 等其他后端。
- 行为对照：
  - 默认 drain：日志 `BACKEND-REMOVED name=<n> remote=<r> old_streams=<k> action=drain`，
    `retireAgent` 等流归零后关闭，在途流正常完成，不产生 `RELAY-STREAM-DROP`。
  - 逃生立即关：日志 `BACKEND-REMOVED name=<n> remote=<r> old_streams=<k> action=close escape=true`，
    立即 `closeDetached(ag, "backend-removed")`；在途流被切断并记
    `RELAY-STREAM-DROP ... class=tunnel-closed`。

## 失败夹具（先红后绿）

1. 旧代码直杀在途流（基线前像 `c1f93497^`）真跑既有回归夹具，确认会失败：

```bash
cd /work/bridge-relaydetach-20261223-11245-1797961309
bash scripts/relay-stream-drop-root2-repro.sh --baseline c1f93497^
```

```text
--- FAIL: TestBackendRemovedDrainsActiveTunnel (0.01s)
    relay_backend_removed_drain_test.go:95: part2 应恰出现 1 次（0），剩余 ""
...
    DISCONNECT-CLASS name=agent kind=planned dead=false reason="planned: relay closed tunnel (backend-removed)"
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:<redacted> class=tunnel-closed err=tunnel: closed
BASELINE_FAIL_CONFIRMED rev=c1f93497^ (expected: 在途流被 tunnel-closed/backend-removed 切断)
BASELINE_RC=0
```

说明：复现脚本把“预期失败”折算为 rc=0；内部 Go 测试实际为 FAIL，日志可见旧实现
直接关闭隧道并把在途流打成 `tunnel-closed`。

2. 新逃生开关夹具在实现前先写并真跑，确认失败：

```bash
go test ./internal/relay -run '^TestDetachBackendEscapeHatchClosesInflight$' -count=1 -v
```

```text
--- FAIL: TestDetachBackendEscapeHatchClosesInflight (2.01s)
    relay_detach_drain_escape_test.go:87: BRIDGE_RELAY_DETACH_DRAIN=0 应立即关闭旧隧道，实际仍在 drain
...
        BACKEND-REMOVED name=agent remote=127.0.0.1:<redacted> old_streams=1 action=drain
FAIL
RED_RC=1
```

3. 实现后同一夹具转绿，并覆盖默认 drain / 配置解析：

```bash
go test ./internal/relay -run '^(TestDetachBackendEscapeHatchClosesInflight|TestDetachDrainConfigResolution|TestBackendRemovedDrainsActiveTunnel|TestDetachBackendDrainsAllInFlightStreams)$' -count=1 -v
```

```text
--- PASS: TestBackendRemovedDrainsActiveTunnel (0.02s)
--- PASS: TestDetachBackendEscapeHatchClosesInflight (0.00s)
--- PASS: TestDetachDrainConfigResolution (0.00s)
--- PASS: TestDetachBackendDrainsAllInFlightStreams (0.01s)
PASS
ok  github.com/stickland1101/bridge/internal/relay 0.042s
TARGETED_RC=0
```

## PASS_TO_PASS / 整树检查

```bash
go test ./internal/relay ./internal/tunnel -count=1
go test ./cmd/bridge -run '^(TestNormalizeBoolFlags|TestServeArgsParseBoolWithSpace|TestNormalizeRelayDetachDrainFlag)$' -count=1 -v
go build ./...
go vet ./...
```

```text
ok  github.com/stickland1101/bridge/internal/relay 3.878s
ok  github.com/stickland1101/bridge/internal/tunnel 5.275s
RELAY_TUNNEL_RC=0

--- PASS: TestNormalizeRelayDetachDrainFlag (0.00s)
--- PASS: TestNormalizeBoolFlags (0.00s)
--- PASS: TestServeArgsParseBoolWithSpace (0.00s)
PASS
ok  github.com/stickland1101/bridge/cmd/bridge 0.027s
CMDFLAGS_RC=0

BUILD_RC=0
VET_RC=0
```

## Gate0 / 隔离环境

- 正向核验：`/work` 存在；`/work/bridge` 为 git 仓（`origin` 经 insteadOf/broker rewrite
  指向 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`）；
  `df -BG /work` 可用 `106G`（>=20G）；`hostname=7cc121d05c8e`。
- 隔离 clone：`/work/bridge-relaydetach-20261223-11245-1797961309`，分支
  `fix/relay-detach-stream-20261223`，基线 `fd61be56`（`origin/main`）。
- 会话专属临时目录：`/tmp/relaydetach-20261223-11245-1797961309`。
- 仅推分支 `fix/relay-detach-stream-20261223`；未推 `main`/`beta`，未删任何分支，未 force；
  未记录凭据。

## 登记面清单（逐项）

1. **registry**：无。未新增/修改服务注册表、relay 成员注册 schema 或持久化登记项；
   `allowed/agents/detached` 仍为进程内既有状态。
2. **env**：有新增。新增 `BRIDGE_RELAY_DETACH_DRAIN`（默认 `true`，`0/false` 为逃生立即关）
   及对应 CLI `-relay-detach-drain`；已接入 `cmd/bridge` 与 `relay.Config.DetachDrain`。
   既有 `BRIDGE_RELAY_COPY_BUFFER` / `BRIDGE_RELAY_WS_BUFFER` / `BRIDGE_RELAY_MAX_CONNS`
   未改默认值。
3. **双写**：无。未改状态文件/DB 双写路径，未改 `relayctl`/status 写入。
4. **schema**：无。未改 JSON/DB/API/schema；`/v1/stats` 等接口不变。既有
   `BACKEND-REMOVED` 日志行新增逃生分支 `action=close escape=true`，默认 drain 行
   `action=drain` 原样保留；`RELAY-STREAM-DROP` 沿用既有 `class=tunnel-closed` 分类。
5. **冲突面**：修改 `internal/relay/relay.go`、`cmd/bridge/relay.go`、`cmd/bridge/flags.go`；
   新增两份测试、一份逃生冒烟脚本与本报告。改动局限在 `detachBackend` 配置/分支与
   启动参数接线，不触碰同名顶替/租约轮换的 drain 实现；既有 relay/tunnel/cmd 测试全绿。

## 冒烟（模块 + 命令 + rc）

### A. 默认 drain（真实二进制 + 合成后端）

- 模块：`internal/relay` 动态后端移除 drain 路径 + `cmd/bridge` 真二进制
  `bridge relay` / `bridge serve`（真实编译、真实隧道注册、真实 TCP/HTTP；延迟响应
  在途时重写 `backends.json` 删除后端，核对在途请求完整收尾、后端端口立即关闭、
  relay 日志零 `RELAY-STREAM-DROP`、另一后端 `/v1/health` 正常）。
- 命令：

```bash
ISO=/work/bridge-relaydetach-20261223-11245-1797961309
TMPD=/tmp/relaydetach-20261223-11245-1797961309
sed -e "s|^ROOT=.*|ROOT=$ISO|" \
    -e "s|^TMP=\$(mktemp -d /tmp/lane-keeper0048-root2-smoke\.XXXXXX)|TMP=\$(mktemp -d $TMPD/smoke.XXXXXX)|" \
    "$ISO/scripts/relay-stream-drop-root2-smoke.sh" > "$TMPD/smoke.sh"
# 在副本末尾追加打印脱敏关键日志（不改变断言），然后：
bash "$TMPD/smoke.sh"
```

- 结果原文（脱敏）：

```text
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
2026/12/22 17:53:49 BACKEND-REMOVED name=agent remote=<redacted> old_streams=1 action=drain
2026/12/22 17:53:50 REGISTER-RETIRE name=agent old_remote=127.0.0.1:40420 streams=0（旧隧道已排空，关闭）
STREAM_DROP_COUNT=0
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
SMOKE_RC=0
```

- rc：`0`。

### B. 逃生开关立即关（真实二进制 + 合成后端）

- 模块：`internal/relay` `detachBackend` 逃生分支 + `cmd/bridge` 真二进制
  `BRIDGE_RELAY_DETACH_DRAIN=0 bridge relay`（真实编译、真实隧道、真实 TCP/HTTP；
  删除动态后端时不等在途响应，立即关闭旧隧道并切断流，核对日志
  `action=close escape=true`、`RELAY-STREAM-DROP ... class=tunnel-closed`、端口关闭、
  另一后端 `/v1/health` 正常）。
- 命令：

```bash
ISO=/work/bridge-relaydetach-20261223-11245-1797961309
TMPD=/tmp/relaydetach-20261223-11245-1797961309
RELAY_SMOKE_TMPDIR="$TMPD" bash "$ISO/scripts/relay-detach-drain-escape-smoke.sh"
```

- 结果原文（脱敏）：

```text
REAL_HEALTH_OK
INFLIGHT_STREAM_CUT bytes=127 no_part2=1
2026/12/22 17:54:20 BACKEND-REMOVED name=agent remote=<redacted> old_streams=1 action=close escape=true
2026/12/22 17:54:20 RELAY-STREAM-DROP backend=agent remote=<redacted> class=tunnel-closed err=tunnel: closed
REAL_RELAY_ESCAPE_CLOSE_OK action=close escape=true class=tunnel-closed backend_port_closed health_unaffected
ESCAPE_SMOKE_RC=0
```

- rc：`0`。

## 推送

仅推分支 `fix/relay-detach-stream-20261223` 到 origin，供 PR/合 beta 判定；未推
`main`/`beta`，未删分支，未 force。远端头以
`git ls-remote origin refs/heads/fix/relay-detach-stream-20261223` 自核为准。

## 新问题

无。基线 `origin/main` 已含 drain 修复，属既有状态确认，不是新的产品缺陷；本 lane 未发现
需要 lane_notify blocked 的新问题。

`RELAY-DETACH-STREAM-DONE`
