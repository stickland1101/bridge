# Cred-direct final canary gate (2026-12-23)

Status: **已结算待合** (settled pending merge; not yet merged to main/beta).
Lane: `fix/cred-direct-canary-gate-20261223` · marker: `CRED-DIRECT-CANARY-GATE-DONE`
Base: `main@12e8121` · isolated worktree: `/work/bridge-credcanary-ae337a78-r2`
Gate commit: `8babc22` (`test(cred): add fail-first direct-fetch canary final gate`)

Scope is a **fail-first final verification gate** plus wiring-gap inventory. The
gate does not enable `BRIDGE_CRED_DIRECT_FETCH`, does not change production
config, does not remove nft rate limits, and never prints credentials. It exits
0 only when every precondition passes; on failure it records every check and,
if the direct route is mounted and a caller-provided rollback command exists,
invokes that command and verifies the route returns 404. No branch deletion was
attempted.

## Deliverables

- `scripts/cred-direct-canary-final-gate.py`: fail-first gate. Checks:
  `deploy.refallow_merge_ref` via `GET /v1/capability/self` (`ref_allow` +
  `merge_ref` + `grant_type`, target `merge_ref` in `merge_refs`);
  `broker.direct_route_mounted` (unauthenticated POST direct-fetch must be 401
  `token-missing`, 404 fails); `lane.git_rewrite_contract` (no GitHub broker
  `insteadOf`, GitHub `pushInsteadOf` for https + ssh, helper exactly
  `!cred-git-helper --direct`, `useHttpPath=true`, CNB rewrite preserved,
  `git ls-remote --get-url` expands to `https://github.com/...`); broker admin
  unix socket `0600`; rollback command configured; `traffic.drop_90` from
  explicit before/after byte counters with nft limit construct present;
  `audit.file_readable`; canary flow on a scratch capability (`token.single_repo_mint`,
  cross-repo 403 `repo-not-allowed`, `direct.ls_remote` ref sha,
  `direct.depth1_clone` shallow + origin github, `token.revoke` admin revoke +
  post-revoke 401 `token-revoked`, `audit.events` with `direct-fetch.mint`/
  `direct-fetch.revoke`, no scratch-lane broker relay rows, no secret bytes);
  and `rollback.auto_verify` (rollback rc=0 + direct route 404).
- `scripts/test-cred-direct-canary-final-gate.py`: hermetic fake-broker test
  that injects a mint 502 after the route passes its mounted check and asserts
  failure auto-rollback, rollback verification, traffic/nft PASS checks, and no
  token leak in output.
- This report.

## Real run against current production shape (expected FAIL, recorded truthfully)

Command (from isolated worktree):

```
python3 scripts/cred-direct-canary-final-gate.py --lane-gitconfig /tmp/.gitconfig
```

Result: **rc=1**, `gate_verdict result=FAIL checks=13 failed=12
route_present=false flag_enabled_by_gate=false prod_config_changed=false
nft_removed=false`.

Raw check lines (redacted output as emitted):

```
FAIL broker.direct_route_mounted :: POST /v1/capability/direct-fetch http=404 route absent; direct_fetch flag off or broker not upgraded
PASS deploy.refallow_merge_ref :: http=200 grants=1 ref_allow_merge_grants=1 merge_refs=['refs/heads/beta'] merge_ref_match=true grant_types=['merge']
FAIL lane.git_rewrite_contract :: GitHub fetch still broker-rewritten (insteadOf present); pushInsteadOf missing https://github.com/; pushInsteadOf missing git@github.com:; GitHub credential helper is not !cred-git-helper --direct; credential.https://github.com.useHttpPath != true; GitHub URL expansion rc=0 got=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
FAIL broker.admin_socket :: admin socket missing/unreadable: FileNotFoundError
FAIL rollback.auto_flag :: no rollback command configured (--rollback-cmd / CRED_DIRECT_ROLLBACK_CMD)
FAIL traffic.drop_90 :: missing traffic evidence (--before-bytes-out and --after-bytes-out); nft rate limit must stay
FAIL nft.rate_limit_active :: missing nft rules snapshot (--nft-rules-file); keep nft rate limit active until traffic target verified
FAIL audit.file_readable :: audit_jsonl_readable=false path=/home/collin/.local/state/bridge/cred-broker/audit.jsonl
FAIL token.single_repo_mint :: blocked: direct-fetch route not healthy/mounted; broker admin socket unavailable; rollback hook not configured; audit.jsonl unreadable
FAIL token.revoke :: blocked: direct-fetch route not healthy/mounted; broker admin socket unavailable; rollback hook not configured; audit.jsonl unreadable
FAIL direct.ls_remote :: blocked: direct-fetch route not healthy/mounted; broker admin socket unavailable; rollback hook not configured; audit.jsonl unreadable
FAIL direct.depth1_clone :: blocked: direct-fetch route not healthy/mounted; broker admin socket unavailable; rollback hook not configured; audit.jsonl unreadable
FAIL audit.events :: blocked: direct-fetch route not healthy/mounted; broker admin socket unavailable; rollback hook not configured; audit.jsonl unreadable
```

The only green precondition is `deploy.refallow_merge_ref`: current lane
capability `/v1/capability/self` returns merge grant with `ref_allow`, `merge_ref
= refs/heads/beta`, and `merge_refs` containing that ref. Everything requiring
the canary plane to be on is blocked as expected while the flag is off. Output
hygiene scan of all run outputs: `secret_value_hits=0`, `cred_regex_hits=0`.

## Wiring-gap list (flag-on blockers before asserting canary)

1. **Broker direct route is absent**: `POST /v1/capability/direct-fetch` returns
   HTTP 404 on `BRIDGE_CRED_URL`. Broker must be upgraded to the merged
   direct-fetch code and `direct_fetch` enabled (with keystore + key file)
   before the gate can pass; none of that was changed by this lane.
2. **Keystore entry / capability grant not present for direct entry**: current
   lane self shows only `git/github` merge grant and no grant on
   `git/bridge-cred-direct`; broker keystore entry `git/bridge-cred-direct`
   (`kind git`, `username app:6345853/installation:196115378`, upstream
   `https://github.com`, `ops fetch`, repo `stickland1101/bridge` per smoke
   script) and canary lane capability grant must be registered. The gate uses a
   scratch capability via admin socket, so it does not depend on the lane's
   existing token grant, but the real canary lane does.
3. **Lane git rewrite still legacy**: `lane.git_rewrite_contract` fails on this
   host — GitHub fetch still broker-rewritten via `insteadOf`; missing GitHub
   `pushInsteadOf` entries, `--direct` helper, and `useHttpPath=true`; URL
   expands to broker. Requires lane flag + `cred refresh-lane`/install path
   (do not run before planned flag-on) and CNB rewrite preserved.
4. **Admin socket/audit unavailable from this control host**: broker unix admin
   socket `/home/collin/.local/state/bridge/cred-broker/admin.sock` is absent
   and `audit.jsonl` unreadable; no local cred-broker process. Gate execution
   needs the broker admin socket and audit JSONL (or run on broker host / mount
   them), otherwise mint/revoke/audit checks stay blocked. Audit check also
   proves no scratch-lane `use.git`/`traffic.git` relay rows and no secrets.
5. **Rollback hook not configured**: no `--rollback-cmd` /
   `CRED_DIRECT_ROLLBACK_CMD`. This must implement the merge-deploy rollback
   contract: lane `BRIDGE_CRED_DIRECT_FETCH=off` + restore legacy rewrite →
   broker `direct_fetch: false` restart → confirm route 404 + legacy rewrite
   restored → revoke capabilities, with tokens/keys never logged. Gate refuses
   to claim pass when route mounted without this fail-closed hook.
6. **Traffic evidence missing**: no `--before-bytes-out`/`--after-bytes-out`
   60 s samples. Gate requires ≥90% reduction and keeps `nft.rate_limit_active`
   as a separate check; it never removes nft rules. Deployment checklist
   baseline is 483 MiB/min pre-limit → target ≤48.3 MiB/min (the older 9.6
   target is against 96 MiB/min rate-limited baseline; see new issues).
7. **Nft rules snapshot missing**: host has no `nft` binary/snapshot; operator
   must supply redacted live rules file (`--nft-rules-file`) showing the
   rate-limit construct. Keep rate limit active until traffic + functional
   checks pass and rollback verification succeeds.
8. **Transient broker/push issue observed during run window**: at 19:11 local a
   push attempt got HTTP 400 `code=token-missing` on `git-receive-pack`
   (broker/Cloudflare briefly returned 502 immediately after); retry succeeded.
   No config was changed; own branch push and `ls-remote` self-check then passed.

## Registration-surface list

- **Broker config**: `internal/credbroker/config.go` `direct_fetch` (bool,
  default off), `direct_fetch_api_base` (optional); validation requires
  keystore and credential-free http(s) API base.
- **Broker entrypoint/server**: `cmd/cred-broker/main.go` conditional
  `srv.EnableDirectFetch(...)`; `internal/credbroker/server.go` mounts
  `DirectFetchPath` only when enabled (off ⇒ 404).
- **Broker direct-fetch implementation/audit**: `internal/credbroker/directfetch.go`
  constants `DirectFetchEntry=git/bridge-cred-direct`,
  `DirectFetchPath=/v1/capability/direct-fetch`,
  `DirectFetchEnv=BRIDGE_CRED_DIRECT_FETCH`; GitHub App
  `6345853`/installation `196115378`; default repo ID map (bridge 1463997650,
  colab-lab 1465318032, one-agent 1459728063, newapi 1459758301, okx
  1463065970); mint/revoke audit rows `direct-fetch.mint` /
  `direct-fetch.revoke` with code `installation-token-issued` /
  `installation-token-revoked`; `DELETE /installation/token` settle path.
- **Broker capability/self contract**: `internal/credbroker/capability_self.go`
  exposes `ref_allow`, `merge_ref`, `grant_type`, `merge_refs`; lease/spec and
  ingress validation in `deploy/cred-lease.spec.example.json` and
  `deploy/test_cred_ingress_config.py` (RefAllow/merge_ref policy).
- **Lane env/install/refresh**: `internal/credgate/gate.go` (`DirectFetch`,
  `BRIDGE_CRED_DIRECT_FETCH` read, `cred refresh-lane` audit), `internal/credtools/install.go`
  calls `InstallDirectFetchRewrite` only when flag on; default off preserves
  legacy behavior.
- **Lane git rewrite/helper**: `internal/credtools/directfetch.go`
  (`EnvDirectFetch`, `DirectFetchEnabled`, `InstallDirectFetchRewrite`,
  fetch URL verification, helper argument `--direct`); `internal/credtools/githelper.go`
  dispatches direct mode to `runDirectFetchHelper` and exchanges capability at
  `POST /v1/capability/direct-fetch`; push remains broker relay via
  `pushInsteadOf`.
- **Canary verification/smoke/tests**: existing
  `scripts/smoke-cred-direct-fetch.sh`, `docs/cred-direct-fetch-canary-20261222.md`,
  `internal/credbroker/directfetch_test.go`,
  `internal/credtools/directfetch_test.go`,
  `internal/credtools/githelper_direct_test.go`,
  `internal/credgate/directfetch_remote_test.go`; new gate
  `scripts/cred-direct-canary-final-gate.py` with hermetic
  `scripts/test-cred-direct-canary-final-gate.py` and this report.
- **Operator inputs for gate**: `--broker-url`/`BRIDGE_CRED_URL`,
  `BRIDGE_CRED_TOKEN` env, `--admin-socket`, `--audit-jsonl`,
  `--lane-gitconfig`, `--nft-rules-file`, `--before-bytes-out`,
  `--after-bytes-out`, `--rollback-cmd`/`CRED_DIRECT_ROLLBACK_CMD`.

## Smoke section

Verified modules: Python gate/test scripts; full Go tree; live broker shape
(control-plane GET/self/route probe via gate); live broker capability helper
was not re-probed here beyond gate's `/v1/capability/self`.

1. Syntax check:
   `python3 -m py_compile scripts/cred-direct-canary-final-gate.py scripts/test-cred-direct-canary-final-gate.py`
   → `rc=0` (empty output).
2. Hermetic end-to-end fake broker + unix admin socket + injected mint failure:
   `python3 scripts/test-cred-direct-canary-final-gate.py`
   → `TEST_RC=0`
   → `TEST_PASS hermetic=failure-auto-rollback rollback_invoked=true rollback_verified=true token_leak=none rc=1`
3. Real gate against current production shape:
   `python3 scripts/cred-direct-canary-final-gate.py --lane-gitconfig /tmp/.gitconfig`
   → `GATE_RC=1`; raw check lines and verdict recorded above
   (`route_present=false`, 12/13 FAIL, no rollback invoked because route
   absent; no flag/config/nft changes; secret scan 0 hits).
4. Full-tree build:
   `go build ./...`
   → `BUILD_RC=0`, stdout/stderr empty, 130 s.
5. Full-tree vet:
   `go vet ./...`
   → `VET_RC=0`, stdout/stderr empty, 181 s.

## New issues / 新问题

- **Transient broker 502/HTTP 400 push auth failure during this window**:
  observed at ~19:11 local on first push attempt (`error: RPC failed; HTTP 400`,
  broker JSON `token-missing` on `git-receive-pack`, followed by Cloudflare
  502 on `/healthz` and `/v1/capability/self`). Retried after broker recovered:
  push rc=0 and `ls-remote` returned branch head; no production change made.
  Impact: transient checkpoint push failures during broker restart/deploy;
  retry/re-verify head before done marker.
- **Pre-existing metric wording mismatch (documented, not newly introduced)**:
  `reports/cred-direct-fetch-canary-20261222.md` says `<=9.6 MiB/min` (90% vs
  96 MiB/min rate-limited baseline, equivalently 48.3 vs unlimited 483
  baseline), while `reports/cred-direct-merge-deploy-20261222.md` /
  `r2` checklist explicitly say use 483-derived target `<=48.3 MiB/min` and do
  not use 9.6. Gate avoids hardcoding either number: it takes explicit
  `--before-bytes-out`/`--after-bytes-out` and enforces ≥90% drop, while
  keeping nft rate-limit check separate. Recommend source report/spec wording
  cleanup in a docs lane.
- No other new issues found; existing blocked 7997 old design / merge-deploy
  rollback notes remain as documented in the beta reports.
