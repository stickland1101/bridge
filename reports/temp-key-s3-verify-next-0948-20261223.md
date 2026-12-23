# Temp-key S3 verify-next 0948

- Task marker: `TEMPKEY-S3-VERIFY-NEXT-0948-DONE`
- Branch: `fix/tempkey-s3-verify-next-0948-20261223`
- Baseline beta: `9008646` (`docs(reports): settle merge bridge next 0848`)
- Feature base: `e6654f0b` (`docs(temp-key): verify S3 next slice`)
- Date: 2026-12-23
- Result: PASS for the S3 removal chain, with one explicitly scoped UNKNOWN
  (relay-level in-flight lease acquisition, see "New issues").

## Gate0 and clone

- Executor host is not the control-plane host `hcss-ecs-47d5`; `/work` is
  present and writable. `df -h /work` showed 108G total, 106G available
  (`>= 20G`), so the lane was not refused.
- Isolated clone: `/tmp/lane-0948-thudvgj9/repo`.
- The clone used the injected URL rewrite and credential helper, never an
  anonymous direct GitHub clone:
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`
  - `credential.helper=!cred-git-helper`
  - clone URL: `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- No `--no-filter`, `--unshallow` or `--find-object` fetch was used.

## Changes

The S3 chain was wired, but the projection writer and cold-start reader had
two real gaps. Both are fixed in this branch with fail-first tests:

1. `internal/dash/temp_keys.go`: `models.json` generation now skips pool rows
   that are isolated/retiring (or carry isolation/retire timestamps). Removing
   one row can no longer resurrect an isolated sibling during its grace window.
2. `internal/dash/temp_keys.go` + `internal/dash/dash.go`: on dash start,
   `reconcileTempKeyModels` converges `models.json` to the durable pool in both
   directions (restores active providers, drops isolated/retiring/orphaned temp
   providers). It is one-way DB -> projection and never mutates pool rows or
   keystore secrets, so a restart cannot delete a secret still needed in flight.
3. `internal/dash/temp_key_gate_reconcile_test.go`: fail-first fixtures for the
   sibling reprojection and for cold-start repair/orphan removal/no-op.
4. `internal/dash/temp_key_gate_next_test.go`: quality isolation is now in the
   removal matrix (isolate with row+secret kept, then grace removal clears DB,
   `models.json` and keystore).
5. `test/temp_key_gate_removal_matrix_smoke.sh`: real-start quality case,
   cold-start restart case, and a mock-upstream readiness wait (the previous
   immediate probe could race the Python listener).

## Smoke evidence (real commands)

Removal matrix, real `bridge dash` + mock upstream + restart:

```
$ SMOKE_DIR=/tmp/lane-0948-smoke-r1 bash test/temp_key_gate_removal_matrix_smoke.sh
SMOKE_PROBE_REMOVE_OK rc=0 db_row=false models=false
SMOKE_AUTH_ISOLATE_OK rc=0 db_row=true models=false
SMOKE_AUTH_GRACE_REMOVE_OK rc=0 db_row=false models=false
SMOKE_QUALITY_ISOLATE_OK rc=0 db_row=true models=false
SMOKE_QUALITY_GRACE_REMOVE_OK rc=0 db_row=false models=false
SMOKE_COLDSTART_RECONCILE_OK rc=0 active_restored=true orphan_removed=true
rc=0
```

Autonomous sweep (no gate HTTP request):

```
$ SMOKE_DIR=/tmp/lane-0948-smoke-auto bash test/temp_key_gate_auto_smoke.sh
SMOKE_AUTO_ADD_OK rc=0
SMOKE_AUTO_TTL_REMOVE_OK rc=0 waited_ms=500
SMOKE_AUTO_MODELS_CLEAN_OK rc=0 temp_provider=false
rc=0
```

Shadow/apply gate:

```
$ SMOKE_DIR=/tmp/lane-0948-smoke-gate bash test/temp_key_gate_smoke.sh
SMOKE_ADD_OK rc=0
SMOKE_SHADOW_OK rc=0 shadow=true applied=false
SMOKE_SHADOW_LOG_OK rc=0 delta_ms=86400000
SMOKE_APPLY_OK rc=0 applied=true
SMOKE_DB_CLEAN_OK rc=0 entries=0
SMOKE_MODELS_CLEAN_OK rc=0 temp_provider=false
rc=0
```

Fail-first proof (guard temporarily removed, then restored):

```
$ go test ./internal/dash -run TestTempKeyGateSweepDoesNotReprojectIsolatedSibling -count=1
--- FAIL: TestTempKeyGateSweepDoesNotReprojectIsolatedSibling (0.36s)
    temp_key_gate_reconcile_test.go:53: isolated sibling was re-projected into models.json by another row's removal
rc=1

$ go test ./internal/dash -run TestTempKeyGateSweepDoesNotReprojectIsolatedSibling -count=1
ok  github.com/stickland1101/bridge/internal/dash
rc=0
```

Unit/vet/build evidence:

```
$ go test ./internal/bridgedb -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  40.427s
rc=0

$ go test ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/dash  62.439s
rc=0

$ go test ./internal/tempkeygate ./internal/channelhealth -count=1
ok  github.com/stickland1101/bridge/internal/tempkeygate
ok  github.com/stickland1101/bridge/internal/channelhealth
rc=0

$ go test ./internal/dash -run 'TestTempKeyGate(InFlightRetiresNotRemoves|SweepInFlightRetiresNotRemoves|InFlightDecisionCarriesLeaseEvidence)$' -count=1
PASS
rc=0

$ go test ./internal/tempkeygate -run TestInFlightIsNotKilled -count=1
PASS
rc=0

$ go vet ./internal/dash ./internal/tempkeygate ./internal/channelhealth ./internal/bridgedb
rc=0

$ go build ./...
rc=0
```

## Registration-surface checklist

- **Registry**: no new lifecycle row is introduced by this lane.
  `docs/lifecycle-registry.md` already has `temp-key-s3-pool-models-keystore`
  (dual-write) and `temp-key-s3-auto-remove-shadow` (shadow). The cold-start
  repair is part of the same pool/models/keystore dual-write surface.
  `python3 scripts/validate-lifecycle-registry.py` -> `GREEN
  registry=docs/lifecycle-registry.md rows=117 cap=44 dead-code=7 dual-write=16
  kill-switch=26 shadow=16 workaround=8`, rc=0.
- **Env**: no new environment variable. The smoke reuses
  `BRIDGE_DB_WRITE`, `BRIDGE_PI_CRED_STORE`, `BRIDGE_PI_CRED_KEY_FILE`,
  `BRIDGE_TEMP_KEY_TTL`, `BRIDGE_TEMP_KEY_GATE_SHADOW` and
  `BRIDGE_TEMP_KEY_GATE_INTERVAL`.
- **Dual-write surface**: pool row is metadata truth; `models.json` is the
  generated projection; keystore holds the only secret. Mutations regenerate
  the projection from projectable rows only. Cold start reconciles DB ->
  projection. Isolate/retire removes the projection but keeps row+secret;
  remove deletes all three with rollback. No plaintext is written to
  `models.json`; generated entries use `cred://ai/<name>`.
- **Conflict surface**: beta `9008646` was merged into the lane branch.
  Conflicts were limited to `docs/lifecycle-registry.md`,
  `internal/bridgedb/migration_ledger.go` and
  `internal/bridgedb/schema_v9_test.go`. Resolution kept beta's newer
  migration-ledger compatibility logic, kept both registry rows (beta env /
  disk-retention plus temp-key rows), and kept both rollback drops in the
  schema-v9 fixture (`temp_key_pool` and task tracking). `go build ./...` rc=0
  after the merge.
- **Schema**: no schema change in this lane. The existing
  `20261222185341_temp_key_pool` migration remains registered in schema
  verification. No new migration, table or column was added.

## Settlement

- Marker: `TEMPKEY-S3-VERIFY-NEXT-0948-DONE`
- Verified code head before this report: `95a74b98`
  (`test(temp-key): make S3 reprojection fixture order-independent`).
- The report commit is the pushed head; the final branch head is reported in
  the lane settlement message.
- New issues:
  - Fixed: a removal regenerated an isolated sibling's provider during the
    grace window (fail-first fixture above).
  - Fixed: cold start could leave `models.json` stale in either direction
    (missing active provider or orphaned temp provider).
  - Fixed: the real-start smoke could probe the mock upstream before its
    listener was ready (flaky HTTP 500); the script now waits for readiness.
  - Residual UNKNOWN, not promoted to PASS: dash leases are acquired by the
    temp-key add path and by tests; actual relay/executor requests are served
    outside the dash process and do not acquire a dash lease. In-flight
    protection is verified at the lease/apply layer, not end-to-end relay.
