# dash_snapshots writer root fix — 2026-12-22

Status: **settled pending merge** (completion only after merge into beta).

- Repo: `bridge`
- Branch: `fix/dash-snapshots-writer-20261222` (only this branch pushed; no direct push to `main`/`beta`; no branch deletions)
- Base: `b861e525fe6112988d32958a519ff24c5a6a44f3` (main, Merge pull request #64)
- Commits:
  - `a11101b` `test(dash-snapshots): add failing cold-start fixture for zero rows`
  - `e9c175a` `fix(dash-snapshots): write committed snapshot row per collect round`
  - `7700316` `docs(lifecycle): register dash_snapshots writer surface and rollback switch`
  - report commit: branch head (verified via `git ls-remote`)
- Isolated checkout: `/work/bridge-dashsnap-95dc0082-r4`; session tmp: `/tmp/lane-dashsnap-95dc0082-r4`

## Gate0

- Lease host present; `/work/bridge` is a git repo; remote resolves via `insteadOf` to `https://code.stickland.top/v1/cred/v1/git/git/github/`; `df` 108G total / 107G available; broker remote reachable (`ls-remote`); credentials supplied only through capability env (values not logged).
- One initial broker attempt returned HTTP 502; retry succeeded, no hard wait.

## Root cause and minimal fix

Symptom: domain rows grow while `dash_snapshots` stays 0 and the dash/keeper reader can only say UNKNOWN.

Root cause: schema v18 defines `dash_snapshots`, but no production writer or reader was wired. `SyncDashSnapshot` committed domain tables, `source_observations`, and telemetry, but never inserted a `dash_snapshots` row.

Fix (no schema migration, no shadow-only behavior):

- Writer `internal/bridgedb/dash_snapshots.go`: inside the existing `SyncDashSnapshot` transaction, write one bounded snapshot row (`version:1`, `observed_at_ms`, per-domain `present/rows/revision/fingerprint` + telemetry/supply presence; credential-free counts/watermarks only). Deterministic ID per `bridge:<observedAtMS>` makes same-round retries upsert and new observed rounds append. `rev` is sha256 of payload.
- Escape hatch: `BRIDGE_DASH_SNAPSHOTS_WRITE=0|false|no|off|disabled` skips only the snapshot insert; domain collection stays active.
- Reader `internal/supplyread/dash_snapshots.go`: passive `mode=ro&immutable=1` freshness view (`DefaultDashSnapshotMaxAgeMS=5m`); missing DB/table/rows => `no_data`; old => `stale` with no latest/total; fresh => `ok` with `total` + validated JSON `latest`; invalid/oversize payload => `error`.
- Wiring: `internal/dash/dash.go` snapshot field `dash_snapshots`; `internal/keepersnap/keepersnap.go` snapshot field + error surface; `cmd/bridge/snapshot.go` prints `dash_snapshots_status` and latest id/rev/collected_at.

## Tests

- Red fixture first: `TestCollectOncePersistsDashSnapshotRow` failed before fix with `dash_snapshots rows=0 want 1 after one observed collect round`; cold-start smoke failed `dash_snapshots has 0 rows after one collect round on empty DB (want 1)`.
- Targeted pass after fix:
  - `go test ./internal/supplyread ./internal/dashcollect ./internal/dash ./internal/keepersnap -run 'TestCollectOncePersistsDashSnapshotRow|TestCollectOnceDashSnapshotsKillSwitch|TestReadDashSnapshots|TestSnapshotReadsDashSnapshotsStaleUnknown' -count=1` -> rc=0: supplyread ok 0.669s, dashcollect ok 2.676s, dash ok 2.367s.
- Full relevant packages (`go test ./internal/bridgedb ./internal/dashcollect ./internal/supplyread ./internal/keepersnap -count=1`) -> rc=0 for bridgedb (51.784s), dashcollect (17.833s), supplyread (1.402s), keepersnap (0.742s).
- Whole tree: `go build ./...` rc=0 (254s); `go vet ./...` rc=0 (334s).
- Lifecycle validator: `python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md` => GREEN rows=109, rc=0.
- Full `internal/dash` package run exposed one timing-sensitive pre-existing test failure under load; see New issues.

## Deploy-shape cold-start smoke (real rows)

Module/entry: built real `cmd/bridge`, started absent DB, ran real `bridge db collect-dash -once` deploy entrypoint against fixture files, inspected SQLite rows, ran real `bridge snapshot -bridge-db ...` reader, appended a second observed round, exercised kill switch, stale snapshot, and missing DB.

Commands and rc:

```
timeout 600 go build -o /tmp/lane-dashsnap-95dc0082-r3/bin/bridge ./cmd/bridge
# build_bridge_rc=0

BRIDGE_BIN=/tmp/lane-dashsnap-95dc0082-r3/bin/bridge timeout 180 scripts/dash-snapshots-realrows-coldstart-smoke.sh
# smoke_rc=0
```

Result text (credential-stripped; fixture credential fields are not present in any row/output):

```
db_before=ABSENT
collect_round_1_rc=0
target=/tmp/.pi/agent/sessions/tmp/dash-snapshots-realrows.hh2UrS/state/bridge.db components=2 leases=2 sessions=1 events=3 telemetry=2 skipped=relay:...
count backends=2
count leases=2
count sessions=1
count events=3
count source_observations=4
count dash_snapshots=1
row dash_snapshots=(<uuid>, 1797959004290, 'bridge', <uuid>, <64-hex rev>, '{"version":1,"observed_at_ms":1797959004290,"components":{"present":true,"rows":2,...},"leases":{"present":true,"rows":2,...},"sessions":{"present":true,"rows":1,...},"events":{"present":true,"rows":3,...},"telemetry":{"present":true,"rows":2},"supply":{"present":true,"rows":0}}', 1797959006905)
reader dash_snapshots={"age_s": 5, "latest": {"collected_at": 1797959004290, ..., "rev": "<64-hex>", "snapshot_id": "<uuid>", "source": "bridge"}, "observed_at_ms": 1797959004290, "status": "ok", "total": 1}
collect_round_2_rc=0
count_after_round2 dash_snapshots=2
collect_round_off_rc=0
kill_switch backends=2 dash_snapshots=0
kill_switch_reader={"status": "no_data"}
stale_reader={"age_s": 1800, "observed_at_ms": 1797957220454, "status": "stale"}
missing_db_reader={"status": "no_data"}
RESULT=PASS dash_snapshots_realrows_coldstart
smoke_rc=0
```

## Surface checklist

- `dash_snapshots` table DDL unchanged; no migration / schema-v14 surface touched.
- Writer in same domain transaction; retry idempotence; new observed rounds append; bounded payload (`<=65536`).
- Escape switch `BRIDGE_DASH_SNAPSHOTS_WRITE` skips snapshot only; registered in `docs/lifecycle-registry.md` env table, dual-write row, kill-switch row.
- Passive reader uses `immutable=1`, never creates DB/sidecars; `no_data`/`stale` explicit UNKNOWN, no last-known counts.
- Dash `/api/state` exposes `dash_snapshots`; keeper snapshot + `bridge snapshot` CLI expose status/latest.
- Fixtures/tests: failure-first `internal/dashcollect/dash_snapshots_test.go`; reader tests `internal/supplyread/dash_snapshots_test.go`; dash read wiring test `internal/dash/dash_snapshots_test.go`; deploy smoke `scripts/dash-snapshots-realrows-coldstart-smoke.sh`.
- Avoided settled surfaces: interrupt-s2 (7985), merge-bridge (7986), schema-v14 (7992).

## New issues

- Observed while running full `internal/dash` suite: pre-existing wall-clock flake `TestTwoPassiveDashboardsLeaveStateUntouched` failed at 29.97s (`独立观测 zeros should reconcile ... Relay 执行端 过期`). Cause: test fixture treats relay observation as fresh for only 30s (`relayStaleAfter=30s`) while 360 passive rounds run ~30s under shared CPU load. This fix only adds a passive `dash_snapshots` read to snapshots and does not change relay freshness; targeted dash snapshot test passes. Suggested follow-up (not done here): make the test's relay observation timestamp controllable or relax its fixture clock so full-package runs are deterministic under load.
