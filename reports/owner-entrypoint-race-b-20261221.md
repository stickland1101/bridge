# owner-entrypoint-race-b-20261221 (lane B: embedded reconciler-owner in dash)

Marker: `OWNER-ENTRYPOINT-RACE-B-DONE`

## Problem (same facts as lane A)

Deployment `6e16c99` succeeded, but five acceptance tables in `bridge.db`
(`lanes`, `lane_events`, `dynconc_ticks`, `dynconc_state`, `dynconc_metrics`)
are at 0 rows. 7540@`25067a6` added a working `bridge reconciler-owner`
subcommand; 7571@`8c9cd79` added an entrypoint/healthcheck/compose service, but
lane B's directive is the **embedded route**, not a new container/service.

## Evidence: 7540/7571 gap and owner code

- `25067a6` only adds `cmd/bridge/reconciler_owner.go` + main dispatch + tests
  + report; no deploy/compose/systemd/Dockerfile change. Cold-start CLI works
  only when invoked manually.
- `8c9cd79` wires a **separate** `reconciler-owner` container, systemd unit,
  entrypoint and healthcheck. This is lane A's approach and adds a new resident
  process; lane B must not ship it as the fix.
- Existing resident `dash` (`cmd/bridge/dash.go`) is guaranteed to start with
  every deployment path (compose `dash`, systemd `bridge-dash`, legacy docker
  run), already mounts the shared state dir rw, and already runs an in-process
  `collect-dash` loop writing to `bridge.db`. It is therefore the embedded host
  with DB write permission.

## Fail-first baseline (base `6e16c990`)

Production dash command/env shape, cold empty temp state dir, no separate
owner container:

```
cmd=/tmp/bridge-owner-b-base dash -listen 127.0.0.1:18765 -interval 10 -history 90 -procs 12 \
  -collect-interval 2s -collect-timeout 2s \
  -state .../home/.local/state/bridge/dash-history.jsonl -queue-state= \
  -events-file .../home/.local/state/bridge/sessions.jsonl \
  -logs-file .../home/.config/bridge/logsources.json \
  -placement .../home/.config/bridge/placement.json \
  -sched .../home/.config/bridge/sched.json \
  -config .../home/.config/bridge/backends.json \
  -relay-control .../home/.local/state/bridge/relay-control.json \
  -relay-status .../home/.local/state/bridge/relay-status.json \
  -creds-broker-socket .../home/.local/state/bridge/cred-broker/admin.sock
env=HOME=<tmp> BRIDGE_CONFIG=<tmp>/home/.config/bridge/backends.json BRIDGE_OS_RELEASE=/etc/os-release BRIDGE_DASH_COLLECT_INTERVAL=2s
dash_rc=0
db_exists=True
count lanes=0
count lane_events=0
count dynconc_ticks=0
count dynconc_state=0
count dynconc_metrics=0
count sessions=0
count leases=0
count events=0
```

The dash loop wrote its schema and collect log lines, but the five owner tables
stayed at 0 rows on the exact production binary/command/env form.

## Embedded fix design

- Add an embedded reconciler-owner subsystem on `cmdDash` startup path.
- Default **on**; single env kill switch `BRIDGE_DASH_OWNER` accepts
  `off|0|false|no|disable|disabled` (and on values
  `1|true|yes|on|enable|enabled`); invalid values fail loudly at startup.
  Interval: `BRIDGE_DASH_OWNER_INTERVAL` then `BRIDGE_RECONCILER_INTERVAL`
  fallback, default `lanelledger.DefaultReconcileInterval` (60s).
- Reuse the existing owner tick implementation (`runReconcilerOwnerTick`),
  not a copy.
- Leader guard: exclusive `flock` lock file next to `bridge.db`
  (`<db>.owner-leader.lock`) via `internal/fslock.TryLock`; a second container
  on the same bind-mounted state dir logs follower state and does not start
  the loop (no double write).
- Startup path runs the first tick before/at startup and exits non-zero with a
  visible error if owner startup fails; periodic ticks log each tick result.
- Graceful stop when dash's signal context is cancelled.
- No new container, no new compose service, no manual cron.

## Pending acceptance

- after-change production form cold start: five tables >0 rows + tick logs.
- restart idempotency; existing sessions/leases/events no regression.
- switch-off: owner does not start + explicit log line.
- single-writer leader test with two instances.
- whole-tree `go build ./...` + `go vet ./...` raw rc/lines.
- Process section (touched resources / absent handling / PLAN debts) and
  new-problems section completed at settlement.


## Implementation (head after fixes)

Commits on `fix/owner-entrypoint-race-b-20261221` (base `6e16c990`):

- `3800a4f` feat: embed reconciler-owner loop in dash with leader guard
- `da21d09` test: cover embedded owner switch, leader lock and cold start
- `d82c5d2` deploy: wire embedded dash owner switch and codeg ro mount
- `66d0d9a` test: add real-binary embedded dash owner smoke
- `0831b52`, `66ea3b0` smoke fixture/workflow fixes
- `56a0a6a` fix: gate CLI `reconciler-owner serve -once` behind the same leader lock

Touched code:
- `cmd/bridge/dash.go`: starts embedded owner on startup path before dash serves
  (`startEmbeddedDashOwner`); startup error prints
  `dash: embedded reconciler-owner startup failed: ...` and exits 1; on server
  exit calls `owner.Stop(); owner.Wait(5s)`.
- `cmd/bridge/dash_owner.go`: embedded loop, env parsing, first tick sync on
  startup path, periodic tick, follower polling (1s), explicit disabled/graceful
  logs, reused `runReconcilerOwnerTick`.
- `cmd/bridge/owner_leader.go`: sidecar flock `<abs db>.owner-leader.lock`
  via `fslock.TryLock`, mode 0600, never unlinked, metadata pid/role/at only.
- `cmd/bridge/reconciler_owner.go`: standalone CLI shares same leader lock
  (including `-once`; busy `-once` fails instead of double-writing).
- Deploy: compose dash gets `BRIDGE_DASH_OWNER: "${BRIDGE_DASH_OWNER:-on}"`
  and read-only `/home/collin/.local/share/codeg` mount; legacy
  `run-control-docker.sh` gets same env + mount; systemd `bridge-dash.service`
  gets `Environment=BRIDGE_DASH_OWNER=on` (dash.env EnvironmentFile can override);
  `control.env.example` documents switch + lock.
- No new container, no new compose service, no cron/systemd unit added.

## After-change acceptance evidence

### Real-binary module smoke (final head `56a0a6a`)

Exact command:
```
cd /work/bridge-owner-b && BRIDGE_BIN=/tmp/bridge-owner-b-new bash scripts/dash-embedded-owner-smoke-20261221.sh 2>&1 | tee /tmp/owner-b-smoke-final.out; echo "SMOKE_RC=${PIPESTATUS[0]}"; wc -l /tmp/owner-b-smoke-final.out
```
Raw result: `SMOKE_RC=0`, `79 /tmp/owner-b-smoke-final.out` (79 raw lines,
`summary failures=0`).

Key raw lines from `/tmp/owner-b-smoke-final.out`:
```
module=cmd/bridge dash embedded reconciler-owner
bin=/tmp/bridge-owner-b-new
git_head=56a0a6a7dba6f8a56ecc6efe4d88636f900ecdb0
script=scripts/dash-embedded-owner-smoke-20261221.sh
=== scenario=default-on-cold-start port=51169 state=/tmp/owner-b-smoke.ZGWUcl/cold ===
PASS: s1 dash /healthz responds 200
PASS: s1 embedded tick log present
PASS: s1 shadow mode logged
s1_stop_rc=0
s1_counts: db_exists=True lanes=1 lane_events=1 dynconc_ticks=1 dynconc_state=1 dynconc_metrics=4 sessions=0 leases=0 events=0
dash-owner 2026/12/21 16:19:10 reconciler-owner embedded shadow tick: db=/tmp/owner-b-smoke.ZGWUcl/cold/.local/state/bridge/bridge.db lanes=1 lane_events=1 tick=dyn-1797869950510-a2930a15b065 desired=13 clamped=13 errors=0 mode=shadow
dash-owner 2026/12/21 16:19:10 stopped gracefully: db=/tmp/owner-b-smoke.ZGWUcl/cold/.local/state/bridge/bridge.db releasing leader lock
PASS: s1 dash exit rc=0 on SIGTERM
PASS: s1 graceful stop log
PASS: s1 leader lock exists
PASS: s1 lanes > 0
PASS: s1 lane_events > 0
PASS: s1 dynconc_ticks > 0
PASS: s1 dynconc_state > 0
PASS: s1 dynconc_metrics > 0
```
Restart idempotence (same state dir, seed existing rows before restart):
```
s2_seeded_counts: db_exists=True lanes=1 lane_events=1 dynconc_ticks=1 dynconc_state=1 dynconc_metrics=4 sessions=1 leases=1 events=1
=== scenario=restart-idempotence port=54533 same_state=/tmp/owner-b-smoke.ZGWUcl/cold ===
PASS: s2 dash /healthz responds 200
PASS: s2 tick log present after restart
s2_stop_rc=0
s2_counts: db_exists=True lanes=1 lane_events=1 dynconc_ticks=2 dynconc_state=1 dynconc_metrics=8 sessions=1 leases=1 events=1
PASS: s2 dash exit rc=0
PASS: s2 restart idempotence lanes stable (1 == 1)
PASS: s2 restart idempotence lane_events stable (1 == 1)
PASS: s2 restart idempotence dynconc_state stable (1 == 1)
PASS: s2 dynconc_ticks did not shrink
PASS: s2 dynconc_metrics did not shrink
PASS: s2 sessions preserved =1
PASS: s2 leases preserved =1
PASS: s2 events preserved =1
```
Switch off (`BRIDGE_DASH_OWNER=off`):
```
=== scenario=switch-off BRIDGE_DASH_OWNER=off port=52789 state=/tmp/owner-b-smoke.ZGWUcl/off ===
PASS: s3 dash /healthz responds 200
s3_stop_rc=0
s3_counts: db_exists=True lanes=0 lane_events=0 dynconc_ticks=0 dynconc_state=0 dynconc_metrics=0 sessions=0 leases=0 events=0
dash-owner 2026/12/21 16:19:13 disabled by BRIDGE_DASH_OWNER=off; embedded reconciler-owner will not start
PASS: s3 explicit disabled log line
PASS: s3 no embedded tick log
PASS: s3 leader lock not created
PASS: s3 lanes = 0 (owner did not run)
PASS: s3 lane_events = 0 (owner did not run)
PASS: s3 dynconc_ticks = 0 (owner did not run)
PASS: s3 dynconc_state = 0 (owner did not run)
PASS: s3 dynconc_metrics = 0 (owner did not run)
```
Two-instance single-writer + failover (same state dir, two real dash processes):
```
=== scenario=two-instance-single-writer ports=42163,53121 state=/tmp/owner-b-smoke.ZGWUcl/leader ===
PASS: s4 instance A health
PASS: s4 instance A leader tick
PASS: s4 instance B health
PASS: s4 instance B follower log
PASS: s4 instance B no tick while follower
s4_instance_a_stop_rc=0
PASS: s4 instance B acquires leadership after A stops
PASS: s4 instance B tick after failover
s4_instance_b_stop_rc=0
s4_counts: db_exists=True lanes=1 lane_events=1 dynconc_ticks=2 dynconc_state=1 dynconc_metrics=8 sessions=0 leases=0 events=0
dash-owner 2026/12/21 16:19:16 follower: leader lock busy at /tmp/owner-b-smoke.ZGWUcl/leader/.local/state/bridge/bridge.db.owner-leader.lock; another owner is active, waiting
dash-owner 2026/12/21 16:19:18 leader acquired: db=/tmp/owner-b-smoke.ZGWUcl/leader/.local/state/bridge/bridge.db; starting embedded reconciler-owner
dash-owner 2026/12/21 16:19:18 reconciler-owner embedded shadow tick: db=/tmp/owner-b-smoke.ZGWUcl/leader/.local/state/bridge/bridge.db lanes=1 lane_events=1 tick=dyn-1797869958247-b5f70797019e desired=13 clamped=13 errors=0 mode=shadow
PASS: s4 single writer lanes=1 (no double write)
PASS: s4 single writer lane_events=1 (no duplicate events)
```
Loud startup failure (invalid switch):
```
s5_rc=1
s5_counts: db_exists=False lanes=0 lane_events=0 dynconc_ticks=0 dynconc_state=0 dynconc_metrics=0 sessions=0 leases=0 events=0
dash: embedded reconciler-owner startup failed: BRIDGE_DASH_OWNER="bogus" is invalid (want on/off)
PASS: s5 invalid switch exit nonzero
PASS: s5 loud startup failure log
...
=== summary failures=0 tmp=/tmp/owner-b-smoke.ZGWUcl ===
```

### Whole-tree gates + targeted tests (final head `56a0a6a`)

Exact commands and raw output (`/tmp/owner-b-gates-final.out`, 7 raw lines):
```
$ go build ./...
BUILD_RC=0
$ go vet ./...
VET_RC=0
$ go test ./cmd/bridge -run ... -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	5.490s
GOTEST_RC=0
```
- `go build ./...` rc=0, raw output 2 lines.
- `go vet ./...` rc=0, raw output 2 lines.
- targeted `go test` includes `TestParseDashOwnerEnabled`,
  `TestParseDashOwnerIntervalPrecedence`, `TestOwnerLeaderSingleWriterAndRelease`,
  `TestEmbeddedDashOwnerColdStartFollowerAndDisable`,
  `TestReconcilerOwnerColdStartTickWritesRealRows`; rc=0.
- Existing deploy tests:
  `python3 deploy/test_reconciler_owner_deploy.py` → `Ran 11 tests ... OK`,
  rc=0; `python3 deploy/test_container_memory_limits.py` → `Ran 9 tests ... OK`,
  rc=0.

### Fail-first comparison

Base `6e16c990` production dash cmd+env cold start: five owner tables all 0
rows (baseline block above, committed at `b1ce9fb`). Final head same shape cold
start: `lanes=1 lane_events=1 dynconc_ticks=1 dynconc_state=1 dynconc_metrics=4`
with tick log + restart stable + sessions/leases/events preserved + switch-off
explicit log and zero owner rows.

## Process section

Touched resources:
- Files: `cmd/bridge/{dash.go,dash_owner.go,owner_leader.go,reconciler_owner.go,dash_owner_test.go}`,
  `deploy/docker/{compose.control.yml,run-control-docker.sh,control.env.example}`,
  `deploy/systemd/bridge-dash.service`,
  `scripts/dash-embedded-owner-smoke-20261221.sh`, this report.
- Runtime: `bridge-dash` process (compose `dash`, systemd user unit, legacy
  docker run, keepalive fallback) now opens/starts embedded owner; creates
  `<BRIDGE_DB>.owner-leader.lock` (0600) beside unified DB; creates unified DB
  tables through existing `runReconcilerOwnerTick`; writes same five owner
  tables. No new container/service/unit/cron.
- What to do if a resource is absent:
  - Missing unified DB/state dir: created on startup by dash/owner
    (`bridge.db`, lock file, parent dirs); no manual bootstrap.
  - Missing host codeg dir on compose/legacy mount: create
    `/home/collin/.local/share/codeg` if Docker auto-created it as root; the
    owner tick tolerates missing codeg DB/transcript/inbox/tasks/ledger
    sources as empty sources (smoke exercised absent codeg/transcripts/tasks).
  - Missing lock file: recreated on next owner start; do not delete while an
    owner is running (inode split would defeat flock; normal stop releases lock
    without unlinking).
  - Missing/invalid `BRIDGE_DASH_OWNER`: empty = default on; invalid = loud
    startup exit 1; `off` = explicit disabled log and no lock/owner start.
  - Coexisting standalone `reconciler-owner` container/CLI: shares the same
    `<abs db>.owner-leader.lock`; only one leader runs, other logs follower.
- PLAN debts:
  - If both lane A's separate `reconciler-owner` service and this embedded
    owner are deployed, keeper should choose one route; leaving both is safe
    against double-write due shared leader lock but one will idle as follower.
  - All writers must resolve the same DB path for the sidecar lock to contend;
    deployment defaults align on `$HOME/.local/state/bridge/bridge.db`, so any
    future per-container `-bridge-db`/`BRIDGE_DB` override must keep them equal.
  - `docs` beyond `control.env.example` not updated; optional follow-up to
    document embedded switch in control-compose README.

## New-problems section

- Session migration/snapshot recovery after the previous gateway error reset
  `/work/bridge` to `main` and wiped `/work/bridge-owner-b` (linked worktree
  had no `.git` dir), `/tmp` binaries and Go module cache. Recovered from the
  pushed checkpoint branch `b1ce9fb` into a fresh full clone with `.git` at
  `/work/bridge-owner-b`; implementation was re-applied, rebuilt, retested,
  and pushed immediately as `3800a4f` and following commits. No credential was
  copied or written; no history was rewritten.
- `dash -trust-proxy-auth` `/healthz` returns 401 without `X-Forwarded-User`
  even on loopback; smoke uses `-H 'X-Forwarded-User: smoke'` for its real HTTP
  call (existing dash auth behavior, not changed by this lane).
- Self-review found CLI `reconciler-owner serve -once` initially bypassed the
  shared leader lock; fixed in `56a0a6a` so `-once` also acquires the lock and
  fails busy instead of double-writing.
- `/work/bridge` is shared by other lanes; lane B operated only in
  `/work/bridge-owner-b` and pushed only
  `fix/owner-entrypoint-race-b-20261221` (no beta/main merge, no deploy).
