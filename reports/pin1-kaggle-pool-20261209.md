# PIN-1 Kaggle 池落点修复报告 (2026-12-09)

Lane: fix/pin1-kaggle-pool-20261209 (branch-only, no main merge, no deploy)
Remote: https://github.com/stickland1101/bridge.git (ls-remote 核对, rc=0)
Branch creation base: origin/main 497bc7e94f3311f416ff59ab4d14075acf8b9f6c
Premise main at bilateral time: 038d5150820aad7194732f61b0118d245bae8aa0
Code checkpoint: 88d331f8b108366eed0ab5c6254091314f447069 (skeleton 2ffc0b9 之上)

## Gate0
- `mkdir -p ~/.config/git`, copy staging credentials to ~/.config/git/credentials,
  `chmod 600 ~/.config/git/*`; `git ls-remote https://github.com/stickland1101/bridge.git HEAD` rc=0.
- Supervisor-proven background not re-investigated: S5 PASS,
  floor.include_leased_pools=true; cost dispatch lands Colab when healthy (expected);
  strict pin to a Kaggle lease was unreachable (2026-12-09 22:44 conv4335):
  BRIDGE_PIN_LEASE=kaggle-balsercamps-5:balsercamps/bridge-kaggle-balsercamps-5-20261209T023733:<updated>

## Root cause (confirmed in code)
- backends.json has ONE generic row `kaggle` (kind=kaggle); executors dir has only
  `kaggle.json` (19020) and `kaggle-probe.json` (kind=colab,19018). Lease backend
  names are kaggle-balsercamps{,-2,-3,-4,-5}; no per-lease executor policy/port.
- leasedPoolTarget builds portByLease by executor policy Name; lease names have no
  policy, so direct probes are all skipped -> cands=0 -> pool path undecided ->
  falls back to single-lease path. (kaggle-probe kind=colab walks the colab pool, no hit.)
- Single-lease strict filter required row name == pin.Backend (`kaggle` !=
  `kaggle-balsercamps-5`) -> filtered with pin_mismatch, unreachable.
- Deeper contradiction: PinMatchesLease requires pin.Backend == lease.Backend
  (kaggle-balsercamps-5), while the row filter required pin.Backend == row name
  (kaggle). Both cannot hold for Kaggle. Colab is unaffected because row name ==
  lease backend there.
- Targeted baseline on premise main reproduces verbatim (see bilateral section):
  `仅允许租约 kaggle-balsercamps-5，当前后端 kaggle 被过滤`.

## Options evaluated

### (a) Pool-aware pin backend semantics — ADOPT
- When pin.Backend names a live lease in the row's leased kind, the generic row
  (e.g. `kaggle`) is a valid entry point for that lease; row filter becomes
  pool-aware, then generation + sampled-lease consistency decide admission.
- Why: minimal, single-package (internal/preflight only, +101/-5), reuses the
  already-sampled row health, preserves Colab semantics exactly (row name ==
  lease backend is the first branch), no-pin path untouched.
- Integrity guard: admission is NOT granted by lease-file existence alone.
  The sampled executor identity must not contradict the pin (see Implementation).

### (b) Per-lease executor policies for Kaggle leases — REJECT (follow-up)
- Generating kaggle-balsercamps-N.json sharing tunnel ports 19018/19020 makes
  portCount>1, which existing code deliberately treats as untrustworthy for
  direct probes (leaseDirectURL also refuses shared ports), so probes would
  still be skipped and nothing changes.
- Real per-lease tunnels need relay registration names per lease on the
  executor/controller side (outside this repo), a much larger change.
- Follow-up (separate lane): per-lease relay registration + per-lease executor
  policies with distinct ports, then pool direct-probe path decides for Kaggle
  without single-lease fallback.

### (c) Alternatives considered — REJECT
- Rewrite pin.Backend to generic `kaggle` at parse time: loses specific lease
  identity (balsercamps-5 vs -3), generation/runtime checks degrade to
  backend-generic, strict pin could silently land on any current Kaggle lease.
- Synthesize pool candidates from the generic kaggle.json policy: needs the
  same sampled-identity corroboration, but touches pool cache/probe semantics;
  the single-lease fallback already has the sampled health, so it is smaller
  and safer to fix the fallback.

## Implementation (internal/preflight/preflight.go only, +101/-5)
- `strictPinAllowsBackendRow(mgr, kind, rowName, pin, now)`: strict row gate.
  Row name == pin.Backend (existing Colab semantics) OR pin.Backend names a
  live lease in that row's kind (LiveLeasesForPoolKind: active/starting,
  unexpired, not degraded/draining). Resident rows (kind="") and nil lease
  state never extend: byte-identical legacy behavior.
- `pinLeaseForSampledRow(mgr, kind, rowName, health, sampledLease, pin, now)`:
  1. Sampled lease itself matches pin -> return it (Colab/pooled path unchanged).
  2. Else resolve pinned lease in the live pool by pin.Backend and run the
     existing PinMatchesLease (backend + runtime_id + generation) on it, so
     generation mismatch yields the precise generation reason.
  3. Corroboration: sampled/health runtime_id == pin.RuntimeID, OR sampled
     lease is the generic row synthetic lease with NO identity at all
     (then pinned-lease expiry gates min_remaining/drain_before are re-checked
     with the same policy thresholds). Admit with Target.Lease = pinned lease.
  4. Sampled lease is a different named lease (tunnel serves balsercamps-4,
     pin is -5): reject. Strict pin never silently lands on the wrong lease.
- Strict rejection code: pin_generation_mismatch only when the failure reason
  is generation; otherwise pin_mismatch (previously hardcoded generation).
- Pool path (leasedPoolTarget) untouched: when per-lease probes exist it still
  decides as before; this fix only repairs its undecided fallback.
- Downstream: leaseDirectURL(lease.Backend) finds no kaggle-balsercamps-5.json
  and falls back to the row URL (current tunnel), which is the correct target
  when the lease view + sampled health corroborate the pin.

## Tests — new Kaggle cases (internal/preflight/pin_kaggle_pool_test.go)
Fixture reproduces production shape: one generic `kaggle` row, only
`kaggle.json` executor policy, live leases kaggle-balsercamps-4/-5,
generation via `updated` fallback (EffectiveGeneration), as in the real pin.
1. TestChooseStrictPinKaggleHit — strict pin hits -5 (generation=updated): admitted.
2. TestChooseStrictPinKaggleHitWithWant — Want=kaggle + pin -5: admitted.
3. TestChooseStrictPinKaggleGenerationMismatch — generation+999: rejected,
   code pin_generation_mismatch, reason contains "generation".
4. TestChooseStrictPinKaggleSampledOtherLeaseRejected — tunnel serves -4,
   pin -5: rejected pin_mismatch, no false admission.
5. TestChooseStrictPinKaggleGenericSampledNoRuntimeID — health without
   runtime_id: admitted with Target.Lease upgraded to pinned -5.
6. TestChooseNoPinKaggleRowUnchanged — no pin: same selection as before.

## Directed tests (candidate, detached, polled)
- `go vet ./internal/preflight/ ./internal/sched/` -> vet_rc=0
- `go test ./internal/preflight/ ./internal/sched/ -count=1 -v` -> EXIT=0
  ok preflight 18.326s, ok sched 2.510s, 310 PASS, 0 FAIL.
- All 6 new Kaggle tests PASS; Colab pin regression PASS:
  TestChooseStrictPinHit, TestChoosePinGenerationMismatch,
  TestChoosePreferPinHit, TestWaitStrictPinTimeout,
  TestPoolDecidePin* (sched), TestPinLeaseMatchGeneration,
  TestFilterLeasesForPinStrict.
- Toolchain: go1.27.5 linux/amd64 (go.mod requires go 1.27), installed locally
  because the executor image had no Go toolchain.

## Bilateral comparison (premise main@038d515 vs candidate)
- Premise note: 038d515 is one `ci: retrigger` commit on top of 497bc7e;
  `git diff --stat 497bc7e..038d515` is empty (identical tree), so the
  candidate base and premise main code trees match exactly.
- Full suite, both detached + polled to completion:
  candidate: `go test ./... -count=1` -> EXIT=0
  baseline:  `go test ./... -count=1` -> EXIT=0
  Both: 48 ok packages, 0 FAIL; preflight 19.739s vs 19.050s,
  sched 4.280s vs 4.275s (timing only).
- Package symmetric diff (parsed ok/FAIL/? status per package, verbatim):
  candidate packages=52 baseline packages=52
  candidate-only: []
  baseline-only: []
  status diffs: []
  candidate FAIL pkgs: []
  baseline FAIL pkgs: []
  Classification: no red on either side; no script-error, no test-failure.
- Targeted bilateral (same 10 tests; baseline tree + only the new test file):
  baseline EXIT=1:
    --- FAIL: TestChooseStrictPinKaggleHit
    --- FAIL: TestChooseStrictPinKaggleHitWithWant
    --- FAIL: TestChooseStrictPinKaggleGenericSampledNoRuntimeID
    --- PASS: TestChooseStrictPinKaggleGenerationMismatch
    --- PASS: TestChooseStrictPinKaggleSampledOtherLeaseRejected
    --- PASS: TestChooseNoPinKaggleRowUnchanged
    --- PASS: TestChooseStrictPinHit (Colab)
    --- PASS: TestChoosePinGenerationMismatch (Colab)
    --- PASS: TestChoosePreferPinHit (Colab)
    --- PASS: TestWaitStrictPinTimeout
  Baseline failure verbatim reason:
  `strict pin kaggle-balsercamps-5:...:1765261200：仅允许租约 kaggle-balsercamps-5，当前后端 kaggle 被过滤`
  Candidate: same tests all PASS (directed run above). This is the exact
  production failure reproduced on premise main and fixed on candidate.

## Files changed
- internal/preflight/preflight.go (+101/-5): pool-aware strict row gate +
  sampled-lease pin resolution with anti-false-admission corroboration.
- internal/preflight/pin_kaggle_pool_test.go (new): 6 production-shape tests.
- reports/pin1-kaggle-pool-20261209.md: this report.
- No sched/client/cmd changes; no control-plane config, no deploy, no main merge.

## Conclusion
Strict pin can now pin a pi-remote session to a specified Kaggle lease
(backend row `kaggle` + lease `kaggle-balsercamps-N` + generation=updated),
with generation mismatch rejected with pin reason and wrong-lease tunnels
rejected. Colab pin semantics and no-pin dispatch are unchanged (bilateral
full-suite symmetric diff empty). Option (b) remains a follow-up lane.
PIN1-KAGGLE-DONE
