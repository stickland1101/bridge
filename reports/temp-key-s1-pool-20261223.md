# temp-key S1 interface pool — 2026-12-23

Branch: `fix/temp-key-s1-pool-20261223`
Base: `3bd590391c915aeb1c5c6e8e619f94ed0a4bae83`
Status: **DONE** — marker `TEMP-KEY-S1-POOL-DONE`（settled pending merge）.

Goal: implement the temp-key S1 interface pool: `POST/GET/DELETE /api/temp-keys` with the
same auth rules as `/api/creds`; secrets only enter the keystore as `ai/<name>` while config
stores only `cred://` references; chat+tool probes must both return 200 before pooling;
unwired deployments refuse pooling; unified DB writer+reader for pool state; models.json is
generated from one source with rollback on failure. Real secrets are never printed or stored
in this report; smoke values are throwaway placeholders.

## Modified surfaces / 修改面清单

- `internal/dash/temp_keys.go` (new): `handleTempKeys` GET/POST/DELETE; admin/viewer auth
  via `requireAdminRole`/`requireAdmin`; wiring readiness guard; double-200 probe adapter;
  keystore put/delete (`ai/<name>`, `KindAI`, chat/models ops); unified DB list/upsert/delete;
  single-source models.json generation + atomic write + snapshot rollback.
- `internal/dash/temp_keys_test.go` (new): negative fixtures (401 chat refusal, unwired
  503 with zero upstream hits, tool 401 refusal) and positive add/list/delete/viewer-403
  + models-write rollback tests with plaintext-absence assertions.
- `internal/bridgedb/migration_20261222185341_temp_key_pool.go` (new): timestamp migration
  creating `temp_key_pool` (PK `name`, UNIQUE `provider`, CHECK constraints) and
  `idx_temp_key_pool_updated`.
- `internal/bridgedb/temp_key_pool.go` (new): `TempKeyPoolEntry`, normalization refusing
  non-`ai/` entries or mismatched refs, `UpsertTempKeyPool`, `GetTempKeyPool`,
  `ListTempKeyPool`, `DeleteTempKeyPool`.
- `internal/bridgedb/temp_key_pool_test.go` (new): writer+reader round trip/delete and
  unsafe-entry rejection.
- `internal/bridgedb/schema_verify.go`: required schema table/index entries for migration
  `20261222185341_temp_key_pool`.
- `internal/bridgedb/migration_ledger.go`: timestamp compatibility version allocation prefers
  the derived slot and falls back above the applied high-water, so repairing a missing
  middle timestamp migration preserves the schema high-water.
- `internal/bridgedb/schema_v9_test.go`: rollback fixture also removes the new
  `temp_key_pool` table/migration row before replay.
- `internal/channelhealth/probe.go`: exported `ProbeCandidate`/`probeWithContext` so temp-key
  admission reuses the exact chat+tool double-200 contract.
- `internal/dash/dash.go`: `TempKeysModelsPath` config field and `/api/temp-keys` route.
- `cmd/bridge/dash.go`: `-temp-keys-models` flag (default `BRIDGE_TEMP_KEYS_MODELS`) wired
  into dash config.
- `docs/lifecycle-registry.md`: env registry row for `BRIDGE_TEMP_KEYS_MODELS`, cap row
  `temp-key-s1-pool-limits` (`source=taskbook`), kill-switch row
  `temp-key-pool-db-write-off` with monthly drill checkpoint.
- `reports/temp-key-s1-pool-20261223.md`: this report.

## Contract summary

- Auth mirrors `/api/creds`: GET uses role check, POST/DELETE require admin + CSRF header;
  viewers get 403 before any probe/state mutation. Unknown delete returns 404.
- Admission order: admin check -> input validation -> wiring readiness -> probe -> models
  snapshot/precompute -> keystore put -> DB upsert -> atomic models.json write. Probe failure
  returns 400 `probe_failed` and mutates nothing. Unwired returns 503 `wiring_unavailable`
  and performs zero upstream requests. Models generation failure rolls back DB/keystore/models;
  deletes roll back on failure.
- Secret handling: plaintext exists only in the in-memory request/probe/keystore-put path;
  response/DB/models/audit/store files never contain it; DB enforces `cred_ref = cred://ai/...`.
- Unified DB: table `temp_key_pool` via bridgedb migration `20261222185341_temp_key_pool`;
  writer uses `bridgedb.Open` with `Role:"dash"`/writer lock, reader uses bridgedb read-only
  open; missing DB/table lists as empty with `missing_db=true`.

## Tests and checks

Fixture coverage (negative fixtures + positive path) and exact results after the checkpoint
recovery:

```
go test ./internal/dash -run TestTempKey -count=1
ok  github.com/stickland1101/bridge/internal/dash  1.203s
go test ./internal/bridgedb -run 'TestTempKeyPool|TestTrainChangesMigrationRepairsMissingV14Table|TestSchemaV9MigrationAndRollbackOrder|TestPartialTimestampLedgerReadOnlyCollision|TestExistingBetaTimestampVersionsHealWithoutCollision' -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb  3.480s
go test ./internal/channelhealth -count=1
ok  github.com/stickland1101/bridge/internal/channelhealth  1.429s
```

The negative fixtures assert: 401 chat yields 400 `probe_failed`, chat hits=1/tool hits=0,
no DB row/models entry/keystore entry persists; missing `BRIDGE_PI_CRED_STORE` or
`BRIDGE_PI_CRED_KEY_FILE` yields 503 `wiring_unavailable` with zero upstream hits; chat 200
then tool 401 yields 400 with requests=2 and nothing pooled. The positive fixture asserts
viewer 403 on GET/POST/DELETE with zero hits, admin add with chat+tool hits=2, `ai/<name>`
keystore entry, `cred://ai/<name>` in models.json, unrelated provider preserved, plaintext
absent from keys.json/audit/DB/models/response, list metadata, delete cleanup.

Full-tree build/vet:

```
go build ./...   -> BUILD_RC=0
go vet ./...     -> VET_RC=0
```

Lifecycle registry validation:

```
python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=111 cap=43 dead-code=7 dual-write=15 kill-switch=24 shadow=14 workaround=8
```

rc=0;
`python3 scripts/validate-lifecycle-registry.py --self-test` rc=0.

## Smoke (module / exact command / redacted result rc)

Module: `cmd/bridge` real `dash` service + `internal/dash /api/temp-keys` +
`internal/bridgedb` unified DB + `internal/channelhealth` probe path. Isolated throwaway
directory `/tmp/tempkeys-smoke-6c4d1e1f` (not committed); mock upstream only accepts throwaway
`sk-SMOKE-GOOD` and rejects `sk-SMOKE-BAD` with 401; no real key was read or printed.

Exact commands:

```
cd /tmp/bridge-tempkeys1
go build -o /tmp/tempkeys-smoke-6c4d1e1f/bridge ./cmd/bridge
python3 /tmp/tempkeys-smoke-6c4d1e1f/smoke.py
```

The Python smoke harness really starts `bridge dash` on `127.0.0.1:18865` with `-auth-file`,
`-creds-store`, `-creds-key-file`, `-creds-db`, `-bridge-db`, `-temp-keys-models`, and env
`BRIDGE_DB_WRITE=1 BRIDGE_PI_CRED_STORE=... BRIDGE_PI_CRED_KEY_FILE=...`, then performs
admin basic-auth HTTP calls to `/api/temp-keys`; it also starts a second real dash on
`127.0.0.1:18866` without `BRIDGE_PI_CRED_STORE`/`BRIDGE_PI_CRED_KEY_FILE` for the unwired
refusal. It also scans generated files for plaintext placeholders.

Redacted result (rc):

```
SMOKE_BUILD_RC=0
SMOKE_401_POST rc=400 code=probe_failed
SMOKE_401_GET rc=200 entries=0 hits=1
SMOKE_GOOD_POST rc=200 ok=True entry={'name': 'smoke', 'entry': 'ai/smoke', 'provider': 'temp-key-smoke', 'base_url': 'http://127.0.0.1:18991/v1', 'model': 'smoke-model', 'api': 'openai-completions', 'cred_ref': 'cred://ai/smoke', 'state': 'pooled', 'probe_status': 'ok', 'probe_chat_http': 200, 'probe_tool_http': 200, 'probe_requests': 2, ...} cred_ref=cred://ai/smoke
SMOKE_GOOD_HITS chat=1 tool=1
SMOKE_LIST rc=200 entries=[('smoke', 'ai/smoke', 200, 200)]
SMOKE_MODELS apiKey=cred://ai/smoke keep=True
SMOKE_MODELS_PLAINTEXT=NO
SMOKE_DELETE rc=200 ok=True
SMOKE_AFTER_DELETE rc=200 entries=0 temp_provider=False
SMOKE_UNWIRED rc=503 code=wiring_unavailable hits=0
SMOKE_PLAINTEXT_FILES=NONE
SMOKE_RC=0
SMOKE_SCRIPT_RC=0
```

## New problems

无。
