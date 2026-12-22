# Cred direct-fetch R2 enable-gate fail-first verification (2026-12-22)

- Lane branch: `fix/cred-direct-canary-r2-20261223`
- Marker: `CRED-DIRECT-CANARY-R2-DONE`
- Status: **settled pending merge** (advisory report; merge lane required for completion)
- Slice: disposable fail-first verification of the direct-flag enable gate: single-repo `<=1h` installation-token mint, direct fetch, push via broker `ref_allow`, and rollback switch.
- Production flag/config change: **none** (`production_flag_enabled=false`, `production_config_changed=false`).
- Production traffic reduction (`>=90%` git downlink): **UNKNOWN** — no production canary was enabled and no production `eth0` 10x60 s measurement was run. This report does **not** claim `>=90%` reduction.

## 1. Gate0 and isolation evidence

- Leased host accepted; hostname alone is not treated as sandbox proof. Gate0 checks re-run at `2026-12-22T23:12:05Z`.
- `/work/bridge` is a git worktree on `main` at `493e724` (`493e724629e2f02c3265e2dbcece36e639317e60`).
- Origin is the broker rewrite URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; broker `insteadOf` rules for GitHub (`https://github.com/`, `git@github.com:`) and CNB are present.
- `df -h /work /tmp`: both `107G` available (`>=20G`).
- Isolated checkout: `/work/bridge-credcanary2`, created by filtered single-branch clone via the broker rewrite (`--filter=blob:none --single-branch --branch main`); unique local branch `fix/cred-direct-canary-r2-20261223`.
- Session-specific temp directory: `/tmp/bridge-credcanary2-6ZRKr3`; disposable test tree `/tmp/bridge-credcanary2-6ZRKr3/r2-gate` (removed after run). Pre-existing `/work/bridge` dirty/untracked files (`.bridge-preserve/`, `.pi/mcp.json`) were not touched.
- Prerequisites merged into the lane branch: `origin/fix/cred-direct-enable-gate-20261223` and `origin/fix/cred-direct-flag-canary-20261223` (octopus merge clean; no unresolved conflicts). Checkpoint pushed to the lane branch before verification.

## 2. Slice verdict (fail-first)

Each item below is based on the disposable gate run in §4, which starts the real `cred-broker`, `cred-key`, `cred-git-helper` CLIs and the real `credtools.RunInstall` path.

| Slice item | Verdict | Evidence |
|---|---|---|
| Single-repo `<=1h` token mint | **PASS** | `mint.single_repo_ttl` PASS: HTTP 200, fake GitHub received exact `{"repository_ids":[1463997650],"permissions":{"contents":"read","metadata":"read"}}`, `auth_is_bearer_jwt=true`, `expires_at` within 1h. `mint.cross_repo_denied` PASS: cross-repo HTTP 403 `repo-not-allowed`, no upstream mint. `mint.over_1h_rejected` PASS: fake upstream 4200 s expiry rejected as HTTP 502 `upstream-error`, no token in response; audit has no allow row for that lane. |
| Direct fetch path | **PASS** | `fetch.install_direct_ok` PASS; flag-on rewrite removes GitHub `insteadOf`, keeps `pushInsteadOf` (2 prefixes), writes `credential.https://github.com.helper=!cred-git-helper --direct` and `useHttpPath=true`; `git ls-remote --get-url` keeps `https://github.com/...`; real `git credential fill` returned `x-access-token` + upstream installation token (cache hit, no second mint), capability token not present in output/stderr. |
| Push via broker `ref_allow` | **PASS** | `push.url_resolves_to_broker` PASS; real `git clone` through broker relay PASS; push to `refs/heads/fix/cred-canary-r2-ok` PASS and upstream tip matches; push to `refs/heads/release/outside` FAILS (client rc 1, upstream ref absent); audit records a `deny` row with `code=scope-exceeded`. |
| Rollback switch (safe revoke-first order) | **PASS** | `rollback.flag_off_reinstall` PASS: reinstall with `BRIDGE_CRED_DIRECT_FETCH=0` restores GitHub `insteadOf` (2 prefixes), removes direct `pushInsteadOf`/`--direct` helper/`useHttpPath`, fetch URL resolves to broker. `rollback.revoke_settles_token` PASS: revoke before broker restart produced upstream `DELETE` delta 1; revoked capability returns 401 `token-revoked`. `rollback.direct_route_absent` PASS: broker restarted with `direct_fetch=false`, POST route returns 404. `rollback.direct_helper_fail_closed` PASS: explicit `--direct get` rc 1 with empty stdout/stderr. |
| Audit/secret hygiene | **PASS** | `audit.rows_and_no_secrets` PASS: `mint_allow=3`, `revoke_allow=1`, `push_scope_deny=1`, `secret_value_hits=0`; no fake installation token, capability token, private key, or upstream secret in audit/broker logs. |
| Production canary / `eth0` >=90% downlink reduction | **UNKNOWN** | Not in this slice; no production flag/config touched and no production traffic samples. `>=90%` reduction is not claimed. |

## 3. New issues

1. **Rollback documentation order loses cached installation-token settlement** (new, not fixed in this slice).
   - Phenomenon: `docs/cred-direct-fetch-canary-20261222.md` §4 lists step 1 as turning `direct_fetch` off and restarting the broker, then step 2 as revoking canary capabilities so cached tokens are deleted via `DELETE /installation/token`.
   - Evidence from this real run: with a cached token minted before restart, revoking **before** restart produced upstream delete delta `1`; following the literal restart-then-revoke order produced `upstream_deletes_delta=0` (`R2NOTE rollback.post_restart_revoke_observation`). The in-memory token cache is lost when the broker restarts, so the revoke hook no longer has the upstream token to settle.
   - Impact: literal rollback order cannot promptly settle cached upstream installation tokens; they remain valid until their `<=1h` expiry. Access is still cut off at the broker route/capability layer, so this is a token-hygiene/rollback-order gap rather than a route bypass.
   - Recommendation: change rollback order/runbook to revoke cached canary capabilities **before** restarting the broker with `direct_fetch:false` (or persist a purge list across restart). The gate now verifies the safe revoke-before-restart order and records the post-restart observation. Also notified via `lane_notify` milestone (`cred-direct-canary-r2-20261223`, seq 1).
2. No other new issues found in this slice.

## 4. Smoke / verification section (real disposable CLI runs)

All commands run from `/work/bridge-credcanary2`; temp tree is session-specific. Output is sanitized/redacted (no token/key material printed).

### 4.1 Disposable R2 enable-gate CLI smoke

- Module/paths: `internal/credbroker` (real `cred-broker`, `cred-key`), `internal/credtools` / `cmd/cred-git-helper` (real helper and `RunInstall` via `scripts/acceptance/cred-direct-canary-r2-20261223/installer`), plus real `git` against loopback fake GitHub HTTP + `git-http-backend`.
- Exact command:
  ```bash
  cd /work/bridge-credcanary2
  TMPD=$(cat /tmp/.credcanary2-session-tmp-path)
  python3 scripts/cred-direct-canary-r2-gate.py --tmp-root "$TMPD/r2-gate" | tee "$TMPD/r2-gate.out"
  ```
- Result (key lines verbatim, redacted; exit rc=0):
  ```text
  R2CHECK PASS fetch.install_direct_ok :: rc=0 out=...STALL-OK dir=/tmp/bridge-credcanary2-6ZRKr3/r2-gate/shims bridge=/tmp/bridge-credcanary2-6ZRKr3/r2-gate/bin/cred-install err=
  R2CHECK PASS fetch.direct_rewrite_http :: github_instead=False push_count=2 helper=['!cred-git-helper --direct'] useHttpPath=['true']
  R2CHECK PASS fetch.github_url_stays_direct :: rc=0 url=https://github.com/stickland1101/bridge.git
  R2CHECK PASS push.url_resolves_to_broker :: rc=0 push_url_is_broker=True
  R2CHECK PASS mint.cross_repo_denied :: http=403 code=repo-not-allowed extra_mints=0
  R2CHECK PASS mint.single_repo_ttl :: http=200 ttl_within_1h=True narrowed_single_repo=True jwt_bearer=True mints=1
  R2CHECK PASS fetch.git_credential_direct_exchange :: rc=0 token_from_upstream=True cache_reused=True cap_leaked=False
  R2CHECK PASS mint.over_1h_rejected :: http=502 code=upstream-error token_absent=True upstream_attempted=1
  R2CHECK PASS push.broker_clone :: rc=0
  R2CHECK PASS push.ref_allow_allows_fix :: rc=0 upstream_ref_matches=True
  R2CHECK PASS push.ref_allow_denies_outside :: push_rc=1 upstream_ref_created=False
  R2CHECK PASS rollback.flag_off_reinstall :: install_rc=0 legacy_instead=2 direct_push_removed=True direct_helper_removed=True fetch_url_broker=True
  R2CHECK PASS rollback.revoke_settles_token :: revoke_http=200 upstream_deletes_delta=1
  R2CHECK PASS rollback.revoked_token_401 :: http=401 code=token-revoked
  R2CHECK PASS rollback.direct_route_absent :: http=404 (route absent with direct_fetch=false)
  R2CHECK PASS rollback.direct_helper_fail_closed :: rc=1 stdout_empty=True stderr_empty=True
  R2NOTE rollback.post_restart_revoke_observation :: revoke_http=200 upstream_deletes_delta=0 (cached token was minted before restart; revoke-after-restart cannot settle it)
  R2CHECK PASS audit.rows_and_no_secrets :: mint_allow=3 revoke_allow=1 push_scope_deny=1 secret_value_hits=0
  R2CHECK PASS audit.over_1h_not_allowed :: overlong_allow_rows=0
  R2NOTE production.fetch_traffic :: UNKNOWN (no production canary or eth0 10x60s run in this gate; >=90% drop not claimed)
  R2_VERDICT result=PASS checks=18 failed=0 production_flag_enabled=false production_config_changed=false
  ```

### 4.2 Existing direct-fetch real broker smoke (re-run)

- Module/paths: `cmd/cred-broker`, `cmd/cred-key`, `internal/credbroker` direct-fetch exchange via real unix admin socket and loopback fake GitHub.
- Exact command:
  ```bash
  cd /work/bridge-credcanary2
  TMPD=$(cat /tmp/.credcanary2-session-tmp-path)
  TMPDIR="$TMPD" bash scripts/smoke-cred-direct-fetch.sh
  ```
- Result (verbatim):
  ```text
  smoke mint1 http_code=200
  smoke mint2 cache_hit http_code=200
  smoke cross_repo http_code=403
  smoke revoke http_code=200
  smoke revoked_token http_code=401
  smoke fake_upstream mints=1 deletes=1 narrowed_body={"permissions": {"contents": "read", "metadata": "read"}, "repository_ids": [1463997650]}
  smoke audit_rows=9 direct_fetch_mint=4 no_secret_values=true
  SMOKE_RC=0
  ```

### 4.3 Unit / package tests

- Exact commands and results:
  ```bash
  cd /work/bridge-credcanary2
  go test ./internal/credbroker -run 'TestDirectFetch' -count=1 -timeout 180s
  -> ok github.com/stickland1101/bridge/internal/credbroker 0.753s

  go test ./internal/credtools -run 'TestDirectFetch|TestInstallDirect|TestRollback|TestBrokerRemoteRewrite' -count=1 -timeout 180s
  -> ok github.com/stickland1101/bridge/internal/credtools 0.212s

  go test ./internal/credgate -count=1 -timeout 180s
  -> ok github.com/stickland1101/bridge/internal/credgate 0.671s

  python3 scripts/test-cred-direct-canary-r2-gate.py
  -> R2_GATE_UNIT_PASS cases=7
  ```
- Note: `go test`/unit checks alone are not treated as smoke; §4.1 and §4.2 are the real CLI runs.

## 5. Registry / env / double-write / conflict / schema register (mandatory)

| Register face | Status / reason |
|---|---|
| Registry | No production registry or model/entry registry change. Disposable gate only starts loopback fake GitHub/`git-http-backend` servers on ephemeral ports; real broker state/config/keystore are in the deleted temp tree. Remote branch `fix/cred-direct-canary-r2-20261223` is the only pushed ref; no branch deletion. |
| Env | No production env or flag change. Only child-process test env inside the temp tree: `BRIDGE_CRED_DIRECT_FETCH=1` then `0`, `BRIDGE_CRED_URL=http://127.0.0.1:<ephemeral>`, `GIT_CONFIG_GLOBAL=<temp>/.gitconfig`, `BRIDGE_STATE_DIR=<temp>/state-home`, `R2_UPSTREAM_TOKEN=<fake>`, plus temp HOME/TMPDIR/PATH. All secrets were fake/ephemeral and redacted; nothing persisted in production. |
| Double-write face | None in production. Disposable broker was explicitly started with `-keystore-source keys_json -keystore-dualwrite off` against an ephemeral keystore/state dir; production `keys.json`/bridge DB/audit JSONL were not touched. |
| Conflict face | No unresolved merge conflicts. Octopus merge of the two prerequisite branches auto-merged `internal/credbroker/directfetch.go` and `directfetch_test.go`; lane changes are new script/test/report files only. `/work/bridge` pre-existing untracked files were left untouched. |
| Schema | None. No DB schema, JSON schema, broker config schema, capability token schema, or API wire schema was changed in this slice. The gate validates against the existing config and API shapes. |

## 6. Operational hygiene

- No production flags/configs modified; no `main`/`beta` push; no branch deletions; no `--no-filter`, `--unshallow`, or `--find-object` runs.
- Secrets: only ephemeral fake RSA/key/token material in the disposable tree; never printed in report/logs; gate sanitizes output and checks audit/broker log for leaks (`secret_value_hits=0`).
- Branch checkpoint pushed before smoke (`de6b81a`, branch `fix/cred-direct-canary-r2-20261223`). Merge is still required before completion.

CRED-DIRECT-CANARY-R2-DONE
