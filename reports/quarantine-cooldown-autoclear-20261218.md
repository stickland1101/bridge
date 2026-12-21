# quarantine/cooldown autoclear — 2026-12-18

Branch: `fix/quarantine-cooldown-autoclear-20261218`
Base: `main` @ `b4ce142`
Status: **DONE** — marker `QUARANTINE-COOLDOWN-AUTOCLEAR-DONE`.
Code head before this report: `ce73aa4` (`git ls-remote` at settlement: `ce73aa4603a7d03e5dbe70a4d273f99d5610ef8f refs/heads/fix/quarantine-cooldown-autoclear-20261218`).

Goal (P0): `colab-health` should not require manual clearing when a backend gets a new
instance or when an old quarantine/cooldown entry is stale or expired.

## Coverage verdict (first checked, no duplicate logic invented)

- **6085 (`5f3a820`) is already in `main`** (via PR #32 `aafccf6` / `688dd26` and PR #35
  `3cc0ea3` / `79ebf42`+`b4b0f72`+`5f3a820`). It already implements:
  - instance+repo-keyed checkout quarantine (`QuarantineCheckoutFor`,
    `ActiveCheckoutQuarantine`, `RenewCheckoutQuarantineFor`, `ClearCheckoutQuarantineFor`);
  - new-instance/legacy-`UNKNOWN` health records not blocking a concrete new instance
    (`HealthMatchesInstance`, `NoteFailureFor` resets old ledger/cooldown on instance change);
  - TTL expiry read-only reprobe + clear on recovery, preserving cooldown
    (`CheckoutQuarantineExpiredFor`, checkout gate `ensureCheckoutReadyFor`).
- **6090 (`d92ede1`) is only on `origin/fix/cooldown-reprobe-deadlock-20261218`**, not
  `main` or `beta`. Its `internal/sched/colab.go` hunk fixes the remaining self-renew
  deadlock: after `CooldownUntil` expires, a failed half-open reprobe restarts from base
  cooldown instead of doubling the old streak forever.
- Therefore this lane did not re-author scheduler logic: it carries the exact 6090
  `internal/sched` hunk (`colab.go` + `cooldown_reprobe_test.go`). The unrelated 6090
  `cmd/acp-remote` migration hunk was dropped after smoke exposed a broken fixture on
  `d92ede1` itself (see New issues). Net diff vs `b4ce142` is only those 2 files.

## What changed

- `internal/sched/colab.go` (`NoteFailureFor`): if a failure arrives at or after
  `CooldownUntil`, reset `ConsecutiveFailures` before incrementing, so expired reprobe
  uses base cooldown and cannot self-renew an old exponential streak.
- `internal/sched/cooldown_reprobe_test.go`: adds the 6090 sched fixtures:
  - old-instance cooldown does not block a new instance (PASS_TO_PASS guard);
  - legacy identity-less cooldown only applies to identity-less callers;
  - same-instance cooldown still blocks;
  - expired reprobe failure restarts at base cooldown (FAIL_TO_PASS against `main`);
  - new-instance failure resets the old failure ledger.

## Fixtures — FAIL_TO_PASS first red, then green

### Historical 6085 fixture (old cooldown/quarantine blocks new instance) on pre-6085 `ade3cff`

Fixture `internal/sched/checkout_instance_acceptance_test.go` copied from `b4ce142` into
an isolated worktree at `ade3cff` (before `79ebf42`/`b4b0f72`):

```
go test ./internal/sched -run '^TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance$' -count=1
```

Raw result:

```
--- FAIL: TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance (0.00s)
    checkout_instance_acceptance_test.go:45: new instance on same backend must not be blocked by old instance quarantine: code=checkout_not_ready reason=colab checkout not ready: /work/colab-lab（缺 .git（不是 git checkout）） health={ConsecutiveFailures:0 CooldownUntil:0 LastError: UpdatedAt:1800000000 CheckoutQuarantined:true CheckoutPath:/work/colab-lab CheckoutReason:缺 .git（不是 git checkout） CheckoutSince:1800000000 CheckoutUntil:0 CheckoutCheckedAt:0}
FAIL
FAIL	github.com/stickland1101/bridge/internal/sched	0.018s
baseline_oldinstance_rc=1
```

### New 6090 sched fixture (expired cooldown reprobe self-renew) on `main` `b4ce142`

Fixture `internal/sched/cooldown_reprobe_test.go` from branch `ce73aa4` copied into an
isolated `b4ce142` worktree:

```
go test ./internal/sched -run '^TestCooldownExpiredReprobeDoesNotSelfRenew$' -count=1
```

Raw result:

```
--- FAIL: TestCooldownExpiredReprobeDoesNotSelfRenew (0.02s)
    cooldown_reprobe_test.go:144: 过期复探应重新按 base 冷却：until=1800000901 want=1800000601（旧 streak 不得自我续期），record=map[consecutive_failures:2 cooldown_until:1.800000901e+09 health_key_version:2 instance_id:inst-1 last_error:half-open probe failed updated_at:1.800000301e+09]
FAIL
FAIL	github.com/stickland1101/bridge/internal/sched	0.028s
baseline_selfrenew_rc=1
```

### Same fixtures green on branch `ce73aa4`

```
go test ./internal/sched -run '^(TestCooldownOldInstanceDoesNotBlockNewInstance|TestCooldownLegacyRecordWildcardOnlyForIdentitylessCaller|TestCooldownSameInstanceStillBlocks|TestCooldownExpiredReprobeDoesNotSelfRenew|TestCooldownFailureForNewInstanceResetsOldLedger|TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance|TestCheckoutQuarantineBlocksMatchingInstanceAndRepo|TestCheckoutQuarantineUnexpiredStaysIsolated|TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe|TestBak1600LegacyHealthAdmitsColabBDINewInstances)$' -count=1 -v
```

Raw result (tail):

```
--- PASS: TestBak1600LegacyHealthAdmitsColabBDINewInstances (0.02s)
--- PASS: TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance (0.01s)
--- PASS: TestCheckoutQuarantineBlocksMatchingInstanceAndRepo (0.01s)
--- PASS: TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe (0.00s)
--- PASS: TestCheckoutQuarantineUnexpiredStaysIsolated (0.01s)
    --- PASS: TestCheckoutQuarantineUnexpiredStaysIsolated/fresh (0.00s)
    --- PASS: TestCheckoutQuarantineUnexpiredStaysIsolated/just-before-ttl (0.00s)
    --- PASS: TestCheckoutQuarantineUnexpiredStaysIsolated/at-ttl (0.00s)
    --- PASS: TestCheckoutQuarantineUnexpiredStaysIsolated/past-ttl (0.00s)
--- PASS: TestCooldownOldInstanceDoesNotBlockNewInstance (0.00s)
--- PASS: TestCooldownLegacyRecordWildcardOnlyForIdentitylessCaller (0.01s)
--- PASS: TestCooldownSameInstanceStillBlocks (0.00s)
--- PASS: TestCooldownExpiredReprobeDoesNotSelfRenew (0.01s)
--- PASS: TestCooldownFailureForNewInstanceResetsOldLedger (0.01s)
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.102s
branch_fixture_rc=0
```

PASS_TO_PASS / truly-dead isolation kept: `TestCheckoutQuarantineBlocksMatchingInstanceAndRepo`
(matching instance+repo active TTL still queues with `checkout_not_ready`),
`TestCheckoutQuarantineUnexpiredStaysIsolated` (fresh/just-before-TTL hard-gated),
`TestCooldownSameInstanceStillBlocks`, plus full `internal/sched` package green below.

## Smoke

### Module `internal/sched` (modified: `colab.go`; key-path interface real call)

Exact command:

```
go test ./internal/sched -count=1
```

Raw result:

```
ok  	github.com/stickland1101/bridge/internal/sched	3.661s
internal_sched_full_rc=0
```

Focused key-path reprobe run too:

```
go test ./internal/sched -run '^TestCooldownExpiredReprobeDoesNotSelfRenew$' -count=1 -v
```

Raw result:

```
=== RUN   TestCooldownExpiredReprobeDoesNotSelfRenew
--- PASS: TestCooldownExpiredReprobeDoesNotSelfRenew (0.01s)
PASS
ok  	github.com/stickland1101/bridge/internal/sched	0.029s
sched_selfrenew_pass_rc=0
```

### Module `cmd/acp-remote` (net diff unchanged; related checkout gate real interface regression)

Exact command:

```
go test ./cmd/acp-remote -run '^(TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered|TestCheckoutGateQuarantinesUnreachableOrigin|TestCheckoutGateQuarantinesDamagedNonGitDirectory|TestCheckoutGateAllowsReadyLease)$' -count=1 -v
```

Raw result (tail):

```
--- PASS: TestCheckoutGateAllowsReadyLease (0.02s)
--- PASS: TestCheckoutGateQuarantinesDamagedNonGitDirectory (0.01s)
--- PASS: TestCheckoutGateQuarantinesUnreachableOrigin (0.01s)
--- PASS: TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered (0.01s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.055s
remote_checkout_rc=0
```

Startup/build real run:

```
go build -o /tmp/lane-ear-20261218/acp-remote ./cmd/acp-remote && /tmp/lane-ear-20261218/acp-remote -h
```

Raw result:

```
build_rc=0
acp_remote_help_rc=0
Usage of acp-remote:
  -adapter string
    	远端 adapter 可执行文件路径
```

## 新问题 / New issues

1. **6090 (`d92ede1`) `cmd/acp-remote` fixture is red on its own branch.**
   - Symptom/evidence: on detached worktree `d92ede1`,
     `go test ./cmd/acp-remote -run '^TestMigrationTerminalCooldownBacksOffAndResumes$' -count=1 -v`
     → `rc=1`, `resumed` false, `lines=[... MIGRATE-TERMINAL-BACKOFF wait=380ms thaw=...]`.
     Cause: `coolingRunner` stores `time.Now().Add(time.Second).Unix()` (truncated to whole
     seconds), while the fixture sets `thaw := time.Now().Add(time.Second)`; terminal backoff
     wakes ~380ms later at the whole-second boundary, still before `thaw`, so `admitFn` returns
     the target instead of `nil`.
   - Impact: 6090's migration terminal-backoff fixture cannot be used as smoke evidence; it is
     unrelated to this P0 sched scope and was excluded from this branch.
   - Suggestion: fix the fixture to derive `thaw` from `time.Unix(CooldownUntil, 0)` (with a
     small margin) or align `coolingRunner` to whole seconds before treating 6090 as settled.
2. No other new issues in this lane. No merge to `main`, no deploy, no source-branch deletion
   attempted (own fix branch is the deliverable).

QUARANTINE-COOLDOWN-AUTOCLEAR-DONE
