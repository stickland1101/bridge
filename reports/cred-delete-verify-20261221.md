# Task 7247 CRED-DELETE-VERIFY-DONE: branch delete verification & keystore doc drift fix

## 1. Gate0 / isolation

- Host: hcss-ecs-47d5 (executor 6db4ed5aaeaa)
- Worktree: /tmp/lane-cdv-7247-20261221 (fix/cred-delete-verify-20261221), created from main (f71f9ec)
- Session-exclusive, no shared state.

## 2. Pre-verification: task-7247 fix (00fdc40) is in HEAD

- Fix commit `00fdc40` (`fix(credbroker): permit beta-merged source branch cleanup via static gate and ancestry proof`) is an ancestor of HEAD (f71f9ec) and origin/main. No new delete-path code is needed.
- Root cause: `checkDeleteGrant` previously required `Grant.Delete`, which ordinary lane capabilities (delete=false) never carried. The fix removes that requirement so merged fix/feat source branches can be cleaned up by the ordinary delete-less lane capability, gated by `checkDeleteGrant` (static: protected refs excluded, fix/feat only, within push scope) + `checkAncestry` (dynamic: source tip must be ancestor of live beta tip).

## 3. Eight targeted tests (report §6 of reports/merge-delete-branch-root-20261218.md)

All pass, `go test ./internal/credbroker -run '...eight tests...' -count=1` rc=0:

| Test | File | Result |
|---|---|---|
| TestE2EStrictUpstreamCreateFFDelete | ancestry_update_delete_test.go:110 | PASS |
| TestBundleDeleteMergedSource | ancestry_update_delete_test.go:212 | PASS |
| TestBundleDeleteUnmergedDenied | ancestry_update_delete_test.go:257 | PASS |
| TestBundleDeleteDenials | ancestry_update_delete_test.go:288 | PASS |
| TestE2EDeletePolicy | gitrelay_capability_update_test.go:174 | PASS |
| TestDeleteGrantKeystoreAndIssuanceGates | broker_ref_delete_test.go:9 | PASS |
| TestProtectedDeletePatternsMirrorBranchCleanup | broker_ref_delete_test.go:126 | PASS |
| TestDeleteCandidateDoesNotNeedDeleteFlag | broker_ref_delete_test.go:156 | PASS |

## 4. Smoke test (real delete path, E2E)

Real git client + real git-http-backend upstream + real broker relay (httptest.Server), exercising the exact production code path:

```text
$ go test ./internal/credbroker -run 'TestE2EDeletePolicy' -count=1 -v
=== RUN   TestE2EDeletePolicy
=== RUN   TestE2EDeletePolicy/unmerged_source_is_delete-denied;_merged_deletes_with_ordinary_capability
=== RUN   TestE2EDeletePolicy/merged_source_deletes_with_normal_capability;_unmerged_does_not_even_with_Delete_grant
--- PASS: TestE2EDeletePolicy (1.42s)
    --- PASS: TestE2EDeletePolicy/unmerged_source_is_delete-denied;_merged_deletes_with_ordinary_capability (0.83s)
    --- PASS: TestE2EDeletePolicy/merged_source_deletes_with_normal_capability;_unmerged_does_not_even_with_Delete_grant (0.58s)
PASS
ok   github.com/stickland1101/bridge/internal/credbroker 1.430s
```

Key code path executed by this smoke test (both subtests):

1. Lane capability with `delete=false` (no `Grant.Delete`): `git push origin HEAD:refs/heads/fix/del-me` (create) → 200 OK.
2. Unmerged source delete: `git push origin --delete refs/heads/fix/del-me` → **403 delete-denied** (checkAncestry fails, ref survives).
3. Merge source into beta on the trusted side.
4. Merged source delete: `git push origin --delete refs/heads/fix/del-me` → **200, upstream ref actually gone** (checkDeleteGrant allows without Delete flag, checkAncestry proves tip is ancestor of beta).
5. Protected target: `git push origin --delete refs/heads/main` → **403 protected-ref** even with an explicit Delete grant.

## 5. Fix delivered in this task: keystore.go doc drift (report §7 of reports/cred-delete-grant-verify-20261219.md)

`internal/credbroker/keystore.go:92-94` comment still claimed the relay "only honours a deletion when the grant carries Delete", which contradicts `capability.go:711` semantics after the 7247 fix (`checkDeleteGrant` deliberately does not require `Grant.Delete`).

Updated the comment to state the real semantics: deletion of a merged fix/feat source branch is honoured by the ordinary delete-less lane capability via `checkDeleteGrant` plus a `checkAncestry` proof — no `Grant.Delete` required; `AllowDelete` exists only for an operator-recorded explicit exception.

```diff
 	// AllowForce/AllowDelete stay false for every lane entry: the relay
-	// verifies fast-forward (Grant.Force changes nothing there) and only
-	// honours a deletion when the grant carries Delete on a non-protected
-	// ref, so these exist only so an operator can record an explicit
-	// exception rather than have the keystore silently disagree with the
-	// relay.
+	// verifies fast-forward (Grant.Force changes nothing there). Deletion of a
+	// merged fix/feat source branch is honoured by the ordinary delete-less
+	// lane capability via checkDeleteGrant plus a checkAncestry proof — no
+	// Grant.Delete is required. These fields exist only so an operator can
+	// record an explicit exception rather than have the keystore silently
+	// disagree with the relay.
```

## 6. Post-fix acceptance

- `go vet ./internal/credbroker/` rc=0.
- All eight targeted tests re-run on the fixed tree: `ok github.com/stickland1101/bridge/internal/credbroker 21.075s` (rc=0).
- Full package build: `go build ./cmd/cred-broker/` rc=0.

## 7. New issues

无

## 8. Settlement

- Only this branch `fix/cred-delete-verify-20261221` is pushed; `main`/`beta` untouched.
- Marker: `CRED-DELETE-VERIFY-DONE`
- Status: settled, pending merge.
