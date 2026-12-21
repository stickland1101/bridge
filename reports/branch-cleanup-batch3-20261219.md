# BRANCH-CLEANUP-BATCH3-DONE

- lane: fix/branch-cleanup-batch3-20261219
- repo: bridge
- isolated clone: /work/bridge-cleanup1033 (lost in mid-lane session migration), resumed in /work/bridge-cleanup1033-r2
- beta head: eada12180309dcffb31ccab2d55549208551a33c
- main head: 9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06
- date: 2026-12-19

## Gate0
- lease host: yes; hostname after migration 23cf33e1fc8d (12-hex hostname alone is not used as sandbox proof)
- /work/bridge is a git repository: true
- remote goes through insteadOf to code.stickland.top broker: yes (https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git)
- df /work: 107G available (>= 20G)

## Method
- Enumerated with `git ls-remote --heads origin 'refs/heads/fix/*'`.
- For every candidate: `git merge-base --is-ancestor <sha> origin/beta || git merge-base --is-ancestor <sha> origin/main`.
- Never deleted unproven branches. Cap 60.
- Protected: main/beta/live; the five named in-flight branches; PR head SHAs from refs/pull/*/head; investigate/*; backup/archive/preserve; branch-audit/cleanup evidence; branches checked out in /work worktrees.

## Result
- deleted: 54 (cap 60, 0 x 403)
- post-delete ls-remote check: all 54 absent
- remaining refs: fix 133, feat 16, investigate 6, main 1, beta 1
- remaining fix classification: proven-ancestor-left 21 (all dated 20261219, intentionally left), protected 17, unproven 95
- 403 list: none

## Deleted branches (54)
- fix/canary-0fbf895-bridge-20261218
- fix/canary-3cc0ea3-20261218
- fix/canary-ade3cff-bridge-20261218
- fix/canary-b4ce142-20261218
- fix/canary-f4a77cb-bridge-20261218
- fix/cred-delete-stale-rebase-20261218
- fix/cred-delete-stale-rebase2-20261218
- fix/cred-delete-stale-rebase4-20261218
- fix/cred-install-rewrite-20261218
- fix/dash-envelope-missing-pool2-20261218
- fix/dash-envelope-pool2-rebase-20261218
- fix/dash-provider-missing-pool-20261218
- fix/dash-provider-status-envelope-20261218
- fix/dash-provider-status-envelope-pool-20261218
- fix/dash-sched-admission-adapters-20261218
- fix/dash-sched-admission-ledger-20261218
- fix/dash-unified-db-collect-20261218
- fix/dash-unified-db-readsource-20261218
- fix/dash-unified-db-sources-20261218
- fix/dash-v3-pool-20261218
- fix/deploy-canary-gate-20261218b
- fix/deploy-canary-gate-v2-20261218
- fix/deploy-manifest-atomic-20261218
- fix/deploy-manifest-unknown-20261218
- fix/dispatch-observability-20261218
- fix/dispatch-observability-e-20261218
- fix/executor-tier-overflow-20261218
- fix/live-shape-gate-template-20261218
- fix/merge-bridge-batch-ab-20261218
- fix/merge-bridge-batch-ac-20261218
- fix/merge-bridge-batch-af-20261218
- fix/merge-bridge-batch-ah-20261218
- fix/merge-bridge-batch-ai-20261218
- fix/merge-bridge-batch-n-20261218
- fix/merge-bridge-batch-p-20261218
- fix/merge-bridge-batch-w-20261218
- fix/merge-bridge-batch-x-20261218
- fix/merge-bridge-batch-y-20261218
- fix/merge-delete-branch-root-20261218
- fix/merge-diskmem-20261218
- fix/path-selfcheck-probe-v2-20261218
- fix/path-selfcheck-timer-20261218
- fix/pi-provider-cred-ref-20261218
- fix/quarantine-cooldown-autoclear-20261218
- fix/quarantine-integrate-pr-20261218
- fix/relay-entrypoint-perm-root-20261218
- fix/relay-entrypoint-root-test-20261218
- fix/relay-hotload-backends-20261218
- fix/relay-lease-rotate-drain-20261218
- fix/session-diff-snapshot-20261218
- fix/session-suspend-noalt-20261218
- fix/stale-cred-comments-20261218
- fix/zombie-session-close-20261218
- fix/zombie-session-close-rebase-20261218

## Smoke
- module: branch deletion path (git push --delete against broker remote)
- exact command: `git push origin --delete fix/canary-0fbf895-bridge-20261218`
- raw result (desensitized, no credentials):
```
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 - [deleted]         fix/canary-0fbf895-bridge-20261218
```
- rc=0. The remaining 53 planned deletions also returned rc=0 (raw line per branch: `- [deleted] <branch>`).

## New issues
- Mid-lane gateway error / session migration lost the /tmp plan and the first clone. Resumed from remote state: 17 of the 54 planned branches were already deleted; the remaining 37 were re-verified and deleted. No duplicate deletion; total stayed 54.
- Observation: two protected in-flight names, fix/dash-envelope-beta-verify-20261219 and fix/laneq-status-shadow-evidence-20261219, were already absent from the broker remote at observation time (local worktrees still have them). This lane did not touch them.
- Executor suggestion: persist deletion plans/results outside ephemeral /tmp (control-plane workspace) so a lease migration can resume without reconstructing them.
