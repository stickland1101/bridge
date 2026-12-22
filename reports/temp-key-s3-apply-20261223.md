# TEMP-KEY S3: autonomous apply sweep

- Marker: `TEMP-KEY-S3-APPLY-DONE`
- Branch: `fix/temp-key-s3-apply-20261223`
- Repo: `bridge`
- Base: `fix/temp-key-s3-autoremove-gate-20261223` @ `e7aaaae8` (S1 pool + S2 shadow + S3 gate already settled)
- Isolated checkout: `/work/bridge-tempkeys3`
- Session tmp: `/tmp/tempkeys3-apply-27798`
- Status: **已结算待合** (only merged counts as complete)

## Gate0

| Condition | Result | Evidence |
|---|---|---|
| lease host | yes | session runs in the `/work` lease workspace; hostname is a 12-hex value and is not treated as sandbox proof by itself |
| `/work/bridge` is a git repo | yes | `git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| remote via insteadOf -> broker | yes | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `git config --get-regexp insteadOf` has `https://github.com/` -> broker and `git@github.com:` -> broker |
| `df >= 20G` | yes | `df -h /work` -> 106G available |
| isolated directory unique | yes | `/work/bridge-tempkeys3`; no shared checkout used |
| session-specific `/tmp` | yes | `/tmp/tempkeys3-apply-27798` |

The clone used the broker-spelled URL with `--single-branch`; no anonymous direct
GitHub connection was made and no credential value was logged or written into
this report.

## Scope / modified surfaces

This lane is the apply slice after the settled S3 gate. The gate already had the
pure decision engine and the manual `POST /api/temp-keys/gate` mutation path.
This slice makes that same path run autonomously, while keeping shadow as the
default:

- `internal/dash/temp_key_gate.go`: `BRIDGE_TEMP_KEY_GATE_INTERVAL` policy
  (default 1m, `0` off, minimum 100ms), `tempKeyGateSweep` (reuses durable pool
  evidence + the existing apply path), and an apply mutex shared with the manual
  endpoint.
- `internal/dash/dash.go`: `Collector.Run` ticks the sweep when apply mode is
  active; `tempKeyApplyMu` serializes manual and autonomous mutation passes.
- `internal/dash/temp_key_gate_test.go`: interval safety, shadow no-op,
  autonomous TTL cleanup, in-flight retire-not-remove, auth isolation and
  probe-failure removal.
- `test/temp_key_gate_auto_smoke.sh` (new): real `bridge dash` + mock upstream,
  pools a throwaway key, waits for the background sweep to remove it, and checks
  the generated provider is gone. No gate HTTP request is made.
- `docs/lifecycle-registry.md`: new `BRIDGE_TEMP_KEY_GATE_INTERVAL` env row and
  refreshed file:line references; the S3 shadow row still records shadow as the
  default.
- `reports/temp-key-s3-apply-20261223.md`: this report.

## Contract

- The autonomous tick is a no-op in shadow mode (the default), when the gate
  kill switch is on, or when the interval is `0`. Shadow decisions stay on the
  explicit endpoint and JSONL record path.
- Apply mode (`BRIDGE_TEMP_KEY_GATE_SHADOW=false`) evaluates the same durable
  evidence as the manual endpoint: TTL expiry, auth/quota isolation, probe
  consecutive failures, quality isolation, isolation grace and retiring rows.
- In-flight work is never killed. A removal with a live lease is downgraded to
  retire/deferred; isolate/retire remove only the `models.json` projection and
  keep the DB row + secret. The secret is deleted only after the last release.
- `models.json` remains the generated projection; the pool row is metadata
  truth and the keystore holds the only secret. Removal keeps the existing
  rollback ordering.

## Verification

| Command | Result | rc |
|---|---|---|
| `go test ./internal/tempkeygate ./internal/channelhealth -count=1` | `ok ...internal/tempkeygate 0.051s`; `ok ...internal/channelhealth 1.600s` | 0 |
| `go test ./internal/bridgedb -run 'TestTempKeyPool\|TestSchemaV9MigrationAndRollbackOrder' -count=1` | `ok ...internal/bridgedb 2.360s` | 0 |
| `go test ./internal/dash -run 'TestTempKey' -count=1` | `ok ...internal/dash 13.556s` | 0 |
| `go vet ./internal/tempkeygate ./internal/dash ./internal/channelhealth ./internal/bridgedb` | no output | 0 |
| `go build ./...` | no output | 0 |
| `python3 scripts/validate-lifecycle-registry.py` | `GREEN registry=docs/lifecycle-registry.md rows=116 cap=44 dead-code=7 dual-write=16 kill-switch=25 shadow=16 workaround=8` | 0 |

## Smoke

Module: `cmd/bridge` real `dash` service + `internal/tempkeygate` +
`internal/dash` pool/gate apply path + `internal/bridgedb` + throwaway keystore.
Both scripts use only `127.0.0.1`, a disposable `sk-SMOKE-THROWAWAY` value and a
throwaway mock upstream. No real key is read or printed.

Existing manual gate smoke:

```
$ bash test/temp_key_gate_smoke.sh
SMOKE_ADD_OK rc=0
SMOKE_SHADOW_OK rc=0 shadow=true applied=false
SMOKE_SHADOW_LOG_OK rc=0 delta_ms=86400000
SMOKE_APPLY_OK rc=0 applied=true
SMOKE_DB_CLEAN_OK rc=0 entries=0
SMOKE_MODELS_CLEAN_OK rc=0 temp_provider=false
rc=0
```

New autonomous apply smoke (no `/api/temp-keys/gate` call):

```
$ bash test/temp_key_gate_auto_smoke.sh
SMOKE_AUTO_ADD_OK rc=0
SMOKE_AUTO_TTL_REMOVE_OK rc=0 waited_ms=500
SMOKE_AUTO_MODELS_CLEAN_OK rc=0 temp_provider=false
rc=0
```

The autonomous smoke starts dash with `BRIDGE_TEMP_KEY_GATE_SHADOW=false`,
`BRIDGE_TEMP_KEY_GATE_INTERVAL=100ms` and `BRIDGE_TEMP_KEY_TTL=1s`; the pooled
row disappears from `GET /api/temp-keys` and its generated provider disappears
from `models.json` without any gate POST.

## Registration surface checklist

| Surface | Status | Note |
|---|---|---|
| registry | updated | `docs/lifecycle-registry.md`: new `BRIDGE_TEMP_KEY_GATE_INTERVAL` env row; S3 shadow row clarified that the autonomous sweep requires explicit `shadow=false`; validator GREEN |
| env | 1 new | `BRIDGE_TEMP_KEY_GATE_INTERVAL` (default 1m, `0` off, min 100ms); only active with `BRIDGE_TEMP_KEY_GATE_SHADOW=false` and `BRIDGE_TEMP_KEY_GATE_DISABLED` off |
| dual-write | unchanged | pool row + `models.json` projection + keystore secret; the sweep uses the existing isolate/retire/remove ordering and rollback |
| conflict surface | checked | only dash gate files and its tests/smoke; no channel-health router or probe files changed; the S3 gate branch already contains the S1/S2 dependencies |
| schema | none | no migration or column change in this slice; it uses the S3 gate columns from the settled branch |

## New issues

无。

## Settlement

- Pushed only `fix/temp-key-s3-apply-20261223`.
- `main`/`beta` untouched; no branch deleted.
- Checkpoint self-check: `git ls-remote --heads origin fix/temp-key-s3-apply-20261223`
  returns the pushed head for this branch (recorded in the lane done notification).
- Merge is still required before this is complete; the marker only records a
  settled, pushed checkpoint.
