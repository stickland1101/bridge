# CRED-DELETE-BACKTEST: 6205 merged-source delete backtest

Date: 2026-12-21 (lane local; 2026-12-20 UTC)
Task: `CRED-DELETE-BACKTEST-DONE`
Repo: `bridge`
Lane branch: `fix/cred-delete-backtest-20261221`
Isolated dir: `/work/bridge-cred-del-0218`
Marker: `CRED-DELETE-BACKTEST-DONE`
Type: report only (no source change; see "Fix decision")

## Verdict

- `6205` (`00fdc40`, "permit beta-merged source branch cleanup via static gate
  and ancestry proof") is an ancestor of live `beta`.
- The live broker delete path **works for merged branches** with the lane's
  ordinary capability, whose grant still says `"delete": false`. A real
  `git push origin --delete` of a merged canary branch returned rc=0 and the
  ref was verified absent.
- The historical canary 403 is **not reproducible**. Recreating the exact
  historic branch name at the exact historic tip (`789062b`) and deleting it
  succeeded.
- The 403s that remain are from **ancestry proof** (source missing/unmerged)
  or **ref scope**, not from grant issuance. No code defect was found in the
  grant-issuance chain that requires another fix.
- One deployment gap was found: the lane CLI is `4c29f40`, an old beta build
  that predates `0cebd9f` (live integration tip) and `6205`. With that binary,
  `bridge branch cleanup -merged-into beta` errors out. A CLI built from
  current beta succeeds.

## Gate0

- `hostname` on the executor is `8788ec2f0987` (12-hex container id), not the
  literal `hcss-ecs-47d5`.
- `/work` is present (overlay, 108G total, ~103G available; Gate0 needs >=20G).
- MCP `workspace_info` reports `control_host=hcss-ecs-47d5` and
  `remote_root=/bridge` mapped to `/work/bridge`.
- Decision: Gate0 passes on the `/work` lease plus control-host evidence. No
  write was made before this check.

## Environment and isolation

- Remote: `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
- `credential.helper=!cred-git-helper`; `insteadOf` rewrites for `github.com`
  and `cnb.cool` are present in repo and global config (no manual rewrite
  needed).
- Cloned into `/work/bridge-cred-del-0218` (unique suffix `0218`), branch
  `fix/cred-delete-backtest-20261221` from `origin/beta`. Session scratch is
  `/work/bridge-cred-del-0218/.tmp`.
- The shared `/work/bridge` checkout was only read, never modified.

Lane capability at `/v1/capability/self` (no token material):

```
entry git/github ops=[fetch,push]
ref_allow=[refs/heads/fix/*, refs/heads/feat/*, refs/heads/beta, refs/heads/crawl/*]
force=false delete=false merge_ref=refs/heads/beta allow_integration=true grant_type=merge
lane=5828d947 lease=lease-cred-prod-20261214
```

## Beta ancestry and deployment head

Live tips observed during the session:

| ref | tip |
|---|---|
| `beta` | `35f54f942a0da601e52f87661ab10874d3ff97cf` (18:xx) then `223f047d402d6d3d0fc0b281ee937a82a4802692` (19:01Z) |
| `main` | `d7847e40723a06cfa32e2fc6a07ec839c2d4918e` |

`beta` moved while this lane ran (another merge lane pushed it); all ancestry
checks below were re-run against the live tip where it matters.

Ancestry of the 6205 chain:

```
$ git merge-base --is-ancestor 00fdc40 origin/beta && echo YES
YES   # 00fdc40 = 6205 code fix
$ git merge-base --is-ancestor b3415ea origin/beta && echo YES
YES   # b3415ea = 6205 settlement report
$ git merge-base --is-ancestor 4da99a2 origin/beta && echo YES
YES   # 4da99a2 = merge of 6205
```

Deployment head:

- Lane CLI: `/usr/local/bin/bridge` reports `bridge 4c29f40`.
  - `4c29f40` IS in beta (2026-12-17 22:18 +0800, PR #30).
  - `6205` is NOT in `4c29f40`.
  - `0cebd9f` ("confirm live remote integration tip before branch cleanup",
    2026-12-17 16:33 UTC) is NOT in `4c29f40`.
  - The running `bridge serve` process (pid 3056) uses this same binary.
- Broker head: not directly queryable from this lane. `/healthz` only returns
  `{"ok":true}` and no version endpoint exists. Its delete-gate behavior is
  post-6205 (proof below: merged deletes succeed while `delete=false`).

## Real delete attempts (verbatim)

All attempts used the same lane capability with `"delete": false`.

### Merged branches: success

Exact historic canary name and tip (`789062b`, which is in beta):

```
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 - [deleted]         fix/canary-789062b-bridge-20261219
delete_rc=0
post_delete_ls_remote=            # empty = verified absent
```

Other merged tips also deleted successfully (rc=0, absent afterwards):

| branch | tip | relation |
|---|---|---|
| `fix/cred-del-canary-0218` | `35f54f9` | live beta tip |
| `fix/cred-del-canary-main-0218` | `d7847e4` | main tip, ancestor of beta |
| `fix/cred-del-canary-deep-0218` | `00fdc40` | deep first-parent ancestor |
| `fix/cred-del-canary-2ndparent-0218` | `b3415ea` | second parent of merge `4da99a2` |

The second-parent case matters: it proves the walk follows merge parents, not
just the first-parent chain.

### Live 403 bodies (non-destructive probes)

Raw receive-pack delete command, HTTP status and body:

```
HTTP=403
{"code":"delete-denied","entry":"git/github","hint":"source branch is not present upstream; cannot prove it is merged into beta","op":"push","scope":"refs/heads/fix/cred-del-nonexistent-probe-0218"}
```

```
HTTP=403
{"code":"scope-exceeded","entry":"git/github","hint":"ref is outside ref_allow or the lane policy","op":"push","scope":"refs/heads/backup/cred-delete-probe-0218"}
```

Both are the documented gates. Neither mentions a missing delete grant.

### CLI deployment-head probe

Deployed CLI:

```
$ bridge branch cleanup -dir . -remote origin \
    -source fix/cred-del-deployhead-probe-0218 -merged-into beta -json
{
  "error": "git merge-base --is-ancestor failed: fatal: Not a valid object name refs/heads/beta",
  "ok": false,
  "status": "error"
}
cli_rc=1
```

CLI built from current beta source (`.tmp/bridge`, `bridge dev`):

```
$ .tmp/bridge branch cleanup -dir . -remote origin \
    -source fix/cred-del-sourcehead-probe-0218 -merged-into beta -json
{
  "status": "deleted",
  "ok": true,
  "remote": "origin",
  "source_branch": "fix/cred-del-sourcehead-probe-0218",
  "source_ref": "refs/heads/fix/cred-del-sourcehead-probe-0218",
  "integration_ref": "refs/heads/beta",
  "merged": true,
  "integration_tip": "223f047d402d6d3d0fc0b281ee937a82a4802692",
  "pre_delete_tip": "00fdc402532f31f5ffdb870b94391ce523008cb7",
  "deleted": true,
  "verified_absent": true,
  "report_marker": "BRANCH-DELETE-VERIFIED refs/heads/fix/cred-del-sourcehead-probe-0218",
  "report_action": "record deletion and empty ls-remote verification in the merge report"
}
cli_rc=0
```

## Grant-issuance chain audit

Where `Delete` can enter the chain, and why it cannot gate this path:

| location | behavior |
|---|---|
| `capability.go` `DefaultGrants` | `Delete: false` |
| `dispatch.go:85` | dispatch refuses a grant with `Delete` |
| `leasebootstrap.go:185` | lease spec refuses a grant with `Delete` |
| `leasebootstrap.go:587` | derive refuses `force` or `delete` |
| `leasebootstrap.go:694` | inherited grants clear `Force/Delete/AllowIntegration/MergeRef` |
| `store.go:402` | merge grant cannot also set `Delete` |
| `keystore.go:913` | `g.Delete` is refused unless the keystore entry policy has `AllowDelete` |

The static delete gate in `capability.go` (`checkDeleteGrant`) deliberately
does **not** consult `Grant.Delete`; it enforces fix/feat source namespace,
non-protected ref, push op, `ref_allow`/`ref_deny`. The dynamic gate
(`checkAncestry` in `gitrelay.go`) then proves the live source tip is an
ancestor of the live beta tip.

Conclusion: the issuance chain is designed never to issue `Delete`, and the
6205 path no longer needs it. The successful merged-branch deletes above were
performed with `"delete": false`, which is direct evidence that the remaining
403s are not a missing-delete-grant problem.

## Fix decision

No source fix is needed for the delete-403 premise: the merged-source delete
path is live and succeeds. The only actionable gap is the stale deployed CLI
(see new issues). This lane makes no source change; it is a report-only lane.

## New issues

1. **Stale lane CLI deployment (actionable).**
   `/usr/local/bin/bridge` is `4c29f40`, an ancestor of beta but older than
   `0cebd9f` and `6205`. Consequence: `bridge branch cleanup -merged-into beta`
   fails with `fatal: Not a valid object name refs/heads/beta` instead of
   resolving the live integration tip. A binary built from beta succeeds.
   Recommendation: redeploy the lane CLI from beta (or at least a build that
   contains `0cebd9f` and `6205`). This lane did not replace the shared binary.
2. **Bundle plane unreachable at the cred URL (observation).**
   `POST $BRIDGE_CRED_URL/v1/bundle/git/github/stickland1101/bridge.git`
   returned `404 page not found` (HTTP 404) even for a valid merged ref and
   lane header. This may simply be `bundle_push` disabled in production; it is
   recorded because the bundle delete path could not be smoke-tested here.
3. **Historic canary 403 has no retained broker body (evidence gap).**
   The prior report only says "403 Forbidden"; no broker JSON was kept. The
   exact branch/tip now deletes successfully, so the old 403 cannot be
   attributed. If it recurs, capture the response body and the beta tip at
   that moment.

## Smoke

Module: `credbroker` git relay (smart-HTTP receive-pack delete) and
`branchcleanup` CLI.

Commands and verbatim results:

```
$ git push origin --delete fix/canary-789062b-bridge-20261219
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 - [deleted]         fix/canary-789062b-bridge-20261219
delete_rc=0
```

```
$ .tmp/bridge branch cleanup -dir . -remote origin \
    -source fix/cred-del-sourcehead-probe-0218 -merged-into beta -json
"status": "deleted", "ok": true, "merged": true,
"integration_tip": "223f047d402d6d3d0fc0b281ee937a82a4802692",
"deleted": true, "verified_absent": true
cli_rc=0
```

```
$ python3 .tmp/probe-delete.py 000...000 refs/heads/fix/cred-del-nonexistent-probe-0218
HTTP=403
{"code":"delete-denied", ... "hint":"source branch is not present upstream; cannot prove it is merged into beta" ...}
```

Supporting unit tests (not the smoke by themselves):

```
$ go test ./internal/branchcleanup -count=1
ok   github.com/stickland1101/bridge/internal/branchcleanup  1.090s

$ go test ./internal/credbroker -run 'Delete|Ancestry|Merged' -count=1
ok   github.com/stickland1101/bridge/internal/credbroker     15.069s
```

Full reproduction log: `.tmp/evidence-20261221.log` in the lane checkout
(scratch, not committed).

## Constraints

- No direct push to `main`; `main` was only read.
- Clone went through the broker `insteadOf` rewrite, not an anonymous URL.
- Only the lane branch and `beta` integration were written (plus short-lived
  canary refs, each verified deleted).
- Isolation dir has the unique `0218` suffix; session scratch is under `.tmp`.
- Gate0 checked before writes; disk was far above 20G.
