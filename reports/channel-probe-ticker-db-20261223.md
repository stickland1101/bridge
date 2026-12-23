# CHANNEL-PROBE-TICKER-DONE

- Date: 2026-12-23
- Branch: `feat/channel-probe-ticker-db-20261223`
- Base: `origin/beta` = `bf580c5c` (moved from `fff788b0` during the lane; patch re-applied cleanly)
- Branch head at settlement: `1a254e3d5e06da7ec694b9eee8ad690f9b783049`
- Isolated checkout: `/work/bridge-cptdb-r3-9cc65fa9` (standalone local-seeded clone, unique suffix `9cc65fa9`; session tmp `/tmp/cptdb-9cc65fa9`)

## Gate0

`hostname` = `ad3977f46805` (not the control-plane `hcss-ecs-47d5`) and `/work` exists, so the lane is in the sandbox and not blocked.

## Registration surface

| Surface | Change | Detail |
|---|---|---|
| lifecycle registry | yes, 1 row | `docs/lifecycle-registry.md`: `channel-probe-ticker-db-shadow`, Type `shadow`, Owner `router`, Found `2026-12-23`, Expires `2026-12-24` (`shadow.exit_date=2026-12-24`, base 2026-12-21 +3d), explicit cutover/delete exit path. Validator rc=0. |
| env | none | No new env var is read or written. The acceptance script sets local dummy `SMOKE_*` variables only for the fake upstream; they are test fixture values, not a product surface. |
| schema | none | Decisions are stored in the already-bounded `channel_probe_ticks.summary_json` (64 KiB cap). No migration, table, column, index or schema version change. `channel_probe_ticks` / `channel_probe_results` already exist on beta. |
| other registries | none | No deploy, systemd, cron, compose or router registry entry is added. |

## Clone / dual URL shape

- Configured `origin` fetch: `https://github.com/stickland1101/bridge.git`
- Configured `origin` pushurl: `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- The sandbox has no usable GitHub credential for a direct fetch (credential helper returns nothing; the host-global `insteadOf` maps github to the broker). To avoid using the broker as a fetch source, objects were seeded from the existing local `/work/bridge` object store into a standalone clone; no broker fetch was used for objects. Push used the broker pushurl and kept `ref_allow` (`git push` rc=0).
- Session migration repeatedly removed `.git` from worktree checkouts, so the durable shape is a standalone clone with `.git` inside the directory. Recovery bundles under `.bridge-preserve/` were applied with `git apply`; no work was redone from scratch.

## Fail-first (red -> green)

Red 1, before implementation (new tests compile against the old API):

```text
internal/channelhealth/ticker_decision_test.go:29:14: tick.Decisions undefined (type bridgedb.ChannelProbeTick has no field or method Decisions)
internal/keepersnap/channel_probe_decision_test.go:28:22: undefined: bridgedb.MarshalChannelProbeSummary
internal/keepersnap/channel_probe_decision_test.go:63:27: snap.ChannelProbe.Decisions undefined (type bridgedb.ChannelProbeSummary has no field or method Decisions)
FAIL	github.com/stickland1101/bridge/internal/channelhealth [build failed]
FAIL	github.com/stickland1101/bridge/internal/keepersnap [build failed]
rc=1
```

Red 2, the real acceptance against a binary built from `origin/beta` (no implementation):

```text
CHECK OK row_growth: ticks +2 results +16 total +18 (12-24)
CHECK FAIL decision_log: latest tick decisions=0, want 3: {}
CHECK FAIL keeper_read: keeper tick_id=accept-2
RESULT FAIL 2 check(s)
rc=1
```

Green, same acceptance against this branch:

```text
$ bash scripts/acceptance/channel-probe-ticker-db-20261223/run.sh
MARKER CHANNEL-PROBE-TICKER-DONE
=== row_growth
CHECK OK row_growth: ticks +2 results +16 total +18 (12-24); tick=accept-2 ... results=8 decisions=3
=== decision_log
CHECK OK decision_log: 3 decisions persisted; 402 event closed->open reason=probe_failed
=== keeper_read
CHECK OK keeper_read: status=ok tick=accept-fail-1 decisions=3 db-unchanged strace SKIP
=== shadow_exit
CHECK OK shadow_exit: channel-probe-ticker-db-shadow shadow expires 2026-12-24（shadow.exit_date=2026-12-24; base 2026-12-21 +3d）; validator rc=0
CHECK SKIP keeper_read: strace unavailable; Go guard test still forbids net imports
RESULT PASS CHANNEL-PROBE-TICKER-DONE rc=0
rc=0
```

`strace` is not installed in the current sandbox, so the runtime syscall trace is an explicit SKIP. The keeper no-probe guard test still passes: it rejects direct `net`/`net/http` imports, the `channelhealth` import and calls to `ProbeAll`/`RunProbeTick`/`RunProbeTicker` in `internal/keepersnap`. The acceptance also proves the keeper did not modify the DB (hash and row counts unchanged) and reads only the latest tick.

## Smoke / real startup

- Acceptance (above) builds the real `cmd/bridge` binary, starts the real `channel-health-ticker` twice against a local fake upstream, then starts the real `bridge snapshot` keeper path. It checks actual row growth, the persisted decision log, a real 402 transition event file, keeper decision consumption and an unchanged DB hash. This is a real startup/key-path/interface call, not unit-only.
- Existing probe regression smoke, real binary:

```text
$ go build -o /tmp/cptdb-9cc65fa9/bridge-r3 ./cmd/bridge
$ bash test/channel_health_smoke.sh /tmp/cptdb-9cc65fa9/bridge-r3
...
=== 10. no secret/raw response body in outputs, state, events, or configs ===
SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed
smoke_rc=0
```

## PASS_TO_PASS

All run in the isolated checkout; `TMPDIR=/tmp` is used for the cmd/bridge suite because one pre-existing test rejects the session tmp path as outside its sync roots.

```text
$ go test ./internal/channelhealth ./internal/keepersnap -count=1
ok  	.../internal/channelhealth
ok  	.../internal/keepersnap
rc=0

$ TMPDIR=/tmp go test ./internal/bridgedb ./cmd/bridge -count=1
ok  	.../internal/bridgedb
ok  	.../cmd/bridge
rc=0

$ TMPDIR=/tmp go build ./...
build_rc=0
$ TMPDIR=/tmp go vet ./...
vet_rc=0
```

The full `cmd/bridge` suite initially failed only at `TestCmdSyncPushPull` with `403 Forbidden: path outside allowed roots: .../sessions/tmp/...`; rerunning with `TMPDIR=/tmp` passes, confirming it is the session tmp location, not this change.

## Lifecycle resource list and coverage

Resources created or consumed by this feature:

1. `channel_probe_ticks` rows (append-only, bounded summary + decision log).
2. `channel_probe_results` rows (one per channel per tick, FK-like `tick_id`).
3. Breaker state JSON at the configured state path (existing probe writer).
4. Transition event JSON files under the inbox root (existing probe writer; referenced by `event_path`).
5. `bridge channel-health-ticker` CLI process and its DB writer.
6. Keeper `snapshot` field `channel_probe` (read-only view).
7. One lifecycle registry shadow row, exit `2026-12-24`.
8. Acceptance temp directory (removed on success; `--keep` preserves it).

Coverage:

| Case | Coverage |
|---|---|
| nonexistent | Covered. Keeper on a missing DB returns explicit `no_data` (test + code path); ticker creates the DB through `bridgedb.Open` on cold start. |
| empty | Covered by the acceptance cold start: fresh empty dir, empty DB, first two ticks produce 18 rows. Keeper on a zero-byte DB is `no_data`, not fake zeros. |
| old-version | Covered by design. No new migration was added; a DB without `channel_probe_ticks` returns `no_data` (the keeper checks `sqlite_master` before querying). Existing bridgedb migrations/`VerifySchema` own older schemas. |
| half-done | Covered by design. A tick and all its result rows are written in one transaction, so a crash cannot leave a tick without its results; a rolled-back transaction leaves no row. |
| broken | Code path returns `status=error` and an error instead of a synthesized healthy view. Not exercised in acceptance. |
| permission-error | Code path returns `status=error` for an unreadable DB. Not exercised because the lane runs as root and root bypasses mode bits. |
| disk-full | Writes return the SQLite error through `RecordChannelProbeTick`; the ticker exits non-zero and the transaction does not leave a partial tick. Not exercised (would require a tiny tmpfs). |
| concurrent-start | SQLite serializes writers and `bridgedb.Open` waits with `WriterLockTimeout: 5s`; no new lock or singleton was introduced. Not exercised in acceptance. |

Cold-start canary: the acceptance starts from an empty temp directory with no DB, no state and no inbox, so the empty/nonexistent canary is a real binary run.

## File-overlap conflicts with in-flight branches

Checked during recon at the earlier base (branch refs were not re-fetched after migration because this lane does not use the broker as a fetch source):

- `fix/channel-health-wire-1218-20261223`: `internal/channelhealth/{gate,probe,status,types}.go` - no overlap with our `ticker.go` / ticker test.
- `fix/channel-health-router-consume-20261223`: `internal/router/router.go`, `internal/client/client.go`, `internal/channelhealth/gate.go`, `test/channel_health_router_smoke.sh` - no overlap.
- `fix/channel-health-wiring-r2-20261223`: docs/report only - no code overlap; our registry row is the only shared doc surface to watch.
- `fix/channel-health-next-0848-20261223`: no remaining channel-health diff observed - no overlap.
- `fix/channel-health-probe-ticker-20261223` (already merged): the original ticker implementation is on beta; this lane adds the decision log, keeper decision view, guard test, acceptance and registry row on top.

## New issues

None in the product change. Environment-only notes: direct GitHub fetch has no credential in this sandbox; session migration removed `.git` from worktree checkouts (recovered from `.bridge-preserve` bundles); `strace` is unavailable here, so the keeper no-TCP proof is the Go guard plus the unchanged-DB check.

## Disk guard

`df -h /work`: `overlay 8.0T 5.6T 2.5T 70% /`. Isolated clone is 63 MiB; no workspace bloat. No deleted-open check was needed.

## Branch head self-check

```text
$ git ls-remote origin refs/heads/feat/channel-probe-ticker-db-20261223
1a254e3d5e06da7ec694b9eee8ad690f9b783049	refs/heads/feat/channel-probe-ticker-db-20261223
$ git rev-parse HEAD
1a254e3d5e06da7ec694b9eee8ad690f9b783049
```

The read-only ref advertisement matches the local head. No direct push to `main` or `beta` was made; the branch is for the beta merge train.
