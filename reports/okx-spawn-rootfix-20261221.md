# OKX spawn rootfix 验收与结算（checkout provisioning / probe fatal 换后端）

- Lane: `fix/okx-spawn-rootfix-20261221`
- Marker: `OKX-SPAWN-ROOTFIX-DONE`
- 隔离目录: `/work/bridge-okxspawn-0218`
- 基线: `origin/beta` = `f0cc59a8c6777d09b1623f5de038b31f46e47147`（原 fail-first 基线为 `554b1f5d`）
- 验收提交: `da14e311`
- 代码修复: 已在基线内的并发 lane `fix/okx-spawn-rootfix2-20261221` 提交
  `c5b626d6`（merge `fffa30c6`），本分支不重复改生产代码；本分支补齐独立
  fail-first 验收（含新 lane external + transcript 增长 + clone/push）与结算报告。

## 根因与落地

7219 结论指出的根因链路在本分支基线复现：

1. `checkout` 对缺失/损坏工作区确认失败时，显式单后端路径只隔离当前候选，
   没有从完整候选池补选，最终以 `all_backends_unavailable` 终局，外部会话
   从未建立（cancelled / 无 external）。
2. 本地同步源缺失/非权威时旧逻辑 `allow_skip` 静默放行，可能继续落到已证实
   损坏的 checkout。
3. `agent_probe_failed` 作为确定性失败没有进入换端路径，显式单后端直接 fatal。

`c5b626d6` 已落地修复：复用 spawn breaker 对 `checkout_not_ready` /
`agent_probe_failed` 确定性失败短路并从完整池重选；删除损坏 checkout 的
`allow_skip` 放行；仅 UNKNOWN origin/probe 仍放行由真实 clone 门兜底；补齐
`CheckoutProbe.ProbeIndeterminate` 避免探测 Exec 失败被误判为确认损坏。

## 先失败验收（现网 FAIL）

基线 `554b1f5d`（隔离目录 `/work/bridge-okxspawn-0218`）运行同一验收脚本
`scripts/acceptance-okx-spawn-rootfix-20261221.sh`：

```
repo=... head=554b1f5d1347518a547a88dc6674b6a2831f76dc branch=fix/okx-spawn-rootfix-20261221
=== RESULT f2p_missing_checkout_failover FAIL rc=1 ===
=== RESULT f2p_probe_fatal_failover FAIL rc=1 ===
=== RESULT p2p_new_lane_spawn_external_growth FAIL rc=1 ===
=== RESULT p2p_checkout_invariants PASS ===
=== RESULT smoke_binary_spawn_failover FAIL rc=1 ===
=== RESULT p2p_git_clone_push PASS ===
=== SUMMARY pass=2 fail=4 ===
RC=1
```

失败原文节选：

```
[dispatch-decision] ... stage=checkout outcome=quarantine error_code=checkout_not_ready backend=okx ... reason=工作区目录不存在
[dispatch-decision] ... stage=checkout outcome=next error_code=checkout_not_ready backend=okx ...
[dispatch-decision] ... stage=spawn outcome=fail error_code=all_backends_unavailable ...
--- FAIL: TestAcceptanceOkxRootfixMissingCheckoutFailover

[dispatch-decision] ... stage=spawn outcome=fatal error_code=agent_probe_failed backend=okx step=功能探针失败 err=探针 [--list-models] 退出码 1: probe failed
--- FAIL: TestAcceptanceOkxRootfixProbeFatalFailover

--- FAIL: TestSmokeRealBinaryOkxRootfixCheckoutFailover
```

说明：会话迁移（旧租约传输中断）使旧宿主上的未跟踪验收文件丢失；在新宿主
重新落盘时修正了两处 fixture 自身缺陷（P2P 健康路径读错了后端 home；probe
用例改为在临时脚本路径注册测试专用非空 Probe 驱动，避免依赖不存在的
`/work/commandcode` 及改动已签名 `/v1/session` query），未放宽任何断言或
验收标准。

## 转绿验收（当前 beta 基线）

命令：

```
$ cd /work/bridge-okxspawn-0218
$ ./scripts/acceptance-okx-spawn-rootfix-20261221.sh /work/bridge-okxspawn-0218
```

结果：

```
repo=/work/bridge-okxspawn-0218 head=f0cc59a8c6777d09b1623f5de038b31f46e47147 branch=fix/okx-spawn-rootfix-20261221
=== CASE f2p_missing_checkout_failover rc=0 ===
=== RESULT f2p_missing_checkout_failover PASS ===
=== CASE f2p_probe_fatal_failover rc=0 ===
=== RESULT f2p_probe_fatal_failover PASS ===
=== CASE p2p_new_lane_spawn_external_growth rc=0 ===
=== RESULT p2p_new_lane_spawn_external_growth PASS ===
=== CASE p2p_checkout_invariants rc=0 ===
=== RESULT p2p_checkout_invariants PASS ===
=== CASE smoke_binary_spawn_failover rc=0 ===
=== RESULT smoke_binary_spawn_failover PASS ===
=== CASE p2p_git_clone_push rc=0 ===
=== RESULT p2p_git_clone_push PASS ===
=== SUMMARY pass=6 fail=0 ===
RC=0
```

关键证据原文：

```
--- PASS: TestAcceptanceOkxRootfixMissingCheckoutFailover (0.22s)
--- PASS: TestAcceptanceOkxRootfixProbeFatalFailover (0.30s)
--- PASS: TestAcceptanceOkxRootfixNewLaneSpawnExternalGrowth (0.35s)
--- PASS: TestSmokeRealBinaryOkxRootfixCheckoutFailover (0.41s)
--- PASS: TestCheckoutGateAllowsEmptyWorkspace (0.00s)
--- PASS: TestCheckoutGateOriginProbeUnknownDoesNotQuarantine (0.01s)
--- PASS: TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows (0.04s)
--- PASS: TestCheckoutGateSkipsMissingLocalSourceAndAllows (0.01s)
    zz_acceptance_okx_rootfix_test.go:473: NEWLANE-OK external_id=sid-acc-okx-rootfix-newlane transcript_growth=56->112 prompts=2 clone_push=script-case
    zz_acceptance_okx_rootfix_test.go:564: SMOKE-BINARY-OK checkout_missing=okx->colab session=sid-smoke-okx-rootfix okx_session_new=0 colab_session_new=1 cancelled=0 exit=0
clone-push-ok origin=https://github.com/stickland1101/demo.git head=8a3deb99ecf5ff94c233c3e1aa9c787298c3dd8f bare_head=8a3deb99ecf5ff94c233c3e1aa9c787298c3dd8f
```

- 新 lane spawn external 证据：dispatch ledger 含 `"external_id":"sid-acc-okx-rootfix-newlane"`；
  两轮 prompt 后 transcript 从 56 字节增长到 112 字节。
- clone/push E2E 证据：通过 `insteadOf` 改写从 `https://github.com/stickland1101/demo.git`
  克隆，提交并 push 后本地 HEAD 与 bare 远端 `refs/heads/acceptance-e2e` 一致。
- 本 lane 自身 clone 也走 broker `insteadOf`（未匿名克隆）：`GIT_TERMINAL_PROMPT=0 git clone --no-tags --branch beta https://github.com/stickland1101/bridge.git /work/bridge-okxspawn-0218`。

## 回归测试

```
$ env -u BRIDGE_SESSION_TMP -u PI_CODING_AGENT -u PI_CODING_AGENT_DIR -u PI_CODING_AGENT_SESSION_DIR \
    GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod go build ./cmd/... ./internal/...
$ env -u BRIDGE_SESSION_TMP -u PI_CODING_AGENT -u PI_CODING_AGENT_DIR -u PI_CODING_AGENT_SESSION_DIR \
    GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod \
    go test ./cmd/acp-remote ./internal/sched ./internal/dispatch -count=1 -timeout 240s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	87.319s
ok  	github.com/stickland1101/bridge/internal/sched	2.773s
ok  	github.com/stickland1101/bridge/internal/dispatch	0.184s
(exit rc=0)
```

注：`go build ./...` 会因仓库既有 `scripts/acceptance/zombie-freeze-20261221` 下
多个 fixture 包名冲突失败，与本分支无关；生产包 `./cmd/... ./internal/...` 全绿。

## 冒烟（真跑 spawn 路径，非仅 unit）

- 模块：`cmd/acp-remote` 真实二进制（脚本先 `go build -o $tmp/acp-remote ./cmd/acp-remote`，
  再通过 `SMOKE_ACP_BIN` 启动真实 `initialize` / `session/new` / dispatch /
  checkout gate / 换端 / session 全路径）。
- 命令：`./scripts/acceptance-okx-spawn-rootfix-20261221.sh /work/bridge-okxspawn-0218`
  中的 `smoke_binary_spawn_failover` case（等价内部命令：
  `SMOKE_ACP_BIN="$tmp/acp-remote" go test -overlay "$overlay" ./cmd/acp-remote -run '^TestSmokeRealBinaryOkxRootfixCheckoutFailover$' -count=1 -v`）。
- 结果原文：

```
=== CASE smoke_binary_spawn_failover rc=0 ===
--- PASS: TestSmokeRealBinaryOkxRootfixCheckoutFailover (0.41s)
    zz_acceptance_okx_rootfix_test.go:564: SMOKE-BINARY-OK checkout_missing=okx->colab session=sid-smoke-okx-rootfix okx_session_new=0 colab_session_new=1 cancelled=0 exit=0
=== RESULT smoke_binary_spawn_failover PASS ===
```

- 纯报告项（未部署）：本次未部署生产，生产 E2E 仍为 UNKNOWN；部署后需观察
  连续 20 路零无 external 才解除风险。

## 新问题

1. 旧宿主迁移导致旧 lane-inbox 路径 `/home/collin/.local/state/bridge` 在本
   宿主不可读；7238/7225（colab-lab/kaggle 两连 `cancelled` 无 external）与
   7242（gemini `cancelled`）仍无外部结算，需上游补发/重派 capability 与
   external 绑定后重验。已通过 `lane_notify` 上报。
2. 7219 的 N1（okx/colab-lab checkout provisioning / 仓库 capability
   `auth_or_403`）仍属 bridge 仓库外问题，本 lane capability 仅覆盖
   `stickland1101/bridge`，未声称修复；需控制面补齐 okx/colab-lab 仓库权限与
   provisioning 指向 `okx_hygiene.clone_lane()` 产物。已通过 `lane_notify` 上报。
