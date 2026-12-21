# relay detachBackend 语义判定与合并（RELAY-DETACH-SEMANTIC-MERGE-DONE）

- 分支：`fix/relay-detach-semantic-merge-20261219`（基于实测 `origin/beta`；仅报告提交）
- Marker：`RELAY-DETACH-SEMANTIC-MERGE-DONE`
- 目标：对 `fix/relay-detach-backend-stream-20261219` @ `2886565`（lane 6359）与
  `fix/relay-detach-semantic-20261219` @ `f00aee2`（lane 6368/6469 语义判定报告）做独立判定；
  结合 merge AX 已记录的冲突跳过，按“等价则择优、不重复合码；先失败验收转绿 + PASS_TO_PASS；不直推 main”
  结算。判定：**PASS（语义等价，择优保留 beta 现有实现；不合入冲突源码，不重复合入已祖先报告）**。
- 基线：`origin/beta` @ `b81e69d6c38cf38ce187c5fbec00e981e6e879f1`（`git ls-remote` 实测）

## Gate0 与隔离环境

| 检查 | 结果 |
|---|---|
| hostname | `2b0a50d903aa`（非 `hcss-ecs-47d5`；12 位 hex 仅作弱证据，不单独证明沙箱） |
| `/work` / 目标仓 | `/work` 存在；`/work/bridge` 为 git checkout；另做隔离 clone，不改共享 checkout |
| git rewrite / credential | `git config --list --show-origin` 见 `credential.helper=!cred-git-helper`；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:`（另含 `cnb`） |
| 磁盘 | `df -BG /work` -> overlay 108G，Avail `105G` ≥ 20G |
| 隔离目录 | `/work/bridge-semmerge-20261219-20261219-055637-24917`（唯一后缀，独立 clone） |
| 会话专属 /tmp | `/tmp/lane-relaydetach-semmerge-20261219-055637-24917` |

Clone 配方：从 broker rewrite 的 GitHub URL 执行 `git clone https://github.com/stickland1101/bridge.git <隔离目录>`，
落到 broker `code.stickland.top`；未直连匿名 GitHub、未输出/记录真实凭据。

## 候选与语义判定

- `fix/relay-detach-backend-stream-20261219` @ `28865652552a8a7a9d128b2aede4da7967abd740`：
  远端存在；`git merge-base --is-ancestor 2886565 origin/beta` rc=1；相对 beta 独有 1 个提交
  `2886565 relay: drain in-flight streams when hot-reload removes a backend`；merge-base=`7d80b3e`。
- `fix/relay-detach-semantic-20261219` @ `f00aee2fa4277dea2581c7a2a1034608a7460df6`：
  远端 ref 当前不存在；commit 对象已在 beta 历史，`git merge-base --is-ancestor f00aee2 origin/beta` rc=0，
  经 `adea86b merge(beta): batch BN fix/relay-detach-semantic-20261219` 进入 beta，属已祖先 no-op。
  其报告含完整等价证据与真二进制冒烟节（`reports/relay-detach-semantic-20261219.md` 的「冒烟」节）。
- merge AX 冲突跳过记录：`reports/merge-bridge-batch-ax-20261219.md` 记载 `2886565` 在 beta 上
  `git merge-tree --write-tree` rc=1，冲突仅在 `internal/relay/relay.go`，当时按冲突跳过未强解。
  本 lane fresh 预判复验：`git merge-tree --write-tree origin/beta 2886565` rc=1，
  `CONFLICT (content): Merge conflict in internal/relay/relay.go`，一致。
- beta 已含独立等价修复 `c1f934973af3acf212dfc98437d673e6382e8b1a`
  （`fix(relay): drain backend-removed tunnels instead of closing active streams`）：
  `git merge-base --is-ancestor c1f9349 origin/beta` rc=0；
  `git diff --exit-code c1f9349 origin/beta -- internal/relay/relay.go internal/relay/relay_backend_removed_drain_test.go` rc=0。
- 择优结论：**保留 beta 现有实现**。两者都将 `detachBackend` 从 `closeDetached("backend-removed")`
  改为登记 `detached` + `retiring=true` + `closed="backend-removed"` 后 `retireAgent`，等在途流归零再回收；
  beta 实现把摘牌与标记放在同一把 `s.mu` 内，消除源实现解锁后再 `drainDetached` 的窗口，并额外记录
  `BACKEND-REMOVED ... old_streams=N action=drain`；回归
  `TestBackendRemovedDrainsActiveTunnel` 更强（含旧 mux 未提前关闭、监听端口立即关闭、排空后自动回收、
  同名后端恢复重注册与 `/ping` 可用）。源提交 `2886565` 不重复合入（冲突源不强解）。

## FAIL_TO_PASS（先失败，后转绿）

现网热加载形态 fixture：后端从 `BackendsSource` 动态移除并 `SyncBackends`，已有 `/stream` 请求在飞，
断言旧流完整收到 `part2`、不出现 `tunnel-closed`/`RELAY-STREAM-DROP`，随后旧隧道排空回收。使用隔离 clone
内 `scripts/relay-stream-drop-root2-repro.sh` 的基线模式（仅将临时 worktree 根改到本 lane 会话 `/tmp`）。

| 用例 | 命令 | 结果 |
|---|---|---|
| 修前基线 `3e87197`（`c1f9349^`，保留旧 `closeDetached("backend-removed")`）贴入同一回归测试 | `bash $TMPD/repro.sh --baseline 3e8719767f8272d539b041a4833aba5bfd3d2161` | rc=0（预期确认失败）；`--- FAIL: TestBackendRemovedDrainsActiveTunnel`；`part2 应恰出现 1 次（0），剩余 ""`；日志 `DISCONNECT-CLASS ... planned: relay closed tunnel (backend-removed)`、`RELAY-STREAM-DROP ... class=tunnel-closed err=tunnel: closed`；`BASELINE_FAIL_CONFIRMED` |
| 修后当前树 `origin/beta@b81e69d` | `go test ./internal/relay -run '^TestBackendRemovedDrainsActiveTunnel$' -count=1 -v` | rc=0；`--- PASS: TestBackendRemovedDrainsActiveTunnel (0.02s)`；`ok github.com/stickland1101/bridge/internal/relay 0.024s` |
| 源实现 `2886565` 等价复核（隔离 worktree，同时跑源测试与 beta 强化测试） | `go test ./internal/relay -run '^(TestDetachBackendDrainsInFlightStream\|TestBackendRemovedDrainsActiveTunnel)$' -count=1 -v` | rc=0；两测试均 PASS；`ok github.com/stickland1101/bridge/internal/relay 0.028s` |

失败原文（基线脱敏节选，脚本内 token 为假值，无真实凭据）：

```text
    relay_backend_removed_drain_test.go:95: part2 应恰出现 1 次（0），剩余 ""
        DISCONNECT name=agent remote=127.0.0.1:42754 uptime=0s streams=1 ... reason="planned: relay closed tunnel (backend-removed)"
        RELAY-STREAM-DROP backend=agent remote=127.0.0.1:47410 class=tunnel-closed err=tunnel: closed
--- FAIL: TestBackendRemovedDrainsActiveTunnel (0.01s)
BASELINE_FAIL_CONFIRMED rev=3e8719767f8272d539b041a4833aba5bfd3d2161
```

## PASS_TO_PASS（relay 既有测试，真跑）

| 用例/范围 | 命令 | 结果 |
|---|---|---|
| `internal/relay` 全量既有测试 | `go test ./internal/relay -count=1 -timeout 10m` | rc=0；`ok github.com/stickland1101/bridge/internal/relay 3.010s` |
| 相关 race 回归 | `go test -race ./internal/relay ./internal/tunnel -count=1 -timeout 10m` | rc=0；`ok .../internal/relay 5.617s`；`ok .../internal/tunnel 6.904s` |

## 冒烟（真二进制 / 热加载删除后端 / 真调用）

- 模块：`internal/relay` 的 `SyncBackends -> detachBackend -> retireAgent` drain 路径 +
  `cmd/bridge` 真二进制 `bridge relay` / `bridge serve`。使用隔离 clone 内
  `scripts/relay-stream-drop-root2-smoke.sh`（仅将 `ROOT` 指向隔离 clone、临时目录固定到本 lane 会话 `/tmp`）：
  真实编译并启动 `bridge relay -backends-file ... -policy-refresh 100ms` 与真实 `bridge serve` 反向注册，
  真实 TCP/HTTP 调 `/v1/health`；真实隧道协议挂延迟执行端，在 `/stream` 已返回 `part1-` 的在途状态下原子重写
  `backends.json` 删除 `agent` 后端触发真实 detach，核对在途流完整收尾、端口立即关闭、日志零
  `RELAY-STREAM-DROP`、旧隧道排空回收且另一真实后端健康。
- 确切命令：

```bash
ISO=/work/bridge-semmerge-20261219-20261219-055637-24917
TMPD=/tmp/lane-relaydetach-semmerge-20261219-055637-24917
sed -e "s|^ROOT=.*|ROOT=$ISO|" \
    -e "s|mktemp -d /tmp/lane-keeper0048-root2-smoke\.XXXXXX|mktemp -d $TMPD/smoke.XXXXXX|" \
    "$ISO/scripts/relay-stream-drop-root2-smoke.sh" > "$TMPD/smoke.sh"
bash "$TMPD/smoke.sh"
```

- 结果原文（脱敏，脚本内 token 为假值，未记录真实凭据）：

```text
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
SMOKE_RC=0
```

## 合前核验与合入

- 合前 `git ls-remote origin`：`beta=b81e69d6c38cf38ce187c5fbec00e981e6e879f1`；
  `fix/relay-detach-backend-stream-20261219=28865652552a8a7a9d128b2aede4da7967abd740`；
  `fix/relay-detach-semantic-20261219` 不存在；本 lane 分支推送前远端不存在。
- 祖先/独有/冲突/冒烟节查收：`2886565` 非 beta 祖先（独有 1 提交），merge-tree rc=1 冲突
  `internal/relay/relay.go`，且该源支无报告/冒烟节文件 → 按冲突跳过，不强解、不合冲突源码；
  `f00aee2` 已是 beta 祖先（独有 0），其报告含冒烟节，按已祖先 no-op；
  当前 beta `c1f9349` 代码/回归与判定等价且实现更优（见上）。
- 本 lane 只提交本报告，按正常合入 `beta` 单次 push；未直推 `main`，未 force。
- 合后目标头与源支删除尝试结果见本 lane 结算回执（删除源支若服务端返回 403 将如实列出）。

## 新问题

无。（已知冲突与等价重复源于 merge AX 已报告项及前序等价报告；未发现新的产品缺陷。）
