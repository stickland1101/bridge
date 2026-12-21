# Fault injection, three scenes (BRIDGE-FAULT-INJECT)

- Lane: `lane-fault-1447`
- Branch: `fix/bridge-fault-injection-3scenes-20261221`
- Base: `origin/beta` at lane start `ed80073e102e325f1c8a5205282f73efa3220c34`
- Marker: `BRIDGE-FAULT-INJECT-DONE`
- Scope: fixtures + one script entry only. No production logic changed.

## Gate0 (positive landing check)

| Check | Value | Verdict |
| --- | --- | --- |
| hostname | `82be358eead6` | OK (not control plane `hcss-ecs-47d5`) |
| `/work` | exists, `bridge-fault-1447` is a git work tree | OK |
| remote | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | OK (broker, not github.com) |
| insteadOf | `https://github.com/` and `git@github.com:` -> `https://code.stickland.top/.../git/github/` | OK |
| disk | overlay 108G, 104G avail, 4% used | OK |

No credential value was read, logged or committed. The fixture only uses the
synthetic string `fixture-token`; the probe backend is a loopback `httptest`
server and the broker is a throw-away unix socket under `t.TempDir()`.

## Baseline and sequencing guard

`git ls-remote origin refs/heads/beta refs/heads/main` was run twice:

- lane start: `beta = ed80073e102e325f1c8a5205282f73efa3220c34` (base of this branch)
- re-check before report: `beta = a015bef7a73be2d433876340692c1ff3d6e44e93` (advanced; not merged)
- `main = f3d96344f2c4161f9efa5454f066d4bbc948657c`

The branch is based on the frozen lane-start SHA and does **not** merge
`beta`/`main`. Only this branch was pushed; nothing was deployed and the merge
queue was not touched. PR#51 backpressure sequencing from the lane brief was
respected: no merge-queue/promoter/defaults/config-load files were modified.

Files touched (all new, none shared with 7483/7454/7482/7461/7494/7495/7491/7487):

- `scripts/acceptance-fault-injection-3scenes-20261221.sh`
- `scripts/acceptance/fault-injection-3scenes-20261221/fault_inject_3scenes_test.go.fixture`
- `reports/fault-injection-3scenes-20261221.md` (this report)

## Reused fixture forms (no second harness)

- `go test -overlay` with a `.fixture` `_test.go` outside the tree: same form as
  `scripts/acceptance/zombie-freeze-20261221/acceptance.sh` (7461).
- Tri-state `PASS | FAIL | UNKNOWN` per case, TSV summary: same form as
  `scripts/coldstart-canary` (7471). Missing test event or `skip` maps to
  UNKNOWN, never PASS.
- Unified result JSON (`run` / `cases` / `conclusion`) is exactly the document
  ingested by `bridge db check-ingest -format unified` from
  `fix/check-tracking-db-20261221` (7476). The report is a single entry with
  `--json`, `--artifact-dir`, `--timeout`, `--fixture`, `--keep`, like the
  `check.sh` entry (7477) but without starting a parallel check framework.

## Three scenes and real results

Each scene runs against the current code first; FAIL is a legal product and
UNKNOWN is never counted as PASS.

| Scene | What is asserted | First run (`ed80073e`) | Final run |
| --- | --- | --- | --- |
| 1 pool-all-dead | dead/draining/expired/degraded targets are rejected (no fake OK); admission rechecks with backoff and **resumes** when one backend returns; a still-dead pool ends bounded with the rejection reason, no invented target, no context cancel | PASS | **PASS** |
| 2 deploy-window | absent cred-broker admin socket is a deploy-window reason; a queued spawn is **held** until the socket appears, then resumes; a real outage ends at the deadline with zero targets (no lease burn / no dropped session, the 6246 shape); long-path edge | FAIL | **FAIL** (edge only; core PASS) |
| 3 broker-death | 408/425/429/5xx are transient; 400/401/403/404/410/422 are deterministic; exponential backoff is capped at 30s; a fake probe backend returns 503 -> transient, 200 advertisement -> OK, 401 -> denied; transient retries are finite | PASS | **PASS** |

Per-test final state (`go test -json`):

```text
pass TestAcceptanceFaultInjectPoolQueuesThenResumes      0.04
pass TestAcceptanceFaultInjectPoolBoundedNoFakeOK        0.17
pass TestAcceptanceFaultInjectDeployResumes              0.10
pass TestAcceptanceFaultInjectDeployBounded              0.15
fail TestAcceptanceFaultInjectDeployLongSocketPathNoBurn 0.00
pass TestAcceptanceFaultInjectBrokerDeath                0.16
```

### Scene 2 red: culprit path

An unix socket path above the kernel limit (108 bytes) is a configuration
error. `cmd/acp-remote/cred_deploy_hold.go`:

- `credPlaneDialTransient` only accepts `ENOENT`, `ECONNREFUSED`, `EAGAIN` and
  timeout. `ENAMETOOLONG`/`EINVAL` are not transient.
- `credPlaneUnavailableReason` therefore returns `""` (read as "broker ready").
- `holdForCredPlane` returns true and `awaitAdmission` hands the lease to the
  spawn, which can only burn `capability_unavailable` and lose the session
  (the 6246 shape documented in `cmd/acp-remote/main.go` near the deploy-hold
  branch).

The first full run actually hit this through the deep session `TMPDIR`
(113-byte socket path) in the bounded test. The test names were shortened so
the core deploy-window cases no longer depend on `TMPDIR` length, and the edge
is now an explicit, deterministic case with a >108-byte path. Per the lane
constraint ("do not opportunistically fix production logic") this stays red
and is registered as a follow-up, not repaired here.

## Smoke evidence (commands, rc, raw, duration)

All commands were run in `/work/bridge-fault-1447` on the branch.

1. First run of current code (before fixture hardening):

```text
$ time scripts/acceptance-fault-injection-3scenes-20261221.sh . --artifact-dir /tmp/lane-fault-1447/artifacts
...
    zz_fault_inject_3scenes_test.go:168: BURN: 1 target(s) handed out while the broker was down
--- FAIL: TestAcceptanceFaultInjectDeployWindowBoundedNoCapabilityBurn (0.00s)
...
go-test rc=1 duration_ms=160629
scene1-pool-all-dead   PASS  220
scene2-deploy-window  FAIL  110
scene3-broker-death   PASS  180
SCRIPT_RC=1
real 2m43.046s
```

2. Final run (fixture names shortened, explicit long-path edge):

```text
$ time scripts/acceptance-fault-injection-3scenes-20261221.sh . --artifact-dir /tmp/lane-fault-1447/artifacts-final
...
go-test rc=1 duration_ms=15165 raw=/tmp/lane-fault-1447/artifacts-final/fault-inject-3scenes.go-test.log
scene1-pool-all-dead   PASS  210  cmd/acp-remote
scene2-deploy-window  FAIL  260  cmd/acp-remote --- TestAcceptanceFaultInjectDeployLongSocketPathNoBurn [fail] ---
scene3-broker-death   PASS  150  cmd/acp-remote
conclusion=FAIL json=/tmp/lane-fault-1447/artifacts-final/fault-inject-3scenes.json
SCRIPT_RC=1
real 0m16.296s
```

3. Tri-state self-test (deliberately broken overlay fixture):

```text
$ time scripts/acceptance-fault-injection-3scenes-20261221.sh . \
    --fixture /tmp/lane-fault-1447/broken.fixture --artifact-dir /tmp/lane-fault-1447/artifacts-unknown
...
go-test rc=1 duration_ms=2080
scene1-pool-all-dead   UNKNOWN  0  cmd/acp-remote FAIL github.com/stickland1101/bridge/cmd/acp-remote [setup failed]
scene2-deploy-window  UNKNOWN  0  cmd/acp-remote FAIL github.com/stickland1101/bridge/cmd/acp-remote [setup failed]
scene3-broker-death   UNKNOWN  0  cmd/acp-remote FAIL github.com/stickland1101/bridge/cmd/acp-remote [setup failed]
conclusion=UNKNOWN json=/tmp/lane-fault-1447/artifacts-unknown/fault-inject-3scenes.json
SCRIPT_RC=2
real 0m3.468s
```

A build failure yields UNKNOWN with rc 2, never PASS. Exit codes: 0 all PASS,
1 any FAIL, 2 any UNKNOWN.

## PASS_TO_PASS

All green on the branch (run with `-count=1`):

```text
cmd/acp-remote:
  PASS TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow
  PASS TestAwaitAdmissionFailsAfterCredBrokerOutageBudget
  PASS TestDispatchRepoProbeTransientSwitchesLeaseAndRetries
  PASS TestDispatchRepoProbeTransientRetryBounded
  PASS TestDispatchRepoProbeTransientTimeoutReusesCandidatesWithinBudget
  PASS TestDispatchRepoProbeMissingFailsClosedWithoutRetry
  PASS TestCapabilityFailureTerminalNoLocalFallback
  PASS TestCredFailureInDeferredModeRequeues
internal/sched:
  PASS TestColabAdmissionForPoolRejectsAll
  PASS TestColabAdmissionForPoolReservedHandle
  PASS TestColabAdmissionForPoolRejectHasNoHandle
```

## Full flow

Resources touched: two new files (plus this report); one pushed branch; per-run
`mktemp -d` work dir (overlay JSON), artifact dir (unified JSON + raw go-test
log), `t.TempDir()` HOME/sockets, one loopback `httptest` server. The script's
trap removes the work dir; artifacts under `/tmp/lane-fault-1447/` were kept as
evidence. No bridge.db, no control-plane endpoint, no real lease/pool, no
deploy, no merge.

Nonexistent / empty / old / bad:

- absent admin socket -> deploy hold, then resume when it appears (tested)
- empty candidate set -> queue with backoff, no fake OK, bounded end (tested)
- stale lease (expired/draining/degraded) -> rejected with a per-lease reason (tested)
- unusable (too long) socket path -> currently read as ready and lease handed out (FAIL, registered)
- transient probe (503/429/5xx/timeout) -> retry with capped backoff; deterministic (401/403/404/400) -> terminal (tested through the classifier and a fake HTTP backend)
- missing `go`/`python3` -> explicit rc 2 message; bad arguments -> usage, rc 2
- missing artifact dir -> created; existing JSON/raw log -> overwritten per run (no append)
- build failure / missing test event -> UNKNOWN per scene, rc 2 (tested)

Debts (not fixed here):

1. `credPlaneDialTransient`/`credPlaneUnavailableReason` do not surface a
   non-transient dial error as a configuration failure; the deploy hold is
   bypassed and a lease is burned. Follow-up lane needed.
2. The unified JSON is produced but not ingested here: the check DB commands
   live on `fix/check-tracking-db-20261221`, not on this tree. The document
   shape is field-compatible (`run`/`cases`/`conclusion`).
3. The fixture uses the package-internal test seam `acpRunner.admitFn`
   (declared in a `_test.go`). If that seam is removed the fixture fails to
   build and is reported UNKNOWN, not silently skipped.
4. Unix socket tests are path-length sensitive; names are kept short and the
   long-path case deliberately exceeds the limit.
