# Cred direct-fetch enable-gate verification (2026-12-23)

- Lane: `fix/cred-direct-enable-gate-20261223`
- Marker: `CRED-DIRECT-ENABLE-GATE-DONE`
- Status: **已结算待合** (settled pending merge). Production canary status remains
  **UNKNOWN**; direct fetch is **not enabled** and no production configuration
  was changed.
- Base: `main@493e7246` (PR #68)
- Isolated checkout: `/work/bridge-creddirect-215505-21837`
- Session temp dir: `/tmp/creddirect-215505-21837`

## 0. Gate0 and scope

Gate0 passed on host `65c39ba10189` (a 12-hex hostname alone was not treated as
sandbox proof):

- `/work/bridge` is a git work tree at `493e7246`;
- `origin` is
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`;
- `git config --get-regexp insteadOf` shows the GitHub/CNB broker rewrites;
- `df` available on `/work` was 103 GiB (`>=20G`);
- `/work/bridge` had pre-existing unrelated dirty/untracked files and was not
  modified; all edits/tests used the isolated checkout and session `TMPDIR`.

This lane checked whether canary evidence satisfies the three enable gates and
delivered only the minimal fail-first wiring fixes. It did not enable
`BRIDGE_CRED_DIRECT_FETCH`, alter production config, withdraw nft limits, or
print credentials.

## 1. Enable-gate assessment

| Gate requirement | Evidence before/after this lane | Verdict |
|---|---|---|
| git downlink `>=90%` reduction, measured as `eth0 rx_bytes` over `>=10` consecutive 60 s samples, `>=8/10 <=9.6 MiB/min` (or `<=48.3` unlimited), remainder `<96 MiB/min` | Production has **no real canary run and no eth0 evidence log**; broker direct route probe is 404 route-absent. Main verifier had no executable evidence subcommand, and `092` gate used a raw single before/after bytes ratio. Added executable fail-closed `evidence` evaluation and acceptance cases. | **UNKNOWN in production; tool/wiring FIXED**. Do not enable until a real 10x60 s log passes. |
| Single-repository, `<=1h` installation token | Existing real broker smoke/test proved one repository and narrowed permissions; main broker only required expiry `> now` (accepted a `+1h10m` token). Fixed mint to reject expiry beyond `1h + 5m` skew; red test failed before, green after. | **FIXED in code; contract/smoke PASS**. No production token issued because route is off. |
| Push `ref_allow` preserved and broker-routed | Production `/v1/capability/self` (read-only probe) shows `git/github` grant with `ops=[fetch,push]`, `ref_allow=[refs/heads/fix/*,refs/heads/feat/*,refs/heads/beta,refs/heads/crawl/*]`, `merge_ref=refs/heads/beta`, `delete=false`, and no direct-fetch grant. Added acceptance witnesses for real push-outside-`ref_allow` denial and fetch/push URL split. | **PASS evidence; no enforcement change needed** (`092` gate previously checked policy fields only). |

**Enable decision: keep direct fetch off.** The production canary is still
UNKNOWN because no real 10x60 s `eth0 rx_bytes` evidence exists. Unit tests,
fake-upstream smoke, and synthetic logs only prove the gate behavior and are
never reported as production PASS.

## 2. Fail-first gap list

| # | Gap found | Fail-first evidence | Resolution |
|---|---|---|---|
| 1 | `092@091330af` `traffic.drop_90` compares one raw `before_bytes_out/after_bytes_out` pair (`1 - after/before >=0.90`), not a 10x60 s `rx_bytes` log/8-of-10/`<96` contract; missing/short/malformed evidence was not executable. | Running the new traffic-evidence tests against baseline `verify-cred-traffic-20261222.py` failed all 4 new tests (`invalid choice: 'evidence'` / missing `STATUS=UNKNOWN`), `TRAFFIC_RED_RC=1`. | Added `evidence` subcommand with strict parser; missing/short/malformed/counter-reset => `UNKNOWN` rc2, threshold/cap failures => `FAIL` rc1, only compliant evidence => `PASS` rc0. |
| 2 | Main `internal/credbroker/directfetch.go` accepted any future installation-token expiry; `092` gate only checked expiry is in the future. | Red test `TestDirectFetchRejectsInstallationTokenOverOneHour` failed: over-1h expiry returned HTTP 200 with `expires_at` about +1h10m and a fake ephemeral token, want 502 `upstream-error`. | Mint now rejects expiry beyond `1h + 5m` skew with fail-closed `upstream-error`; no token returned/cached/audited as allowed. |
| 3 | `092` gate checked existence of `ref_allow`/merge_ref policy fields but had no denial witness for a push outside `ref_allow`, nor URL-split proof while direct fetch is on. | Broker enforcement and rewrite tests existed on main, but the final-gate script did not run them; added explicit acceptance cases for `TestE2EDenyMatrix/branch_outside_ref_allow` and `TestInstallDirectFetchRewriteSeparatesFetchAndPush`. | Added fail-first acceptance runner; both witnesses pass with no broker push-path change. |
| 4 | Single-repository mint pinning | Existing main smoke/tests already prove single `repository_ids` + narrowed permissions and exact `owner/name` pinning. | No gap found; retained in acceptance smoke. |

## 3. Changes

| File | Change |
|---|---|
| `internal/credbroker/directfetch.go` | Enforce GitHub installation-token expiry `<=1h + 5m` skew; return error before caching/returning overlong tokens. |
| `internal/credbroker/directfetch_test.go` | Fail-first over-1h expiry test, including no token leak and no allowed mint audit row. |
| `scripts/verify-cred-traffic-20261222.py` | Add `evidence` subcommand: strict timestamp/rx/tx parser, 60 s normalization, rate-limited/unlimited baselines, 10-sample/8-pass/`<96` cap contract, UNKNOWN/FAIL/PASS exit 0/1/2, JSON and redacted output. |
| `scripts/test_verify_cred_traffic_20261222.py` | Add fail-first evidence tests for missing/short/malformed/counter-reset UNKNOWN, 8/10, remainder cap, 120 s normalization, unlimited baseline and JSON. |
| `scripts/smoke-cred-direct-fetch.sh` | Honor `${TMPDIR:-/tmp}` so disposable smoke state stays in the session temp dir. |
| `scripts/acceptance/cred-direct-enable-gate-20261223/run.sh` | Disposable Gate0 + traffic-caliber + token TTL/single-repo + broker push `ref_allow`/URL acceptance runner. |
| `reports/cred-direct-enable-gate-20261223.md` | This settlement report. |

## 4. Registration surface

- No new environment variables, config keys, database tables, broker routes,
  capability grants, systemd/nginx/nft rules, or host-registered services.
- New CLI surface is only the `evidence` subcommand on the existing
  `scripts/verify-cred-traffic-20261222.py`; existing `snapshot`/`verify`
  interfaces remain unchanged.
- The new acceptance runner and modified smoke script are disposable scripts;
  they write only under the caller's session `TMPDIR` and clean up on exit.
- Production flag/config and nft rate limits remain untouched; no lifecycle
  registry row or production registration surface changed.

## 5. Smoke section

| Module | Exact command | Sanitized raw result | rc |
|---|---|---|---|
| enable-gate acceptance (real CLI + disposable temp) | `TMPDIR=/tmp/creddirect-215505-21837 bash scripts/acceptance/cred-direct-enable-gate-20261223/run.sh` | `GATE0 PASS`; `CASE traffic_missing PASS rc=2 STATUS=UNKNOWN`; `CASE traffic_short PASS rc=2 STATUS=UNKNOWN`; `CASE traffic_malformed PASS rc=2 STATUS=UNKNOWN`; `CASE traffic_counter_reset PASS rc=2 STATUS=UNKNOWN`; `CASE traffic_7_of_10 PASS rc=1 STATUS=FAIL`; `CASE traffic_8_of_10 PASS rc=0 STATUS=PASS`; `CASE traffic_over_96_cap PASS rc=1 STATUS=FAIL`; `CASE traffic_120s_normalized PASS rc=0 STATUS=PASS`; `CASE token_single_repo_ttl_tests PASS`; `CASE smoke_real_broker PASS SMOKE_RC=0`; `CASE push_ref_allow_denied PASS`; `CASE push_url_stays_broker PASS`; `ACCEPT_RC=0` | 0 |
| real broker direct-fetch smoke (real `cred-broker`/`cred-key`, unix admin socket, ephemeral fake RSA key, loopback fake GitHub) | `TMPDIR=/tmp/creddirect-215505-21837 bash scripts/smoke-cred-direct-fetch.sh` | `smoke mint1 http_code=200`; `smoke mint2 cache_hit http_code=200`; `smoke cross_repo http_code=403`; `smoke revoke http_code=200`; `smoke revoked_token http_code=401`; `smoke fake_upstream mints=1 deletes=1 narrowed_body={"permissions": {"contents": "read", "metadata": "read"}, "repository_ids": [1463997650]}`; `smoke audit_rows=9 direct_fetch_mint=4 no_secret_values=true`; `SMOKE_RC=0` | 0 |
| direct-fetch TTL and single-repo pinning | `go test ./internal/credbroker -run 'TestDirectFetchMintNarrowingJWTClaimsCacheAndRevoke\|TestDirectFetchRejectsInstallationTokenOverOneHour' -count=1 -timeout 180s` | `ok github.com/stickland1101/bridge/internal/credbroker 1.012s` | 0 |
| broker direct-fetch + E2E deny matrix incl. ref_allow | `go test ./internal/credbroker -run 'TestDirectFetch\|E2EDenyMatrix' -count=1 -timeout 180s` | `ok github.com/stickland1101/bridge/internal/credbroker 7.278s` | 0 |
| direct rewrite fetch/push split and rollback | `go test ./internal/credtools -run 'DirectFetch\|RollbackRemovesDirectOnlyKeys\|BrokerRemoteRewrite' -count=1 -timeout 180s` | `ok github.com/stickland1101/bridge/internal/credtools 0.613s` | 0 |
| traffic verifier contract suite | `python3 scripts/test_verify_cred_traffic_20261222.py -v` | `Ran 14 tests in 34.591s` / `OK` | 0 |
| syntax and whitespace | `python3 -m py_compile scripts/verify-cred-traffic-20261222.py scripts/test_verify_cred_traffic_20261222.py && git diff --check` | no output | 0 |

Production read-only probe (no credentials printed): `GET /v1/capability/self`
returned 200 for the lane grant above; unauthenticated `POST
/v1/capability/direct-fetch` returned 404 route-absent, confirming the flag is
still off.

## 6. New issues

None.
