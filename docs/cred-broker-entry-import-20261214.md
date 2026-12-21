# Credential broker — entry import (密钥库) and staged-PAT migration

Date: 2026-12-14
Branch: `fix/cred-broker-entry-import-20261214` (push only, not merged)
Marker: `CRED-BROKER-ENTRY-IMPORT-DONE`
Baseline: `beta` @ `c7bb34d` (Stage1-8 already merged)
Scope: the original keystore design — the broker stores the *existing* keys dynamically and injects
them on the control-plane side; a lane only ever receives a temporary capability. **No GitHub App is
required or created**, and this lane creates no App ID / Installation ID prerequisite.

Explicitly **not** done: no production config change, no deploy, no real credential value read,
copied or rotated, no merge into `beta`/`main`.

---

## 1. Keystore status on `beta` (item by item, before this lane)

| Item | State on `beta` @ `c7bb34d` | Gap this lane closes |
| --- | --- | --- |
| Entry types | `git`, `ai`, `api` with `token_env`/`token_file` only; `KeyRef` field exists but resolves nothing | Adds the encrypted store behind `key_ref`, plus `site` (account/password, store-only) |
| Encryption at rest | none — the broker read the secret from env/file at request time | AES-256-GCM per record, nonce per write, AAD binds name+kind+version |
| Master key | none | 0600 regular file, 32 bytes, no symlink, fail-closed `ErrKeyLocked`; `key_check` verifier detects the wrong key at open |
| Import CLI | none | `cmd/cred-key`: `init-key import update rotate delete list show rotate-master migrate-staged` |
| Import UI | none | dash `/api/creds` + creds section (admin only, value pasted or uploaded once, never echoed) |
| Audit | request-level use audit only | `key.import/update/rotate/delete/use/deny/migrate/master-rotate`, sanitised, no values |
| Rotation | none | per-entry `rotate`, `version` counter, `rotate_after_days` → `needs_rotation` |
| Capability binding | capability grants entry+ops+refs; the secret came from env/file, so any broker-side reader saw it | `key_ref` entry + `CheckGrant` at issue/lease/API time; the broker injects, the lane never sees the key |
| Migration | none | `migrate-staged`: staged `.git-credentials` → encrypted entry → verify → enumerate copies → delete under explicit roots |

So `beta` could *route* a credential but could not *store* one. Everything below is additive and
default-off.

---

## 2. What changed

### 2.1 Entry model (`internal/credbroker/config.go`, `entryimport.go`)

| Kind | Stored value | Injection | Lane sees |
| --- | --- | --- | --- |
| `git` | PAT/token + username + upstream | `basic` auth by the relay | capability only |
| `ai` | API key | `Authorization` bearer by the relay | capability only |
| `api` | any header value | `headers[]` with `name`/`format`/`key_ref` | capability only |
| `site` | account + password | **none** (store-only, no relay plane) | nothing |

- `Entry.KeyRef` (and per-header `HeaderSpec.KeyRef`) resolve through the store; `Entry.Secret()`
  returns `(string, error)` so a store failure is never silently treated as “no credential”.
- One reference per entry/header: `key_ref` XOR (`token_env`|`token_file`) is enforced.
- `site` entries are keystore-only by design: they are refused in a broker config because there is
  no plane that could inject them, and a config error is better than a dead entry.
- Keystore off ⇒ any `key_ref` in config is a **load-time error** (`… but keystore is off`).
  That is the whole default-off guarantee: with `keystore:false` no new code path runs.

### 2.2 Encryption (`internal/credbroker/keystore.go`)

```
keys.json
  version: 1
  cipher: "aes-256-gcm"
  key_check: hex(HMAC-SHA256(master, "credbridge-keys-check-v1"))
  entries[]: { name, kind, username, upstream, policy, version, rotate_after_days,
               created_at, updated_at, expires_at, last_used_at,
               cipher: "aes-256-gcm", nonce: b64(12B random), data: b64(GCM seal) }
```

- Key: 32 bytes from `key_file`; `LoadKeyMaster` refuses a symlink, wrong size, or mode with any
  group/other bit, and `GenerateKeyMaster` refuses to overwrite.
- One random 96-bit nonce per write (`crypto/rand`); the AAD is `name|kind|version`, so swapping a
  record between names/kinds or replaying an old version fails authentication.
- `key_check` means a mistyped `-key-file` fails at `OpenKeyStore`, not at first use.
- File is written to a temp file in the same dir with 0600, `fsync`ed, then renamed; read-back
  refuses a `keys.json` whose mode is not 0600.
- Plaintext lives only inside the request that resolved it; `ResolveEntrySecret` zeroes the decoded
  buffer after use.

### 2.3 Import surfaces

CLI (`cmd/cred-key`):

```
cred-key init-key   -key-file M
cred-key import     -store D -key-file M -name git/github -kind git -username x-access-token \
                    -upstream https://github.com -ops fetch,push -repos acme/demo -refs 'refs/heads/fix/*'
                    # value on stdin, or -in <0600 file>; there is no -secret flag
cred-key update|rotate|delete -store D -key-file M -name NAME [flags]
cred-key list|show  -store D -key-file M [-name NAME]
cred-key rotate-master -store D -key-file M -key-file-new M2
cred-key migrate-staged -store D -key-file M -staged PATH -name git/github \
                    [-search-roots R] [-delete-roots D] [-upstream U] [-replace]
```

- The value is read from stdin or a 0600 file only, never argv (an argument is world-readable in
  `ps`). `ReadKeySecretFrom` rejects interior newlines, padding, empty input, TTY-less empty stdin.
- Output is metadata only; `list`/`show`/`import` never print the value or the ciphertext.

Dash (`internal/dash/creds.go`, `page.go`):

- `GET /api/creds` → entries without values (`credsEntryView`: formatted times, `needs_rotation`).
- `POST /api/creds` with `op` = `import|update|rotate|delete`, 64 KiB body cap, dash CSRF header.
- **Admin only.** A viewer gets 403 on both verbs — entry names are sensitive too, so the list is
  not readable by viewers either.
- The value is cleared from the DOM and the request struct after submit, and never rendered back.

### 2.4 Policy ceiling and capability binding

`KeyPolicy{Ops, Hosts, Repos, Refs, Models, ExpiresAt}` is stored with the entry and acts as a
*ceiling*: a capability asking for more is refused at issue time (`keystore policy: …`), in the lease
bootstrap, and on the API plane. Ops are case-folded per kind (`fetch`/`push`/`chat` lower-case,
HTTP methods upper-case) and names are looked up case-insensitively, so `Git/GitHub` cannot shadow
`git/github`.

At startup the broker verifies every configured `key_ref` against the store and exits 1 on a typo
(`entry "git/github": cred-keystore: entry not found: git/typo`), so a mis-referenced entry never
reaches a lane as a mysterious deny.

Denials are audited with a code, never the value; `Sanitize` strips `cbt_`/`cbk_`/`cba_`, `ghp_`,
`github_pat_`, `sk-` and URL userinfo before anything reaches the audit log.

### 2.5 Migration tool (`internal/credbroker/migrate_staged.go`)

`MigrateStagedGitCredential` = read staged file (regular file, no symlink, 0600 only) → parse
`https://user:token@host` → `Put` (or `Rotate` with `replace`) → `Verify` (re-open and decrypt) →
scan `search_roots` (default: the staged dir + `HOME`, depth ≤ 3, symlinked dirs skipped) for copies
with the same HMAC fingerprint → delete **only** paths under `delete_roots` → `Verify` again → audit
`key.migrate`.

Design points:

- `delete_roots` empty ⇒ **report-only**: nothing is deleted, a warning is emitted, and every copy
  is returned with `removable=false` and the reason. Deletion always requires an explicit root.
- `underRoots` compares path elements, not string prefixes, so `/x/gitcred-stage-evil` is not
  inside `/x/gitcred-stage`.
- Fingerprints are HMAC(master) over the file bytes; the report lists path + fingerprint, never the
  value. Deletion is `os.Remove` only (no recursive delete).
- A failed import leaves no entry behind; a duplicate without `replace` returns `ErrKeyExists`.

---

## 3. Enablement chain (on the control plane)

This lane only ships code + a mock backtest. The real migration is an enablement step, run by the
operator, and the value never appears in a chat, lane or report.

| Step | Action | Gate / expected result | Rollback if it fails |
| --- | --- | --- | --- |
| 0 | Pin the branch image/digest; keep the current broker running | new binary starts with `keystore` **off** | — (nothing enabled yet) |
| 1 | `cred-key init-key -key-file /etc/bridge/cred-master.key` → 0600 root, backed up offline | `OpenKeyStore` succeeds; no `keys.json` yet | delete the key file |
| 2 | Migration **report-only**: `cred-key migrate-staged -staged /work/gitcred-stage/.git-credentials -name git/github -search-roots /work /root` | copy list produced, `deleted: []`, warning present, entry `v1` usable (`Verify`) | `cred-key delete -name git/github`; the staged file is still there |
| 3 | Flip broker config: `keystore: true`, `key_file: …`, entry `key_ref: git/github` (keep `token_env` removed), restart | startup banner shows the keystore; a capability issue with an over-reach grant is denied | revert config, restart, `token_env` entry is still in git history |
| 4 | Real lane backtest with **one** lane: clone, fetch, `fix/*` push | lane env has only `BRIDGE_CRED_*`; broker audit has `key.use`; no `key.deny` storm | kill the lane, revert step 3 |
| 5 | Enable `capability_only: true` (Stage8) | unbound issue → 403 `lease-required` | flip back to `false` |
| 6 | Delete the staged PAT and every copy: re-run `migrate-staged` with `-replace -delete-roots /work -delete-roots /root` (or delete by hand from the step-2 list) | `deleted` lists every path, `copies` no longer matches, `Verify` still ok | re-stage from the operator's own secret manager |

Order matters: migration (2) and the real backtest (4) must succeed *before* the staged PAT is
deleted (6); the rollback of (6) is “re-stage from the source of truth”, so do not delete until (4)
is green and the master key is backed up.

Post-conditions to check in the audit log: `key.migrate`, `key.use` (per lane), `key.deny` only for
deliberate negative tests, and no value/plaintext anywhere in `keys.json`, `audit.jsonl` or the
broker request log.

---

## 4. Backtest (mock only, fake values)

Environment: `go1.27.5`, `GOCACHE`/`GOMODCACHE` under `/tmp`, fake PAT/AI/generic/site values
generated for the tests (`ghp_FAKE…`, `sk-…fake…`), no real credential read.

| Scenario | Test | Result |
| --- | --- | --- |
| Import all four kinds, encrypted at rest, grep shows no plaintext | `TestKeyStoreImportAllKindsEncryptedAtRest` | PASS |
| Reopen with the same key, values still usable | `TestKeyStoreReopenWithSameMaster` | PASS |
| Missing / 0644 / short / symlinked / overwritten / wrong master key, tampered record → refused | `TestKeyMasterFailClosed` | PASS |
| Validation, duplicate name (case-insensitive), bad policy | `TestKeyStoreValidationAndDuplicates` | PASS |
| Rotate/delete, version bump, use-after-delete refused | `TestKeyStoreRotateAndDelete` | PASS |
| Capability over-reach denied by the entry ceiling | `TestKeyStoreCheckGrantDeniesOverReach` | PASS |
| Expired entry refused | `TestKeyStoreExpiredEntryDenied` | PASS |
| Audit contains no value; audit write failure fails closed | `TestKeyStoreAuditHasNoPlaintextAndFailsClosed` | PASS |
| Relay injects the stored value to a mock upstream, lane sees only the capability | `TestKeyStoreInjectionE2E` | PASS |
| Over-reach denied **at issue** and audited in the issue audit | `TestKeyStoreOverReachDeniedAtIssue` | PASS |
| `rotate-master` re-seals every record | `TestKeyStoreRotateMasterKey` | PASS |
| `ReadKeySecretFrom` stdin/file rules | `TestReadKeySecretFrom` | PASS |
| Staged fake PAT → migrate → usable → copy list → delete under roots, decoy survives | `TestMigrateStagedPATHappyPath` | PASS |
| Report-only when no delete root; boundary of delete roots | `TestMigrateStagedReportOnlyWhenNoDeleteRoots`, `TestMigrateStagedDeleteRootsAreABoundary` | PASS |
| Negatives: missing/0644/symlink staged file, mixed tokens, duplicate, no replace | `TestMigrateStagedNegatives` | PASS |
| Upstream/policy override really narrows the ceiling | `TestMigrateStagedUpstreamOverrideAndPolicy` | PASS |
| CLI: stdin/-in import, no `-secret` flag, no echo, duplicate/update/rotate/delete, wrong key, `-in` 0644 refused, empty/multi-line stdin refused | `TestCLIImportListRotateDelete`, `TestCLIStdinAndFileGuards` | PASS |
| CLI `migrate-staged` report-only then delete | `TestCLIMigrateStaged` | PASS |
| Dash: viewer 403 on list+write, admin CRUD, value never echoed, 0600 store, missing master key → 503 and no file, CSRF header required | `TestCredsViewerForbidden` … `TestCredsRequiresCSRFHeader` (6) | PASS |
| Default-off: keystore off keeps the Stage1-8 env shape, `key_ref` refused, legacy issue unchanged | `TestKeystoreOffKeepsLegacyPath` | PASS |

Aggregate (branch vs `beta` @ `c7bb34d`, same toolchain):

| Command | Branch | beta |
| --- | --- | --- |
| `go build ./...` | PASS | PASS |
| `go vet ./...` | PASS | PASS |
| `go test ./...` | 52 `ok`, 8 no-test, **0 FAIL** | 51 `ok`, 8 no-test, 0 FAIL |
| `internal/credbroker` top-level+sub tests | 104 PASS | 86 PASS |
| `internal/dash` | 180 PASS | 174 PASS |
| `cmd/cred-key` (new) | 3 PASS | — |
| `go test -race ./internal/credbroker/ ./internal/dash/ ./cmd/cred-key/` | PASS | — |

No new failures; the extra `ok` package is the new `cmd/cred-key`.

---

## 5. Residual risks (honest list)

1. **The migrated PAT is still wide-scope.** Migration does not narrow the token itself. What it
   buys today: the value sits encrypted in the keystore, only the broker can read it, only issued
   capabilities can use it, and every use is audited. Narrowing/rotating the underlying token
   (fine-grained PAT) remains optional, not a prerequisite.
2. **Master key is a single point of failure.** Lost key ⇒ store unrecoverable by design; the
   operator must back it up offline. There is no re-key without the old key.
3. **`key_check` detects a wrong key, not a malicious swap of both `keys.json` and the key file.**
   An attacker who can write the state dir can also replace the master key; that is filesystem
   trust, same as any local secret file.
4. **Deletion is best-effort.** `migrate-staged` deletes only listed paths under explicit roots;
   copies outside the searched roots (other homes, other hosts, editor backups, `~/.config/git`)
   are not found. The report lists what it saw so the operator can finish the cleanup.
5. **`site` entries are store-only.** There is no browser/session plane, so these entries cannot be
   used yet; they exist so the keystore schema does not need a migration when that plane arrives.
6. **No HSM/KMS, no per-entry DEK.** All records share the master key; GCM AAD binds name/kind/
   version, but a memory dump of the broker process would expose plaintext during a request.
7. **Dash is the only UI, no 2FA step-up.** Admin is already the top role; a stolen admin session
   can rotate/delete entries. Values still cannot be read back through the UI or API.
8. **Migration assumes one credential per staged file.** A `.git-credentials` with several hosts is
   refused (explicitly), so it must be split by hand — deliberate, to avoid guessing which line is
   the lane's upstream.

---

## 6. Conflict surface with parallel lane `fix/cred-broker-secret-import-20261214` (4842)

4842 built an App-private-key import store (`internal/credbroker/secrets.go`, 921 lines, in that lane's
worktree only — it is not present in this clone). After the pivot the App path is **optional and non-blocking**;
this lane's `keystore.go` is the mainline.

| File | This lane | 4842 | Merge note |
| --- | --- | --- | --- |
| `internal/credbroker/keystore.go` | owner | absent | canonical |
| `internal/credbroker/secrets.go` | untouched | owner | keep App-specific code behind its own type; do not merge its encryption into `keystore.go` |
| `internal/credbroker/config.go` | `KeyRef`, `Secret() (string,error)`, `BindKeyStore`, `Keystore`/`KeyFile` | its own entry fields | text conflicts possible in `Validate`; this lane only adds a `keystore off + key_ref` error and a `site` refusal |
| `internal/credbroker/server.go` | `SetKeyStore`, `checkKeyGrant` in git/AI/API issue | App binding hooks | additive; keep both |
| `internal/credbroker/leasebootstrap.go` | `LeaseIssuer.Keys`, `checkKeyGrants` | none known | additive |
| `internal/credbroker/audit.go` | no change (reuses `Sanitize`) | may extend events | event names here are `key.*`; 4842 should namespace its own |
| `internal/dash/*` | new `creds.go` + page section | App import UI may touch `page.go` | `page.go` has 41 `creds` lines in a self-contained section; merge by keeping both sections |
| `cmd/cred-key/*` | new | App key import CLI (if any) | separate binary is fine |

If both land, the order should be: this lane first (generic store + migration), then 4842 reduces
itself to an App-key *producer* that writes a `git`/`ai` entry through `cmd/cred-key`, reusing
`KeyStore.Put` instead of its own store.

---

## 7. Not done / next (explicitly out of scope here)

- Deploy, production config change, `capability_only` flip, real lane backtest → enablement lane.
- Deleting or rotating the real staged PAT → enablement lane (step 6 above).
- GitHub App creation → cancelled by direction; optional later, non-blocking.
- Retirement of the Python file guard / `internal/relay/policy.go` staged-file fingerprinting →
  follows the staged-file deletion, not this lane.
