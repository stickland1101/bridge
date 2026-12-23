# Cred direct-fetch flag enable-gate R3 (2026-12-23)

- Lane branch: `fix/cred-direct-flag-r3-0748-20261223`
- Marker: `CRED-DIRECT-FLAG-R3-0748-DONE`
- Status: **已结算待合** (settled pending merge; completion requires merge).
- Slice: the direct-flag **enable gate** only, fail-first:
  `>=90%` git-downlink criterion, escape-switch measured before deploy,
  push still broker-routed with `ref_allow`, flag default off.
- Production flag/config change: **none** (`production_flag_enabled=false`,
  `production_config_changed=false`).
- Production `>=90%` downlink reduction: **UNKNOWN**. No production canary was
  enabled and no production `eth0` 10x60 s log exists. This report does not
  claim production PASS; the synthetic log in the smoke proves gate wiring only.

## 0. Gate0, isolation and prior-lane cross-check

Gate0 was re-run on the new lease host `d3ab7aa25196` (a 12-hex hostname is
not treated as sandbox proof):

- `/work/bridge` is a git repository;
- `origin` is
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`;
- `git config --get-regexp insteadOf` shows the GitHub (https + ssh) and CNB
  rewrites to `code.stickland.top`;
- `df -h /work` shows ~106G available (`>=20G`).

The lane checkout is `/work/bridge-creddirect0748` (unique suffix), cloned
through the broker URL, with session temp `/tmp/creddirect0748.qN3vwg`; no
shared checkout was used. A gateway/session migration occurred mid-lane: the
old checkout and `/tmp` were gone on the new lease, so Gate0 was repeated and
the checkout was recreated from the broker remote. Work already analysed was
continued, not restarted.

Prior-lane conclusions were checked first to avoid double-fixing:

- **8133 `fix/cred-direct-flag-canary-20261223` @ `6a5f63c7`**: settled
  UNKNOWN; fixed exact `owner/name` repo-id pinning, flag-off cleanup of
  direct-only gitconfig keys, and pinned the traffic-evidence caliber
  (`cred-direct-traffic-evidence.py`). Left production canary UNKNOWN.
- **8154 r2 `fix/cred-direct-canary-r2-20261223` @ `db6646cd`**: settled
  pending merge; real disposable gate PASS for single-repo `<=1h` mint,
  direct fetch, broker push `ref_allow` allow/deny and rollback. It explicitly
  left the `>=90%` production downlink measurement UNKNOWN and found the
  rollback-order issue.
- **8184 manifest-e2e / 8197 cred-max-verify**: in flight, different slices;
  not touched by this lane.

This branch is based on the settled r2 branch (`db6646cd`) so those
conclusions are reused rather than redone. The R3 delta is `590768ac`
(and this report).

## 1. Slice verdict (fail-first)

| Slice item | Verdict | Evidence |
|---|---|---|
| Fetch-direct canary git downlink `>=90%` criterion | **FIXED (tooling); production UNKNOWN** | The target was a hardcoded `9.6`/`48.3`. It is now derived: `target = baseline_MiB_per_min * (1 - min_drop_pct/100)` with `--min-drop-pct` (default 90), and the verifier reuses the same source of truth. The R2 enable gate now consumes the `eth0` evidence: missing/short/malformed/counter-reset => **UNKNOWN**, 7/10 => **FAIL**, 8/10 with remainder `<96` => **PASS**. Real gate runs: PASS rc0, FAIL rc1, UNKNOWN rc2 (below). No production log exists, so no production PASS is claimed. |
| Escape switch measured before deploy | **PASS (disposable real run)** | The real gate re-runs the flag-off installer, revokes cached capabilities **before** broker restart (`upstream_deletes_delta=1`), confirms the direct route is 404, and the direct helper fails closed with empty output. The runbook order was corrected to revoke-before-restart (the post-restart observation is retained as `R2NOTE`). |
| Push still broker-routed, `ref_allow` preserved | **PASS (disposable real run)** | `push.url_resolves_to_broker` PASS; real broker clone PASS; push to `refs/heads/fix/*` allowed with matching upstream tip; push to `refs/heads/release/outside` denied and no upstream ref created. |
| Flag default off | **PASS** | New explicit `flag.default_off_install` check: with `BRIDGE_CRED_DIRECT_FETCH` unset, install writes the legacy `insteadOf` (2 prefixes), no direct `pushInsteadOf`, no `--direct` helper and no `useHttpPath`. Existing env-flag unit test also covers default-off activation. |

## 2. Fail-first evidence

Red before the fix (captured on the recreated checkout before implementation):

```text
cred-direct-traffic-evidence.py: error: unrecognized arguments: --min-drop-pct 95
AttributeError: module 'r2gate' has no attribute 'evaluate_traffic_log'
```

Green after the fix:

```text
TRAFFIC_TEST_PASS cases=13
R2_GATE_UNIT_PASS cases=12
```

The new cases pin that the contract is a ratio, not a constant: at
`--min-drop-pct 95`, 5.0 MiB/min must FAIL (target 4.8) and 4.0 must PASS;
`--baseline unlimited` moves the target to 48.3; short/malformed evidence is
UNKNOWN.

## 3. Changes

| File | Change |
|---|---|
| `scripts/cred-direct-traffic-evidence.py` | Baselines keep only the measured MiB/min; `target_mib_per_min()` derives the absolute target from the drop ratio; `--min-drop-pct` (default 90, validated `(0,100)`); remainder cap derives from the rate-limited baseline. |
| `scripts/test-cred-direct-traffic-evidence.py` | Fail-first cases for 95% ratio, unlimited baseline, and the target formula. |
| `scripts/cred-direct-canary-r2-gate.py` | Loads the canonical evaluator; `traffic.downlink_90` check with UNKNOWN/FAIL/PASS and gate exit 2/1/0; `flag.default_off_install` check; traffic CLI arguments. |
| `scripts/test-cred-direct-canary-r2-gate.py` | Fail-first traffic cases (missing/short/7-of-10/8-of-10/95%). |
| `scripts/verify-cred-traffic-20261222.py` | Reuses the same baseline constants and target formula instead of a second hardcoded copy; `evidence --min-drop-pct`. |
| `docs/cred-direct-fetch-canary-20261222.md` | Criterion stated as ratio with derived target; rollback order revoke-before-restart. |
| `reports/cred-direct-flag-r3-0748-20261223.md` | This settlement. |

## 4. Smoke / verification (real CLI, sanitized)

All commands ran in `/work/bridge-creddirect0748`; temp under
`/tmp/creddirect0748.qN3vwg`.

| Module | Exact command | Sanitized result | rc |
|---|---|---|---|
| Traffic criterion contract | `python3 scripts/test-cred-direct-traffic-evidence.py` | `TRAFFIC_TEST_PASS cases=13` | 0 |
| Enable-gate predicate | `python3 scripts/test-cred-direct-canary-r2-gate.py` | `R2_GATE_UNIT_PASS cases=12` | 0 |
| Verifier evidence contract | `python3 scripts/test_verify_cred_traffic_20261222.py -v` | `Ran 14 tests in 3.691s` / `OK` | 0 |
| Real enable gate, synthetic passing log (real `cred-broker`, `cred-key`, `cred-git-helper`, `RunInstall`, broker relay) | `python3 scripts/cred-direct-canary-r2-gate.py --tmp-root /tmp/creddirect0748.qN3vwg/r2-gate-pass --traffic-evidence /tmp/creddirect0748.qN3vwg/traffic-pass.log` | `R2CHECK PASS traffic.downlink_90 :: baseline=rate-limited min_drop=90% samples=10 reason=samples<=target 10/10 (need 8 at 9.60 MiB/min), remainder<96.0 True mean_rx=5.0000 median_rx=5.0000`; `R2CHECK PASS flag.default_off_install :: install_rc=0 legacy_instead=2 direct_push=0 direct_helper=False`; `R2CHECK PASS push.ref_allow_allows_fix :: rc=0 upstream_ref_matches=True`; `R2CHECK PASS push.ref_allow_denies_outside :: push_rc=1 upstream_ref_created=False`; `R2CHECK PASS rollback.revoke_settles_token :: revoke_http=200 upstream_deletes_delta=1`; `R2CHECK PASS rollback.direct_route_absent :: http=404`; `R2NOTE production.fetch_traffic :: UNKNOWN ... synthetic gate evidence is never production PASS`; `R2_VERDICT result=PASS checks=20 failed=0 production_flag_enabled=false production_config_changed=false` | 0 |
| Real enable gate, failing log | same with `--traffic-evidence .../traffic-fail.log` | `R2CHECK FAIL traffic.downlink_90 :: ... samples<=target 0/10 (need 8 at 9.60 MiB/min) ... mean_rx=120.0000`; `R2_VERDICT result=FAIL checks=20 failed=1` | 1 |
| Real enable gate, no evidence | same without `--traffic-evidence` | `R2CHECK UNKNOWN traffic.downlink_90 :: no eth0 traffic evidence log provided; >=90% downlink drop not claimed`; `R2_VERDICT result=UNKNOWN checks=20 failed=1` | 2 |
| credtools direct | `go test ./internal/credtools -run 'DirectFetch\|DirectHelper' -count=1` | `ok github.com/stickland1101/bridge/internal/credtools 0.165s` | 0 |
| credgate direct | `go test ./internal/credgate -run 'DirectFetch' -count=1` | `ok github.com/stickland1101/bridge/internal/credgate 0.057s` | 0 |
| credbroker direct | `go test ./internal/credbroker -run 'TestDirectFetch' -count=1` | `ok github.com/stickland1101/bridge/internal/credbroker 0.903s` | 0 |
| Syntax / whitespace | `python3 -m py_compile <changed scripts> && git diff --check` | no output | 0 |

The gate run is a real start/call of the critical path (real broker process,
unix admin socket, real helper, real installer and real git relay), not only
unit/build. The traffic log is synthetic: it validates the `>=90%` wiring and
thresholds, not production traffic.

## 5. Registration surface (mandatory)

| Register face | Status / reason |
|---|---|
| Registry | None. No new env, config key, broker route, grant, lifecycle row or service; reuses existing `direct_fetch` and `BRIDGE_CRED_DIRECT_FETCH`. |
| Env | None new. `BRIDGE_CRED_DIRECT_FETCH` is reused; `--min-drop-pct` is a CLI option of disposable scripts, not a production env default. |
| Double-write face | None. No production DB/keystore/config/audit/state write; the gate writes only under the session temp tree and deletes it. |
| Conflict face | This lane only. It is based on the settled r2 branch and changes `scripts/cred-direct-*`, `scripts/verify-cred-traffic-20261222.py` and the canary doc; no overlap with 8184 manifest-e2e or 8197 cred-max-verify slices. `/work/bridge` dirty/untracked files were not touched. |
| Schema | None. No DB migration, JSON-schema, config-schema or API wire change. |

## 6. New issues

- No new blocker beyond the already-known production gap: the real production
  canary and `>=90%` `eth0` measurement have still not run, so the enable
  decision remains **UNKNOWN** and the flag must stay off until a real log
  passes. The runbook rollback order issue reported by r2 is fixed here
  (revoke before restart).
- Low-risk residue: the verifier and the standalone evaluator still have
  separate log parsers (only the baselines and target formula are unified).
  Recommend deleting one parser in a later cleanup; no behavior divergence was
  observed in the 14 verifier tests + 13 evaluator cases.

## 7. Boundary / self-check

- No production flag/config/nft/key was changed; no token, capability, PEM or
  private key appears in this report or command output.
- Only `fix/cred-direct-flag-r3-0748-20261223` was pushed; `main`/`beta` were
  not pushed and no branch was deleted.
- No `--no-filter`, `--unshallow` or `--find-object` was used.
- Remote head is self-checked with
  `git ls-remote origin refs/heads/fix/cred-direct-flag-r3-0748-20261223`
  after the final push; marker settlement follows that check. Merge is still
  required for completion.

CRED-DIRECT-FLAG-R3-0748-DONE
