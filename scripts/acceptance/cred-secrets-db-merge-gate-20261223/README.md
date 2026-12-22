# Credentials unified-DB merge gate (2026-12-23)

Real-process, fail-first backtest gate for the unified `bridge.db` keystore payload
(`cred_secrets`, DB-authoritative dual-read, legacy import counters, cold-start
keys.json fallback, and `keys_json` escape switch).

Run from the repository root:

```bash
bash scripts/acceptance/cred-secrets-db-merge-gate-20261223/run.sh
```

The script builds the real `cred-key` and `cred-broker` binaries into a private
temporary directory, generates throwaway fake secrets/master key, starts the real
broker against a temporary SQLite DB and loopback fake upstream, and verifies:

- master key file is 0600 and 32 decoded bytes;
- one-time `keys.json` import counts (`entries/existing/imported/names`) and atomic `key.import.legacy`;
- `cred_secrets` rows hold only AES-256-GCM ciphertext + 12-byte nonce metadata;
- DB wins over stale `keys.json`; DB-only cold start works without `keys.json`;
- unavailable DB at cold start falls back to `keys.json` and still serves API injection;
- `-keystore-source keys_json` escape switch ignores and does not mutate DB rows;
- plaintext secrets and raw/hex master key are absent from DB family, keys.json, audit, logs, config.

Exit code 0 means every invariant passed. No real secrets are read or printed.
