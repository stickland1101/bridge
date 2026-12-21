# Cooldown half-open 自续期修复（COOLDOWN-HALFOPEN-DONE）

- 结论标记：`COOLDOWN-HALFOPEN-DONE`
- 状态：`settled-pending-merge`（分支已推送，等待合入）
- 分支：`fix/cooldown-halfopen-20261220`
- 代码头：`6667a632f1d5d0639767c750b8302ef0c5844037`
- 克隆基线：`426434bc2fdb547e970fec41e57c817d85afdb2d`（隔离克隆 graft 头）
- 隔离工作区：`/work/bridge-cooldown-1833`；会话临时目录：`/tmp/lane-cooldown-1833`
- 未改共享 `/work/bridge`，未触碰 7071/7073 及任何其他 lane 工作区，未直推 `main`/`beta`。

## 1. 根因与修复

生产形态（2026-12-20 10:53–10:58）：唯一存活 backend 的 overflow cooldown 到期进入 half-open，但空闲合成健康轮询（`pressure_full10>=85` / 可用内存低、`kills==0`）被 `ObserveOverflowHealth` 当成一次真实 probe failure，持续叠加 `overflow_failures` 并把 cooldown 重新拉回 `open`，导致合法真实探测始终拿不到派发，形成 half-open 自续期。

修复：

- `internal/sched/overflow.go`：`ObserveOverflowHealth` 的保护条件从 `state == open && kills == 0` 扩为 `(state == open || state == half-open) && kills == 0`。半开/打开状态下的合成健康轮询只刷新证据（`reason=health_poll`/`overflow_updated_at`），不增加失败计数、不重设 cooldown；真实派发失败仍续期，成功仍清零。
- `internal/sched/colab.go`：通用 cooldown 过期后的 half-open 失败重臂改为从 `threshold-1` 起算，使 threshold>1 时失败探测也会立即续期，同时只从 base 时长开始，避免旧指数 streak 自续期。
- `internal/sched/checkout.go`：`renewCheckoutQuarantine` 的 top-level 镜像更新时间只在 top 记录确实命中当前 `(instance, repo)`（或 legacy 空 path 调用）时推进，不再因为同 repo 的另一 instance 续期而连带延长另一实例的隔离。
- 未重做既有 migration cooldown 结构（`MIGRATE-HALF-OPEN`、tiers、30s 上限、2h suspension 保持原样）。

新增/修改测试与验收：

- `internal/sched/overflow_halfopen_test.go`：half-open 空闲轮询不续期（FAIL_TO_PASS）、真实失败续期且封顶 3600s（PASS_TO_PASS）、旧 instance overflow 记录不阻塞新 instance。
- `internal/preflight/overflow_halfopen_live_test.go`：live-shape fixture 复现“唯一存活 resident backend 因空闲 pressure 轮询被 `memory_overflow` 拒绝”，修复后保持可选并可真实失败续期/成功清除（FAIL_TO_PASS）。
- `internal/sched/cooldown_halfopen_renew_test.go`：threshold>1 half-open 失败按 base 续期；同 repo 不同 instance 不共享 checkout 续期。
- `scripts/acceptance-cooldown-halfopen-20261220.sh`：统一验收与真实二进制 smoke。

## 2. FAIL-first / PASS-after 验收

修复前（将上述三个源码修改临时回退、保留新测试；rc=1，日志 `/tmp/lane-cooldown-1833/fail-before-current.log`）：

```text
--- FAIL: TestCooldownHalfOpenProbeFailureRenewsAtBase
    half-open failed probe should restart at threshold: got=1 want=2
--- FAIL: TestRenewCheckoutQuarantineForDoesNotExtendOtherInstance
    renewing inst-b must not extend inst-a top-level quarantine
--- FAIL: TestOverflowHalfOpenIdleHealthPollDoesNotRenew
    idle poll 0: state="open" want half-open (failures=3 cooldown=1797768916)
--- FAIL: TestOverflowHalfOpenIdlePollKeepsSoleLiveBackendAdmissible
    expired cooldown with idle pressure poll must keep sole live backend admissible: ok=false ... rejected=res-a: resident overflow overflow: state=open failures=3/2 ... reason=health_poll ... [code=memory_overflow]
```

修复后验收脚本（rc=0，日志 `/tmp/lane-cooldown-1833/acceptance-final.log`）：

```text
cd /work/bridge-cooldown-1833
bash scripts/acceptance-cooldown-halfopen-20261220.sh
```

关键结果：

```text
PASS TestCooldownHalfOpenProbeFailureRenewsAtBase
PASS TestRenewCheckoutQuarantineForDoesNotExtendOtherInstance
PASS TestOverflowHalfOpenIdleHealthPollDoesNotRenew
PASS TestOverflowHalfOpenProbeFailureRenewsCapped
PASS TestOverflowCooldownOldInstanceDoesNotBlockNewInstance
PASS TestOverflowHalfOpenIdlePollKeepsSoleLiveBackendAdmissible
ok  github.com/stickland1101/bridge/internal/sched       5.130s
ok  github.com/stickland1101/bridge/internal/preflight  23.100s
ok  github.com/stickland1101/bridge/cmd/acp-remote       1.739s
SMOKE_SELECTED=res-a SMOKE_OVERFLOW_FAILURES=2 SMOKE_COOLDOWN_UNCHANGED=1 SMOKE_EXPIRED=1797767339
smoke_rc=0
acceptance_rc=0
```

PASS_TO_PASS 覆盖：spawn shape（`TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows`）、checkout 复探/隔离/清除、migration terminal cooldown 退避恢复、`internal/sched` 与 `internal/preflight` 全包均通过。

相关包整体验证（rc=0，日志 `/tmp/lane-cooldown-1833/go-test-relevant-final.log`）：

```text
cd /work/bridge-cooldown-1833
env -u BRIDGE_SESSION_TMP -u TMPDIR GOCACHE=/tmp/lane-cooldown-1833/gocache \
  go test ./internal/sched ./internal/preflight ./internal/router ./internal/channelhealth ./cmd/acp-remote ./cmd/bridge -count=1
```

```text
ok  internal/sched 6.354s
ok  internal/preflight 24.203s
ok  internal/router 7.928s
ok  internal/channelhealth 1.155s
ok  cmd/acp-remote 97.828s
ok  cmd/bridge 54.836s
```

## 3. 冒烟（新问题验收必填）

- 模块：`cmd/bridge`（真实构建二进制 + `sched why`，连接本地合成健康服务 `/v1/health`）；同时覆盖 `internal/sched` / `internal/preflight` live-shape 单测。
- 场景：fixture 中唯一 resident backend `res-a` 有 2 次 overflow failure、已过期 `overflow_cooldown_until/cooldown_until`，健康服务上报 `runtime_id=res-a-1`、`pressure_full10=95`、`mem_avail_mb=400/8000`；连续两次真实 `bridge sched why` 均选中 `remote / res-a`，空闲轮询后失败数仍为 2，过期 cooldown 未被续期（仅证据刷新为 `reason=health_poll`）。
- 精确命令：

```text
cd /work/bridge-cooldown-1833
bash scripts/acceptance-cooldown-halfopen-20261220.sh
```

- 结果（去敏原文，rc=0）：

```text
== REAL SMOKE cmd/bridge binary + local health service ==
SMOKE_SELECTED=res-a SMOKE_OVERFLOW_FAILURES=2 SMOKE_COOLDOWN_UNCHANGED=1 SMOKE_EXPIRED=1797767339
smoke_rc=0
acceptance_rc=0
```

## 4. 新问题（new issues）

无由本分支引入的新问题。验收中观察到以下既有/环境相关问题（均非本修复回归，独立记录）：

1. `cmd/acp-remote` 的 `TestEnvPairsForSessionTmpFallback` 在完整测试且外层设置 `BRIDGE_SESSION_TMP` 时失败；`env -u BRIDGE_SESSION_TMP -u TMPDIR go test ./cmd/acp-remote -run '^TestEnvPairsForSessionTmpFallback$' -count=1` 返回 rc=0（`ok ... 0.017s`）；取消上述 env 后 `./cmd/acp-remote` 整包 rc=0（97.828s）。
2. 既有 checkout 验收 harness 曾打印 `FAIL: existing source not reported exists`（先前 lane 记录，独立现象，本分支未复现/未扩大范围）。
3. 取消 `TMPDIR` 且使用共享 `/tmp/.cache/go-build` 跑全量时，多包 `vet` 报 `can't import facts for package "net": ... no such file or directory`；使用会话专属 `GOCACHE=/tmp/lane-cooldown-1833/gocache` 后相关包全部 rc=0，属共享缓存环境问题。

## 5. 推送与头自检

- 代码推送：`6667a63 fix(cooldown): stop half-open idle poll renewal and scope renewal by instance (COOLDOWN-HALFOPEN-DONE)` 已推送至 `origin/fix/cooldown-halfopen-20261220`。
- `git ls-remote origin refs/heads/fix/cooldown-halfopen-20261220` → `6667a632f1d5d0639767c750b8302ef0c5844037 refs/heads/fix/cooldown-halfopen-20261220`（结算报告提交后再次 `ls-remote` 复核最终头）。

`COOLDOWN-HALFOPEN-DONE`
