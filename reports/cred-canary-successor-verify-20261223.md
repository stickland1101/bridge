# Cred canary successor verification (2026-12-23)

Status: **已结算待合** (settled pending merge; not yet merged to main/beta).
Lane: `fix/cred-canary-successor-verify-20261223` · marker: `CRED-CANARY-SUCCESSOR-VERIFY-DONE`
Base: `main@12e8121` · isolated checkout: `/work/bridge-credcanary2`
Gate branch reviewed: `fix/cred-direct-canary-gate-20261223@091330a`

Scope: verify where the direct-fetch final-gate work landed, re-check every
pre-flag gap, and rerun the fail-first gate. This successor does **not** enable
`BRIDGE_CRED_DIRECT_FETCH`, change production config, remove nft limits, print
credentials, or attempt branch deletion. Only this lane's fix branch is pushed;
status remains settled pending merge.

## Gate0 / isolation evidence

- Run window started `2026-12-22T19:39:40Z`; hostname `2d5ac45c732e` (12-hex
  hostname alone is not treated as sandbox proof).
- Lease-backed host: `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`,
  `BRIDGE_CRED_LANE=b2d03189`, `BRIDGE_CRED_EXPIRES=2026-12-22T20:39:25Z`;
  no credential value read into this report.
- `/work` overlay had `107G` available at start (`103G` at final check, `>=20G`);
  `/work/bridge` is a git worktree at `main@12e8121`.
- `/tmp/.gitconfig` has the four broker `insteadOf` rewrites (GitHub and CNB,
  https and ssh) and helper `!cred-git-helper`; no direct GitHub remote was used.
- Cloned isolated checkout `/work/bridge-credcanary2` through the broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  (`--depth=20 --branch main --single-branch`); shared `/work/bridge` was not
  modified. Session temp dir: `/tmp/credcanary2-b2d03189`.
- Remote did not yet contain `fix/cred-canary-successor-verify-20261223`
  (`ls-remote` head count 0 before creating it from `main@12e8121`).

## Landing verification

- Remote gate branch head: `091330afaceb2fc9dfc6c0067fbe7b748be998bf`.
- Commit chain: `8babc22` `test(cred): add fail-first direct-fetch canary final gate`
  (parent `12e8121`) → `091330a`
  `docs(cred): settle direct-fetch canary gate inventory (CRED-DIRECT-CANARY-GATE-DONE)`.
- `git merge-base --is-ancestor origin/fix/cred-direct-canary-gate-20261223 main`
  returned rc=1; `main` and `beta@402746d5` both lack all three gate files:
  `reports/cred-direct-canary-gate-20261223.md`,
  `scripts/cred-direct-canary-final-gate.py`,
  `scripts/test-cred-direct-canary-final-gate.py`. Diff `main..gate` is exactly
  those three files.
- The gate report's base/gate commit, marker, scope, check inventory, and
  "settled pending merge" status match the pushed branch. **Conclusion: the
  gate settlement exists only on the unmerged gate branch, not on main or beta.**

## Fail-first gate rerun

Run from a clean detached worktree of `091330a` at
`/tmp/credcanary2-b2d03189/gate`; `/tmp/.gitconfig` was read-only input and was
unchanged afterward.

1. `python3 -m py_compile scripts/cred-direct-canary-final-gate.py scripts/test-cred-direct-canary-final-gate.py`
   → `PYCOMPILE_RC=0`.
2. `TMPDIR=/tmp/credcanary2-b2d03189 python3 scripts/test-cred-direct-canary-final-gate.py`
   → `HERMETIC_RC=0`; output:
   `TEST_PASS hermetic=failure-auto-rollback rollback_invoked=true rollback_verified=true token_leak=none rc=1`.
3. `python3 scripts/cred-direct-canary-final-gate.py --lane-gitconfig /tmp/.gitconfig`
   → `REAL_GATE_RC=1`; verdict:
   `result=FAIL checks=13 failed=12 route_present=false flag_enabled_by_gate=false prod_config_changed=false nft_removed=false rollback_invoked=false rollback_verified=false`.
   Redacted result by check:
   - PASS `deploy.refallow_merge_ref`: self http=200, grants=1,
     `merge_refs=['refs/heads/beta']`, `grant_types=['merge']`.
   - FAIL `broker.direct_route_mounted`: POST direct-fetch http=404 route absent.
   - FAIL `lane.git_rewrite_contract`: GitHub broker `insteadOf` still present;
     both GitHub `pushInsteadOf` entries missing; helper not
     `!cred-git-helper --direct`; `useHttpPath != true`; URL expands to broker.
   - FAIL `broker.admin_socket`: missing/unreadable (`FileNotFoundError`).
   - FAIL `rollback.auto_flag`: no rollback command configured.
   - FAIL `traffic.drop_90`: missing before/after byte evidence.
   - FAIL `nft.rate_limit_active`: missing nft rules snapshot.
   - FAIL `audit.file_readable`: `audit.jsonl` not readable at
     `/home/collin/.local/state/bridge/cred-broker/audit.jsonl`.
   - FAIL/blocked `token.single_repo_mint`, `token.revoke`, `direct.ls_remote`,
     `direct.depth1_clone`, `audit.events` because the mounted route, admin
     socket, rollback hook, and audit file are unavailable.
- Output hygiene: secret token hits=0, credential-regex hits=0, private-key
  markers=0. Flag was not set, config/nft were not modified, and rollback was
  not invoked because the route is absent. The coverage of this FAIL matches
  the gate report's recorded FAIL; only the self merge check is green.

## Remaining gaps before enabling the flag

1. **Direct route not mounted (OPEN)**: live POST returned 404; broker must run
   the merged direct-fetch code with keystore and `direct_fetch: true` (this
   lane did not change it).
2. **Keystore entry / canary direct grant unverified (OPEN)**: current lane
   self shows only the `git/github` merge grant (`fetch`,`push`; `ref_allow`
   covers fix/feat/beta/crawl; `merge_ref=refs/heads/beta`), no grant on
   `git/bridge-cred-direct`. The production keystore entry
   `git/bridge-cred-direct` (GitHub App `6345853`/installation `196115378`,
   fetch, repo `stickland1101/bridge`) cannot be confirmed from this control
   host because no broker admin socket/keystore is mounted; treat as open until
   verified without printing key material.
3. **Lane git rewrite contract still legacy (OPEN)**: broker `insteadOf` for
   GitHub remains; no `pushInsteadOf`/`--direct`/`useHttpPath=true`; URL expands
   to broker. Requires the planned single-lane flag plus refresh/install path;
   CNB rewrite must remain preserved.
4. **Admin socket / audit unavailable here (OPEN)**: `/home/collin/.local/state/bridge/cred-broker/`
   does not exist on this host (`admin.sock` and `audit.jsonl` absent). Gate
   mint/revoke/audit checks need these mounted or execution on the broker host.
5. **Rollback hook not configured (OPEN)**: no `--rollback-cmd` and
   `CRED_DIRECT_ROLLBACK_CMD` unset. It must implement the documented lane +
   broker rollback, verify direct route 404, revoke capabilities, and never log
   tokens/keys.
6. **Traffic evidence missing / target wording mismatch (OPEN)**: no
   before/after 60 s byte counters. Keep nft rate limit active until >=90% drop
   is proven. Deployment checklist target is `<=48.3 MiB/min` from the 483
   baseline; the older `9.6 MiB/min` wording remains a pre-existing unresolved
   docs mismatch, not a new issue.
7. **nft snapshot unavailable (OPEN)**: `nft` binary absent and no
   `--nft-rules-file` snapshot; keep the stop-loss rule active.
8. **Scratch canary flow unproven (OPEN)**: single-repo mint, cross-repo 403,
   revoke→401 `token-revoked`, direct ls-remote/depth-1 clone, and audit event
   assertions are all blocked until items 1–7 are supplied.

## Registry / env / dual-write / conflict / schema surface checklist

- **Registry**: broker config keys `direct_fetch` (default off),
  `direct_fetch_api_base`, and required `keystore` + `key_file` remain as on
  `main@12e8121`; route remains absent on live broker (404). Entry
  `git/bridge-cred-direct` registration in the live keystore is unverified
  (see gap 2). No registry change made by this lane.
- **Env**: `BRIDGE_CRED_DIRECT_FETCH` unset; `CRED_DIRECT_ROLLBACK_CMD` unset;
  lease env present (`BRIDGE_CRED_LEASE`, lane `b2d03189`, expiry timestamp).
  No production env changed.
- **Dual-write**: no production keystore/dual-write store touched. The existing
  smoke script only uses a temp store with `-keystore-source keys_json
  -keystore-dualwrite off`; before flag-on, verify `git/bridge-cred-direct`
  exists consistently in the active encrypted keystore (and both stores if
  production dual-write is on).
- **Conflict**: gate branch and this report branch both start at `main@12e8121`
  and touch disjoint files (gate: report + 2 scripts; this lane: only this new
  report), so no textual merge conflict is expected. Neither branch is merged.
- **Schema**: no DB/config schema or migration changes; existing additive DB v4
  columns remain. No destructive migration or key deletion performed.
- **Secrets/audit**: no token/key values in report or command output; all
  credential scans returned 0 hits. No branch deletion attempted.

## Smoke section

Modified module: **none** (pure report lane; no production code changed). No
modified-module smoke was performed. Related real CLI/tests were run instead:

1. `python3 -m py_compile ...` → rc=0 (above).
2. Hermetic gate test (fake broker/unix-socket HTTP flow, fail-first injected
   failure auto-rollback) → rc=0, `TEST_PASS ... token_leak=none rc=1` above.
3. Real gate CLI against the live broker shape → rc=1, 13 checks/12 failed,
   `route_present=false`, no flag/config/nft changes, no secrets in output; it
   performed a real `GET /v1/capability/self` (http=200) and real
   `POST /v1/capability/direct-fetch` probe (404) against `BRIDGE_CRED_URL`.
4. Live broker git access used for verification succeeded (`ls-remote`,
   fetch/clone via broker), and the only gate PASS is the self merge check.
   Full Go build/vet from the gate report were not re-run for this report-only
   change; the gate branch's existing build/vet evidence remains on `091330a`.

## New issues / 新问题

- **No new issues found in this successor window.** The previously documented
  transient broker 502/400 issue did not recur here (self 200 and remote fetch
  succeeded); the pre-existing `9.6` vs `48.3 MiB/min` wording mismatch remains
  open and is recorded in gap 6, not reclassified as new. Nothing was enabled.
