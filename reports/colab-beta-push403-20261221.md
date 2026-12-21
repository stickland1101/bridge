# COLAB-BETA-PUSH403 — merge grant beta push + merged-source delete

COLAB-BETA-PUSH403-DONE

Branch: `fix/colab-beta-push403-20261221` @ `72ad7fa87be978d31ccc329b8e134f94a7371f60` (code/test commit; report commit follows)
Repo: `bridge` (base `f3d96344`, origin/main)

## Root cause

The grant-policy layer split merge authority from source-cleanup authority:

- `Capability.Authorize` admits `refs/heads/beta` through an explicit merge
  grant (`MergeRef` / legacy `allow_integration`), including the documented
  merge-only shape with no ordinary `ref_allow` patterns.
- `Capability.checkDeleteGrant` and the relay/bundle delete paths still
  required `matchAnyRef(g.RefAllow, ref)` for the source branch. A merge-only
  merge grant could therefore push beta but its merged `fix/*` source delete
  was refused as `delete-denied` ("ref deletion is outside the capability's
  push scope") / `scope-exceeded` before ancestry was even checked.
- The bundle plane also called `Store.Authorize` before looking at the
  `X-Cred-Delete` header, so it hit the same scope-exceeded path.

Live capability probes also showed the current colab-lab/okx/bridge lease
capabilities all carry the same merge grant shape with
`ref_allow=[fix/*,feat/*,beta,crawl/*]`, ruling out a per-repo grant-shape
divergence as the live difference; the policy gap above is the merge-grant
source-delete defect fixed here.

## Fix

`internal/credbroker/capability.go`
- Add `mergeBetaCleanupGrant` / `mergeBetaSourceDeleteAllowed`: only an
  explicit merge grant bound to `refs/heads/beta` (validated by
  `mergeGrantTarget`, failures fail closed) may clean up merged `fix/*` /
  `feat/*` source branches without ordinary `ref_allow` patterns.
- `checkDeleteGrant` accepts that beta-bound merge grant; protected refs,
  `main`/`master`/`beta`, other namespaces and `ref_deny` remain denied.
- Add `AuthorizePush(now, entry, repo, ref, deleteRef)` which applies the
  normal push policy and only widens the deletion dimension for that exact
  beta-bound merge cleanup; ordinary source pushes stay scope-exceeded.

`internal/credbroker/store.go`
- Add `Store.AuthorizePush` wrapper preserving the 401/token-missing
  short-circuit and existing denial taxonomy.

`internal/credbroker/gitrelay.go`
- `checkPushCommand` passes the zero-new-OID delete bit into
  `AuthorizePush`, then still applies `checkDeleteGrant` and the unchanged
  `checkAncestry` live-beta merged proof.

`internal/credbroker/bundle.go`
- Parse `X-Cred-Delete` before authorization and use `AuthorizePush`.

`internal/credbroker/merge_cleanup_grant_test.go`
- New FAIL_TO_PASS tests:
  `TestMergeGrantBetaSourceCleanup` (static matrix: merged source allow,
  beta allow, main/master/beta/release/crawl deny, foreign repo deny,
  ref_deny wins, okx target no beta cleanup) and
  `TestMergeOnlyGrantRelaySourceCleanup` (real relay round-trip: merge-only
  token pushes beta, deletes merged fix/topic, denies unmerged source and main).

All existing invariants preserved: no wildcard repo, merge target closed to
`refs/heads/beta` / okx `crawl/full-20261126`, no `main` widening,
no force/delete inheritance, source delete still requires live-beta ancestry
proof.

## Tests and smoke

FAIL_TO_PASS (before fix, captured):
`go test ./internal/credbroker -run '^TestMergeGrantBetaSourceCleanup$' -count=1 -timeout 60s`
rc=1: `delete-denied ... ref deletion is outside the capability's push scope`.

After fix:
- `go test ./internal/credbroker -count=1 -timeout 360s` rc=0 (full package, 54.6s)
- `go test ./internal/credbroker -run '^(TestDataPlaneIngressPrefix|TestGitDataPlanePrefixes|TestIntegrationRefPolicyAuthorize|TestMergeGrantBetaSourceCleanup|TestMergeOnlyGrantRelaySourceCleanup)$' -count=1 -timeout 90s -v` rc=0
- Real test binary smoke:
  `go test -c -o /tmp/credbroker-smoke.test ./internal/credbroker && /tmp/credbroker-smoke.test -test.run '^(TestDataPlaneIngressPrefix|TestIntegrationRefPolicyAuthorize|TestMergeGrantBetaSourceCleanup|TestMergeOnlyGrantRelaySourceCleanup)$' -test.v`
  rc=0; module `internal/credbroker` (policy/git relay/bundle)
- PASS_TO_PASS deterministic 401 short-circuit: `TestDataPlaneIngressPrefix` and `TestGitDataPlanePrefixes` rc=0.
- PASS_TO_PASS spawn-probe transient (7340):
  `go test ./cmd/acp-remote -run '^(TestDispatchRepoProbeTransientSwitchesLeaseAndRetries|TestDispatchRepoProbeTransientRetryBounded|TestDispatchRepoProbeTransientTimeoutReusesCandidatesWithinBudget)$' -count=1 -timeout 150s -v` rc=0.
  Real binary smoke:
  `go build -o /tmp/cred-broker-smoke ./cmd/cred-broker && BRIDGE_SMOKE_BROKER_BIN=/tmp/cred-broker-smoke go test ./cmd/acp-remote -run '^TestSmokeRealBrokerRepoProbeTransientRetry$' -count=1 -timeout 150s -v`
  rc=0 (transient retry attempt 3 then 200, `SMOKE-TRANSIENT-RETRY-SUCCESS`).

## New problems observed (not widened/fixed here)

- Live capability/self for bridge/prod, colab-lab and okx env files is
  identical in grant shape (merge_ref beta, allow_integration, ref_allow
  fix/*, feat/*, beta, crawl/*, delete:false); per-repo grant divergence ruled out.
- Bridge merge lanes `merge-bridge-batch-da/ep/eq/bt` and
  `branch-cleanup-batch12b` recorded source delete 403 after a successful
  beta merge; all four bridge source tips were verified beta ancestors and a
  bogus-old live delete probe returned 200, so those look state/timing/client
  related rather than static policy.
- Empty-pack no-op push to colab-lab `refs/heads/beta` via broker returned
  HTTP 200 in 2.36s; broker object fetch of the colab beta tip returned rc=0
  in 1.7-2.6s. Broker advert omits `thin-pack`.
- Cross-repo `403 repo-not-allowed` remains a separate known issue
  (`reports/path-selfcheck-timer-20261218.md`,
  `reports/branch-cleanup-batch21-20261220.md`).
- Unmerged-source delete on colab-lab `fix/kaggle-successor-push-backoff-20261221`
  is correct fail-closed behavior: tip `8960bbc` was ahead of live beta
  `bbf7189`; beta must advance first.
- Production broker skew / stale docs noted earlier remain out of scope
  (no deploy in this lane).
