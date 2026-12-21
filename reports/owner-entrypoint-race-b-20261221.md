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
- Default **on**; env kill switch `BRIDGE_DASH_OWNER=off|0|false|no` (also
  accept `BRIDGE_EMBEDDED_OWNER`? final implementation pins one name in report).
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
