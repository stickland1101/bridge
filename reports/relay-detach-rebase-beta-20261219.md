# relay detach 语义 rebase 到 beta（RELAY-DETACH-REBASE-BETA-DONE）

- 分支：`fix/relay-detach-rebase-beta-20261219`（仅报告提交，**no-op**）
- Marker：`RELAY-DETACH-REBASE-BETA-DONE`
- 基线：`origin/beta` @ `97257ca92aefd5ba6f30f7d2eb6b2bc911c87c3f`（起支前 `git ls-remote` 实测）
- 语义来源：`fix/relay-detach-backend-stream-20261219` @ `28865652552a8a7a9d128b2aede4da7967abd740`（`fix(relay): drain in-flight streams when hot-reload removes a backend`）
- 结论：**beta 当前逻辑已语义等价实现 detachBackend drain，本次不重复合入代码，仅记录等价证据；保留 beta 现有实现与新增审计日志/测试。**

## Gate0 / 隔离

- 宿主：`hostname` = `aa52c79dba52`（12 位 hex，仅作弱证据，不单独证明沙箱）；当前用户/工作目录隔离 clone，未改动共享 `/work/bridge`。
- `/work` 存在，`/work/bridge` 是 git 仓；`remote.origin.url` =
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- `git config --get-regexp 'insteadOf|url\.'` 已存在 broker rewrite：
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/` 与 `git@github.com:`（另含 `cnb`）。
- 磁盘 `df -h /work` 可用 `107G`（>=20G）。
- 以 broker remote 隔离 clone 至 `/work/bridge-relaydetach-0648`（唯一后缀 `0648`），非同共享 checkout；会话临时目录
  `/tmp/relaydetach-0648`。未直连 github.com、未输出/记录凭据。
- 仅本地创建并推送 `fix/relay-detach-rebase-beta-20261219`，不推 `main`/`beta`，未删除分支。

## 语义等价判定（逐处）

来源修复 `2886565` 相对 main 基线 `7d80b3e` 的唯一生产代码改动：`internal/relay/relay.go` 的 `detachBackend` 原先在摘除
`allowed/slots/agents/regs` 后调用 `s.closeDetached(ag, "backend-removed")` 直接关隧道；修复改为调用新增 helper
`drainDetached(ag, "backend-removed")`，在锁内标记 `detached[ag]`、`ag.retiring=true`、`ag.closed="backend-removed"`，
然后调用既有 `retireAgent(ag)`，仅在 `mux.Stats().Streams == 0` 后才关闭 mux。

对 beta 当前实现的逐处核对：

1. **来源提交已在 beta 被独立等价修复吸收**：beta 包含 `c1f934973af3acf212dfc98437d673e6382e8b1a`
   （`fix(relay): drain backend-removed tunnels instead of closing active streams`），经 merge `35d965a` 合入；
   `git merge-base --is-ancestor c1f9349 origin/beta` rc=0。来源 `2886565` 本身不是 beta 祖先。
2. **detachBackend 行为逐点等价**：beta `internal/relay/relay.go` 的 `detachBackend` 在 `s.mu` 下删除
   `allowed`/`slots`/`agents`/`regs`；若存在旧 agent，则把 `ag` 加入 `detached`、置 `ag.retiring=true`、预置
   `ag.closed="backend-removed"`，释放锁后记录
   `BACKEND-REMOVED name=... remote=... old_streams=N action=drain`，再调用 `s.retireAgent(ag)`。
   这覆盖来源 `drainDetached` 的全部状态转换，且在同一把锁内完成摘牌与标记，没有“摘牌后直杀”窗口。
3. **retireAgent 不直杀在飞流**：来源与 beta 共用同一 `retireAgent` 语义（来源提交未改该函数；beta 的
   `retireAgent` 注释与实现均保持 `Streams > 0` 时继续等待轮询，`Streams == 0` 才 `closeDetached(..., "replaced-drained")`，
   mux 已死时仅回收）。因此后端移除路径不会把在途流复位为 `tunnel-closed`。
4. **beta 保留并增强的新逻辑**：beta 相对来源多出 `BACKEND-REMOVED ... old_streams=N action=drain` 可观测日志，
   并已有回归 `internal/relay/relay_backend_removed_drain_test.go:TestBackendRemovedDrainsActiveTunnel`，断言
   删除后端口关闭、`oldMux` 未立即关闭、在途流完整收到 `part2`、`StreamDrops`/`StreamDropStats`/日志零
   `RELAY-STREAM-DROP`/`class=tunnel-closed`、排空后旧隧道自动回收、同名后端恢复可重新注册。
5. **内容 diff 对照**：`git diff c1f9349 origin/beta -- internal/relay/relay.go internal/relay/relay_backend_removed_drain_test.go`
   为空（rc=0）；`git diff 2886565 c1f9349 -- internal/relay/relay.go` 仅差注释、helper 内联与新增 `BACKEND-REMOVED`
   日志，无关闭时机/状态转换差异。

因判为等价 no-op，按任务规则不执行“不等价才需要”的语义 rebase 与先失败改码；不向 beta 重复 cherry-pick 来源提交，
避免重复代码/测试与覆盖 beta 现有实现。

## 相关测试（真跑）

| 命令 | 结果原文（节选/脱敏） |
|---|---|
| `go test ./internal/relay -run '^TestBackendRemovedDrainsActiveTunnel$' -count=1 -v` | `--- PASS: TestBackendRemovedDrainsActiveTunnel (0.02s)`；`ok github.com/stickland1101/bridge/internal/relay 0.029s`（rc=0） |
| `go test -race ./internal/relay ./internal/tunnel -count=1` | `ok github.com/stickland1101/bridge/internal/relay 5.516s`；`ok github.com/stickland1101/bridge/internal/tunnel 6.886s`（rc=0） |
| `go vet ./internal/relay ./internal/tunnel` | 无输出，`VET_RC=0` |

## 冒烟（真二进制 relay/detach 真调用）

- 模块：`internal/relay` 后端动态移除 drain 路径 + `cmd/bridge` 真二进制 `bridge relay` / `bridge serve`。
- 使用仓库脚本 `scripts/relay-stream-drop-root2-smoke.sh`（内容不变，仅将会话临时目录固定到
  `/tmp/relaydetach-0648`、`ROOT` 指向隔离 clone，以遵守会话专属 `/tmp` 子目录）。该脚本实际编译 `bridge`，
  启动真实 `bridge relay -backends-file ... -policy-refresh 100ms` 与真实 `bridge serve` 反向注册，通过真实
  TCP/HTTP 调用 `/v1/health`；再用真实隧道协议挂延迟执行端，在 `/stream` 已返回 `part1-` 的在途状态下原子重写
  `backends.json` 删除 `agent` 后端触发真实 detach，核对旧流完整收尾、监听端口关闭、日志零 `RELAY-STREAM-DROP`、
  另一真实后端仍健康。
- 确切命令：
  ```bash
  mkdir -p /tmp/relaydetach-0648
  sed -e 's|^ROOT=.*|ROOT=/work/bridge-relaydetach-0648|' \
      -e 's|^TMP=$(mktemp -d /tmp/lane-keeper0048-root2-smoke\.XXXXXX)|TMP=$(mktemp -d /tmp/relaydetach-0648/smoke.XXXXXX)|' \
      /work/bridge-relaydetach-0648/scripts/relay-stream-drop-root2-smoke.sh > /tmp/relaydetach-0648/smoke.sh
  bash /tmp/relaydetach-0648/smoke.sh
  ```
- 结果原文（脱敏，测试 token 为脚本内假值，未记录真实凭据；脚本 rc=0）：
  ```text
  REAL_HEALTH_OK name=health proto=2
  INFLIGHT_STREAM_COMPLETED bytes=137
  REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
  SMOKE_RC=0
  ```

## 新问题

无。

`RELAY-DETACH-REBASE-BETA-DONE`
