# Credentials unified-DB merge gate (2026-12-23)

Lane: `fix/cred-secrets-db-merge-gate-20261223`
Status: **settled pending merge** (acceptance/tests/gates complete locally; merge not performed by this lane).
Marker: `CRED-SECRETS-DB-MERGE-GATE-DONE`

## 1. Gate0

- Checked at `2026-12-22T19:19:51Z`: `pwd=/work/bridge`, hostname `68a46c4c9ca6`, user `root`.
- `/work` exists; `df -h /work` = overlay 108G total, 1.8G used, **106G available** (>= 20G requirement: PASS).
- `/work/bridge` is a git repository (left untouched; dirty on `main` from other work).
- Origin remote: `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (via broker `insteadOf` rewrite; `git config --get-regexp insteadOf` showed GitHub HTTPS and SSH rewrites present).
- Isolated checkout: `/work/bridge-credsecrets`, branch `fix/cred-secrets-db-merge-gate-20261223`, cloned with `--filter=blob:none --no-checkout --no-single-branch` and checked out from `origin/main`.
- Session temp dir: `/tmp/credsecrets-20261223-6217`. No production writes, no branch deletions, no plaintext keys printed.

## 2. Payload ancestry and deployment verdict

| Check | Evidence | Result |
|---|---|---|
| Remote `main` | `git ls-remote origin refs/heads/main` = `12e812104f1e00832acfe241538cec5ff22c8363` | at main tip |
| Remote `beta` | `git ls-remote origin refs/heads/beta` = `402746d5cc964b6b0f5e4724faf5b15972d8bc5a` (advanced from `62c645ad` during lane; fetched single branch) | contains payload |
| Payload commit | `10e13dc45aada5a1ec64e3e854b7bfae65d623bb` (`docs(report): record beta sync, retests, remote verification and source branch deletion`) | ancestor of `origin/main` rc=0 and `origin/beta` rc=0 |
| Implementation commit | `15f4dfd` (`feat(creds) unify encrypted keystore in bridge.db`) | ancestor of `origin/main` rc=0 |
| Payload files at `origin/main` | `internal/credbroker/keystore_db.go`, `internal/credbroker/keystore_db_internal_test.go`, `internal/credbroker/keystore_unified_external_test.go`, `internal/credevents/cred_secrets_test.go`, `reports/cred-secrets-unified-db-20261219.md` | all present |
| Live deployed real-row evidence | `ls -ld /home/collin/.local/state/bridge /home/collin/.local/share/bridge` -> both `No such file or directory`; `command -v docker podman sqlite3` -> no output; no live `bridge.db` / cred-broker container observable from this host | **UNKNOWN** |

**Verdict:** the payload commit/code tree has verifiably reached `main` (and current `beta`) by `ls-remote` + `merge-base --is-ancestor` + tree contents. Live deployment real-row evidence (`cred_secrets`/`cred_events` rows on the running production deployment) is **UNKNOWN** from this host because no deployed state directory/DB/container runtime is accessible; repository-only reports were not treated as a substitute.

## 3. Fail-first gate added

- Go backtest gate (new): `internal/credbroker/keystore_db_backtest_gate_test.go` (`package credbroker_test`, uses real `credevents.OpenSink` + `credevents.NewBrokerSecretStore`, not a fake SecretStore).
- Tests cover: ciphertext-only DB row + master key/secret absence; atomic import event; dual-read DB precedence + cold DB failure fallback; import counters + corrupt legacy abort; escape switch (`source=keys_json`).
- Fail-first baseline: `git grep -n -E 'OpenKeyStoreWithOptions|cred_secrets|KeystoreSource' 15f4dfd^ -- internal/credbroker internal/credevents` -> no matches (`rc=1`); the gate targets APIs/tables absent before the payload, so the old tree fails to compile/satisfy the gate.
- Real-process acceptance gate (new): `scripts/acceptance/cred-secrets-db-merge-gate-20261223/run.sh` + `gate.py` + `README.md`. It builds real `cred-key`/`cred-broker`, uses throwaway fake secrets, a real temp SQLite DB, real admin unix socket and loopback fake upstream; output is counts/booleans only.

## 4. Smoke (real process / real invocation)

### 4.1 Real CLI + broker process gate

- Modules: `cmd/cred-key` (`init-key`, `import`, `update`), `cmd/cred-broker` (real startup, admin `/v1/capability`, data plane `/v1/api/<entry>/path` → loopback fake upstream), SQLite `bridge.db` rows via `cred_secrets` / `cred_events`.
- Exact command (from repo root `/work/bridge-credsecrets`):
  `TMPDIR=/tmp/credsecrets-20261223-6217 bash scripts/acceptance/cred-secrets-db-merge-gate-20261223/run.sh`
- Redacted result text:
  ```text
  PASS: built real cred-key and cred-broker binaries
  PASS: init-key mode=0600 decoded_bytes=32
  PASS: real broker startup + admin issue + API injection via DB-imported entry (import counts 1/0/1)
  PASS: dual-read DB wins over stale keys.json value; import reconciliation total=2 existing=1 imported=1 names=[api/extra]
  PASS: DB-only cold start (keys.json removed) decrypts/injects from bridge.db ciphertext
  PASS: cred_secrets rows=2 cipher=aes-256-gcm enc_version=1 nonce=12B atomic import events=2, no plaintext
  PASS: cold-start DB outage falls back to keys.json; real API injection succeeds; no DB writes
  PASS: escape switch -keystore-source keys_json serves keys.json and leaves DB cred_secrets unchanged
  PASS: plaintext secrets and raw/hex master key absent from bridge.db family, keys.json, audit, logs, config
  GATE PASS rc=0
  ```
- `rc=0` (`2026-12-22T19:42:29Z`, runtime ~41s).

### 4.2 Go backtest gate

- Module: `internal/credbroker` (external test package against real `credevents` SQLite store).
- Exact command: `go test ./internal/credbroker -run 'TestCredSecretsDBBacktestGate' -count=1 -v`
- Redacted result text:
  ```text
  === RUN   TestCredSecretsDBBacktestGateCiphertextInDBMasterKeyAbsent
  --- PASS: TestCredSecretsDBBacktestGateCiphertextInDBMasterKeyAbsent (0.11s)
  === RUN   TestCredSecretsDBBacktestGateDualReadDBWinsAndFallback
  --- PASS: TestCredSecretsDBBacktestGateDualReadDBWinsAndFallback (0.08s)
  === RUN   TestCredSecretsDBBacktestGateImportCountsAndCorruptAbort
  --- PASS: TestCredSecretsDBBacktestGateImportCountsAndCorruptAbort (0.24s)
  === RUN   TestCredSecretsDBBacktestGateEscapeSwitch
  --- PASS: TestCredSecretsDBBacktestGateEscapeSwitch (0.15s)
  PASS
  ok  	github.com/stickland1101/bridge/internal/credbroker	0.600s
  ```
- `rc=0`.

### 4.3 Related package tests

- Exact command: `go test ./internal/credbroker ./internal/credevents ./cmd/cred-broker ./cmd/cred-key -count=1`
- Redacted result text:
  ```text
  ok  	github.com/stickland1101/bridge/internal/credbroker	147.908s
  ok  	github.com/stickland1101/bridge/internal/credevents	2.797s
  ?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
  ok  	github.com/stickland1101/bridge/cmd/cred-key	28.061s
  ```
- `rc=0`.

## 5. Registry-surface

| Surface | Finding / evidence |
|---|---|
| Registry | `docs/lifecycle-registry.md` row 167 registers `cred-keystore-keysjson-db` (`dual-write`, cred-broker, transition mirror) and row 168 registers `cred-audit-jsonl-db`; row references `cmd/cred-broker/main.go:34,84,145`. Gap: no lifecycle-registry entry lists the new `BRIDGE_CRED_SECRETS_SOURCE` / `BRIDGE_CRED_SECRETS_DUALWRITE` env switches themselves (see G4). |
| Env | `deploy/docker/compose.control.yml:445-450` wires `BRIDGE_CRED_SECRETS_SOURCE="${BRIDGE_CRED_SECRETS_SOURCE:-db}"` and `BRIDGE_CRED_SECRETS_DUALWRITE="${BRIDGE_CRED_SECRETS_DUALWRITE:-on}"`; `deploy/docker/containers.spec.json:121-122,165-166` mirrors both; `cmd/cred-broker/main.go:33-34,131,145` resolves flag > env with exit 2 on invalid values. No production env file changed by this lane. |
| Dual-write surface | `source=db` (default) writes `cred_secrets`; `dualwrite=on` (default) mirrors DB secret mutations to `keys.json`, `off` leaves DB authoritative with `keys.json` read fallback; `source=keys_json` is the explicit escape switch that reads/writes only `keys.json` and does not mutate `cred_secrets`. Audit JSONL remains a separate dual-write transition (`BRIDGE_CRED_AUDIT_JSONL=off`); see registry rows 167-168. |
| Conflict surface | `cred_secrets`, `cred_events`, `cred_capabilities`, `cred_schema_migrations` are distinct from bridgedb's tables; shared `bridge.db` uses WAL + `BEGIN IMMEDIATE` + busy timeout. No table/schema name conflict found. Operational conflict: offline `cred-key` remains legacy `keys.json`-only (`cmd/cred-key/main.go:133`), while broker defaults to DB authoritative; existing names are skipped by import reconciliation (see G1/G2). |
| Schema | `internal/credevents/schema.go` `CredSchemaVersion = 4`; v3 creates `cred_secrets` with cipher/enc_version/nonce/ciphertext columns, checks and `kind`/`updated` indexes; migrations tracked checksum-authoritatively in `cred_schema_migrations`. File-wide `PRAGMA user_version` is seeded only when still 0 (`schema.go:454-476`) so it does not overwrite bridgedb's registry. No schema high-water conflict found; migration must still be applied to the deployed DB before relying on rows (live state UNKNOWN). |

## 6. Gap checklist

| ID | Gap | Evidence | Impact | Recommendation |
|---|---|---|---|---|
| G1 | `cmd/cred-key` offline CLI not wired to unified DB/source/dualwrite | `cmd/cred-key/main.go:133` calls legacy `credbroker.OpenKeyStore`; no `SecretStore`/`KeyStoreOptions` wiring | Offline `update/rotate/delete/import` mutate only `keys.json`; in default broker `source=db` these changes are invisible/ignored | Wire `cred-key` open path to `credevents.NewBrokerSecretStore` + `OpenKeyStoreWithOptions` with `-keystore-source`/env parity, or fail-closed refuse mutating legacy CLI when DB mode is expected |
| G2 | Legacy import silently skips existing DB names | `internal/credbroker/keystore_db.go:291-292` increments `Existing` and skips; gate log `entries=2 existing=1 imported=1` with stale legacy value ignored | Editing an existing name in `keys.json` during DB mode does not update DB; rollback/escape reliance on stale `keys.json` can mislead | Document immutable-until-rotated behavior; add operator check or reconciliation/update path if legacy edits are supported |
| G3 | Broker healthz is liveness-only during DB fallback/degraded mode | `internal/credbroker/server.go` `/healthz` liveness only; fallback path logs `database unavailable at open; serving keys.json fallback` but health endpoint remains 200 | Orchestrator/operator cannot detect DB outage/fallback from health alone; writes/spooling may degrade silently | Expose explicit degraded/source/DB-error readiness detail or metric (without secrets), and alert on fallback log/spool |
| G4 | Registry/env docs incomplete for new switches | `docs/lifecycle-registry.md` has row 167 but no `BRIDGE_CRED_SECRETS_SOURCE`/`DUALWRITE` entries; `deploy/docker/control.env.example` has no notes for them | Operator discoverability/rollback audit trail weaker than compose/spec wiring | Add lifecycle-registry rows and sample env comments pointing to DB default, escape `keys_json`, and mirror-off caveat |
| G5 | Live deployed real-row evidence unverifiable from this host | Section 2 host checks; no state dir/DB/docker | Deployment claim limited to code ancestry; production row/count verification remains **UNKNOWN** | On deployment host verify `cred_secrets`/`cred_events` counts and broker startup import log; retain as merge/deploy acceptance evidence |
| G6 | `keys.json` mirror-off rollback caveat manual | Existing report section 4.2/rollback notes: with mirror off, new DB writes are not in `keys.json` | Blind escape rollback could drop recent secrets | Before switching escape after mirror-off, require explicit DB→file reconcile/check; keep mirror on through observation window |

## 7. New issues

Two new operational gaps found during this gate and reported immediately via `lane_notify` (`kind=milestone`, seq 2, `2026-12-22T19:47:50Z`, lane inbox `cred-secrets-db-merge-gate-20261223/2-milestone-20261222T194750Z.json`):

1. **Offline `cred-key`/existing-name reconciliation gap (G1+G2):** symptom: `cred-key` opens legacy keys.json only; import skips existing DB names. Evidence: `cmd/cred-key/main.go:133`, `internal/credbroker/keystore_db.go:291-292`, gate A2 log `entries=2 existing=1 imported=1 names=[api/extra]` while stale existing value was ignored. Impact: offline edits/rotations/deletes to existing keys.json entries are lost in default DB mode. Recommendation: wire `cred-key` to unified DB store/options (or fail closed) and add legacy-vs-DB reconciliation/update semantics or explicit operator guard.
2. **Degraded-mode observability + registry surface (G3+G4):** symptom: `/healthz` stays liveness-only during DB fallback and lifecycle-registry/control env docs omit new env entries. Evidence: `server.go` `/healthz`; fallback log path in `cmd/cred-broker/main.go`; `docs/lifecycle-registry.md` rg for `BRIDGE_CRED_SECRETS` returns no rows. Impact: fallback/degraded state and switch ownership harder to detect/audit. Recommendation: add degraded/source readiness detail (redacted) and register both env vars in lifecycle registry/control env example.

No other new issues found; no production changes made.

## 8. Settlement notes

- Only `fix/cred-secrets-db-merge-gate-20261223` is pushed; `main` and `beta` untouched. No branch deletions attempted.
- Settlement status is pending merge; counts are complete only after merge. Final branch head self-check via `ls-remote` is in the lane settlement message.
