# OKX spawn 根因修复：checkout/probe 确定性失败换端并短路熔断

- Lane: `fix/okx-spawn-rootfix2-20261221`
- Marker: `OKX-SPAWN-ROOTFIX2-DONE`
- 基线: `origin/beta` = `edb5ab2fdee1e313acfbd36887ae7a279f3dba65`
- 分支: `fix/okx-spawn-rootfix2-20261221`
- 代码提交: `c5b626d6`
- 范围: 只推本任务分支；未推 main/beta，未部署。

## 根因

1. spawn 选定后端后的 `checkout`/`probe` 确定性失败（如
   `stage=checkout outcome=not_ready error_code=checkout_not_ready backend=colab-a path=/work/colab-lab reason=工作区目录不存在`）
   直接结束当前整路，未切换到其它候选后端，表现为 `cancelled` 且无 external 结算/无 inbox。
2. 本地同步源缺失/非权威时 `ensureCheckoutReadyFor` 曾对 `skipped` 静默
   `allow_skip` 放行；即使远端探测已证实 checkout 损坏，也不会隔离换端，
   可能继续落到坏 checkout。
3. 显式 `-backend` 被确定性熔断后缺少自动重选全候选池的兜底；延迟绑定
   模式在全部候选被确定性熔断时缺少回排队语义。

## 修复

- `cmd/acp-remote/spawn_breaker.go`
  - 复用现有短 TTL spawn breaker；仅将 `checkout_not_ready` /
    `agent_probe_failed` 归为确定性失败，命中后端直接短路，不走瞬时退避重试。
  - 新增确定性候选过滤、完整候选池重选与换端标记函数；输出
    `SPAWN-BREAKER-SKIP/SWITCH/OPEN`、`SPAWN-BREAKER-RESELECT-ERROR` 等日志。
- `cmd/acp-remote/main.go`
  - `runTargets` 在候选循环前短路已打开确定性熔断的后端；全被过滤时重选
    其它候选。若延迟绑定模式仍无可用候选则 `requeueWanted` +
    `DISPATCH-DEFER-ALLFAILED`，避免提前终局。
  - probe/checkout 确定性失败调用 `failoverDeterministicStep`，记录熔断并
    立即换端；checkout 隔离返回 `errCheckoutQuarantined` 时继续下一候选。
  - 显式后端被确定性熔断且无候选时清空 `opts.Want` 从全池重选；artifact
    重选结果同样经过确定性过滤。
  - 删除 `ensureCheckoutReadyFor` 的 `skipped -> allow_skip` 静默放行：同步源
    不可用时不再重推，但远端探测已证实损坏仍隔离换端；只有 UNKNOWN 才
    `allow_unknown` 放行，由真实 clone 门兜底。
  - 提前被过滤候选携带的 inflight 预留按未被保留句柄交还，避免预留泄漏。
- `internal/sched/checkout.go`
  - 新增 `CheckoutProbe.ProbeIndeterminate`：探测脚本 Exec 失败/异常退出属于
    UNKNOWN，不再被误判成“工作区目录不存在”的已证实损坏。
- `cmd/acp-remote/workspace_local_source_test.go`、`internal/sched/checkout_origin_test.go`
  - 同步断言：缺本地源且确认 checkou 缺失时必须隔离交调用方换端；探测执行失败
    必须返回 UNKNOWN 且不构成 confirmed damage。
- 验收与冒烟脚本
  - `scripts/acceptance-okx-spawn-rootfix2-20261221.sh` +
    `scripts/acceptance/okx-spawn-rootfix2-20261221/checkout_not_ready_fixture_test.go.fixture`
  - `scripts/smoke-okx-spawn-rootfix2-20261221.sh`

## 测试（先失败后通过）

基线 `origin/beta` 临时 worktree 跑同一验收脚本：

```
BASELINE_SCRIPT_RC=1
SUMMARY pass=3 fail=3
```

失败项为 3 个 F2P（单后端 checkout_not_ready 整路 cancelled、第二路未短路熔断、
全候选失败终局），3 个 P2P 通过；worktree 已删除。

修复后验收脚本（overlay 注入 fixture）：

```
$ ./scripts/acceptance-okx-spawn-rootfix2-20261221.sh .
=== CASE f2p_checkout_not_ready_to_colab rc=0 ===
=== RESULT f2p_checkout_not_ready_to_colab PASS ===
=== CASE f2p_breaker_skips_second rc=0 ===
=== RESULT f2p_breaker_skips_second PASS ===
=== CASE p2p_unknown_origin_dispatches rc=0 ===
=== RESULT p2p_unknown_origin_dispatches PASS ===
=== CASE f2p_all_candidates_fatal rc=0 ===
=== RESULT f2p_all_candidates_fatal PASS ===
=== CASE p2p_checkout_origin_unknown rc=0 ===
=== RESULT p2p_checkout_origin_unknown PASS ===
=== CASE p2p_spawn_breaker_unit rc=0 ===
=== RESULT p2p_spawn_breaker_unit PASS ===
=== SUMMARY pass=6 fail=0 ===   (exit rc=0)
```

全量回归（净化会话预设环境变量后）：

```
$ env -u BRIDGE_SESSION_TMP -u TMPDIR -u PI_CODING_AGENT -u PI_CODING_AGENT_DIR -u PI_CODING_AGENT_SESSION_DIR \
    go test ./cmd/acp-remote ./internal/sched -count=1 -timeout 180s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	95.920s
ok  	github.com/stickland1101/bridge/internal/sched	5.633s
(exit rc=0)
```

## 冒烟

模块：`cmd/acp-remote` 真实二进制（先 `go build` 到临时目录，再通过
`SMOKE_ACP_BIN` 启动，走真实 dispatch/checkout/probe/session 路径，不是单测/build）。

```
$ ./scripts/smoke-okx-spawn-rootfix2-20261221.sh .
--- PASS: TestSmokeRealBinaryCheckoutNotReadyFailover (0.33s)
zz_acceptance_okx_rootfix2_test.go:507: SMOKE-BINARY-OK checkout_not_ready switched=unicom->colab session=sid-acc-rootfix2 cancelled=0 exit=0
== SMOKE rc=0 ==
(exit rc=0)
```

## 新问题

- 自测暴露并已在本分支修复：`probeCheckout` 执行失败此前返回空 `CheckoutProbe`，
  被 `ConfirmedDamageReason` 当成“工作区目录不存在”的已证实损坏，失联后端因此
  被隔离/写确定性熔断；已新增 `ProbeIndeterminate` 按 UNKNOWN 放行。
- 自测暴露并已在本分支修复：确定性熔断在候选循环前提前过滤并返回时，被过滤
  target 的 inflight 预留未交还会导致计数残留；已在提前返回/过滤路径释放未使用句柄。
- 无其它未决新问题。

## 未做 / 边界

- 未部署、未合并 main/beta；解除条件需合入部署后连续 20 路零无 external。
- UNKNOWN origin/探测失败仍放行，由真实 capability clone 作为最终门，未放宽鉴权或凭据。
