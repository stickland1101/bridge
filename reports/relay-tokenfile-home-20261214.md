# Relay token_file ~ expansion regression — 2026-12-14

Branch: `fix/relay-tokenfile-home-20261214`
Marker: `RELAY-TOKENFILE-HOME-DONE`
Baseline: `main` @ `1c65721` (batch-1438)
Status: branch only; no merge, no deploy, no real credential value read.

## 1. Failure and root-cause path

P0 deploy of `bridge-relay` at `sha-1c65721` restarted with:

```
读取策略失败: /home/bridge/.config/bridge/executors/agent.json:
token_file /.config/bridge/ecs.token（0 字符，至少要 24）
```

The policy file contains `"token_file": "~/.config/bridge/ecs.token"`, the
container runs as `--user 1000:1000` with `HOME=/home/bridge`, and the mount
`/home/collin/.config/bridge -> /home/bridge/.config/bridge` is correct.

Exact load chain:

1. `cmd/bridge/executor.go:222` `loadPolicies` (for `executor relay -all`,
   also `cmd/bridge/executor.go:156` `executor.LoadDir`)
2. `internal/executor/policy.go:500` `LoadDir`
3. `internal/executor/policy.go:479` `Load`
4. `internal/executor/policy.go:559` `normalize` ->
   `p.TokenFile = expandHome(p.TokenFile)`
5. `internal/executor/policy.go:611` `Validate` -> `SecretLen`, which prints
   the already-expanded path.

The failing function is `expandHome` in `internal/executor/policy.go`. Its
pre-fix implementation had a single home source:

```go
home, err := os.UserHomeDir()
```

On Unix that is `$HOME`; when the relay process did not see the mounted
`HOME=/home/bridge` for uid 1000 (uid 1000 is absent from the relay target's
`/etc/passwd`), the resolver degraded to `/`, so
`filepath.Join("/", ".config/bridge/ecs.token")` became
`/.config/bridge/ecs.token`.

Audit note: `git diff c7bb34d..1c65721 -- internal/executor/policy.go` does
**not** change `expandHome`; the batch adds `BootstrapWindows`, `isAbsPath`,
and `-token-policy` / `RelayArgsFor` shared-token handling. The defect is the
env-only assumption in `expandHome`, exposed by the uid/HOME combination of
the new relay invocation, not a textual edit to the function. The 1c65721
`-token-policy` path calls `executor.LoadDir` again per registration, so the
same resolver must also be correct there.

## 2. Fix

`internal/executor/policy.go` now resolves home in this order:

1. `$HOME` (container mount view; authoritative when present)
2. passwd (`os/user.Current().HomeDir`) only when `$HOME` is empty
3. `os.UserHomeDir()` as a final platform fallback

If no home resolves, `~...` is returned unchanged rather than being joined
with `/`. `~/x` and `~` behavior is otherwise unchanged; absolute paths,
relative paths, and `~user` are untouched.

Regression test: `internal/executor/policy_home_test.go`

- `HOME=/home/bridge` wins and passwd is never consulted.
- `HOME` missing falls back to passwd.
- no passwd and no HOME leaves `~...` unchanged.
- production `agent.json` shape (`kind` absent, `token_file` in `~` form)
  loads with a fake 0600 token file, uid absent from passwd modeled by a
  wrong passwd stub, and asserts `TokenFile == $HOME/.config/bridge/ecs.token`
  plus `SecretLen`.

## 3. Verification (this branch, Go 1.27.5)

| Command | Result |
| --- | --- |
| `go test ./internal/executor -run 'TestExpandHome|TestLoadAgentPolicy' -count=1` | PASS (4 tests) |
| `CGO_ENABLED=0 go build ./...` | PASS |
| `go build ./...` | PASS |
| `go vet ./...` | PASS |
| `go test ./... -count=1` | 56 `ok`, 8 no-test, **0 FAIL** |

No new failures. The 4 new tests are the only test delta in
`internal/executor`.

## 4. Cred-broker entry migration (item 4, read-only)

### 4.1 Entry form

The 4843 entry-import migration entry is a **standalone binary**,
`cmd/cred-key` (subcommands `init-key import update rotate delete list show
rotate-master migrate-staged`). It is **not** a `bridge` subcommand and
**not** only a dash API.

Dash is the admin UI/API for entry CRUD: `GET/POST /api/creds` (admin only).
The broker daemon is the separate `cmd/cred-broker` binary. Neither is
present in the production image today (see 4.6).

### 4.2 Master key generation and custody

```sh
sudo install -d -m 0700 /etc/bridge
cred-key init-key -key-file /etc/bridge/cred-master.key
sudo chmod 0600 /etc/bridge/cred-master.key
```

- 32 bytes, generated with `crypto/rand`; `GenerateKeyMaster` refuses to
  overwrite an existing key.
- `LoadKeyMaster` refuses a symlink, wrong size, or any group/other bit.
- Custody: operator/root-owned 0600 file, backed up offline **before** any
  import. Lost key means the store is unrecoverable by design; there is no
  re-key without the old key.
- `keys.json` lives in the broker `state_dir` (example:
  `/var/lib/cred-broker`), written 0600 via temp file + fsync + rename.
- `key_check` in `keys.json` makes a wrong/mistyped key fail at open.

### 4.3 Report-only migration

Do this before deleting anything:

```sh
sudo cred-key migrate-staged \
  -store /var/lib/cred-broker \
  -key-file /etc/bridge/cred-master.key \
  -staged /work/gitcred-stage/.git-credentials \
  -name git/github \
  -search-roots /work,/root
```

Expected: entry `v1` is written and `Verify` succeeds; a copy list is printed;
`deleted: []`; a warning because no `-delete-roots` was given. The staged file
is still present.

### 4.4 Switch the broker config to the keystore

```json
{
  "keystore": true,
  "key_file": "/etc/bridge/cred-master.key"
}
```

Change the entry from `token_env`/`token_file` to `key_ref`:

```json
{
  "name": "git/github",
  "upstream": "https://github.com",
  "username": "x-access-token",
  "key_ref": "git/github"
}
```

`key_ref` XOR (`token_env`|`token_file`) is enforced; with `keystore:false`
any `key_ref` is a load-time error. Restart `cred-broker -config ...`.
Startup verifies every configured `key_ref` and exits 1 on a typo.

### 4.5 Capability-only switch (Stage8)

Broker config (must be paired; `capability_only` requires `lease_bootstrap`):

```json
{
  "lease_bootstrap": true,
  "capability_only": true
}
```

Runner/lane side:

```sh
BRIDGE_CRED_DISPATCH=on
BRIDGE_CRED_LEASE_BOOTSTRAP=on
BRIDGE_CRED_CAPABILITY_ONLY=on
# plus the 0600 lease token file / BRIDGE_CRED_* values written by cred-lease
```

Behavior when on:

- `POST /v1/capability` without a `lease` returns **403 `lease-required`** and
  mints nothing.
- runner removes static-PAT pointers (`GIT_CONFIG_GLOBAL`,
  `GIT_CONFIG_SYSTEM`, `GIT_CONFIG_COUNT/KEY_*/VALUE_*`, `GIT_ASKPASS`,
  `SSH_ASKPASS`, `GIT_CREDENTIAL_HELPER`, `GIT_CREDENTIALS`) before dispatch;
  any issuance/lease-token error is fatal.
- `cred-lease` with `BRIDGE_CRED_CAPABILITY_ONLY=on` and
  `BRIDGE_CRED_LEASE_BOOTSTRAP` off exits 2 instead of silently continuing on
  a static PAT.

Order: migrate report-only (4.3) -> switch keystore (4.4) -> one real lane
retest with `fix/*` push (4.7) -> capability-only (4.5) -> delete staged PAT
(4.8) last.

### 4.6 Production-image gap (enablement blocker)

`deploy/docker/Dockerfile` builds and copies only `cmd/bridge` and
`cmd/a2a-server`. It does **not** build or install `cmd/cred-key`,
`cmd/cred-broker`, `cmd/cred-lease`, or `cmd/cred-git-helper`, and
`compose.control.yml` has no cred-broker service. Therefore the current
production image has no `cred-key` and `bridge --help` has no `credbroker`
subcommand. That is an enablement blocker for the exact commands above.

Minimal image fix (not done in this lane, no deploy):

```dockerfile
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/cred-key ./cmd/cred-key
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/cred-broker ./cmd/cred-broker
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/cred-lease ./cmd/cred-lease
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/cred-git-helper ./cmd/cred-git-helper

COPY --from=build /out/cred-key /usr/local/bin/cred-key
COPY --from=build /out/cred-broker /usr/local/bin/cred-broker
COPY --from=build /out/cred-lease /usr/local/bin/cred-lease
COPY --from=build /out/cred-git-helper /usr/local/bin/cred-git-helper
```

Then add a `cred-broker` compose service with the config file (0600), state
dir, master key (0600), and admin unix socket; the lane side needs
`cred-lease` and `cred-git-helper` on the lane image. Until that lands,
operators must run these binaries from a host build (or `go run`), not from
the production image.

### 4.7 Real-lane retest

Use one lane only:

1. Bootstrap/renew a lease capability; confirm the lane env has only
   `BRIDGE_CRED_*` and no staged PAT pointer.
2. `git clone`, `git fetch`, then push a `fix/<topic>` branch.
3. Broker audit must show `key.use`; no `key.deny` except deliberate negative
   tests; no plaintext/token value in `keys.json`, `audit.jsonl`, or logs.
4. Negative checks: push to `main`/`beta` denied (`protected-ref`), expired
   token denied, ended lease token revoked.
5. Only after the lane is green, proceed to 4.8.

### 4.8 Delete the staged PAT and copies

After 4.7 is green and the master key is backed up:

```sh
sudo cred-key migrate-staged \
  -store /var/lib/cred-broker \
  -key-file /etc/bridge/cred-master.key \
  -staged /work/gitcred-stage/.git-credentials \
  -name git/github \
  -replace \
  -search-roots /work,/root \
  -delete-roots /work \
  -delete-roots /root
```

Expected: the report lists `deleted` paths only under the explicit roots; the
step-2 copy list no longer matches; `Verify` still succeeds. Deletion is
`os.Remove` only under explicit roots and is report-only without
`-delete-roots`.

Rollback: flip `capability_only`/`keystore` off and restart the broker; the
staged PAT must be re-staged from the operator's source of truth. Do not
delete the staged file before 4.7 is green and the master key is backed up.
