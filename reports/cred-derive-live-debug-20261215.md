# Credential derive live failure diagnosis — 2026-12-15

Branch: `fix/cred-derive-live-debug-20261215` (from `49b66bb`, includes `2f7a154` / `b09f447`)
Marker: `CRED-DERIVE-LIVE-DEBUG-DONE`
Status: branch only; no merge, no deploy, no production switch change, no credential value read.
Deliverable: exact config/deployment change list for the main session (no code fix required; the failing path is working as designed fail-closed).

## 1. Root cause (one sentence)

Dispatch fails **before derive** because `BRIDGE_CRED_DISPATCH=on` / `BRIDGE_CRED_CAPABILITY_ONLY=on` auto-enable the dispatch-time lease refresh (`cmd/acp-remote/cred_refresh.go:73`), while the lane's `/usr/local/bin/bridge` is still `3ea885d` (older than commit `4f78908` that added `cred refresh-lane`, and lacking the refresh subcommand) and no bridge updater URL is configured, so `refreshScript` immediately exits 20 with `bridge_subcommand_missing` at `cmd/acp-remote/cred_refresh.go:139-140`; `cmd/acp-remote/main.go:2656-2662` then returns 1 before `issueDispatchCredential` at `cmd/acp-remote/main.go:2674`, so the broker never receives a derive request (`cmd/acp-remote/cred_dispatch.go:485-499`).

## 2. Evidence (file:line + live host/log)

1. **Refresh runs before derive and is fail-closed**
   - Enabled automatically by `BRIDGE_CRED_DISPATCH` / `BRIDGE_CRED_CAPABILITY_ONLY`:
     `cmd/acp-remote/cred_refresh.go:73`.
   - Dispatch path: `cmd/acp-remote/main.go:2656-2662` returns 1 on refresh error,
     before `issueDispatchCredential` at `cmd/acp-remote/main.go:2674`.
   - Derive (lease mode) is only reached later at `cmd/acp-remote/cred_dispatch.go:485-499`.
2. **Refresh script fails on the missing subcommand**
   - `cmd/acp-remote/cred_refresh.go:127-164` (`refreshScript`):
     - probe `"$bp" cred refresh-lane -h` at line 139;
     - if missing and `BRIDGE_CRED_BRIDGE_URL` is empty: `fail bridge_subcommand_missing` at line 140;
     - `fail()` prints JSON and exits 20 at line 134.
   - Lane binary on the reported lane (this host):
     - `/usr/local/bin/bridge --version` -> `bridge 3ea885d`
     - `/usr/local/bin/bridge cred refresh-lane -h` -> rc 2, `unknown cred command: refresh-lane`
     - commit chronology: `3ea885d` (2026-12-14 17:00Z) predates `4f78908`
       (2026-12-14 20:47Z, "fix(cred): refresh lease credentials on real dispatch spawn path").
     - `/usr/local/bin/cred-git-helper` and `/usr/local/bin/cred-lease` shims exist (mtime 00:46).
3. **Live lane log matches the failing script exactly**
   - `/tmp/bridge-serve.log:622-623`, `:645-646`, `:661-662` (just before this lane started):
     ```
     exec start trace=cred-refresh ... argv0=/bin/sh
     exec exit  trace=cred-refresh ... code=20 dur_ms=16/36/55
     ```
   - Replaying the exact `refreshScript` from `cmd/acp-remote/cred_refresh.go:127-164`
     against the lane's current `/usr/local/bin/bridge` with the production-shaped empty
     updater URL and `BRIDGE_CRED_REQUIRED_VERSION=31f1eb0`:
     `rc=20`, `ms=51.2`, stdout `{"ok":false,"error_class":"bridge_subcommand_missing"}`.
     This matches the observed 16–55 ms exit-20 calls.
4. **Why no broker derive event / why codeg shows ~14s cancelled shell**
   - Derive is never called: `cred_refresh.go:275-276` logs
     `CRED-DISPATCH-REFRESH-FAIL ... error_class=bridge_subcommand_missing` to
     control-plane stderr (not captured), then `main.go:2662` returns 1 before
     any `DeriveFromLease` (`cred_dispatch.go:499`). Hence broker audit has no derive row.
   - The session never gets an `external_id` because dispatch aborts before
     `buildArgv`/session creation (`main.go:2662` precedes `main.go:2674` and `main.go:2680`).
   - Turning `BRIDGE_CRED_DISPATCH=off` makes spawn succeed immediately because both
     `credRefresh.Enabled` and `credDispatch` become inactive, so all credential-plane
     gates are skipped.
5. **Version-pin trap**
   - `deploy/acp-remote.env.example:39` shows the old pin `BRIDGE_CRED_LANE_VERSION=31f1eb0`.
   - `refreshScript` compares the configured pin for **exact equality** with
     `/usr/local/bin/bridge --version` (`cred_refresh.go:132,138,143`) and
     `checkLaneCredPlane` also requires exact equality (`cred_dispatch.go:326-331`).
   - Therefore, after upgrading the lane binary to `2f7a154`, leaving the pin at
     `31f1eb0` (or setting any value not equal to the installed lane build) will
     still fail refresh with `version_stale_no_updater` (no updater URL), and will
     later fail `CRED-DISPATCH-LANE-STALE` at `cred_dispatch.go:455-458`.

## 3. Exact config / deployment change list (main session)

No credential values are needed or included. Apply in this order:

### 3.1 Lane side (required)

Replace the lane's `/usr/local/bin/bridge` with the build containing `4f78908`
(use the same deployed build as the control side, `2f7a154`; any build at/after
`4f78908` works but the version pin below must match it):

```sh
install -m 0755 <bridge-build-2f7a154> /usr/local/bin/bridge
/usr/local/bin/bridge --version                    # must print "bridge 2f7a154"
/usr/local/bin/bridge cred install -dir /usr/local/bin
/usr/local/bin/bridge cred refresh-lane -h >/dev/null; echo $?   # must print 0
```

Then run one refresh check on the lane (no credentials printed):

```sh
/usr/local/bin/bridge cred refresh-lane -json \
  -bridge-path /usr/local/bin/bridge \
  -install-dir /usr/local/bin \
  -staged-dir /work/gitcred-stage \
  -required-version 2f7a154
```

Expect `result=ok`, `shims_ok=true`, `staged_clean=true`, `gitconfig_ok=true`.
This refresh is also what scrubs `/work/gitcred-stage` and rewrites
`credential.helper` away from the static-PAT store (`internal/credgate/gate.go:518-558`),
so do **not** bypass it.

### 3.2 Control-plane `~/.config/bridge/acp-remote.env` (required alignment)

Keep the existing working lease-mode keys unchanged:

```ini
BRIDGE_CRED_DISPATCH=on
BRIDGE_CRED_CAPABILITY_ONLY=on
BRIDGE_CRED_DISPATCH_MODE=lease
BRIDGE_CRED_ADMIN_SOCKET=/home/collin/.local/state/bridge/cred-broker/admin.sock
BRIDGE_CRED_URL=https://code.stickland.top/v1/cred
BRIDGE_CRED_DECLARATION_FILE=/home/collin/.config/bridge/lease-dispatch.json
BRIDGE_CRED_LEASE_TOKEN_FILE=/home/collin/.local/state/bridge/cred-broker/lease.token
BRIDGE_CRED_LEASE_END=on
```

Set the lane version pin to the **actual installed lane build** (or remove the line
entirely to accept any build that reports the credential plane):

```ini
BRIDGE_CRED_LANE_VERSION=2f7a154
```

If the existing file has `BRIDGE_CRED_LANE_VERSION=31f1eb0`, change it as above
(or delete the line). Leaving `31f1eb0` will keep failing the exact-match check.

Do **not** set `BRIDGE_CRED_REFRESH=off` or `BRIDGE_CRED_REFRESH_DISABLED=on` as a
workaround: that skips the staged-PAT scrub/gitconfig rewrite and would leave the
lane using the static store helper.

### 3.3 Optional auto-update path (only if no direct lane binary deployment)

If the main session instead wants `refreshScript` to download the new lane binary
automatically, add a real binary HTTP(S) URL and its SHA-256 to `acp-remote.env`:

```ini
BRIDGE_CRED_BRIDGE_URL=<http(s) URL serving the bridge binary build containing 4f78908>
BRIDGE_CRED_BRIDGE_SHA256=<sha256 of that binary>
BRIDGE_CRED_LANE_VERSION=2f7a154
```

Do not confuse this with the broker data-plane key `BRIDGE_CRED_URL`. If no such
binary URL exists in the deployment, use section 3.1 and leave
`BRIDGE_CRED_BRIDGE_URL` unset.

## 4. Verification run in this lane

Toolchain: Go 1.27.5 (`/tmp/lane-cred-canary-gate-0946/go/bin/go`).

| Check | Result |
| --- | --- |
| `/usr/local/bin/bridge --version` | `bridge 3ea885d` (old build) |
| `/usr/local/bin/bridge cred refresh-lane -h` | rc 2, `unknown cred command: refresh-lane` |
| Replay of `refreshScript` (`req=31f1eb0`, `url=""`) | rc 20, `{"ok":false,"error_class":"bridge_subcommand_missing"}`, 51.2 ms |
| `go test ./cmd/acp-remote -run 'Test(ParseCredRefreshConfig\|RunLaneRefreshSuccessAndFailClosed\|EnvFileCredentialPlaneTriggersLeaseDerive)' -count=1 -v` | PASS (3 tests) |
| `go test ./cmd/acp-remote -count=1` | PASS (`ok ... 77.8s`) |
| `go test ./internal/credgate ./internal/credbroker -count=1` | PASS |

No code change was required on this branch; the branch adds only this diagnosis/config report.
