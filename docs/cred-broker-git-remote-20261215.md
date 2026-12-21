# Executor git remote: broker form, cbt_ host-gating (2026-12-15, fix/cred-helper-cbt-remote-20261215)

## Problem

On a capability-only executor lane, `git clone https://github.com/<owner>/<repo>.git`
failed with GitHub `Invalid username or token`: the credential helper returned
the lane's `cbt_…` capability token as the password for `github.com`, verbatim.
GitHub rejects a broker capability token presented directly — the broker is
the party that exchanges it for the scoped upstream secret. Meanwhile
`bridge cred doctor` reported `ready=true` and broker `/healthz` was 200, so
the lane looked healthy while every direct-github clone/push was doomed.
The lane's only working path was manually typing broker-form remotes
(observed working, straight from existing lane checkouts):

```
BRIDGE_CRED_URL=https://code.stickland.top/v1/cred
github: https://github.com/stickland1101/colab-lab.git
broker: https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/colab-lab.git
```

## Fix (this branch, from beta 26d2a95)

Baseline is the `bridge` repo (`beta=26d2a95`); the helper source lives in
`internal/credtools/githelper.go` (backs both `cmd/cred-git-helper` and
`bridge cred git-helper`), so the fix lands here, not in colab-lab.

1. **Helper host-gating** (`internal/credtools/githelper.go`): the helper now
   parses the credential request (protocol/host/path, or the `url=` line) and
   returns the token only when the request host matches the `BRIDGE_CRED_URL`
   host. A `cbt_` is therefore never handed to `github.com` (or any other
   host): with no usable broker URL it fails closed (silence, exit 0), and
   effective ports must match (implicit-443 ≠ explicit :8443).
   Legacy exception: a non-capability token with no `BRIDGE_CRED_URL`
   configured keeps the historical direct-to-GitHub behaviour; the moment a
   broker URL is set, every token is broker-host-only.
2. **Remote rewrite** (`BrokerGitRemote` / `BrokerRemotePrefix` /
   `InstallBrokerRemoteRewrite`): pure mapping
   `https://github.com/<owner>/<repo>.git` →
   `<BRIDGE_CRED_URL>/v1/git/git/github/<owner>/<repo>.git`
   (https/http, `git@github.com:…`, `ssh://git@github.com/…`, bare host;
   `.git` canonicalized; non-GitHub hosts, extra path segments, embedded
   credentials, query/fragment rejected; already-broker URLs idempotent).
   Installation is the gitconfig prefix form, written by the spawn gate /
   `bridge cred refresh-lane` (new `-broker-url` flag; audit fields
   `git_remote_rewrite` / `git_remote_rewrite_ok`):

   ```
   url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf = https://github.com/
   url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf = git@github.com:
   ```

   No token is written to gitconfig; git asks the helper at request time.
   Broker authorization is unchanged and still the real gate
   (403 repo-not-allowed / protected-ref / scope-exceeded / token-expired);
   host-gating is defence in depth.
3. **Doctor no longer false-ready** (`internal/credtools/doctor.go`): new
   `broker-remote` check verifies the insteadOf rewrite exists for the
   configured `BRIDGE_CRED_URL`; fatal in capability-only mode. Before this
   fix a fresh lane reports `broker-remote FAIL … run: bridge cred refresh-lane`
   instead of `ready=true`.

## Keeper retest path (after this branch is merged to beta and a new binary is deployed to lanes)

On a **fresh executor lane** with the new binary (dispatch env carries the
seven `BRIDGE_CRED_*` keys; do not read/print token values — check lengths
only if at all):

1. `bridge cred doctor -json` → `broker-remote` ok (gate/refresh-lane at
   spawn installs the insteadOf; if the serve process env lacked
   `BRIDGE_CRED_URL`, run once:
   `bridge cred refresh-lane -broker-url "$BRIDGE_CRED_URL" -json`
   → `git_remote_rewrite >= 1`).
2. ls-remote through the plain GitHub URL — must succeed via the broker
   (this is the form that used to fail with `Invalid username or token`):
   `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/beta`
   and `…/colab-lab.git refs/heads/main refs/heads/fix/*` (glob as supported).
3. Single-branch clone from the plain GitHub URL:
   `git clone --filter=tree:0 --single-branch --branch beta https://github.com/stickland1101/bridge.git <dir>`
   (tree:0 fetch itself; see promisor caveat below before expecting checkout).
4. Push a scratch `fix/*` commit:
   commit on top of beta in that checkout, then
   `git push origin HEAD:refs/heads/fix/cred-helper-cbt-retest-20261215`
   (broker remote after rewrite; protected refs main/beta must still 403).
5. Negative checks: with insteadOf disabled
   (`HOME=<empty> git -c credential.helper='!<newbridge> cred git-helper' ls-remote https://github.com/…`)
   the helper returns nothing — git fails with “could not read Username”
   (terminal prompts disabled), never “Invalid username or token” from a cbt_.
   Over-privilege (push `…:beta`, repo outside the capability grant) still
   returns the broker 403 codes above.

Known separate follow-up (not this fix): the broker git relay does not yet
support promisor lazy object fetch — after a `--filter=tree:0` clone,
checkout fetching a missing blob fails `HTTP 400 / expected 'packfile'`
(re-encountered on this lane; same finding as the oa-piai-browser report of
2026-12-15). Until the broker supports `uploadpack.allowFilter` promisor
requests, use `--depth 1 --single-branch` for an editable checkout; the
tree:0 fetch/ls-remote steps above are unaffected.

## Tests

- `internal/credtools`: remote-rewrite forms/rejections, cbt_ never sent to
  github.com/any non-broker host (broker host incl. default-port and
  url=-line forms still served), legacy-token compatibility,
  `InstallBrokerRemoteRewrite` round-trip + idempotence + no-token-in-config,
  doctor `broker-remote` pass/fail. Updated `TestGitHelperProtocol` (the old
  case codified returning a cbt_ to github.com).
- `internal/credgate`: refresh installs the rewrite (explicit broker URL and
  per-spawn creds hint), skips cleanly when no broker URL is known.
- `internal/credbroker` (unchanged, over-privilege still denied):
  `Authorize` repo/protected-ref/scope/expired/revoked cases pass.
