# Credential direct-fetch S1 canary specification (2026-12-22)

Status: implementation landed on `fix/cred-direct-fetch-canary-20261222`; the
production canary has **not** run yet. This document defines its rollout,
measurement, acceptance and rollback contract.

## 1. Change under canary

When enabled (`direct_fetch: true` on the broker config and
`BRIDGE_CRED_DIRECT_FETCH=1` on the lane), GitHub **fetch** traffic goes
directly to `github.com` instead of through the broker HTTP git relay:

* Broker mounts `POST /v1/capability/direct-fetch` (data plane). It validates
  the capability binding/repo/`op=fetch` and the keystore grant ceiling, mints a
  GitHub App JWT (`iss=6345853`, `iat=now-60`, `exp=now+180`), and calls
  `POST /app/installations/196115378/access_tokens` with the explicit single
  `repository_ids` value and `permissions={contents:read,metadata:read}`. The
  installation token is cached in memory per capability+repo with a 30 s
  pre-expiry guard and never logged. Revocation settles via
  `DELETE /installation/token`.
* The lane helper (`cred-git-helper --direct`) accepts only a clean HTTPS
  `github.com` URL, exchanges the broker capability for the repo-scoped token,
  and emits `username=x-access-token`. `store`/`erase` are no-ops and malformed
  or mismatched requests fail closed with exit 1. No token is written to git
  config, the URL, argv, a file, or logs.
* Lane gitconfig keeps fetch on `https://github.com/`, sets
  `credential.https://github.com.useHttpPath=true`, and rewrites **push** to the
  broker with `url.<broker>.pushInsteadOf` so `ref_allow` enforcement remains
  on every push. `bridge cred install` and the credgate refresh/spawn path both
  honour the flag; flag off keeps the legacy `url.<broker>.insteadOf` rewrite
  and host-gated helper behavior unchanged.

Repo-id map used by the mint (one exact repository id per request):

| repo | GitHub repository id |
|---|---|
| `stickland1101/bridge` | `1463997650` |
| `stickland1101/colab-lab` | `1465318032` |
| `stickland1101/one-agent` | `1459728063` |
| `stickland1101/newapi` | `1459758301` |
| `stickland1101/okx` | `1463065970` |

## 2. Activation preconditions

1. Production broker keystore has rotated/written `git/bridge-cred-direct` v1
   (`kind=git`, `username=app:6345853/installation:196115378`, `ops=[fetch]`,
   five repos; value is single-line base64(PEM), decoded only in memory).
2. Broker config sets `keystore: true`, `key_file`, `direct_fetch: true`
   (optionally `direct_fetch_api_base` omitted => `https://api.github.com`).
   No config/example/deploy default turns the flag on.
3. Pick exactly **one** canary lane. Set `BRIDGE_CRED_DIRECT_FETCH=1` in that
   lane's env (reuse the existing credential env delivery; do not add the flag
   to other lanes), then run `bridge cred install` / let credgate refresh
   install the config rewrite.
4. Verify before traffic:
   * `git config --get-all url.<broker>.insteadOf` has no `github.com` value;
   * `git config --get-all url.<broker>.pushInsteadOf` has both
     `https://github.com/` and `git@github.com:`;
   * `credential.https://github.com.helper` is `!cred-git-helper --direct`,
     `credential.https://github.com.useHttpPath` is `true`;
   * `git ls-remote --get-url https://github.com/stickland1101/bridge.git`
     prints the github.com URL unchanged;
   * a lane push URL still resolves to the broker (`git remote get-url --push`
     on a repo cloned with the lane config);
   * `ls-remote github.com` and a shallow fetch/clone work directly on the
     canary lane; `store`/`erase` leave no file and exit 0;
   * broker audit has `direct-fetch.mint` rows with `lane`, `repo`,
     `expires_at`, `fingerprint` and no token/PEM/private-key material.

## 3. Measurement: control-plane `eth0` 60 s increments

Measure the control-plane host interface carrying the broker/git relay
traffic. Capture byte counters once per 60 s for 10 consecutive minutes of
normal canary lane work (at least one clone/fetch and normal lane operations):

```sh
# rx = git downlink into the control plane; record both directions.
while :; do
  date -u +%FT%TZ
  cat /sys/class/net/eth0/statistics/rx_bytes
  cat /sys/class/net/eth0/statistics/tx_bytes
  sleep 60
done | tee /tmp/cred-direct-canary-eth0.log
```

For each consecutive pair `(t0,b0) -> (t1,b1)` compute
`delta_MiB_per_min = (b1-b0) / 1048576` (normalize if interval drifts from
60 s). Take at least 10 samples and report every sample verbatim plus the mean
and median; subtract the pre-canary idle control-plane baseline only if it is
recorded in the same window and report both raw and subtracted values.

Reference baselines measured before direct fetch:

* broker proxy rate-limited baseline: **96 MiB/min**;
* broker proxy unlimited baseline: **483 MiB/min**.

Acceptance target: **≥90% reduction in git downlink / control-plane `eth0`
traffic** versus the chosen reference baseline. The ratio is the contract and
the MiB target is derived, never an independent constant:
`target = baseline_MiB_per_min × (1 − 90/100)`, i.e. `rx delta <= 9.6
MiB/min` against the 96 MiB/min rate-limited baseline or `<= 48.3 MiB/min`
against the 483 MiB/min unlimited baseline if the rate-limit table is removed
during the canary. PASS needs at least 8 of 10 one-minute samples at or below
that target, with the remaining samples still below 96 MiB/min. Functional
checks (`ls-remote`, shallow clone, normal lane fetch) must pass throughout;
any audit/token leak or push-path change fails the canary immediately.

## 4. Rollback

Triggers: `eth0` git downlink does not show ≥90% reduction after 10 minutes,
any fetch/auth failure on the canary lane, any unexpected push path/ref_allow
change, or any token/PEM leak signal.

Rollback order and timing (target ≤5 minutes end-to-end):

1. **0–60 s — turn the lane flag off and settle cached tokens first.** Remove
   `BRIDGE_CRED_DIRECT_FETCH` (or set it to `0`) for the canary lane and rerun
   `bridge cred install`/credgate refresh so the legacy
   `url.<broker>.insteadOf` rewrite returns; confirm
   `git ls-remote --get-url https://github.com/...` resolves to the broker
   again. **While the broker still has the in-memory token cache, revoke the
   canary capabilities** on the admin socket (`POST /v1/capability/revoke`) so
   cached installation tokens are settled with `DELETE /installation/token`.
   Revoking after the broker restart cannot settle them (the cache is gone);
   any already-issued token then expires upstream within its ≤1 h lifetime.
2. **60–120 s — turn the broker route off.** Set `direct_fetch: false` (or
   remove it) in broker config and restart the broker (or roll back to the
   pre-canary config). Confirm `POST /v1/capability/direct-fetch` returns 404
   on the data plane and the direct helper fails closed with empty output.
3. **nft rate-limit table timing.** During rollout, do **not** delete the
   control-plane nft rate-limit table until the canary acceptance run has
   passed (10 min samples + functional checks) and preferably 24 h of normal
   lane traffic. On rollback, the legacy broker proxy returns immediately, so
   **keep the nft rate-limit table in place** to preserve the 96 MiB/min cap;
   deleting it before/during rollback would re-expose the 483 MiB/min
   unlimited broker path. If the table must later be removed as a separate
   capacity change, schedule that deletion only after direct-fetch is accepted
   and verified, and record the exact deletion timestamp and post-deletion
   `eth0` 60 s increments (the next sample after table removal).

## 5. Spec-check addendum (2026-12-23, `fix/cred-direct-flag-canary-20261223`)

This addendum pins the evidence caliber checked against the implementation. It
does **not** claim the canary ran: the production canary remains **UNKNOWN**.

### 5.1 Status vocabulary

- **UNKNOWN** (default, current): no real canary run with attached evidence.
  Unit tests, fake-upstream smokes, rollback drills, or a gate dry-run never
  promote to PASS.
- **PASS**: every condition in 5.2-5.4 recorded with raw evidence and no
  rollback trigger fired.
- **FAIL**: any rollback trigger fired, or evidence exists but misses target.

### 5.2 Single-repo pinning

One canary lane and one repository per canary. `POST /v1/capability/direct-fetch`
resolves a repository id only by exact `owner/name`; a bare name or another
owner's same-named repository is `403 repo-not-allowed` and mints nothing. The
default map keys are owner-qualified (`stickland1101/...`). The mint body is
exactly `repository_ids:[<one id>]` plus
`permissions:{contents:read,metadata:read}`.

### 5.3 Traffic evidence caliber

- Metric: control-plane `eth0` `rx_bytes` (GitHub -> control-plane git
  downlink). `tx_bytes` is recorded but is not the acceptance metric.
- At least 10 consecutive 60 s pairs; normalize
  `delta_MiB_per_min = (b1-b0)/1048576 * 60/dt` when an interval drifts.
- PASS requires >=8/10 samples at or below the derived target
  `baseline × (1 − min_drop_pct/100)` (default 90%: `<=9.6` against 96,
  `<=48.3` against 483), and every remaining sample `<96` MiB/min. The
  evaluator takes `--min-drop-pct`; changing the baseline or the drop contract
  moves the target automatically.
- Evaluate a captured log with `scripts/cred-direct-traffic-evidence.py
  --baseline rate-limited <log>`; its contract tests are
  `scripts/test-cred-direct-traffic-evidence.py`. Status/exit is
  0/PASS, 1/FAIL, 2/UNKNOWN; short or malformed evidence is UNKNOWN, never PASS.

### 5.4 Activation and rollback conditions

- Enable only when broker `keystore: true`, `key_file` set, `direct_fetch:
  true`, entry `git/bridge-cred-direct` present with `ops=[fetch]`, and exactly
  one canary lane has `BRIDGE_CRED_DIRECT_FETCH=1`. No default enables it.
- Before traffic: direct route mounted (unauthenticated POST = 401
  `token-missing`, not 404), lane fetch URL expands to `https://github.com/...`,
  push URL to the broker, helper is `!cred-git-helper --direct` with
  `useHttpPath=true`, CNB rewrite preserved, audit readable.
- Rollback: lane flag off + reinstall/refresh, revoke cached canary
  capabilities **before** the broker `direct_fetch: false` restart so
  `DELETE /installation/token` can settle them, then confirm route 404 and
  legacy `insteadOf` restored. Flag-off install also removes the direct-only
  `pushInsteadOf`, host `--direct` helper, and `useHttpPath` keys while
  preserving unrelated values.
- Keep the nft rate-limit table until PASS evidence exists; never delete it
  during rollback.

### 5.5 Secret hygiene

No capability token, installation token, App private key, or PEM may appear in
argv, a URL, git config, a file, audit rows, logs, or reports. Tests use
ephemeral fake keys and placeholder tokens only.
