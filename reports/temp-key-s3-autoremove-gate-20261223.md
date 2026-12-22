# TEMP-KEY S3: auto-removal gate

- Marker: `TEMP-KEY-S3-AUTOREMOVE-GATE-DONE`
- Branch: `fix/temp-key-s3-autoremove-gate-20261223`
- Repo: `bridge`
- Base: S2 shadow `633d187e` on `main` @ `12e812104f1e00832acfe241538cec5ff22c8363`, with settled S1 pool `090976dc` merged in
- Implementation checkpoint head: `b54181bb` (report commit follows; branch head is re-checked with `ls-remote` after push)
- Isolated checkout: `/work/bridge-tempkeys3`
- Session tmp: `/tmp/bridge-tempkeys3-s3`
- Status: **已结算待合** (only merged counts as complete)

## Gate0

| Condition | Result | Evidence |
|---|---|---|
| lease host | yes | session runs in the `/work` lease workspace with the broker credential env; hostname is a 12-hex value and is not treated as sandbox proof by itself |
| `/work/bridge` is a git repo | yes | `git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge` |
| remote via insteadOf -> broker | yes | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `git config --get-regexp insteadOf` has `https://github.com/` -> broker and `git@github.com:` -> broker |
| `df >= 20G` | yes | `df -h /work` -> 105G available |
| isolated directory unique | yes | `/work/bridge-tempkeys3`; no shared checkout used |
| session-specific `/tmp` | yes | `/tmp/bridge-tempkeys3-s3` |

The clone used the broker-spelled URL; no anonymous direct GitHub connection was
made and no credential value was logged or written into this report.

## Scope / modified surfaces

- `internal/tempkeygate/gate.go` (new): pure `Evaluate`, policy normalization
  (TTL, isolation grace, auth/quota/probe/quality limits), in-flight `Gate`
  leases, shadow record with a hard 24h cutover clamp.
- `internal/tempkeygate/gate_test.go` (new): fail-first fixtures for TTL,
  auth/quota isolation, probe consecutive failures, quality isolation,
  isolation grace, in-flight retire-not-remove, and shadow cutover.
- `internal/channelhealth/shadow.go`: S2 shadow record now carries
  `cutover_exit_at_ms` / `cutover_max_ms`; `AppendShadowDecisionLog` clamps an
  oversized exit to 24h.
- `internal/channelhealth/shadow_test.go`: cutover fixture (written and
  clamped values, shadow invariants).
- `internal/dash/temp_key_gate.go` (new): env policy, `GET/POST
  /api/temp-keys/gate`, shadow JSONL append, and the apply path that isolates,
  retires, or removes DB + models.json + keystore with rollback.
- `internal/dash/temp_key_gate_test.go` (new): HTTP-level fixtures for shadow
  no-mutation, TTL full cleanup, in-flight 409/retire/release, auth/quota/quality
  isolation, probe removal, kill switch.
- `internal/dash/dash.go`: `/api/temp-keys/gate` route and gate fields.
- `internal/dash/temp_keys.go`: admission lease and delete refusal while a key
  is in flight.
- `internal/bridgedb/{migration_20261222185341_temp_key_pool.go,temp_key_pool.go,schema_verify.go}`:
  additive gate columns (`expires_at_ms`, `isolated_at_ms`, `isolate_reason`,
  `consecutive_failures`, `quality_failures`, `last_failure_at_ms`,
  `retire_at_ms`) on the unmerged S1 table migration.
- `docs/lifecycle-registry.md`: env rows, S3 shadow/cap/dual-write/kill-switch rows.
- `test/temp_key_gate_smoke.sh` (new): real-start smoke.
- `reports/temp-key-s3-autoremove-gate-20261223.md`: this report.

## Contract

- **TTL**: expiry is `expires_at_ms`, or `created_at_ms + BRIDGE_TEMP_KEY_TTL`
  when unset. Expired rows are removed.
- **auth/quota isolation**: confirmed auth failure isolates immediately; quota
  isolates at the configured consecutive count. Isolation removes the key from
  `models.json` but keeps the DB row and secret, so no live request loses its
  credential.
- **probe consecutive failures**: at the limit the key is removed.
- **quality isolation**: malformed/forbidden quality evidence isolates.
- **in-flight not killed**: a removal with a live lease becomes
  `retire`/`deferred`; the secret is deleted only after the last release.
  `DELETE /api/temp-keys` returns 409 while a lease is held.
- **shadow**: every shadow record is `shadow=true, applied=false` and writes
  `cutover_exit_at_ms`; the exit is anchored at the first shadow record and is
  always `<= 24h` away, even if a larger value is supplied. After the exit the
  record is `cutover_overdue=true`, so shadow must cut over or stop.

## Fail-first fixture

Before `internal/tempkeygate` existed, the fixture failed to build:

```
$ go test ./internal/tempkeygate -count=1
# github.com/stickland1101/bridge/internal/tempkeygate [github.com/stickland1101/bridge/internal/tempkeygate.test]
internal/tempkeygate/gate_test.go:18:31: undefined: Entry
internal/tempkeygate/gate_test.go:33:7: undefined: Evaluate
internal/tempkeygate/gate_test.go:33:19: undefined: DefaultPolicy
internal/tempkeygate/gate_test.go:34:17: undefined: ActionRemove
internal/tempkeygate/gate_test.go:34:45: undefined: ReasonTTLExpired
FAIL	github.com/stickland1101/bridge/internal/tempkeygate [build failed]
```

After implementation: `ok github.com/stickland1101/bridge/internal/tempkeygate 0.016s`.

## Verification

| Command | Result | rc |
|---|---|---|
| `go test ./internal/tempkeygate -count=1` | `ok ...internal/tempkeygate 0.016s` | 0 |
| `go test ./internal/channelhealth -count=1` | `ok ...internal/channelhealth 1.104s` | 0 |
| `go test ./internal/bridgedb -run 'TestTempKeyPool\|TestSchemaV9MigrationAndRollbackOrder' -count=1` | `ok ...internal/bridgedb 0.361s` | 0 |
| `go test ./internal/dash -run 'TestTempKey' -count=1` | `ok ...internal/dash 1.900s` | 0 |
| `go vet ./internal/tempkeygate ./internal/dash ./internal/channelhealth ./internal/bridgedb` | no output | 0 |
| `go build ./...` | no output | 0 |
| `python3 scripts/validate-lifecycle-registry.py` | `GREEN registry=docs/lifecycle-registry.md rows=116 cap=44 dead-code=7 dual-write=16 kill-switch=25 shadow=16 workaround=8` | 0 |
| `python3 scripts/validate-lifecycle-registry.py --self-test` | `GREEN positive fixture: 3 rows valid` | 0 |

## Smoke

Module: `cmd/bridge` real `dash` service + `internal/dash /api/temp-keys[/gate]` +
`internal/tempkeygate` + `internal/bridgedb` pool + real keystore. The script
starts `bridge dash` on `127.0.0.1:18867` and a throwaway mock upstream on
`127.0.0.1:18992`, pools a throwaway `sk-SMOKE-THROWAWAY` key, runs shadow, then
applies TTL removal. No real key is read or printed.

Exact command:

```
bash test/temp_key_gate_smoke.sh
```

Redacted result (rc=0):

```
SMOKE_ADD_OK rc=0
SMOKE_SHADOW_OK rc=0 shadow=true applied=false
SMOKE_SHADOW_LOG_OK rc=0 delta_ms=86400000
SMOKE_APPLY_OK rc=0 applied=true
SMOKE_DB_CLEAN_OK rc=0 entries=0
SMOKE_MODELS_CLEAN_OK rc=0 temp_provider=false
```

The shadow JSONL line parsed as `shadow=true, applied=false` with
`cutover_exit_at_ms - generated_at_ms = 86400000` (exactly 24h, the ceiling).
The apply step left no `temp_key_pool` row, no generated provider, and the
keystore entry no longer resolves.

## Registration surface checklist

| Surface | Status | Note |
|---|---|---|
| registry | updated | `docs/lifecycle-registry.md`: 10 env rows plus S3 shadow, cap, dual-write, and kill-switch rows; validator GREEN |
| env | 10 vars | `BRIDGE_TEMP_KEY_{TTL,ISOLATION_GRACE,PROBE_FAILURE_LIMIT,AUTH_FAILURE_LIMIT,QUOTA_FAILURE_LIMIT,QUALITY_FAILURE_LIMIT,GATE_SHADOW,SHADOW_MAX,GATE_DISABLED,SHADOW_LOG}`; all read in `internal/dash/temp_key_gate.go:69-100` |
| dual-write | registered | pool row (metadata truth) + `models.json` projection + keystore secret; isolate/retire keeps row+secret, remove deletes all three with rollback |
| conflict surface | checked | S3 touches the S1 pool files and the S2 shadow file; no in-flight `errclass` files (`internal/channelhealth/{config,decide,probe,types}.go`) were changed; the gate's fixed chain is separate from the configured `Decide` chain |
| schema | additive | columns added to the unmerged S1 `temp_key_pool` migration; no new table, no data rewrite, no secret column; `schema_verify` pins the columns |

## New issues

无。

## Settlement

- Pushed only `fix/temp-key-s3-autoremove-gate-20261223`.
- `main`/`beta` untouched; no branch deleted.
- Checkpoint self-check: `git ls-remote --heads origin fix/temp-key-s3-autoremove-gate-20261223`
  returned the pushed head for this branch.
- Merge is still required before this is complete; the marker only records a
  settled, pushed checkpoint.
