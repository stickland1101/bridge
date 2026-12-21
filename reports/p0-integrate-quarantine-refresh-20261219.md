# P0 integrate quarantine refresh / zombie closeout settlement (2026-12-19)

## Conclusion

**NO-OP / already absorbed in `main`.** Branch `fix/p0-integrate-quarantine-zombie-20261219` at
`b4b9d08de6f57cee10df422884a9e33372b1a3f2` is already contained in `main` at
`7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` via PR #38. No source replay or semantic
conflict resolution is required; this branch adds only this settlement report.

Marker: `P0-INTEGRATE-QUARANTINE-REFRESH-DONE`

## Gate0

- Hostname: `9a6d10f0bbfa` (not `hcss-ecs-47d5`).
- `/work/bridge` exists and is a git repository (`git rev-parse --show-toplevel` →
  `/work/bridge`); it was treated read-only and left untouched.
- Origin credentials route through the capability broker rewrite (host
  `code.stickland.top`), with GitHub HTTPS/SSH `insteadOf` rewrites verified; no credentials
  are recorded here.
- Free space on `/`: `107814892` KiB (~102.8 GiB) ≥ 20 GiB.
- Work performed in isolated shallow clone `/work/bridge-p0refresh-0548`.

## Ancestry / uniqueness proof

- `main` (clone base): `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`
  (`Merge pull request #38 from stickland1101/fix/p0-integrate-quarantine-zombie-20261219`)
  with parents `3300bdce6889d77d0024065ecf69e089a75a8996` and
  `b4b9d08de6f57cee10df422884a9e33372b1a3f2`.
- `git rev-list --count 7d80b3e..b4b9d08` → `0` (`b4b9d08` is an ancestor of `main`).
- `git merge-base 3300bdc b4b9d08` → `3300bdce6889d77d0024065ecf69e089a75a8996`.
- PR #38 merge diff: 11 files changed, 1325 insertions(+), 6 deletions(-), covering the
  quarantine/cooldown auto-clear and zombie closeout work. Because the branch is fully
  ancestor-contained, there are no unique commits left to rebase and no conflict hunks to
  resolve; replaying would duplicate already-merged logic.

## Smoke / verification

All commands run in `/work/bridge-p0refresh-0548`; return codes are desensitized shell exit
statuses (no credentials in logs).

- Focused Go tests: `go test ./internal/sched -run '^(TestCooldownExpiredReprobeDoesNotSelfRenew|TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance|TestCheckoutQuarantineBlocksMatchingInstanceAndRepo|TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe|TestCheckoutQuarantineUnexpiredStaysIsolated)$' -count=1` → rc `0` (`ok ... 0.176s`);
  `go test ./cmd/acp-remote -run '^(TestCheckoutGateAllowsReadyLease|TestCheckoutGateQuarantinesUnreachableOrigin|TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered|TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable|TestMigrationPoolWS1006TargetsHealthyPeer)$' -count=1` → rc `0` (`ok ... 3.384s`).
  Covered expired read-only reprobe clear, unexpired quarantine retention, matching
  instance/repo blocking, old-instance non-blocking, reachable/unreachable reprobe
  renewal, cooldown non-self-renewal, and healthy-peer migration admission.
- Package suites: `go test ./internal/sched -count=1` → rc `0` (`ok ... 8.161s`);
  `go test ./cmd/acp-remote -run '^(TestCooldown|TestCheckoutGate|TestMigrationPool)' -count=1` → rc `0` (`ok ... 3.576s`).
- Zombie closeout unit coverage: `go test ./internal/sched -run '^(TestZombie|TestCloseZombie)' -count=1` → rc `0` (`ok ... 0.110s`), covering min-age floor, live-connection skip, growing/recent transcript skip, missing transcript, dry-run, fail-closed list/snapshot errors, max-close limit, and update-error warning.
- Real binary build: `go build -o /tmp/lane-refresh0548/bin/bridge ./cmd/bridge` → rc `0`; `go build -o /tmp/lane-refresh0548/bin/acp-remote ./cmd/acp-remote` → rc `0`.
- Real-binary zombie closeout acceptance: `go test ./cmd/bridge -run '^TestZombieSessionClosedViaOfficialAPI$' -count=1 -v` → rc `0` (`ok ... 10.495s`). The test builds and invokes the real `bridge` binary (`bridge sched close-zombies -apply ...`) against a fake codeg HTTP API; observed output `candidates=1 closed=1 would_close=0 verified=1` with `in_progress->cancelled` and audit JSONL written.
- Real-binary quarantine reprobe smoke: temporary `go test ./cmd/acp-remote -run '^TestSmokeRealBinaryQuarantineReprobe$' -count=1 -v` → rc `0` (`ok ... 4.126s`). Harness built/launched the real `acp-remote` binary against the real bridge server handler with a local health stub, seeded an expired checkout quarantine plus old cooldown ledger, and drove `initialize` + `session/new`; observed `DISPATCH-CHECKOUT-REPROBE-CLEARED` and `DISPATCH-CHECKOUT-CLEARED`, verified the quarantine fields were cleared while `ConsecutiveFailures=2` and the cooldown timestamp were preserved. Temporary smoke test file was removed afterward and is not committed.

## New issues

None.

## Push / branch hygiene

- Settlement branch: `fix/p0-integrate-quarantine-refresh-20261219` created from `main`
  (`7d80b3e`), containing only this report.
- `main` and `beta` were not pushed; no branches were deleted; no temporary smoke test remains.
