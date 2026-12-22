# Cred secrets unified-DB merge gate — checkpoint (2026-12-23)

Lane: `fix/cred-secrets-db-merge-gate-20261223`
Status: checkpoint (settlement pending; final report + smoke follow in this branch)
Marker: `CRED-SECRETS-DB-MERGE-GATE-CHECKPOINT`

## Gate0
- Host `68a46c4c9ca6`, cwd `/work/bridge-credsecrets` (isolated clone, unique suffix; shared `/work/bridge` untouched and left dirty on `main`).
- `/work/bridge` is a git repo; `origin` resolves via global `insteadOf` rewrite to `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`.
- `df -h /work`: 106G available (>= 20G).
- Session tmp: `/tmp/credsecrets-20261223-6217`. No credentials read/printed; fake test values only; no production writes/deploys/branch deletions.

## Ancestry / deployment evidence (ls-remote + local object graph)
- `git ls-remote origin refs/heads/main` = `12e812104f1e00832acfe241538cec5ff22c8363` (`Merge pull request #67 from stickland1101/beta`).
- `git ls-remote origin refs/heads/beta` = `62c645ada8eaeb49128729558efbeed4ee112a4f`.
- Payload merge `10e13dc4` is an ancestor of both `origin/main` and `origin/beta` (`git merge-base --is-ancestor`, rc=0 both).
- `git merge-base origin/beta origin/main` = `62c645ad...` (beta tip); main tip merges beta tip. Payload files (`internal/credbroker/keystore_db.go`, tests, reports) are present in both `origin/main` and `origin/beta` trees.
- Verdict: code/commit ancestry has reached `main`. Live deployed runtime row evidence is **UNKNOWN** from this host: no `/home/collin/.local/state/bridge` state dir, no `bridge.db`, no Docker CLI / cred-broker container. Repo-only deployment reports are not a substitute for real-row evidence.

## Fail-first gate (implemented)
`internal/credbroker/keystore_db_backtest_gate_test.go` uses real `bridge.db` + `credevents` transaction adapter (not a fake store) and covers:
1. ciphertext row in `cred_secrets` (`aes-256-gcm`, enc_version 1, 12-byte nonce) + atomic legacy-import event row
2. plaintext secret and raw/hex master key absent from DB family, keys.json, audit and metadata list
3. dual-read per-name DB wins + cold-start DB outage falls back to keys.json fail-closed
4. legacy import `Total/Existing/Imported/Names` counts, idempotent rerun, corrupt legacy aborts with zero writes
5. escape switch `source=keys_json` ignores/writes-around DB rows and leaves DB ciphertext unchanged

Local run at 19:32Z:
`go test ./internal/credbroker -run 'TestCredSecretsDBBacktestGate' -count=1 -v` -> rc=0, 4/4 PASS (0.600s).

## Pending before settlement
- Real-process/CLI smoke (`cred-key init-key/import`, real `cred-broker` startup + data-plane API injection, DB fallback, escape switch, SQLite/real-row checks).
- Related package tests + gap checklist + registry-surface section + smoke section in final report.
