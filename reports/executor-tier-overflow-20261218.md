# EXECUTOR-TIER-OVERFLOW-DONE 结算报告

- 分支：`fix/executor-tier-overflow-20261218`
- 实现提交：`2f2c88d`（基线：`origin/beta@65208da21688f136c16b04a421bf3e0fc0005288`）
- Marker：`EXECUTOR-TIER-OVERFLOW-DONE`
- 范围核对：`f92baa81dbd5daf59995896d5a91e4fa12cb5ddf`（tier）和
  `49d8eff5f961c812a7606a28d692444b60d5d838`（telemetry）均为 `HEAD` 祖先
  （`git merge-base --is-ancestor` rc=0），本 lane 只补 PLAN §5 连续溢出降级缺口。

## Gate0

- 主机名 `0ac3541184c9`（非控制面 `hcss-ecs-47d5`）；`/work/bridge` 与 `/work/bridge/.git` 存在。
- `/work` 可用约 `106G`（>= `20G`）。
- GitHub→broker rewrite 存在（`https://github.com/`、`git@github.com:` 均重写到 broker），
  `credential.helper=!cred-git-helper`；`BRIDGE_CRED_*` 仅检查键存在，全部 `SET`，未输出值。
- 隔离 worktree：`/work/bridge-wt/executor-tier-overflow-20261218-1402`，独立分支，不触碰共享 checkout。

## 实现摘要

- 溢出归类：`tasklog.ClassifyStderr` 识别 OOM stderr；`sessionclient.ClassifyExitError(137)`
  返回 `memory_overflow`。
- 实例级连续溢出账本：`colab-health.json` 新增 `overflow_failures`、
  `overflow_cooldown_until`、`overflow_last_error`、`overflow_evidence`、
  `overflow_updated_at`、`overflow_health_kills`；实例切换清旧实例状态，成功清失败但保留
  OOM kill 水位防重复计数；阈值后指数冷却（上限 3600s），到期进入 `half-open` 探测。
- 派发/准入：`sched` 常驻与租约候选共用溢出状态；`open` 拒绝为 `memory_overflow`，
  池内按 `overflow state` 排序降级；不终止在飞会话，不改变 Pin strict 语义。
- 预检与日志：`Target`/`Plan` 暴露 `OverflowState/Failures/Threshold/Evidence`；
  `DISPATCH-DECISION` 一行固定追加 `overflow_state=... overflow_failures=d/d overflow_evidence=...`；
  无候选时保留 `decision=no_candidate`、结构化 `reason`/`rejected` 与 `[code=memory_overflow]`。
- 消费端：`cmd/acp-remote/main.go`（spawn 退出/probe）、`cmd/bridge/exec.go`、
  `cmd/bridge/shim.go` 将 137/溢出失败回写实例级健康账本；`cmd/bridge/schedwire.go`
  透传 `MemOOMKills`。

## 测试

FAIL_TO_PASS（基线 `4b8a985` 红灯证据见运行记录，修复后全绿）：

- `internal/preflight/overflow_degrade_test.go`
  - `TestNormalCandidateNotFalselyDegraded`
  - `TestContinuousResidentOverflowDegradesToAlternate`
  - `TestOverflowOpenEmitsStructuredNoCandidateReason`
  - `TestOverflowHalfOpenProbeAndSuccessRestores`
  - `TestOverflowHealthKillsWatermarkDoesNotFalseDegrade`
- `internal/sessionclient/overflow_classify_test.go`
  - `TestClassifyExit137AsMemoryOverflow`

基线失败摘录（脱敏）：

```text
--- FAIL: TestContinuousResidentOverflowDegradesToAlternate
    continuous overflow must degrade to res-b, got ok=true backend="res-a" rejected=
--- FAIL: TestOverflowOpenEmitsStructuredNoCandidateReason
    open overflow candidate must not be selected
--- FAIL: TestOverflowHalfOpenProbeAndSuccessRestores
    half-open target state="<nil>", want half-open
--- FAIL: TestClassifyExit137AsMemoryOverflow
    ClassifyExitError(137, empty) = "adapter_exited", want memory_overflow
```

PASS_TO_PASS（全部 rc=0）：

```text
go test ./internal/sched/... ./internal/preflight/... ./internal/sessionclient/... ./internal/router/... ./internal/tasklog/... -count=1
ok internal/sched 3.978s; ok internal/preflight 22.912s; ok internal/sessionclient 10.336s;
ok internal/router 7.597s; ok internal/tasklog 0.091s
go test ./cmd/bridge -count=1      -> ok 43.001s
go test ./cmd/acp-remote -count=1  -> ok 82.481s
```

## 冒烟

- `internal/tasklog`：真实 `/bin/sh` 输出 OOM stderr，再由调用方加载库分类。
  命令：`go run ./.smoke/tasklog.go`；结果 rc=0：
  `smoke=tasklog cmd=sh(oom stderr) stderr="Out of memory: Killed process 4242 (python)\n" classified=memory_overflow`
- `internal/sessionclient`：真实子进程 `exit 137`，调用 `ClassifyExitError`。
  命令：`go run ./.smoke/sessionclient.go`；结果 rc=0：
  `smoke=sessionclient cmd=sh(exit 137) exit_code=137 stderr="" classified=memory_overflow`
- `internal/sched`：真实临时健康账本落盘/重载，连续两次新 OOM kill 推进到 open，成功恢复 none。
  命令：`go run ./.smoke/sched.go`；结果 rc=0：
  `smoke=sched observe kills=1 state=observing failures=1; kills=2 state=open failures=2 reason="resident overflow overflow: state=open failures=2/2 evidence=oom_kills=2 ... cooldown_until=..."`；
  `smoke=sched after-success state=none failures=0`
- `internal/preflight`：真实 HTTP 健康端 + 真实 router/manager，注入连续 137 溢出后选择备选。
  命令：`go run ./.smoke/preflight.go`；结果 rc=0：
  `smoke=preflight selected=res-b ok=true line=DISPATCH-DECISION trace=smoke-trace decision=selected backend=res-b tier=resident ... rejected="res-a: resident overflow overflow: state=open failures=2/2 evidence=exit_code=137 ... [code=memory_overflow]" overflow_state=open overflow_failures=2/2 overflow_evidence=exit_code=137 ...`
- `cmd/bridge`：真实构建二进制并执行 CLI（`sched why` + `exec` 真跑 `/bin/sh`）。
  构建 rc=0；`bridge sched why sid:smoke-key -config ...` rc=0，输出含 `would be: local / local`；
  `bridge exec -backend local -cwd ... -tasks off /bin/sh -c 'echo bridge-cli-exec-ok'` rc=0，
  输出含 `DISPATCH-DECISION trace=smoke-exec decision=selected backend=local ... overflow_state=none overflow_failures=0/2 overflow_evidence=-` 和 `bridge-cli-exec-ok`。
- `cmd/acp-remote`：真实构建二进制并启动 ACP 预检路径，无远端候选时结构化退出。
  命令：`BRIDGE_CONFIG=only-local.json acp-remote -config ... -adapter /bin/true -cwd ... -tasks off -wait 0s -backend auto -trace smoke-acp`；
  结果 rc=1，输出含
  `DISPATCH-DECISION trace=smoke-acp decision=no_candidate backend=- tier=- ... rejected="local: control plane excluded (local backend) [code=control_plane_excluded]" overflow_state=none overflow_failures=0/2 overflow_evidence=-`
  和 `acp-remote: 无可用远端后端：local: control plane excluded (local backend)（trace=smoke-acp）`。

## 新问题

1. 会话/网关迁移导致上一轮隔离 worktree（`...-1405`）和 `/tmp/lane-*` 产物丢失：
   现象为本轮开始核对时旧路径均 `No such file or directory`；影响是上一轮未提交实现和红灯证据全部不可用；
   处置为在新主机重新 Gate0、重建 worktree、重写实现与测试并重新生成红灯/绿灯/冒烟证据；
   建议后续在实现首批文件后立即 checkpoint push，降低迁移丢失窗口。
