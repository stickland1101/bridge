# relay detachBackend 语义判定与验收（RELAY-DETACH-SEMANTIC-DONE）

- 分支：`fix/relay-detach-semantic-20261219`（基于实测 `origin/beta`，仅报告提交，**no-op**）
- Marker：`RELAY-DETACH-SEMANTIC-DONE`
- 基线：`origin/beta` @ `a0b3d4c0e29ee9743375ac705f71052037fa6f1f`（`git ls-remote origin refs/heads/beta` 实测）
- 待判定源：`fix/relay-detach-backend-stream-20261219` @ `28865652552a8a7a9d128b2aede4da7967abd740`（`relay: drain in-flight streams when hot-reload removes a backend`）
- 结论：**beta 当前实现已语义等价覆盖该修复**；不重复合入代码，仅记录等价证据、验收结果与删源尝试。
- 状态：已结算待 merge lane 合入 beta；未直接推 `main` / `beta`。

## Gate0 / 隔离

- `hostname` = `7e654dc8aafc`（非 `hcss-ecs-47d5`；12 位 hex 只作弱证据，另做正面核验）。
- `/work` 存在，`/work/bridge` 为 git 仓（`git rev-parse --is-inside-work-tree` = `true`）。
- `df -BG /work`：可用 `106G`（>=20G）。
- git 全局 rewrite / credential helper 已注入并经 `git config --get-regexp 'insteadOf|credential'` 核对：
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`（另含 `git@github.com:` / `cnb`）与 `credential.helper !cred-git-helper`。
- 通过 GitHub URL 经 broker rewrite 隔离 clone 至 `/work/bridge-relaydetach-sem2-20261219-040807-9881`（唯一后缀 `sem2-20261219-040807-9881`），未改动共享 `/work/bridge`；会话临时目录 `/tmp/relaydetach-sem2-20261219-040807-9881`。未直连 github.com、未读取/输出真实凭据。

## 祖先 / 独有提交 / diff 判定

`git ls-remote origin refs/heads/beta refs/heads/fix/relay-detach-backend-stream-20261219 refs/heads/fix/relay-detach-semantic-20261219` 实测：

```text
a0b3d4c0e29ee9743375ac705f71052037fa6f1f	refs/heads/beta
28865652552a8a7a9d128b2aede4da7967abd740	refs/heads/fix/relay-detach-backend-stream-20261219
```

（目标分支 `fix/relay-detach-semantic-20261219` 起支前远端不存在。）

- `git merge-base --is-ancestor 2886565 origin/beta` rc=1；源提交本身不是 beta 祖先。
- 源分支相对 beta 独有提交仅 1 个：`2886565 relay: drain in-flight streams when hot-reload removes a backend`；
  beta 相对源分支多 178 个提交；merge-base = `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`。
- beta 已含独立等价修复 `c1f934973af3acf212dfc98437d673e6382e8b1a`
  （`fix(relay): drain backend-removed tunnels instead of closing active streams`，经 merge `35d965a` 进入 beta）：
  `git merge-base --is-ancestor c1f9349 origin/beta` rc=0。
- `git diff --exit-code c1f9349 origin/beta -- internal/relay/relay.go internal/relay/relay_backend_removed_drain_test.go` rc=0。
- `git diff 2886565 c1f9349 -- internal/relay/relay.go` 仅差注释、helper `drainDetached` 内联及新增 `BACKEND-REMOVED` 日志，无状态转换/关闭时机差异。

## 语义等价逐点核对

1. **摘牌同时进入 drain**：beta `detachBackend` 在同一把 `s.mu` 锁内删除 `allowed`/`slots`/`agents`/`regs`；
   若存在旧 agent，则加入 `detached`、置 `ag.retiring=true`、若 `ag.closed==""` 置为 `"backend-removed"`，再释放锁。
   覆盖源 `drainDetached` 的全部状态转换，不存在“摘牌后直杀”窗口。
2. **可观测日志**：beta 额外输出
   `BACKEND-REMOVED name=... remote=... old_streams=N action=drain`，随后调用既有 `retireAgent(ag)`。
3. **retire 不杀在飞流**：`retireAgent` 在 `mux.Err()==nil` 时轮询等待 `mux.Stats().Streams == 0` 后才
   `closeDetached(ag, "replaced-drained")`；源提交未修改该函数，beta 语义一致。
4. **回归覆盖更强**：beta 含 `internal/relay/relay_backend_removed_drain_test.go:TestBackendRemovedDrainsActiveTunnel`，
   覆盖移除后监听端口关闭、旧 mux 不立即关闭、在途流完整收到 `part2`、`StreamDrops`/`StreamDropStats` 为零、
   日志无 `RELAY-STREAM-DROP`/`class=tunnel-closed`、流归零后旧隧道回收、同名后端恢复注册与新连接可用；
   等价覆盖源分支的 `relay_detach_stream_test.go`。

## 6368 rebase 待核

- `git ls-remote origin | grep -E '6368|detach-rebase|semantic'` 无任何匹配 ref。
- 既有的 `reports/relay-detach-rebase-beta-20261219.md`（equiv no-op 报告）已通过提交 `b1a5485` 在 beta 中
  （`git merge-base --is-ancestor b1a5485 origin/beta` rc=0）；远端无残留 rebase 分支可核或需 rebase。

## 删源尝试

已按“已在 beta 则报告证明 + 删源尝试”对远端源分支执行实际删除尝试：

```bash
git push origin --delete refs/heads/fix/relay-detach-backend-stream-20261219
```

结果原文（脱敏）：`error: RPC failed; HTTP 403 ... fatal: the remote end hung up unexpectedly`，`DELETE_RC=1`；
源分支仍在（`git ls-remote` 仍见 `2886565... refs/heads/fix/relay-detach-backend-stream-20261219`）。
此前 `--dry-run` 为 rc=0，但服务端实际删除返回 403，故保留源分支。

## 测试（真跑）

| 命令（隔离 clone 内） | 结果原文（节选/脱敏） |
|---|---|
| `go test ./internal/relay -run '^(TestBackendRemovedDrainsActiveTunnel\|TestLeaseRotationDrainsActiveTunnel\|TestReRegister.*)$' -count=1 -v` | `--- PASS: TestBackendRemovedDrainsActiveTunnel (0.04s)`；`ok github.com/stickland1101/bridge/internal/relay 0.054s`；`TARGET_RC=0` |
| `go test -race ./internal/relay ./internal/tunnel -count=1` | `ok github.com/stickland1101/bridge/internal/relay 5.799s`；`ok github.com/stickland1101/bridge/internal/tunnel 7.965s`；`RACE_RC=0` |
| `go vet ./internal/relay ./internal/tunnel` | 无输出；`VET_RC=0` |

## 冒烟（真二进制 / relay 关键路径）

- 模块：`internal/relay` 后端动态移除 drain 路径 + `cmd/bridge` 真二进制 `bridge relay` / `bridge serve`。
- 使用隔离 clone 内仓库脚本 `scripts/relay-stream-drop-root2-smoke.sh`，仅将会话临时目录固定到
  `/tmp/relaydetach-sem2-20261219-040807-9881/smoke.XXXXXX`、`ROOT` 指向隔离 clone；脚本真实编译 `bridge`，
  启动真实 `bridge relay -backends-file ... -policy-refresh 100ms` 与真实 `bridge serve` 反向注册，调用真实
  TCP/HTTP `/v1/health`；再用真实隧道协议挂延迟执行端，在 `/stream` 已返回 `part1-` 的在途状态下重写
  `backends.json` 删除 `agent` 触发真实 detach，核对旧流完整收尾、监听端口关闭、日志零 `RELAY-STREAM-DROP`、
  另一真实后端仍健康。
- 命令：

```bash
ISO=/work/bridge-relaydetach-sem2-20261219-040807-9881
TMPD=/tmp/relaydetach-sem2-20261219-040807-9881
sed -e "s|^ROOT=.*|ROOT=$ISO|" \
    -e "s|^TMP=\$(mktemp -d /tmp/lane-keeper0048-root2-smoke\.XXXXXX)|TMP=\$(mktemp -d $TMPD/smoke.XXXXXX)|" \
    "$ISO/scripts/relay-stream-drop-root2-smoke.sh" > "$TMPD/smoke.sh"
bash "$TMPD/smoke.sh"
```

- 结果原文（脱敏，脚本内 token 为假值，未记录真实凭据；rc=0）：

```text
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
SMOKE_RC=0
```

## 新问题

无。

`RELAY-DETACH-SEMANTIC-DONE`
