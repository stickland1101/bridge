# CLEANUP-BATCH13-DONE

- lane: `fix/branch-cleanup-batch13-20261219`
- repo: bridge
- isolated clone: `/work/bridge-cleanup13-1905` (unique suffix `1905`)
- session tmp: `/tmp/.pi/agent/sessions/tmp/bc13-1905`
- marker: `CLEANUP-BATCH13-DONE`
- date: 2026-12-19
- integration target: `beta` (`main`/`beta` are never deleted)
- report branch: `origin/fix/branch-cleanup-batch13-20261219`
- final snapshot (after this report branch push): **119 heads**, sorted sha256 `c0a245318a235a34eade531ea27f8d640652231655b0c72849fa9021fc01ba5e`; PR heads **39**, sha256 `2d8e2ef1480c29cf1d35788ae787d8af0ff413daafc8e6f2655cc1ef7cd11978`
- nature: pure verification/report. No code module changed, no push to `main`/`beta`, no remote branch deleted by this lane.

## Gate0

| check | result |
|---|---|
| hostname | `325ef9a6cfd7` (12-hex; **not** used alone as sandbox proof) |
| /work/bridge checkout | PASS: `/work` exists; `/work/bridge` is a git worktree (`git rev-parse --is-inside-work-tree` -> `true`) |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (broker, not anonymous github) |
| insteadOf rewrite | PASS: `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`, `git@github.com:`; cnb same shape (credential values not printed) |
| disk | overlay 108G, Avail 106G >= 20G |
| isolation | clone path `/work/bridge-cleanup13-1905` has a unique suffix; session-specific `/tmp` subdir `/tmp/.pi/agent/sessions/tmp/bc13-1905` |

Conclusion: Gate0 PASS (`/work` exists, target verified as a git checkout at the broker remote, rewrite present, disk sufficient).

## Snapshot

- initial `git ls-remote --heads origin`: **120 heads**, sorted sha256 `e926b2ae8e48d0fe872e51b77012f4d1edbff48a47eb28d3bc11df0893ed6511`.
- final snapshot used for all counts (re-taken after this report branch push): **119 heads**, sorted sha256 `c0a245318a235a34eade531ea27f8d640652231655b0c72849fa9021fc01ba5e`.
- final tips: `main=f26695a03eacf03761b9837fa45e9dcfa36c0478`, `beta=dec6bab3f4a992090c01bb6ab310a7aa2bd53a18`.
- `main`/`beta`: **diverged**; merge-base `4740ecaadefefa96052be11f40b4fb355e3d191b` (`4740eca`), `main` 1 ahead, `beta` 19 ahead. Both are permanent protected mainlines.
- PR heads: 39 refs, sha256 `2d8e2ef1480c29cf1d35788ae787d8af0ff413daafc8e6f2655cc1ef7cd11978` (unchanged); 1 surviving branch tip matches a PR head (`fix/capability-binding-live-20261216`).
- isolated clone matches the final live snapshot **119/119**; `git rev-parse --is-shallow-repository` -> `false`; `git replace -l` empty; no grafts.
- concurrent movement during the run (not done by this lane): `beta` advanced `212e810` -> `dec6bab` when the 6609 merge-BY lane completed; that lane deleted `fix/branch-cleanup-batch12b-20261219` and `fix/merge-bridge-batch-bx-20261219`; this lane's report branch appeared. No other head changed; PR refs unchanged.
- ancestry was re-run against the final `beta` (`dec6bab`); the non-mainline proven-ancestor set stayed at 16 and no new deletable branch appeared.

## Method

1. Isolated clone from the broker-rewritten remote `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` into `/work/bridge-cleanup13-1905`; no anonymous direct `github.com` private access, no credential printed.
2. Per head: `git merge-base --is-ancestor <tip> refs/remotes/origin/beta` and separately `... refs/remotes/origin/main`. rc=0 proves ancestry; rc=1 or anything else is kept as unproven, never guessed.
3. Never deleted: `main`/`beta`; `investigate/*`; backup names; live names; PR-head tips; integration/merge branches; cleanup report evidence; the 20261219 in-flight window (including the 6609 merge-BY branch and `beta` itself).
4. A branch would be deleted only if **proven ancestor AND unprotected AND a `fix/*` branch**, cap 40, via `git push origin --delete <b>` (never force), followed by a per-branch `ls-remote` re-check. **No branch qualified**, so no delete command was issued.
5. After pushing the report branch, the snapshot was re-taken; the merge-BY movement above was observed and the final snapshot was re-classified before writing this settlement.

## Result

- **deleted by this lane: 0** (cap 40; **0 x 403**; no `push --delete` was run, therefore no deletion rc to quote).
- **report branch pushed: 1** (`fix/branch-cleanup-batch13-20261219`); final heads: **119** (120 initial - 2 concurrent merge-BY deletions + 1 report branch).
- **proven ancestor: 18** including `main`/`beta` (**16** non-mainline); all 16 are protected -> **0 deleted**.
- **unproven / kept: 101** = 90 unprotected + 11 protected.
- **protected: 29** = 2 permanent (`main`/`beta`) + 27 others.
- no push to `main` or `beta`; this lane changed no remote ref except its own report branch.

### Deleted

None by this lane. No branch was both proven ancestor and unprotected, so no `push --delete` was issued and there is no deletion rc to report.

The two branches that disappeared during the run (`fix/branch-cleanup-batch12b-20261219`, `fix/merge-bridge-batch-bx-20261219`) were deleted by the concurrent 6609 merge-BY lane, not by this lane.

### Proven ancestors (all protected)

| branch | tip12 | ancestor of | protection |
|---|---|---|---|
| `beta` | `dec6bab3f4a9` | - (mainline) | permanent-mainline |
| `fix/branch-cleanup-batch10-20261219` | `e1127cb9370d` | beta,main | cleanup-report-evidence,inflight-20261219-window |
| `fix/branch-cleanup-batch11-20261219` | `82ce85142f49` | beta,main | cleanup-report-evidence,inflight-20261219-window |
| `fix/branch-cleanup-batch7-20261219` | `272dd5a5a96a` | beta | cleanup-report-evidence,inflight-20261219-window |
| `fix/canary-789062b-bridge-20261219` | `789062b8c4ba` | beta,main | inflight-20261219-window |
| `fix/canary-b4596fc-bridge-20261219` | `b4596fcd935e` | beta,main | inflight-20261219-window |
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e09b2e` | beta,main | inflight-20261219-window |
| `fix/canary-f26695a-bridge-20261219` | `f26695a03eac` | main | inflight-20261219-window |
| `fix/disk-rootcause-20261219b` | `23c49653d89d` | beta,main | inflight-20261219-window |
| `fix/merge-bridge-batch-bp-20261219` | `201184f97fea` | beta,main | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bq-20261219` | `ea8041fcba69` | beta | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bt-20261219` | `3c1f4ef8e74e` | beta,main | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bv-20261219` | `c533cff76f0a` | beta,main | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bw-20261219` | `7f67f30a7662` | beta | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-z-20261218` | `df6c159799c3` | beta | integration-merge |
| `fix/merge-bridge-batch54-20261217` | `152abbdcbac4` | beta | integration-merge |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834256d8` | beta,main | inflight-20261219-window |
| `main` | `f26695a03eac` | - (mainline) | permanent-mainline |

### Protected (never deleted)

| branch | tip12 | protection |
|---|---|---|
| `beta` | `dec6bab3f4a9` | permanent-mainline |
| `feat/lane-queue-live-20261217` | `6bd50c2d0016` | live |
| `fix/branch-cleanup-batch10-20261219` | `e1127cb9370d` | cleanup-report-evidence,inflight-20261219-window |
| `fix/branch-cleanup-batch11-20261219` | `82ce85142f49` | cleanup-report-evidence,inflight-20261219-window |
| `fix/branch-cleanup-batch13-20261219` | `329fd257683e` | cleanup-report-evidence,inflight-20261219-window |
| `fix/branch-cleanup-batch7-20261219` | `272dd5a5a96a` | cleanup-report-evidence,inflight-20261219-window |
| `fix/canary-789062b-bridge-20261219` | `789062b8c4ba` | inflight-20261219-window |
| `fix/canary-b4596fc-bridge-20261219` | `b4596fcd935e` | inflight-20261219-window |
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e09b2e` | inflight-20261219-window |
| `fix/canary-f26695a-bridge-20261219` | `f26695a03eac` | inflight-20261219-window |
| `fix/capability-binding-live-20261216` | `eba7d64ec776` | live,pr-head |
| `fix/cred-derive-live-debug-20261215` | `bb78d9a78ec9` | live |
| `fix/disk-rootcause-20261219b` | `23c49653d89d` | inflight-20261219-window |
| `fix/merge-bridge-batch-bp-20261219` | `201184f97fea` | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bq-20261219` | `ea8041fcba69` | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bt-20261219` | `3c1f4ef8e74e` | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bv-20261219` | `c533cff76f0a` | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-bw-20261219` | `7f67f30a7662` | integration-merge,inflight-20261219-window |
| `fix/merge-bridge-batch-z-20261218` | `df6c159799c3` | integration-merge |
| `fix/merge-bridge-batch54-20261217` | `152abbdcbac4` | integration-merge |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834256d8` | inflight-20261219-window |
| `fix/session-backups-retention-20261217` | `19eb31c1d9d8` | backup |
| `investigate/bridge-beta-ready-9cb3104-20261215` | `4f7abbb68756` | investigate |
| `investigate/bridge-beta-ready-dba1e135-20261215` | `969491bf1dee` | investigate |
| `investigate/bridge-control-image-49b66bb-20261215` | `402d1ff5dd97` | investigate |
| `investigate/bridge-deploy-ready-2f7a154-20261215` | `1794a73717e5` | investigate |
| `investigate/bridge-deploy-ready-49b66bb-20261215` | `b90b46ba53e0` | investigate |
| `investigate/bridge-image-ready-49b66bb-20261215` | `a7d82ec42c69` | investigate |
| `main` | `f26695a03eac` | permanent-mainline |

### Unproven kept (90 unprotected; not deleted on a guess)

```text
feat/deploy-chain-gpt62sol-20261216
feat/deploy-manifest-order-20261217
feat/deploy-version-handshake-20261217
feat/infra-perf-gpt62sol-20261216
feat/second-deploy-gpt62sol-20261216
feat/unicom-win-probe-20261217
fix/acp-sync-limit-20261217
fix/audit-true-verify-20261218
fix/backtest-check-gate-post-20261216
fix/backtest-env-separation-v2-20261216
fix/backtest-env-separation-v3-20261216
fix/bridge-beta-promote-preflight-20261218
fix/bridge-beta-promote-preflight2-20261218
fix/bridge-beta-promote-rehearsal-20261218
fix/bridge-lane-queue-internal-20261216
fix/broker-entry-investigate-widen-v2-20261216
fix/broker-ref-policy-sync-20261216
fix/canary-merge-4c29f40-20261217
fix/canary-pool-20261218-1600
fix/capmint-placement-v2-20261217
fix/check-user-feedback-clean-20261215
fix/checkout-tmp-gate-v3-20261217
fix/cooldown-reprobe-deadlock-20261218
fix/cred-beta-push-retest-20261216
fix/cred-beta-push-retest-probe-20261218
fix/cred-beta-push-retest2-20261216
fix/cred-broker-secret-import-20261214
fix/cred-canary-v11-20261215
fix/cred-delete-stale-comments-20261218
fix/cred-delete-stale-comments-rebase-20261218
fix/cred-delete-stale-comments-rebase3-20261218
fix/cred-deploy-retest-20261217
fix/cred-install-rewrite-20261218-rebased-beta
fix/cred-lease-exact-repo-v2-20261216
fix/cred-multirepo-v2-20261217
fix/cred-relay-rebase-beta-20261218
fix/cred-resign-refresh-e2e-20261218
fix/dash-envelope-missing-pool-20261218
fix/dash-execqueue-readonly-20261217
fix/dash-firstbuild-backtest-20261216
fix/dash-overview-backtest-harness-20261216
fix/dash-provider-envelope-pool-20261218
fix/dash-session-count-20261216
fix/dash-session-count-recheck-20261218
fix/deploy-acpbin-sync-20261217
fix/disk-memory-governance-20261216
fix/dispatch-capability-repo-binding-20261218
fix/double-heartbeat-20261216
fix/double-heartbeat-v2-20261216
fix/double-heartbeat-v4-20261216
fix/double-heartbeat-v5-20261216
fix/empty-workspace-regress-20261218
fix/emptyws-writecheck-20261218
fix/keeper-inbox-wake-integration-v2-20261216
fix/lane-hibernate-wake-20261216
fix/lane-hibernate-wake-v2-20261216
fix/lane-hibernate-wake-v3-20261216
fix/lane-hibernate-wake-v4-20261216
fix/lane-notify-done-gate-20261216
fix/lane-notify-migration-verify-20261216
fix/lane-notify-migration-verify-v2-20261216
fix/lane-queue-depends-on-20261216
fix/laneq-auto-settle-20261219
fix/laneq-dispatch-sink-20261219
fix/laneq-inflight-ledger-20261219
fix/lanequeue-mvp-backtest-20261216
fix/mcp-relay-conn-limit-20261217
fix/mcp-tunnel-failopen-20261215
fix/migrate-cred-coords-20261217
fix/migration-exhausted-cooldown-20261216
fix/path-selfcheck-g-20261218
fix/pi-acp-dist-sync-20261218
fix/pool-recovery-probe-20261215-1355
fix/quarantine-pr-preflight-20261218
fix/relay-backends-hotreload-20261216
fix/relay-closefin-retest-20261218
fix/relay-detach-backend-stream-20261219
fix/relay-entrypoint-perm-test-20261218
fix/relay-entrypoint-perm-test-20261218-rebased-beta
fix/relay-lease-register-reject-verify-20261218
fix/relay-stream-drop-20261218b
fix/retention-delete-to-main-20261219
fix/stale-investigate-comments-20261218
fix/transcript-archive-disk-20261219
fix/windows-exe-self-uninstall-20261216
fix/windows-exe-self-uninstall-v2-20261216
fix/windows-exe-vet-20261217
fix/zombie-close-verify-20261218
fix/zombie-session-audit-20261218
fix/zombie-session-close-20261218b
```

The 11 protected unproven heads are in the protected table above. Full per-head data: `reports/branch-cleanup-batch13-20261219.tsv`.

## New issues / observations

1. Concurrent movement: the 6609 merge-BY lane completed during this run and advanced `beta` to `dec6bab`, deleting `fix/branch-cleanup-batch12b-20261219` and `fix/merge-bridge-batch-bx-20261219`. This lane did not touch those refs; the final snapshot above reflects the new state.
2. `main` and `beta` are diverged: merge-base `4740eca`, `main` 1 ahead, `beta` 19 ahead. Both are protected; this lane did nothing about it.
3. No blocking issue; `lane_notify blocked` is not needed.

## Smoke

Pure report / verification: **no code module was changed**, so there is no startup/path/interface code smoke. No remote branch qualified for deletion, so the remote deletion path was not invoked and there is no rc to quote; **0 x 403**. Only read-only git plumbing was run (`ls-remote`, `clone`, `fetch`, `rev-list`, `merge-base --is-ancestor`, `for-each-ref`). No unit/build result is claimed as smoke.

## Settlement

已结算待合 (settled, pending merge): this report and its marker are pushed on `fix/branch-cleanup-batch13-20261219`; this lane did not merge it into `beta` and does not claim completion beyond the marker.
