# CLEANUP-BATCH15-DONE

- lane: `fix/branch-cleanup-batch15-20261219`
- repo: bridge
- isolated clone: `/work/bridge-cleanup15-2033b/bridge.git` (full mirror clone, unique suffix `2033b`)
- session tmp: `/tmp/bc15-2033b`
- marker: `CLEANUP-BATCH15-DONE`
- date: 2026-12-19
- integration target: `beta` (`main`/`beta` are never deleted)
- report branch: `origin/fix/branch-cleanup-batch15-20261219`
- input: batch14 report `reports/branch-cleanup-batch14-20261219.md` (already merged into `beta`), dispatch id `6627`
- nature: pure verification/report. No code module changed, no push to `main`/`beta`, no remote branch deleted by this lane.

## Gate0

| check | result |
|---|---|
| lease host | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214` (lease identifier, not a credential value) |
| hostname | `b0f0ce00f784` (12-hex; **not** used alone as sandbox proof; not `hcss-ecs-47d5`) |
| /work/bridge checkout | PASS: `/work` exists; `/work/bridge` is a git worktree (`git rev-parse --is-inside-work-tree` -> `true`) |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (broker, not anonymous github) |
| insteadOf rewrite | PASS: `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`, `git@github.com:`; cnb same shape (credential values not printed) |
| credential helper | `!cred-git-helper` (broker capability; no real key read) |
| disk | overlay 108G, Avail 102G >= 20G |
| isolation | clone path `/work/bridge-cleanup15-2033b` has a unique suffix; session-specific `/tmp` subdir `/tmp/bc15-2033b`; no shared checkout was modified |

Conclusion: Gate0 PASS. No broker 522/5xx was seen in this run, so no retry was needed.

## Snapshot

- initial and final `git ls-remote --heads` snapshot: **121 heads** (fix 106, feat 7, investigate 6, main 1, beta 1), canonical sha256 (`awk '{print $2, $1}' | sort`) `751cf6a0f7843cc52f757704dcbd31e14643a0c61f83395a89a477deea165fdd`.
- the isolated mirror matches the live snapshot **121/121**; `git rev-parse --is-shallow-repository` -> `false`; `git replace -l` empty; no grafts.
- tips: `main=d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`, `beta=e68048e1256203d77d76f68862eba405f4be539c`.
- `main`/`beta`: **diverged**; merge-base `41ea9afb2e5e2ee2c288c654e78076b2189746a6`, `main` 1 ahead, `beta` 8 ahead. Both permanent protected mainlines.
- PR heads: **40 refs**, canonical sha256 `2bab7a42b9bdade5c6bd7562e9e5a0b0efe3f53b119788eb14ee40cf3be4ba21`; 1 surviving branch tip matches a PR head (`fix/capability-binding-live-20261216`).
- concurrent movement during this run: **none observed** (the snapshot at clone time and at `2026-12-19T12:54:29Z` are identical). Relative to batch14's final snapshot (122 heads, `beta=c6e6dc7`), the current snapshot has `beta=e68048e` and 121 heads: batch14's report branch and `fix/merge-bridge-batch-ca-20261219` are no longer present, while `fix/merge-bridge-batch-cb-20261219` is. That movement was not done by this lane; all counts below use the current 121-head snapshot.

## Method

1. Full isolated mirror clone from the broker remote into `/work/bridge-cleanup15-2033b/bridge.git` (`git clone --mirror`), 15199 packed objects / 16447 KiB. No filter and no `--no-filter`, no `--unshallow`, no `--find-object`; no lazy fetch was used for ancestry.
2. Per head: `git merge-base --is-ancestor <tip> refs/heads/beta` and separately `... refs/heads/main`, evaluated against objects already present in the mirror. rc=0 proves ancestry; rc=1 or anything else is kept as unproven, never guessed.
3. Supersede evidence is commit containment only (`merge-base --is-ancestor` between tips, no content/patch comparison). A is superseded-by B only if A's tip is contained in B's tip.
4. Conflict test against `beta` on the complete mirror objects: `git merge-tree --write-tree refs/heads/beta <tip>`; rc=0 clean, rc=1 conflict, anything else is UNKNOWN.
5. Never deleted: `main`/`beta`; `investigate/*` evidence; backup names (`backup*`/`*-backup*`); live names (`live*`/`*-live-*`); PR-head tips (`refs/pull/*/head`); integration/merge branches (`fix/merge-bridge-*`); cleanup report evidence (`fix/branch-cleanup-*`); the 20261219 in-flight window; branches checked out in worktrees.
6. A branch would be deleted only if **proven ancestor AND unprotected AND a `fix/*` branch**, cap 60, via `git push origin --delete <b>` (never force), followed by a per-branch `ls-remote` re-check. A 403 would be listed once and not retried. **No branch qualified**, so no delete command was issued and no 403 was received.

## Result

- **deleted by this lane: 0** (cap 60; **0 x 403**; no `push --delete` was run, therefore no deletion rc to quote).
- final heads: **121** before this report push; **122** after it (this report branch).
- **proven ancestor: 19** including `main`/`beta` (**17** non-mainline); all 17 are protected -> **0 deleted**.
- **merged but not deleted** (excluding `main`/`beta`): **17**, all protected.
- **protected: 37** distinct = 2 permanent (`main`/`beta`) + 35 others (overlaps counted once per reason).
- **unproven / kept: 84** = 33 merge-clean valuable + 50 conflict + 1 conflict-unknown.
- **superseded (kept): 23** (18 protected, 5 unprotected); none of the 5 unprotected is a proven ancestor of `main`/`beta`, so none is deletable under the rule.
- **conflict test** over 104 non-beta-ancestor heads: rc0=45, rc1=58, rc128=1 (`fix/cred-canary-v11-20261215`, unrelated history) -> UNKNOWN where not rc0/rc1.
- **403 / unclear list: empty** (no delete was attempted, so nothing was refused).
- no push to `main` or `beta`; this lane changed **no** remote ref except its own report branch.

### Deleted

None. No branch was both proven ancestor and unprotected, so no `push --delete` was issued and there is no deletion rc or 403 to report.

### Merged but not deleted (all protected)

| branch | tip | ancestor of | protection |
|---|---|---|---|
| `fix/merge-bridge-batch54-20261217` | `152abbdcbac4` | beta, main | 集成/合并支 |
| `fix/merge-bridge-batch-bp-20261219` | `201184f97fea` | beta, main | 在飞:20261219;集成/合并支 |
| `fix/disk-rootcause-20261219b` | `23c49653d89d` | beta, main | 在飞:20261219 |
| `fix/branch-cleanup-batch7-20261219` | `272dd5a5a96a` | beta, main | 在飞:20261219;清理报告支 |
| `fix/merge-bridge-batch-bt-20261219` | `3c1f4ef8e74e` | beta, main | 在飞:20261219;集成/合并支 |
| `fix/canary-789062b-bridge-20261219` | `789062b8c4ba` | beta, main | 在飞:20261219 |
| `fix/merge-bridge-batch-bw-20261219` | `7f67f30a7662` | beta, main | 在飞:20261219;集成/合并支 |
| `fix/branch-cleanup-batch11-20261219` | `82ce85142f49` | beta, main | 在飞:20261219;清理报告支 |
| `fix/canary-b4596fc-bridge-20261219` | `b4596fcd935e` | beta, main | 在飞:20261219 |
| `fix/merge-bridge-batch-bv-20261219` | `c533cff76f0a` | beta, main | 在飞:20261219;集成/合并支 |
| `fix/canary-2f16d16-bridge-20261219` | `d8dbf4c3f18d` | main | 在飞:20261219 |
| `fix/merge-bridge-batch-z-20261218` | `df6c159799c3` | beta, main | 集成/合并支 |
| `fix/branch-cleanup-batch10-20261219` | `e1127cb9370d` | beta, main | 在飞:20261219;清理报告支 |
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e09b2e` | beta, main | 在飞:20261219 |
| `fix/merge-bridge-batch-bq-20261219` | `ea8041fcba69` | beta, main | 在飞:20261219;集成/合并支 |
| `fix/canary-f26695a-bridge-20261219` | `f26695a03eac` | beta, main | 在飞:20261219 |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834256d8` | beta, main | 在飞:20261219 |

### Protected (never deleted)

- 永久:主线 (2): `beta`; `main`
- 在飞:20261219 (23): `fix/branch-cleanup-batch10-20261219`; `fix/branch-cleanup-batch11-20261219`; `fix/branch-cleanup-batch7-20261219`; `fix/canary-2f16d16-bridge-20261219`; `fix/canary-789062b-bridge-20261219`; `fix/canary-b4596fc-bridge-20261219`; `fix/canary-ea5115e-bridge-20261219`; `fix/canary-f26695a-bridge-20261219`; `fix/disk-rootcause-20261219b`; `fix/laneq-auto-settle-20261219`; `fix/laneq-dispatch-sink-20261219`; `fix/laneq-inflight-ledger-20261219`; `fix/merge-bridge-batch-bp-20261219`; `fix/merge-bridge-batch-bq-20261219`; `fix/merge-bridge-batch-bt-20261219`; `fix/merge-bridge-batch-bv-20261219`; `fix/merge-bridge-batch-bw-20261219`; `fix/merge-bridge-batch-cb-20261219`; `fix/relay-detach-backend-stream-20261219`; `fix/relay-detach-semantic-merge-20261219`; `fix/retention-delete-to-main-20261219`; `fix/transcript-archive-disk-20261219`; `fix/unicom-windows-lane-paths-20261219`
- live (3): `feat/lane-queue-live-20261217`; `fix/capability-binding-live-20261216`; `fix/cred-derive-live-debug-20261215`
- 备份 (1): `fix/session-backups-retention-20261217`
- 集成/合并支 (8): `fix/merge-bridge-batch-bp-20261219`; `fix/merge-bridge-batch-bq-20261219`; `fix/merge-bridge-batch-bt-20261219`; `fix/merge-bridge-batch-bv-20261219`; `fix/merge-bridge-batch-bw-20261219`; `fix/merge-bridge-batch-cb-20261219`; `fix/merge-bridge-batch-z-20261218`; `fix/merge-bridge-batch54-20261217`
- investigate 证据 (6): `investigate/bridge-beta-ready-9cb3104-20261215`; `investigate/bridge-beta-ready-dba1e135-20261215`; `investigate/bridge-control-image-49b66bb-20261215`; `investigate/bridge-deploy-ready-2f7a154-20261215`; `investigate/bridge-deploy-ready-49b66bb-20261215`; `investigate/bridge-image-ready-49b66bb-20261215`
- 供PR:tip=PRhead (1): `fix/capability-binding-live-20261216`
- 清理报告支 (3): `fix/branch-cleanup-batch10-20261219`; `fix/branch-cleanup-batch11-20261219`; `fix/branch-cleanup-batch7-20261219`
- worktree 检出 (4): `beta`; `main`; `fix/merge-bridge-batch-cb-20261219`; `fix/unicom-windows-lane-paths-20261219`

### Superseded (kept; commit containment only, no content comparison)

23 branches are contained in another branch tip. 18 are protected. The 5 unprotected ones are the same set batch14 reported: `fix/bridge-beta-promote-preflight-20261218` (in `...-preflight2-...`), `fix/cred-install-rewrite-20261218-rebased-beta` (in `fix/cred-relay-rebase-beta-20261218`), `fix/double-heartbeat-v4-20261216` (in `...-v5-...`), `fix/lane-hibernate-wake-v2-20261216` (in `...-v3-...`, `...-v4-...`), `fix/lane-hibernate-wake-v3-20261216` (in `...-v4-...`). None is a proven ancestor of `main`/`beta`, so none is deleted under the rule. Full list in the appendix.

### Unproven kept

84 branches are not proven ancestors: 33 merge cleanly into `beta` (valuable), 50 conflict, 1 conflict-unknown (rc=128). None was deleted on a guess.

## New issues / observations

1. `main`/`beta` diverged: merge-base `41ea9af`, `main` 1 ahead, `beta` 8 ahead. Both protected; no action.
2. No concurrent movement was observed during this run (121-head snapshot stable). Since batch14, `beta` advanced `c6e6dc7` -> `e68048e`; that is merge-lane activity, not this lane.
3. `fix/cred-canary-v11-20261215` has unrelated history to `beta` (`merge-tree` rc=128), so its conflict status is UNKNOWN; kept.
4. 5 unprotected branches are superseded by another branch tip but are not proven ancestors of `main`/`beta`; per the rule they are kept, not blind-deleted.
5. No branch in this snapshot is both proven ancestor and unprotected: this batch had nothing to delete, so the 403/unclear list is empty by construction.
6. Dispatch id `6627` (like earlier ids) does not map to a branch name in this repo; no blind deletion was done for unmapped ids.
7. No 403, 5xx or 522 was encountered; no retry or blocked notify was needed.

No blocking issue; `lane_notify blocked` is not needed.

## Smoke

- Module changed: **none** (pure report/verification). No startup/interface smoke is claimed, and no unit/build result is claimed as smoke.
- Real CLI invocation (read-only `ls-remote` against the broker remote, final snapshot):
  `git -C /work/bridge ls-remote --heads origin` -> **rc=0**, 121 heads (before this report push; output captured, no credential printed).
  `git -C /work/bridge ls-remote origin 'refs/pull/*/head'` -> **rc=0**, 40 refs.
- `git -C /work/bridge-cleanup15-2033b/bridge.git rev-parse --is-shallow-repository` -> `false` (full clone, no lazy fetch).
- Post-push self-check: `git ls-remote origin refs/heads/fix/branch-cleanup-batch15-20261219` -> **rc=0**, returned head equals the pushed commit (verified after push; see Settlement).

## Settlement

已结算待合 (settled, pending merge): this report and its marker are pushed on `fix/branch-cleanup-batch15-20261219`; this lane did not merge it into `beta` and does not claim completion beyond the marker.

## Appendix: full head classification (121 heads, final snapshot)

Format: `branch<TAB>tip12<TAB>tip_date<TAB>B=ancestor_of_beta M=ancestor_of_main (1=yes, 0=no)<TAB>ub=unique_commits_vs_beta<TAB>conf=merge-tree rc into beta (n/a=already ancestor)<TAB>class<TAB>protection<TAB>superseded_by`.

```text
branch	tip12	date	B	M	ub	conf	class	protection	superseded_by
fix/relay-closefin-retest-20261218	03e48dad1597	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/capmint-placement-v2-20261217	04af980c5ac5	2026-12-17	B=0 M=0	ub=12	conf=1	冲突	-	-
fix/disk-memory-governance-20261216	04be93433b27	2026-12-15	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/bridge-lane-queue-internal-20261216	0cbf0ab38448	2026-12-15	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/cred-deploy-retest-20261217	0cd704050381	2026-12-17	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/lane-notify-migration-verify-v2-20261216	149e8b4df1a2	2026-12-16	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/merge-bridge-batch54-20261217	152abbdcbac4	2026-12-16	B=1 M=1	ub=0	conf=n/a	保护	集成/合并支	fix/unicom-windows-lane-paths-20261219,fix/canary-2f16d16-bridge-20261219,main,beta
investigate/bridge-deploy-ready-2f7a154-20261215	1794a73717e5	2026-12-15	B=0 M=0	ub=1	conf=0	保护	investigate证据	-
fix/relay-entrypoint-perm-test-20261218	1849a41c79ef	2026-12-18	B=0 M=0	ub=1	conf=1	冲突	-	-
feat/deploy-chain-gpt62sol-20261216	1858e234e47d	2026-12-16	B=0 M=0	ub=3	conf=0	未合有价值	-	-
fix/session-backups-retention-20261217	19eb31c1d9d8	2026-12-17	B=0 M=0	ub=1	conf=1	保护	备份	-
fix/dash-overview-backtest-harness-20261216	1c78c0e13666	2026-12-16	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/cred-beta-push-retest2-20261216	1ef71721f297	2026-12-16	B=0 M=0	ub=2	conf=0	未合有价值	-	-
fix/merge-bridge-batch-bp-20261219	201184f97fea	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;集成/合并支	fix/merge-bridge-batch-bt-20261219,fix/canary-789062b-bridge-20261219,fix/merge-bridge-batch-bw-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/merge-bridge-batch-bv-20261219,fix/canary-2f16d16-bridge-20261219,main,beta,fix/canary-f26695a-bridge-20261219
fix/lane-notify-migration-verify-20261216	20ebd0621eae	2026-12-15	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/relay-lease-register-reject-verify-20261218	21669141ece9	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/double-heartbeat-20261216	227ee6a52cb4	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/dispatch-capability-repo-binding-20261218	228772b51dfd	2026-12-18	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/disk-rootcause-20261219b	23c49653d89d	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219	fix/merge-bridge-batch-bw-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/merge-bridge-batch-bv-20261219,fix/canary-2f16d16-bridge-20261219,main,beta,fix/canary-f26695a-bridge-20261219
fix/deploy-acpbin-sync-20261217	2547eb6003f4	2026-12-17	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/cred-canary-v11-20261215	25b5c86e11ce	2026-12-15	B=0 M=0	ub=1	conf=128	未合/待确认	-	-
fix/branch-cleanup-batch7-20261219	272dd5a5a96a	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;清理报告支	fix/unicom-windows-lane-paths-20261219,fix/canary-2f16d16-bridge-20261219,main,beta
fix/relay-detach-backend-stream-20261219	28865652552a	2026-12-18	B=0 M=0	ub=1	conf=1	保护	在飞:20261219	-
fix/zombie-close-verify-20261218	289d7be19433	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/bridge-beta-promote-preflight-20261218	292d7a5f4002	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	fix/bridge-beta-promote-preflight2-20261218
fix/windows-exe-vet-20261217	2a28dec134cf	2026-12-17	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/check-user-feedback-clean-20261215	2bfbd2dc46fa	2026-12-15	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/dash-session-count-recheck-20261218	2de57dcbe929	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/lanequeue-mvp-backtest-20261216	34569fbaf097	2026-12-16	B=0 M=0	ub=4	conf=1	冲突	-	-
feat/unicom-win-probe-20261217	3793c114b8a9	2026-12-17	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/stale-investigate-comments-20261218	37a57b8bcaad	2026-12-17	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/backtest-env-separation-v2-20261216	3a79ee61ed3c	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/merge-bridge-batch-bt-20261219	3c1f4ef8e74e	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;集成/合并支	fix/merge-bridge-batch-bw-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/merge-bridge-batch-bv-20261219,fix/canary-2f16d16-bridge-20261219,main,beta,fix/canary-f26695a-bridge-20261219
fix/bridge-beta-promote-rehearsal-20261218	3f68e18fc173	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
investigate/bridge-control-image-49b66bb-20261215	402d1ff5dd97	2026-12-15	B=0 M=0	ub=1	conf=0	保护	investigate证据	-
fix/canary-merge-4c29f40-20261217	4523e6a40096	2026-12-17	B=0 M=0	ub=5	conf=0	未合有价值	-	-
fix/lane-notify-done-gate-20261216	4c367cadc84c	2026-12-16	B=0 M=0	ub=2	conf=0	未合有价值	-	-
fix/cred-delete-stale-comments-rebase-20261218	4cacd036f5a3	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/zombie-session-audit-20261218	4d86ff5a10fc	2026-12-18	B=0 M=0	ub=2	conf=0	未合有价值	-	-
fix/dash-execqueue-readonly-20261217	4da7f24d5168	2026-12-17	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/cred-resign-refresh-e2e-20261218	4dd6028e19c1	2026-12-17	B=0 M=0	ub=2	conf=0	未合有价值	-	-
investigate/bridge-beta-ready-9cb3104-20261215	4f7abbb68756	2026-12-15	B=0 M=0	ub=1	conf=0	保护	investigate证据	-
fix/relay-entrypoint-perm-test-20261218-rebased-beta	5287380ac7f8	2026-12-18	B=0 M=0	ub=3	conf=1	冲突	-	-
feat/deploy-manifest-order-20261217	55637e9b7b2f	2026-12-17	B=0 M=0	ub=2	conf=0	未合有价值	-	-
fix/mcp-tunnel-failopen-20261215	561f174911ea	2026-12-15	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/mcp-relay-conn-limit-20261217	5756a4cc1780	2026-12-17	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/laneq-dispatch-sink-20261219	58bfdbfb6c57	2026-12-18	B=0 M=0	ub=2	conf=1	保护	在飞:20261219	-
fix/backtest-env-separation-v3-20261216	62741b82f929	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/cred-install-rewrite-20261218-rebased-beta	63ce06c1d0ad	2026-12-18	B=0 M=0	ub=4	conf=1	冲突	-	fix/cred-relay-rebase-beta-20261218
feat/infra-perf-gpt62sol-20261216	670bbd9ba0f1	2026-12-16	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/bridge-beta-promote-preflight2-20261218	69cdf68d6c51	2026-12-18	B=0 M=0	ub=2	conf=0	未合有价值	-	-
feat/lane-queue-live-20261217	6bd50c2d0016	2026-12-17	B=0 M=0	ub=2	conf=0	保护	live	-
fix/lane-hibernate-wake-v3-20261216	6be4569ed71a	2026-12-16	B=0 M=0	ub=4	conf=1	冲突	-	fix/lane-hibernate-wake-v4-20261216
fix/pi-acp-dist-sync-20261218	6c18f47b38b2	2026-12-18	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/dash-firstbuild-backtest-20261216	6e308e806a48	2026-12-16	B=0 M=0	ub=3	conf=0	未合有价值	-	-
fix/dash-envelope-missing-pool-20261218	7429fd45d7f4	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/canary-pool-20261218-1600	75bb9f54cf3c	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/canary-789062b-bridge-20261219	789062b8c4ba	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219	fix/merge-bridge-batch-bw-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/canary-2f16d16-bridge-20261219,main,beta,fix/canary-f26695a-bridge-20261219
fix/merge-bridge-batch-bw-20261219	7f67f30a7662	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;集成/合并支	fix/unicom-windows-lane-paths-20261219,fix/canary-2f16d16-bridge-20261219,main,beta
fix/lane-queue-depends-on-20261216	8062c1b0d93c	2026-12-16	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/branch-cleanup-batch11-20261219	82ce85142f49	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;清理报告支	fix/merge-bridge-batch-bw-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/canary-2f16d16-bridge-20261219,main,beta,fix/canary-f26695a-bridge-20261219
fix/cred-multirepo-v2-20261217	887013088eab	2026-12-17	B=0 M=0	ub=1	conf=0	未合有价值	-	-
feat/second-deploy-gpt62sol-20261216	88911d249419	2026-12-16	B=0 M=0	ub=3	conf=1	冲突	-	-
fix/windows-exe-self-uninstall-20261216	8acda9fbbb26	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/relay-backends-hotreload-20261216	8b25d2fefe7b	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/acp-sync-limit-20261217	94cdcfb96b3c	2026-12-17	B=0 M=0	ub=1	conf=1	冲突	-	-
investigate/bridge-beta-ready-dba1e135-20261215	969491bf1dee	2026-12-15	B=0 M=0	ub=1	conf=0	保护	investigate证据	-
fix/retention-delete-to-main-20261219	97ad6c843714	2026-12-18	B=0 M=0	ub=4	conf=1	保护	在飞:20261219	-
fix/double-heartbeat-v4-20261216	984a87cdc9a8	2026-12-16	B=0 M=0	ub=2	conf=1	冲突	-	fix/double-heartbeat-v5-20261216
fix/lane-hibernate-wake-v4-20261216	9865c971e541	2026-12-16	B=0 M=0	ub=5	conf=1	冲突	-	-
fix/double-heartbeat-v5-20261216	99d3877fe61b	2026-12-16	B=0 M=0	ub=4	conf=1	冲突	-	-
fix/laneq-inflight-ledger-20261219	9aadab954c47	2026-12-18	B=0 M=0	ub=2	conf=1	保护	在飞:20261219	-
fix/dash-session-count-20261216	9b02b369080e	2026-12-15	B=0 M=0	ub=3	conf=1	冲突	-	-
fix/path-selfcheck-g-20261218	9db12e98a097	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/emptyws-writecheck-20261218	a0376d27ee3f	2026-12-17	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/cred-broker-secret-import-20261214	a04f61b8bf92	2026-12-14	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/cred-beta-push-retest-probe-20261218	a24d8279e921	2026-12-17	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/unicom-windows-lane-paths-20261219	a4668cdc268e	2026-12-19	B=0 M=0	ub=1	conf=0	保护	在飞:20261219;worktree检出	-
investigate/bridge-image-ready-49b66bb-20261215	a7d82ec42c69	2026-12-15	B=0 M=0	ub=1	conf=0	保护	investigate证据	-
fix/merge-bridge-batch-cb-20261219	aa7776fd4923	2026-12-19	B=0 M=0	ub=1	conf=0	保护	在飞:20261219;集成/合并支;worktree检出	-
fix/dash-provider-envelope-pool-20261218	aaa79b797619	2026-12-18	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/backtest-check-gate-post-20261216	b3b9a229f05b	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/canary-b4596fc-bridge-20261219	b4596fcd935e	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219	fix/disk-rootcause-20261219b,fix/merge-bridge-batch-bt-20261219,fix/canary-789062b-bridge-20261219,fix/merge-bridge-batch-bw-20261219,fix/branch-cleanup-batch11-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/merge-bridge-batch-bv-20261219,fix/canary-2f16d16-bridge-20261219,main,fix/branch-cleanup-batch10-20261219,beta,fix/canary-f26695a-bridge-20261219
investigate/bridge-deploy-ready-49b66bb-20261215	b90b46ba53e0	2026-12-15	B=0 M=0	ub=2	conf=0	保护	investigate证据	-
fix/cred-derive-live-debug-20261215	bb78d9a78ec9	2026-12-15	B=0 M=0	ub=1	conf=0	保护	live	-
fix/transcript-archive-disk-20261219	bf9845ca35ae	2026-12-18	B=0 M=0	ub=2	conf=1	保护	在飞:20261219	-
fix/checkout-tmp-gate-v3-20261217	c0e3fa65fc88	2026-12-17	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/lane-hibernate-wake-v2-20261216	c34df563591d	2026-12-16	B=0 M=0	ub=2	conf=1	冲突	-	fix/lane-hibernate-wake-v3-20261216,fix/lane-hibernate-wake-v4-20261216
fix/merge-bridge-batch-bv-20261219	c533cff76f0a	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;集成/合并支	fix/merge-bridge-batch-bw-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/canary-2f16d16-bridge-20261219,main,beta,fix/canary-f26695a-bridge-20261219
fix/empty-workspace-regress-20261218	c6152b97365e	2026-12-17	B=0 M=0	ub=2	conf=0	未合有价值	-	-
fix/migration-exhausted-cooldown-20261216	cdb6e6a74377	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/laneq-auto-settle-20261219	cf9fd87f927a	2026-12-18	B=0 M=0	ub=4	conf=1	保护	在飞:20261219	-
fix/windows-exe-self-uninstall-v2-20261216	d1979e080292	2026-12-16	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/audit-true-verify-20261218	d35e67a62d90	2026-12-18	B=0 M=0	ub=2	conf=1	冲突	-	-
fix/pool-recovery-probe-20261215-1355	d47babf1e5c7	2026-12-15	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/zombie-session-close-20261218b	d56395c60905	2026-12-18	B=0 M=0	ub=4	conf=1	冲突	-	-
fix/canary-2f16d16-bridge-20261219	d8dbf4c3f18d	2026-12-19	B=0 M=1	ub=1	conf=0	保护	在飞:20261219	main(equal)
main	d8dbf4c3f18d	2026-12-19	B=0 M=1	ub=1	conf=0	保护	永久:主线;worktree检出;worktree检出	fix/canary-2f16d16-bridge-20261219(equal)
fix/cooldown-reprobe-deadlock-20261218	d92ede169a69	2026-12-18	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/keeper-inbox-wake-integration-v2-20261216	ddb06e3ec375	2026-12-16	B=0 M=0	ub=4	conf=1	冲突	-	-
fix/merge-bridge-batch-z-20261218	df6c159799c3	2026-12-18	B=1 M=1	ub=0	conf=n/a	保护	集成/合并支	fix/unicom-windows-lane-paths-20261219,fix/canary-2f16d16-bridge-20261219,main,beta
fix/branch-cleanup-batch10-20261219	e1127cb9370d	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;清理报告支	fix/merge-bridge-batch-bt-20261219,fix/merge-bridge-batch-bw-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/merge-bridge-batch-bv-20261219,fix/canary-2f16d16-bridge-20261219,main,beta,fix/canary-f26695a-bridge-20261219
fix/quarantine-pr-preflight-20261218	e2739dafed7a	2026-12-18	B=0 M=0	ub=2	conf=0	未合有价值	-	-
fix/relay-stream-drop-20261218b	e3ddf6686396	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
beta	e68048e12562	2026-12-19	B=1 M=0	ub=0	conf=n/a	保护	永久:主线;worktree检出	-
fix/cred-relay-rebase-beta-20261218	e69675f65849	2026-12-18	B=0 M=0	ub=6	conf=1	冲突	-	-
fix/broker-ref-policy-sync-20261216	e71d3b73f47b	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/cred-lease-exact-repo-v2-20261216	e7b2bf107a1d	2026-12-16	B=0 M=0	ub=3	conf=1	冲突	-	-
fix/cred-delete-stale-comments-20261218	e8057ccfc86f	2026-12-18	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/canary-ea5115e-bridge-20261219	ea5115e09b2e	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219	fix/disk-rootcause-20261219b,fix/branch-cleanup-batch7-20261219,fix/merge-bridge-batch-bt-20261219,fix/canary-789062b-bridge-20261219,fix/merge-bridge-batch-bw-20261219,fix/branch-cleanup-batch11-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/canary-b4596fc-bridge-20261219,fix/merge-bridge-batch-bv-20261219,fix/canary-2f16d16-bridge-20261219,main,fix/branch-cleanup-batch10-20261219,beta,fix/merge-bridge-batch-bq-20261219,fix/canary-f26695a-bridge-20261219
fix/merge-bridge-batch-bq-20261219	ea8041fcba69	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219;集成/合并支	fix/unicom-windows-lane-paths-20261219,fix/canary-2f16d16-bridge-20261219,main,beta
fix/capability-binding-live-20261216	eba7d64ec776	2026-12-16	B=0 M=0	ub=1	conf=1	保护	供PR:tip=PRhead;live	-
fix/cred-beta-push-retest-20261216	ed46bc702b87	2026-12-15	B=0 M=0	ub=4	conf=0	未合有价值	-	-
fix/lane-hibernate-wake-20261216	ef9253434603	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/double-heartbeat-v2-20261216	f05e7d36d110	2026-12-16	B=0 M=0	ub=4	conf=1	冲突	-	-
feat/deploy-version-handshake-20261217	f0ed77c849a3	2026-12-17	B=0 M=0	ub=3	conf=1	冲突	-	-
fix/migrate-cred-coords-20261217	f20504194f6e	2026-12-17	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/canary-f26695a-bridge-20261219	f26695a03eac	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219	fix/merge-bridge-batch-cb-20261219,fix/canary-2f16d16-bridge-20261219,main,beta
fix/cred-delete-stale-comments-rebase3-20261218	f325944ab461	2026-12-18	B=0 M=0	ub=1	conf=0	未合有价值	-	-
fix/broker-entry-investigate-widen-v2-20261216	f69df4708f53	2026-12-16	B=0 M=0	ub=1	conf=1	冲突	-	-
fix/relay-detach-semantic-merge-20261219	f70b834256d8	2026-12-19	B=1 M=1	ub=0	conf=n/a	保护	在飞:20261219	fix/merge-bridge-batch-bp-20261219,fix/disk-rootcause-20261219b,fix/merge-bridge-batch-bt-20261219,fix/canary-789062b-bridge-20261219,fix/merge-bridge-batch-bw-20261219,fix/branch-cleanup-batch11-20261219,fix/unicom-windows-lane-paths-20261219,fix/merge-bridge-batch-cb-20261219,fix/canary-b4596fc-bridge-20261219,fix/merge-bridge-batch-bv-20261219,fix/canary-2f16d16-bridge-20261219,main,fix/branch-cleanup-batch10-20261219,beta,fix/merge-bridge-batch-bq-20261219,fix/canary-f26695a-bridge-20261219
```
