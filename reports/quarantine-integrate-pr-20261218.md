# quarantine/cooldown integration PRs — 2026-12-18

Branch: `fix/quarantine-integrate-pr-20261218`
Base: `main` @ `b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`
Status: **DONE** — marker `QUARANTINE-INTEGRATE-PR-DONE`.
Integration code head before this report: `7c99e18` (`7c99e189b92c05150bb4268448f23193c99dc05b`).
Raw `git ls-remote` after code push:

```
7c99e189b92c05150bb4268448f23193c99dc05b	refs/heads/fix/quarantine-integrate-pr-20261218
```

## Coverage / dedupe (checked before integrating)

- **6085 (`fix/quarantine-instance-key-rebase` @ `5f3a8202b55fb41a044d9db88077088cd5abea6c`)**:
  already an ancestor of `main` via merge `3cc0ea3` (PR #35). No action, no duplicate
  cherry-pick.
- **6150 (`fix/quarantine-cooldown-autoclear` @ `e76a7879afa450776f9d769b700aef77cb0e1db4`)**:
  contains `354c7f6` sched fix (`internal/sched/colab.go` +6,
  `internal/sched/cooldown_reprobe_test.go` +174), `ce73aa4` which dropped the
  acp-remote hunk, and `e76a787` report. Merged as `e299b5c` (no conflicts).
- **6090 (`fix/cooldown-reprobe-deadlock` @ `d92ede169a69033501c5eed1471aa666e6904a9a`)**:
  based on `5f3a820`; carries the **same** `internal/sched` hunk from `354c7f6` plus the
  separate `cmd/acp-remote` hunk (`migrate.go` +52, new
  `cmd/acp-remote/cooldown_terminal_resume_test.go`). Because the sched hunk was already
  integrated via 6150, only the non-overlapping `cmd/acp-remote` hunk was applied in
  `7c99e18`. Fixture `thaw` was made deterministic from the truncated
  `CooldownUntil` second (`time.Unix(CooldownUntil, 0).Add(50ms)`) because
  `coolingRunner` stores whole-second Unix timestamps.
- Net diff vs `main`: `internal/sched/colab.go`, `internal/sched/cooldown_reprobe_test.go`,
  `cmd/acp-remote/migrate.go`, `cmd/acp-remote/cooldown_terminal_resume_test.go`,
  acceptance script/fixtures, and reports. No merge into `main` or `beta`; only this
  branch was pushed.

## FAIL_TO_PASS gate

Gate script: `scripts/acceptance-quarantine-integrate-20261218.sh` (installs test fixtures
from `scripts/acceptance/quarantine-integrate-20261218/` into isolated workdir when missing).
It runs PASS_TO_PASS `internal/sched` quarantine/cooldown suite, PASS_TO_PASS
`cmd/acp-remote` spawn/checkout gate, and two FAIL_TO_PASS tests.

### Baseline `main` (`b4ce142`) — red (raw)

```
== FAIL_TO_PASS internal/sched cooldown reprobe no self-renew ==
=== RUN   TestCooldownExpiredReprobeDoesNotSelfRenew
    cooldown_reprobe_test.go:144: 过期复探应重新按 base 冷却：until=1800000901 want=1800000601（旧 streak 不得自我续期），record=map[consecutive_failures:2 cooldown_until:1.800000901e+09 health_key_version:2 instance_id:inst-1 last_error:half-open probe failed updated_at:1.800000301e+09]
--- FAIL: TestCooldownExpiredReprobeDoesNotSelfRenew (0.05s)
FAIL
FAIL	github.com/stickland1101/bridge/internal/sched	0.083s
FAIL
== FAIL_TO_PASS cmd/acp-remote migration terminal cooldown backoff resume ==
=== RUN   TestMigrationTerminalCooldownBacksOffAndResumes
...
    cooldown_terminal_resume_test.go:48: 冷却解冻后应重新选路 resume，而不是终局杀会话；lines=[... MIGRATE-EXHAUSTED ...]
--- FAIL: TestMigrationTerminalCooldownBacksOffAndResumes (0.31s)
FAIL
FAIL	github.com/stickland1101/bridge/cmd/acp-remote	0.359s
FAIL
acceptance_rc=1 pass=0 spawn=0 f2p_sched=1 f2p_migrate=1
```

### Integrated branch (`7c99e18`) — green (raw tail)

```
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.175s
== PASS_TO_PASS cmd/acp-remote ==
--- PASS: TestCheckoutGateAllowsReadyLease (0.03s)
--- PASS: TestCheckoutGateQuarantinesUnreachableOrigin (0.02s)
--- PASS: TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered (0.02s)
--- PASS: TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable (0.02s)
--- PASS: TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows (0.01s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.117s
== FAIL_TO_PASS internal/sched cooldown reprobe no self-renew ==
=== RUN   TestCooldownExpiredReprobeDoesNotSelfRenew
--- PASS: TestCooldownExpiredReprobeDoesNotSelfRenew (0.02s)
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.032s
== FAIL_TO_PASS cmd/acp-remote migration terminal cooldown backoff resume ==
=== RUN   TestMigrationTerminalCooldownBacksOffAndResumes
... MIGRATE phase=terminal-backoff ...
... MIGRATE phase=start from=colab-src to=colab-x ...
--- PASS: TestMigrationTerminalCooldownBacksOffAndResumes (0.65s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.716s
acceptance_rc=0
```

PASS_TO_PASS coverage preserved: checkout quarantine/cooldown TTL, instance+repo
isolation, expired read-only reprobe, renew/clear semantics, same-instance cooldown still
blocks, legacy wildcard only blocks identity-less callers, spawn shape remote cwd skips
local mirror push, and checkout gate allow/quarantine/reprobe paths.

## Smoke

### Module `internal/sched` — key-path real binary run

Built real binary: `go build -o .../bin/bridge ./cmd/bridge` (`rc=0`).
Exact binary invocation (with isolated `HOME`/`BRIDGE_CONFIG`/`BRIDGE_COLAB_*` state and a
local fake execution endpoint serving `/v1/health` reporting `runtime_id=inst-new`):

```
/tmp/quarantine-integrate-pr-20261218-keeper2333/bin/bridge sched colab -agent claude
```

Raw result (two runs: old-instance health record vs same-instance health record), `rc=0`:

```
=== RUN A: old-instance cooldown in health file vs server runtime inst-new ===
policy:     enabled=true require_lease=true drain_before=10m0s min_remaining=15m0s reserve=1
            load/cpu<=1.00 mem<=85% fail=2 cooldown=5m0s affinity=lease
state:      lease=/tmp/quarantine-integrate-pr-20261218-keeper2333/smoke-sched/lease.json
            control=/tmp/quarantine-integrate-pr-20261218-keeper2333/smoke-sched/control.json
            health=/tmp/quarantine-integrate-pr-20261218-keeper2333/smoke-sched/health.json
rotation:   active=colab role=active draining=false expires=2026-12-18T18:04:12（剩 2h0m0s）
backend colab      healthy=true runtime=colab id=inst-new accelerator=-
  lease:    status=active expires=2026-12-18T18:04:12（剩 2h0m0s） remaining=2h0m0s
  capacity: sessions=0/2 load=0.00 cpu=0 mem=0/0MB
  admit:    true reason=colab ready（2ns left） wait_reason=ok
lease colab      id=inst-new status=active role=active draining=false endpoint=- expires=2026-12-18T18:04:12（剩 2h0m0s）
=== RUN B: same-instance cooldown in health file vs server runtime inst-new ===
policy:     enabled=true require_lease=true drain_before=10m0s min_remaining=15m0s reserve=1
            load/cpu<=1.00 mem<=85% fail=2 cooldown=5m0s affinity=lease
state:      lease=/tmp/quarantine-integrate-pr-20261218-keeper2333/smoke-sched/lease.json
            control=/tmp/quarantine-integrate-pr-20261218-keeper2333/smoke-sched/control.json
            health=/tmp/quarantine-integrate-pr-20261218-keeper2333/smoke-sched/health.json
rotation:   active=colab role=active draining=false expires=2026-12-18T18:04:12（剩 2h0m0s）
backend colab      healthy=true runtime=colab id=inst-new accelerator=-
  lease:    status=active expires=2026-12-18T18:04:12（剩 2h0m0s） remaining=2h0m0s
  capacity: sessions=0/2 load=0.00 cpu=0 mem=0/0MB
  admit:    false reason=colab cooldown: 20m0s left wait_reason=cooldown
  health:   failures=2 cooldown=2026-12-18T16:24:12（剩 20m0s） err=same instance dial failed
lease colab      id=inst-new status=active role=active draining=false endpoint=- expires=2026-12-18T18:04:12（剩 2h0m0s）
rc=0
```

Observation: old instance's active cooldown is ignored for the new runtime instance
(`admit: true`), while matching instance cooldown still rejects with `wait_reason=cooldown`.

### Module `cmd/acp-remote` — startup + real HTTP interface call

Built real binary: `go build -o .../bin/acp-remote ./cmd/acp-remote` (`rc=0`).
Exact command (isolated config, local unreachable backend to force real `/v1/health` call):

```
env -i PATH="$PATH" HOME="$D/home" BRIDGE_CONFIG="$D/home/.config/bridge/backends.json" \
  BRIDGE_COLAB_LEASE="$D/lease.json" BRIDGE_COLAB_CONTROL="$D/control.json" \
  BRIDGE_COLAB_HEALTH="$D/health.json" BRIDGE_KAGGLE_LEASE="$D/kaggle-lease.json" \
  BRIDGE_MODELSCOPE_LEASE="$D/modelscope-lease.json" BRIDGE_EXECUTOR_DEAD="$D/executor-dead.json" \
  BRIDGE_AFFINITY="$D/affinity.json" BRIDGE_TASKS="$D/tasks.jsonl" \
  timeout 15 .../bin/acp-remote -config "$D/home/.config/bridge/backends.json" \
  -backend colab -adapter /bin/true -local-adapter /bin/true -cwd "$D" -tasks off \
  -trace smoke-acp-20261218 -log -wait 0 < /dev/null
```

Raw result `rc=0` (stderr):

```
[turn-retry] 2026-12-18T16:05:08Z trace=smoke-acp-20261218 TURN-RETRY-CONFIG attempts=3 base=2m0s max=8m0s
[acp-remote] trace=smoke-acp-20261218 DISPATCH-COLDSTART-ON trace=smoke-acp-20261218 agent=pi init_budget=20s ready_budget=45s progress=10s：adapter 冷启动慢时先本地应答 initialize，超预算主动收场（不产生 60s 空壳）
[acp-remote] remote unavailable (colab: Get "http://127.0.0.1:1/v1/health": dial tcp 127.0.0.1:1: connect: connection refused); local fallback trace=smoke-acp-20261218 adapter=/bin/true
```

## 新问题 / New issues

1. **6090 fixture truncation (carried from prior report, fixed here)**: on `d92ede1`,
   `TestMigrationTerminalCooldownBacksOffAndResumes` was red because `coolingRunner`
   truncates `CooldownUntil` to whole seconds while the fixture compared a sub-second
   `time.Now().Add(time.Second)`. Fixed deterministically in `7c99e18` by deriving the thaw
   from `time.Unix(CooldownUntil, 0).Add(50ms)`.
2. No other new issues in this lane. `main` and `beta` untouched; no source-branch
   deletions and no direct pushes.

QUARANTINE-INTEGRATE-PR-DONE
