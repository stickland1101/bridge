# Cred push direct rulesets gate checkpoint (2026-12-23)

- Lane / branch: `fix/cred-push-rulesets-gate-20261223`
- Marker: `CRED-PUSH-RULESETS-GATE-DONE`
- Repo: `bridge`
- Isolated workspace: `/work/bridge-credrules-6d68e14c`
- Session scratch: `/tmp/cred-rules-6d68e14c`
- Status: 已结算待合（merge lane 合并后才算完成）
- Scope: library-only fail-closed gate + evidence. No flag was enabled, no
  production config/broker/DB was changed, no token was printed, and only this
  fix branch was pushed.

## 1. 7999 conclusion landing point

`fix/cred-direct-s0-verify-20261222` head `7588abd46b52711293fdef8c6d8f2628e8983428`
is an ancestor of `origin/main` (`ancestor_rc=0`). Landing path observed in
history: `d5fe0f56 merge(beta): fix/cred-direct-s0-verify-20261222` → beta
integration → `12e81210 Merge pull request #67 from stickland1101/beta`.
The document is present on `origin/main`:
`docs/investigations/20261222/2026-12-22-cred-direct-s0-verify.md`
(`git cat-file -e origin/main:...` → `file_rc=0`).

The recorded 7999 conclusion is unchanged: account plan/rulesets availability
**UNKNOWN**, five-repo protection **UNKNOWN**, R2 status **UNKNOWN**, one-agent
HEAD bundle 38.37 MiB > 32 MiB bundle-plane default, App permissions checklist
delivered but not executed. It was docs-only: no schema/env/registry/deploy
change.

## 2. Push-direct fail-first gate

New files:

- `internal/credtools/directpush.go` — `EvaluateDirectPush(DirectPushEvidence) DirectPushDecision`
- `internal/credtools/directpush_test.go` — fail-first and per-evidence coverage

The gate is fail-closed and secret-free. It never reads the environment,
enables a flag, contacts GitHub, or handles a token; callers must supply
already-proven evidence. Zero evidence must deny.

| Concern | Evidence required | Deny condition | Current status |
| --- | --- | --- | --- |
| Token has no ref constraint | Non-empty `RefAllow`; `RulesetCovers(ref)` true for every allowed ref | Empty scope, nil coverage proof, or any uncovered ref | **UNKNOWN → deny**: rulesets cannot be read from this lane |
| Private-repo rulesets availability | `RulesetsAvailable`, `RulesetsEnforced` | Either unproven | **UNKNOWN → deny**: `gh auth status` rc=1 |
| merge_ref protection | `MergeRef` must be empty | Any `merge_ref` is denied even with full ruleset coverage | Broker-only path proven by broker tests |
| Failure rollback to broker | `BrokerFallbackReady` | Fallback unproven | Current push URL resolves to broker (rc=0); direct-fetch install rewrite test rc=0 |

`merge_ref` is never delegated to direct push: the broker is the only place
that can enforce the merge target, protected refs and ancestry checks.

## 3. Real checks performed (exact rc)

```console
$ gh auth status
You are not logged into any GitHub hosts. To log in, run: gh auth login
gh_auth_rc=1
$ env | grep -iE '^(GH_|GITHUB_)' | sed 's/=.*/=<redacted>/'
(empty)

$ git config --get-regexp '^url\..*\.insteadOf$'
url.https://<broker>.insteadof https://github.com/
url.https://<broker>.insteadof git@github.com:
url.https://<broker>.insteadof https://cnb.cool/
url.https://<broker>.insteadof git@cnb.cool:
insteadof_rc=0

$ git remote get-url --push origin   # temp remote https://github.com/stickland1101/bridge.git
https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
push_url_rc=0

$ git config --get-all url.https://<broker>.pushInsteadOf
pushinstead_rc=1   # expected baseline: insteadOf is active; direct-fetch installer writes pushInsteadOf
```

Interpretation: GitHub-side ruleset/plan evidence is not obtainable with this
lane's git-only `cbt_` capability, so the gate correctly remains denied. The
current baseline is even stronger for push: the resolved push URL is the broker
relay, not GitHub.

## 4. Smoke section

No production process was started and no flag was enabled. Real Go tests were
run in `/work/bridge-credrules-6d68e14c` with session `GOCACHE`/`TMPDIR` under
`/tmp/cred-rules-6d68e14c`.

- Module `internal/credtools` (new gate):
  `go test ./internal/credtools -run '^TestEvaluateDirectPushGate' -count=1 -v`
  → `--- PASS: TestEvaluateDirectPushGateFailsClosed (0.00s)`,
  `--- PASS: TestEvaluateDirectPushGateRequiresEveryProof (0.00s)`,
  `--- PASS: TestEvaluateDirectPushGateNeverDelegatesMergeRef (0.00s)`,
  `PASS`, `ok github.com/stickland1101/bridge/internal/credtools 0.032s`,
  `TEST_RC=0`.
- Module `internal/credbroker` (ref policy + merge grants):
  `go test ./internal/credbroker -run '^(TestIntegrationRefPolicyAuthorize|TestMergeGrantBetaSourceCleanup|TestMergeOnlyGrantRelaySourceCleanup)$' -count=1 -v`
  → `--- PASS: TestMergeGrantBetaSourceCleanup (0.00s)`,
  `--- PASS: TestMergeOnlyGrantRelaySourceCleanup (2.63s)`,
  `--- PASS: TestIntegrationRefPolicyAuthorize (0.00s)`, `PASS`,
  `ok github.com/stickland1101/bridge/internal/credbroker 2.657s`,
  `BROKER_RC=0`.
- Module `internal/credbroker` (real relay deny matrix):
  `go test ./internal/credbroker -run '^TestE2EDenyMatrix$' -count=1 -v`
  → `--- PASS: TestE2EDenyMatrix/direct_push_to_beta (0.33s)`,
  `--- PASS: TestE2EDenyMatrix/direct_push_to_main (0.32s)`,
  `--- PASS: TestE2EDenyMatrix/branch_outside_ref_allow (0.35s)`,
  `--- PASS: TestE2EDenyMatrix/force_push (1.01s)`,
  `--- PASS: TestE2EDenyMatrix/ref_deletion (0.25s)`,
  `--- PASS: TestE2EDenyMatrix/unknown_entry (0.22s)`, `PASS`,
  `ok github.com/stickland1101/bridge/internal/credbroker 3.280s`,
  `DENY_MATRIX_RC=0`.
- Module `internal/credtools` (fetch/push separation + unchanged push path):
  `go test ./internal/credtools -run '^(TestInstallDirectFetchRewriteSeparatesFetchAndPush|TestDirectFetchHelperFlagOffAndPushPathUnchanged)$' -count=1 -v`
  → both `--- PASS` (`0.15s` / `0.01s`), `PASS`,
  `ok github.com/stickland1101/bridge/internal/credtools 0.162s`,
  `REWRITE_RC=0`.

## 5. 登记面清单

| Surface | Change | Reason |
| --- | --- | --- |
| registry | 无 | No new entry, route, model, tool or broker endpoint; gate is an internal pure function. |
| env / flag | 无 | No new environment variable or flag; `BRIDGE_CRED_DIRECT_FETCH` and all existing switches are untouched, and nothing was enabled. |
| 双写面 | 无 | No store/DB/audit write path; the gate only returns a decision. |
| 冲突面 | 无 | Only new files under `internal/credtools`; no existing file edited, so no overlap with direct-fetch/mint work. |
| schema | 无 | No DB schema, migration or persisted field. |

## 6. 新问题

No new issue. Known unresolved items are the 7999 ones above (rulesets/plan and
five-repo protection UNKNOWN); the gate intentionally stays denied until a
GitHub-admin-capable session verifies them. Evidence boundary: this lane's
global config uses `insteadOf` rather than `pushInsteadOf`, so direct-fetch-mode
fallback is proven by the installer test, not by a live direct-fetch config.

`CRED-PUSH-RULESETS-GATE-DONE`
