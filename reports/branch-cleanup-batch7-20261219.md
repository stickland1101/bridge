# BRANCH-CLEANUP-BATCH7-DONE

- lane: `fix/branch-cleanup-batch7-20261219`
- repo: bridge
- isolated clone: `/work/bridge-clean7-1219-053212` (unique suffix `1219-053212`)
- session tmp: `/tmp/branch-cleanup-batch7-1219-053212`
- marker: `BRANCH-CLEANUP-BATCH7-DONE`
- date: 2026-12-19
- integration target: `beta` (`main`/`beta` are never deleted)
- report branch: `origin/fix/branch-cleanup-batch7-20261219`

## Gate0

| check | result |
|---|---|
| hostname | `2b0a50d903aa` (12-hex; **not** used alone as sandbox proof; not `hcss-ecs-47d5`) |
| /work/<repo> checkout | PASS: `/work/bridge` is a git worktree (`git rev-parse --is-inside-work-tree` -> `true`), remote is the broker URL |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| insteadOf rewrite | PASS (global): `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`, `git@github.com:`; cnb same shape |
| credential helper | `!cred-git-helper` (broker capability; no anonymous private clone) |
| disk | overlay 108G, Avail 107G >= 20G |
| isolation | clone dir has a unique suffix; session-specific `/tmp` subdir |

Conclusion: Gate0 PASS (has `/work`, target is a git checkout at the broker remote, rewrite present, disk sufficient).

## Snapshot

- first `git ls-remote --heads origin`: 109 heads.
- final snapshot before this report: **109 heads** at `2026-12-19T05:42:20Z` (sorted `ls-remote` output sha256 `bcdce35790fb...`).
- `main=ea5115e09b2ee8792a777b5d189e8d25200c766b`
- `beta=b81e69d6c38cf38ce187c5fbec00e981e6e879f1`
- PR heads: `git ls-remote origin 'refs/pull/*/head'` = 36 refs; 1 surviving branch tip matches a PR head.

Concurrent movement during the run (not touched by this lane): `beta` advanced `0bafc64` -> `b81e69d`; 3 heads disappeared (`fix/merge-bridge-batch-bm-20261219`, `fix/merge-bridge-batch-bn-20261219`, `fix/branch-cleanup-batch6-20261219`); 3 appeared (`fix/dash-reconcile-bypool-20261219`, `fix/windows-native-lane-20261219`, `fix/merge-bridge-batch-bo-20261219`). The final snapshot above is the basis for all counts.

## Method

1. Isolated clone from the broker URL: `git clone --filter=tree:0 --no-checkout --no-tags --single-branch --branch main <broker-url> /work/bridge-clean7-1219-053212`.
2. `beta` and every remaining head were fetched with an **explicit refspec, one branch per fetch, `--filter=tree:0`** (`git fetch --filter=tree:0 origin refs/heads/<b>:refs/remotes/origin/<b>`). No wildcard fetch, no `--no-filter`, no `--unshallow`, no `--find-object`, no bulk blob comparison.
3. Ancestry: tip must exist locally, then `git merge-base --is-ancestor <tip> origin/main` and `... origin/beta`; rc=0 proves merged. rc=1 (or any other rc) => kept, never guessed.
4. Protected and never deleted: `main`/`beta`, `backup*`/`*-backup*`, `live*`/`*-live-*`, the 20261219 in-flight window, PR head SHAs (`refs/pull/*/head`), report/audit/cleanup evidence (`fix/branch-*`), and branches checked out in `/work` worktrees.
5. Deletion would go through `git push origin --delete <b>` (never force), cap 60, then a per-branch `ls-remote` re-check. No branch met `proven AND unprotected`, so no delete was issued.

## Result

- **deleted: 0** (cap 60; 0 x 403; no `push --delete` was run)
- final heads: **109** (no ref was removed by this lane); the report-branch push adds 1 -> 110 after push
- **proven: 1** -> `fix/canary-ea5115e-bridge-20261219` (tip == `main`), protected as 20261219 in-flight
- **unproven / kept: 106**
- protected among non-main/beta: 15 (11 in-flight-20261219, 3 live, 1 backup; 1 of the live ones is also a PR head)
- no push to `main` or `beta`; `main=ea5115e`, `beta=b81e69d` unchanged by this lane

### Deleted

None.

### Left proven ancestors (protected, not deleted)

| branch | tip | reason |
|---|---|---|
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e09b2e` | tip == `main`; 20261219 in-flight; deleting would be a no-op/risky |

### Unproven kept (106)

Each has >=1 commit not in `main`/`beta` (tip is not an ancestor of either). Listed, not deleted.

```text
branch                                                       tip12        tip_date   ahead/behind beta
feat/deploy-chain-gpt62sol-20261216                          1858e234e47d 2026-12-16 3/563
feat/deploy-manifest-order-20261217                          55637e9b7b2f 2026-12-17 2/508
feat/deploy-version-handshake-20261217                       f0ed77c849a3 2026-12-17 3/508
feat/infra-perf-gpt62sol-20261216                            670bbd9ba0f1 2026-12-16 1/574
feat/lane-queue-live-20261217                                6bd50c2d0016 2026-12-17 2/521
feat/second-deploy-gpt62sol-20261216                         88911d249419 2026-12-16 3/563
feat/unicom-win-probe-20261217                               3793c114b8a9 2026-12-17 1/521
fix/acp-sync-limit-20261217                                  94cdcfb96b3c 2026-12-17 1/532
fix/audit-true-verify-20261218                               d35e67a62d90 2026-12-18 2/389
fix/backtest-check-gate-post-20261216                        b3b9a229f05b 2026-12-16 1/738
fix/backtest-env-separation-v2-20261216                      3a79ee61ed3c 2026-12-16 1/738
fix/backtest-env-separation-v3-20261216                      62741b82f929 2026-12-16 1/731
fix/bridge-beta-promote-preflight-20261218                   292d7a5f4002 2026-12-18 1/287
fix/bridge-beta-promote-preflight2-20261218                  69cdf68d6c51 2026-12-18 2/287
fix/bridge-beta-promote-rehearsal-20261218                   3f68e18fc173 2026-12-18 1/238
fix/bridge-lane-queue-internal-20261216                      0cbf0ab38448 2026-12-15 1/854
fix/broker-entry-investigate-widen-v2-20261216               f69df4708f53 2026-12-16 1/731
fix/broker-ref-policy-sync-20261216                          e71d3b73f47b 2026-12-16 1/632
fix/canary-merge-4c29f40-20261217                            4523e6a40096 2026-12-17 5/508
fix/canary-pool-20261218-1600                                75bb9f54cf3c 2026-12-18 1/500
fix/capability-binding-live-20261216                         eba7d64ec776 2026-12-16 1/669
fix/capmint-placement-v2-20261217                            04af980c5ac5 2026-12-17 12/546
fix/check-user-feedback-clean-20261215                       2bfbd2dc46fa 2026-12-15 1/891
fix/checkout-tmp-gate-v3-20261217                            c0e3fa65fc88 2026-12-17 1/532
fix/cooldown-reprobe-deadlock-20261218                       d92ede169a69 2026-12-18 1/497
fix/cred-beta-push-retest-20261216                           ed46bc702b87 2026-12-15 4/811
fix/cred-beta-push-retest-probe-20261218                     a24d8279e921 2026-12-17 1/553
fix/cred-beta-push-retest2-20261216                          1ef71721f297 2026-12-16 2/801
fix/cred-broker-secret-import-20261214                       a04f61b8bf92 2026-12-14 1/992
fix/cred-canary-v11-20261215                                 25b5c86e11ce 2026-12-15 1/1898
fix/cred-delete-stale-comments-20261218                      e8057ccfc86f 2026-12-18 1/502
fix/cred-delete-stale-comments-rebase-20261218               4cacd036f5a3 2026-12-18 1/297
fix/cred-delete-stale-comments-rebase3-20261218              f325944ab461 2026-12-18 1/258
fix/cred-deploy-retest-20261217                              0cd704050381 2026-12-17 1/532
fix/cred-derive-live-debug-20261215                          bb78d9a78ec9 2026-12-15 1/938
fix/cred-install-rewrite-20261218-rebased-beta               63ce06c1d0ad 2026-12-18 4/333
fix/cred-lease-exact-repo-v2-20261216                        e7b2bf107a1d 2026-12-16 3/794
fix/cred-multirepo-v2-20261217                               887013088eab 2026-12-17 1/534
fix/cred-relay-rebase-beta-20261218                          e69675f65849 2026-12-18 6/333
fix/cred-resign-refresh-e2e-20261218                         4dd6028e19c1 2026-12-17 2/508
fix/dash-envelope-missing-pool-20261218                      7429fd45d7f4 2026-12-18 1/297
fix/dash-execqueue-readonly-20261217                         4da7f24d5168 2026-12-17 2/556
fix/dash-firstbuild-backtest-20261216                        6e308e806a48 2026-12-16 3/794
fix/dash-overview-backtest-harness-20261216                  1c78c0e13666 2026-12-16 2/632
fix/dash-provider-envelope-pool-20261218                     aaa79b797619 2026-12-18 1/500
fix/dash-reconcile-bypool-20261219                           372bb45ead7c 2026-12-19 1/8
fix/dash-session-count-20261216                              9b02b369080e 2026-12-15 3/843
fix/dash-session-count-recheck-20261218                      2de57dcbe929 2026-12-18 1/243
fix/deploy-acpbin-sync-20261217                              2547eb6003f4 2026-12-17 1/532
fix/disk-memory-governance-20261216                          04be93433b27 2026-12-15 1/850
fix/disk-retention-verify-20261219                           d81b2dcbd54f 2026-12-19 7/18
fix/dispatch-capability-repo-binding-20261218                228772b51dfd 2026-12-18 2/500
fix/double-heartbeat-20261216                                227ee6a52cb4 2026-12-16 1/711
fix/double-heartbeat-v2-20261216                             f05e7d36d110 2026-12-16 4/643
fix/double-heartbeat-v4-20261216                             984a87cdc9a8 2026-12-16 2/623
fix/double-heartbeat-v5-20261216                             99d3877fe61b 2026-12-16 4/568
fix/empty-workspace-regress-20261218                         c6152b97365e 2026-12-17 2/441
fix/emptyws-writecheck-20261218                              a0376d27ee3f 2026-12-17 1/442
fix/keeper-inbox-wake-integration-v2-20261216                ddb06e3ec375 2026-12-16 4/632
fix/lane-hibernate-wake-20261216                             ef9253434603 2026-12-16 1/711
fix/lane-hibernate-wake-v2-20261216                          c34df563591d 2026-12-16 2/643
fix/lane-hibernate-wake-v3-20261216                          6be4569ed71a 2026-12-16 4/618
fix/lane-hibernate-wake-v4-20261216                          9865c971e541 2026-12-16 5/568
fix/lane-notify-done-gate-20261216                           4c367cadc84c 2026-12-16 2/632
fix/lane-notify-migration-verify-20261216                    20ebd0621eae 2026-12-15 2/811
fix/lane-notify-migration-verify-v2-20261216                 149e8b4df1a2 2026-12-16 2/794
fix/lane-queue-depends-on-20261216                           8062c1b0d93c 2026-12-16 2/711
fix/laneq-auto-settle-20261219                               cf9fd87f927a 2026-12-18 4/483
fix/laneq-dispatch-sink-20261219                             58bfdbfb6c57 2026-12-18 2/483
fix/laneq-inflight-ledger-20261219                           9aadab954c47 2026-12-18 2/483
fix/lanequeue-mvp-backtest-20261216                          34569fbaf097 2026-12-16 4/794
fix/mcp-relay-conn-limit-20261217                            5756a4cc1780 2026-12-17 1/556
fix/mcp-tunnel-failopen-20261215                             561f174911ea 2026-12-15 1/932
fix/merge-bridge-batch-bo-20261219                           5cbb4310697f 2026-12-19 1/0
fix/merge-bridge-batch-z-20261218                            df6c159799c3 2026-12-18 1/316
fix/merge-bridge-batch54-20261217                            152abbdcbac4 2026-12-16 1/553
fix/migrate-cred-coords-20261217                             f20504194f6e 2026-12-17 1/532
fix/migration-exhausted-cooldown-20261216                    cdb6e6a74377 2026-12-16 1/597
fix/path-selfcheck-g-20261218                                9db12e98a097 2026-12-18 1/506
fix/pi-acp-dist-sync-20261218                                6c18f47b38b2 2026-12-18 1/500
fix/pool-recovery-probe-20261215-1355                        d47babf1e5c7 2026-12-15 1/934
fix/quarantine-pr-preflight-20261218                         e2739dafed7a 2026-12-18 2/491
fix/relay-backends-hotreload-20261216                        8b25d2fefe7b 2026-12-16 1/574
fix/relay-closefin-retest-20261218                           03e48dad1597 2026-12-18 1/496
fix/relay-detach-backend-stream-20261219                     28865652552a 2026-12-18 1/205
fix/relay-entrypoint-perm-test-20261218                      1849a41c79ef 2026-12-18 1/502
fix/relay-entrypoint-perm-test-20261218-rebased-beta         5287380ac7f8 2026-12-18 3/333
fix/relay-lease-register-reject-verify-20261218              21669141ece9 2026-12-18 1/426
fix/relay-stream-drop-20261218b                              e3ddf6686396 2026-12-18 1/243
fix/retention-delete-to-main-20261219                        97ad6c843714 2026-12-18 4/483
fix/session-backups-retention-20261217                       19eb31c1d9d8 2026-12-17 1/508
fix/stale-investigate-comments-20261218                      37a57b8bcaad 2026-12-17 1/508
fix/transcript-archive-disk-20261219                         bf9845ca35ae 2026-12-18 2/483
fix/windows-exe-self-uninstall-20261216                      8acda9fbbb26 2026-12-16 1/801
fix/windows-exe-self-uninstall-v2-20261216                   d1979e080292 2026-12-16 2/794
fix/windows-exe-vet-20261217                                 2a28dec134cf 2026-12-17 1/508
fix/windows-native-lane-20261219                             3ac0fc3860dd 2026-12-19 1/8
fix/zombie-close-verify-20261218                             289d7be19433 2026-12-18 1/486
fix/zombie-session-audit-20261218                            4d86ff5a10fc 2026-12-18 2/500
fix/zombie-session-close-20261218b                           d56395c60905 2026-12-18 4/496
investigate/bridge-beta-ready-9cb3104-20261215               4f7abbb68756 2026-12-15 1/936
investigate/bridge-beta-ready-dba1e135-20261215              969491bf1dee 2026-12-15 1/934
investigate/bridge-control-image-49b66bb-20261215            402d1ff5dd97 2026-12-15 1/938
investigate/bridge-deploy-ready-2f7a154-20261215             1794a73717e5 2026-12-15 1/944
investigate/bridge-deploy-ready-49b66bb-20261215             b90b46ba53e0 2026-12-15 2/938
investigate/bridge-image-ready-49b66bb-20261215              a7d82ec42c69 2026-12-15 1/938
```

## Smoke

- Pure branch-cleanup/report change: **no code changed, no module smoke**.
- Real read-only checks that were run:
```text
$ git ls-remote --heads origin | wc -l
109
$ git ls-remote origin refs/heads/main refs/heads/beta
b81e69d6c38c...  refs/heads/beta
ea5115e09b2e...  refs/heads/main
$ git merge-base --is-ancestor ea5115e09b2e origin/main; echo rc=$?
rc=0
$ git merge-base --is-ancestor 5cbb4310697f origin/beta; echo rc=$?
rc=1
# all 107 non-main/beta heads: rc=0: 1 | rc=1: 106 | rc>1: 0
```
- Deletion path: not exercised (0 deletions), so there is no `push --delete` smoke result and no 403 list.
- Post-push `ls-remote` re-check of this report branch is recorded in `lane_notify done`.

## New issues

- Concurrent lane activity during the run (`beta` advanced; 3 heads removed; 3 added). This lane did not touch them.
- `/work/bridge` is a depth-1 shallow single-branch checkout (`git rev-parse --is-shallow-repository` -> `true`), so branch ancestry cannot be proven from its local objects; this lane used the isolated `tree:0` clone with explicit single-branch fetches instead. Not blocking.
- No blocking issue.

## Attachment

- `reports/branch-cleanup-batch7-20261219.tsv`: all 107 non-main/beta heads with tip, ancestry flags, tip date, ahead/behind beta, protection.
