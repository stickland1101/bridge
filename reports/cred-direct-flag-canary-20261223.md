# Cred direct-fetch flag canary spec check (2026-12-23)

- Lane: `fix/cred-direct-flag-canary-20261223`
- Marker: `CRED-DIRECT-FLAG-CANARY-DONE`
- Status: **已结算待合** (settled pending merge). Production canary status is
  **UNKNOWN** -- the canary has not really run and the flag is still off. No
  PASS is claimed.
- Base: `main@493e7246` (PR #68)
- Isolated checkout: `/work/bridge-creddirectcanary`; session temp dir
  `/tmp/creddirectcanary-98ae976d`
- First checkpoint: `8a8a52d0` (pushed before this report)

## 0. Gate0 / session migration

The session migrated mid-lane (gateway failure). The previous isolated checkout
was gone, so disk state was treated as authoritative and Gate0 was re-run on the
new host `98ae976dd658` (a 12-hex hostname alone is not treated as sandbox
proof):

- `/work/bridge` is a git repository at `main@493e7246`;
- `origin` is `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`;
- `git config --get-regexp insteadOf` has the GitHub and CNB -> broker rewrites
  (https and ssh);
- `df -h /work` shows 106G available (>=20G).

The isolated clone was recreated through the broker URL (never anonymous
github.com), on this lane's own branch, with a session-specific `TMPDIR`. No
shared checkout was used and no credential value was read into this report.

## 1. Spec check: document claim -> code/test evidence

Spec: `docs/cred-direct-fetch-canary-20261222.md` (addendum in section 5).

| Spec claim | Code / test evidence | Result |
|---|---|---|
| Broker direct route is default-off (404 when off) | `internal/credbroker/server.go`, `TestDirectFetchDefaultOffAndMethodAuth` | PASS |
| Lane flag is default-off; `1/true/yes/on` activate | `internal/credtools/directfetch.go` `DirectFetchEnabled`, `TestDirectFetchEnvFlagDefaultsOffAndActivates` | PASS |
| Mint is single-repo: exactly one `repository_ids` + `{contents:read,metadata:read}` | `mintInstallationToken`, `TestDirectFetchMintNarrowingJWTClaimsCacheAndRevoke`, real smoke | PASS |
| Repo id resolution is exact `owner/name` (single-repo pinning) | `repoID`, `TestDirectFetchRepoIDRequiresExactOwnerRepo`, `TestDirectFetchDefaultRepoIDsAreOwnerQualified` | **FIXED** (bare name used to resolve another owner's repo) |
| JWT `iss/iat/exp`, RS256, per-capability+repo cache, revoke DELETE | broker tests, real smoke | PASS |
| Fetch stays github.com; push stays broker; CNB preserved; `--direct` + `useHttpPath` | `InstallDirectFetchRewrite`, `TestInstallDirectFetchRewriteSeparatesFetchAndPush` | PASS |
| Flag-off restores the legacy contract | `InstallBrokerRemoteRewrite` + new `cleanupDirectFetchRewrite`, `TestInstallBrokerRemoteRewriteRollbackRemovesDirectOnlyKeys` | **FIXED** (direct-only keys used to remain) |
| Traffic evidence caliber (eth0 rx, 10x60 s, 8/10, remainder <96) | `scripts/cred-direct-traffic-evidence.py`, `scripts/test-cred-direct-traffic-evidence.py`, doc section 5.3 | **PINNED** (was prose only) |
| Status is UNKNOWN until a real run | doc section 5.1, this report | PASS (UNKNOWN, not PASS) |

## 2. Fail-first evidence

Red: a detached baseline worktree at `493e7246` carrying only the new tests
(no production fix) failed exactly as expected:

```
--- FAIL: TestDirectFetchRepoIDRequiresExactOwnerRepo (0.00s)
    directfetch_test.go:353: exact repo id = 1463997650,true; want 111,true
--- FAIL: TestDirectFetchDefaultRepoIDsAreOwnerQualified (0.00s)
    directfetch_test.go:373: default repo id key "one-agent" id 1459728063 is not owner-qualified
--- FAIL: TestInstallBrokerRemoteRewriteRollbackRemovesDirectOnlyKeys (0.22s)
    directfetch_test.go:341: rollback pushInsteadOf = [https://github.com/ git@github.com: https://mirror.example/], want only the unrelated mirror value
```

Green after the fixes:

```
ok  github.com/stickland1101/bridge/internal/credbroker  0.494s
ok  github.com/stickland1101/bridge/internal/credtools   0.714s
ok  github.com/stickland1101/bridge/internal/credgate    0.283s
```

## 3. Changes

| File | Change |
|---|---|
| `internal/credbroker/directfetch.go` | Repo-id map keys are owner-qualified; `repoID` resolves only exact `owner/name` (case-insensitive), never a bare name. |
| `internal/credbroker/directfetch_test.go` | Fail-first tests for exact pinning and owner-qualified defaults. |
| `internal/credtools/directfetch.go` | `cleanupDirectFetchRewrite`: remove direct-only `pushInsteadOf`, host `--direct` helper and `useHttpPath` while preserving unrelated values. |
| `internal/credtools/githelper.go` | Flag-off `InstallBrokerRemoteRewrite` runs the cleanup after restoring `insteadOf`. |
| `internal/credtools/directfetch_test.go` | Fail-first rollback-residue test. |
| `scripts/cred-direct-traffic-evidence.py` | Executable traffic-evidence caliber: rx downlink, 60 s normalization, >=10 samples, 8/10 rule, 96 cap, PASS/FAIL/**UNKNOWN** (exit 0/1/2). |
| `scripts/test-cred-direct-traffic-evidence.py` | Contract tests: short evidence is UNKNOWN not PASS, 8/10, remainder cap, 120 s normalization, counter reset. |
| `docs/cred-direct-fetch-canary-20261222.md` | Section 5: status vocabulary, single-repo pinning, traffic caliber, activation/rollback, secret hygiene. |
| `reports/cred-direct-flag-canary-20261223.md` | This settlement. |

## 4. Smoke section

| Module | Exact command | Verbatim result (redacted) | rc |
|---|---|---|---|
| credbroker direct-fetch | `go test ./internal/credbroker -run 'TestDirectFetch' -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/credbroker 0.494s` | 0 |
| credtools helper/install/rollback | `go test ./internal/credtools -run 'DirectFetch|RollbackRemovesDirectOnlyKeys|BrokerRemoteRewrite' -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/credtools 0.714s` | 0 |
| credgate lane refresh | `go test ./internal/credgate -run 'DirectFetch' -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/credgate 0.283s` | 0 |
| Real broker (real `cred-broker`/`cred-key` processes, real admin socket, ephemeral fake RSA key, loopback fake GitHub) | `bash scripts/smoke-cred-direct-fetch.sh` | `smoke mint1 http_code=200` / `smoke mint2 cache_hit http_code=200` / `smoke cross_repo http_code=403` / `smoke revoke http_code=200` / `smoke revoked_token http_code=401` / `smoke fake_upstream mints=1 deletes=1 narrowed_body={"permissions": {"contents": "read", "metadata": "read"}, "repository_ids": [1463997650]}` / `smoke audit_rows=9 direct_fetch_mint=4 no_secret_values=true` / `SMOKE_RC=0` | 0 |
| Traffic-evidence contract | `python3 scripts/test-cred-direct-traffic-evidence.py` | `TRAFFIC_TEST_PASS cases=8` | 0 |
| Syntax | `python3 -m py_compile scripts/cred-direct-traffic-evidence.py scripts/test-cred-direct-traffic-evidence.py` | no output | 0 |
| Whitespace | `git diff --check` | no output | 0 |

The broker smoke is a real start/call of the critical path, not only unit or
build: it starts the real broker, issues a capability over the unix admin
socket, exchanges it over HTTP, verifies narrowing/cache/cross-repo denial,
revokes and checks the upstream DELETE, and scans the audit for secrets. It
uses only an ephemeral fake RSA key and never the production key entry.

## 5. Traffic evidence and canary status

**Current status: UNKNOWN.** No production broker config, lane env, canary
capability/keystore entry, or `eth0` counters were changed or captured in this
lane. The flag is still off, so there is no real canary evidence to judge.

The caliber is now executable (doc section 5.3):

- metric is control-plane `eth0` `rx_bytes` (git downlink); `tx_bytes` is
  recorded but not the acceptance metric;
- >=10 consecutive 60 s pairs, normalized to MiB/min;
- PASS needs >=8/10 samples `<=9.6` MiB/min (96 MiB/min baseline) or `<=48.3`
  (483 baseline if unlimited), with every remaining sample `<96`;
- missing/short/malformed evidence returns **UNKNOWN**, never PASS.

## 6. Rollback

Triggers remain: no >=90% drop after 10 minutes, any fetch/auth failure on the
canary lane, any push/ref_allow change, or any token/PEM leak signal.

Order: lane flag off + reinstall/refresh -> broker `direct_fetch: false`
restart -> confirm direct route 404 and legacy `insteadOf` restored -> revoke
capabilities so cached installation tokens settle via
`DELETE /installation/token` -> keep the nft rate-limit table until rollback is
verified.

This lane closes the gitconfig-residue gap: flag-off install now also removes
the direct-only `pushInsteadOf`, host `--direct` helper and `useHttpPath`
entries, preserving unrelated values. The three-state drill on
`fix/cred-direct-flag-rollback-drill-20261223@2c75904` already covers the
flag-off/on/failure-auto-rollback paths; the real production rollback was
**not** executed here (UNKNOWN).

## 7. Registration surface checklist

| Surface | Change | Evidence / reason |
|---|---|---|
| registry | None | Reuses existing `direct_fetch`, `direct_fetch_api_base`, `git/bridge-cred-direct`, `BRIDGE_CRED_DIRECT_FETCH`; no new runtime surface, only the doc addendum. |
| env | None new | Existing `BRIDGE_CRED_DIRECT_FETCH` only; no production env changed. |
| dual-write | None | No production DB/keystore/config/audit write. Tests and smoke use temp dirs, an ephemeral fake key and a loopback fake GitHub; the real smoke's store is temporary. |
| conflict | This lane only | Changed paths: `internal/credbroker/directfetch{,_test}.go`, `internal/credtools/{directfetch,githelper,directfetch_test}.go`, `docs/cred-direct-fetch-canary-20261222.md`, `scripts/cred-direct-traffic-evidence*`, this report. The rollback-drill branch touches `scripts/cred-direct-flag-rollback-drill-*`/its report; the canary-gate branch touches `scripts/cred-direct-canary-final-gate*`/its report. No path overlap; the doc has no other branch edit (`git log --all` shows only the original S1 commit). |
| schema | None | No DB migration or config schema change. |

## 8. New issues / 新问题

1. **Production canary still not run (OPEN, blocker for PASS).** Flag off, no
   canary lane grant/keystore verification from this control host, no 10x60 s
   `eth0` samples. Impact: acceptance cannot be claimed; status stays UNKNOWN.
   Suggestion: run the final gate on the broker host with the admin socket,
   audit file, rollback command and traffic log attached.
2. **Traffic caliber mismatch in the settled canary gate (OPEN).** On
   `fix/cred-direct-canary-gate-20261223` (`091330a`/`8babc22`),
   `check_traffic` accepts a single before/after pair via
   `--before-bytes-out`/`--after-bytes-out` (tx/"out") and computes one drop
   ratio. The spec requires control-plane `eth0` **rx** 60 s samples, >=10
   pairs, 8/10 rule and a 96 MiB/min remainder cap. Impact: a single noisy or
   wrong-direction pair can pass. Suggestion: after merge, have the gate call
   `scripts/cred-direct-traffic-evidence.py` (exit 0/1/2) instead of the
   single-pair ratio.

## 9. Boundary / self-check

- No production flag/config/nft/key was changed; no token, capability, PEM or
  private key appears in this report or command output.
- No branch was deleted; `main`/`beta` were not pushed. Only
  `fix/cred-direct-flag-canary-20261223` is pushed.
- The remote head is self-checked with
  `git ls-remote origin refs/heads/fix/cred-direct-flag-canary-20261223` after
  the final push; marker settlement follows that check. Merge is still
  required for completion.
