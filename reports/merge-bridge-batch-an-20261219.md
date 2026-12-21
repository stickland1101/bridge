# MERGE-BRIDGE-BATCH-AN-DONE

- Lane: `fix/merge-bridge-batch-an-20261219`
- Date: 2026-12-18 (UTC)
- Target: `beta`
- Beta head before: `02131b5ae31a7be631fc058308fc516b7fe23599`
- Beta head after: `02131b5ae31a7be631fc058308fc516b7fe23599` (unchanged; no branch landed)
- Marker: `MERGE-BRIDGE-BATCH-AN-DONE`

## Gate0

- hostname: `b4d376242719` (NOT `hcss-ecs-47d5`); `/work` exists and `/work/bridge` is a real checkout, so the alternate `/work` condition was satisfied and work proceeded.
- `/work/bridge/.git` exists; `origin` = broker URL; `insteadOf` rewrites for github/cnb present.
- `df -h /work`: overlay 108G, 8.6G used, 100G available (> 20G).
- Isolated worktree: `/tmp/merge-batch-an-132096/wt` (unique suffix `132096`), plus `/tmp/merge-batch-an-132096/ch` for source-branch smoke.

## Pre-merge ls-remote / ancestry

`git ls-remote` before any merge (origin):

```
02131b5ae31a7be631fc058308fc516b7fe23599	refs/heads/beta
5af4f8b5a82b66b1f9e0a706f5d115bdac622579	refs/heads/fix/channel-health-failover-20261219
d0f032158c15bbd77d0ae9bdceec2e5a6fa88b08	refs/heads/fix/cred-install-rewrite-20261218
5afbbb516576834383d4bc60310e2cba7af7260f	refs/heads/fix/pi-acp-initialize-smoke-20261218
```

- `fix/channel-health-failover-20261219` = `5af4f8b` (matches request). Not an ancestor of beta; merge-base `b4ce142`.
- `fix/pi-acp-initialize-smoke-20261218` = `5afbbb5` (matches request). Already contained in beta (`git merge-base --is-ancestor 5afbbb5 02131b5` = YES) -> merge is a no-op.
- `fix/cred-install-rewrite-20261218` remote head = `d0f0321`, but requested commit was `6141fcf` -> REF DIFFERS. `6141fcf` is NOT an ancestor of `d0f0321`; `6141fcf` itself is already contained in beta. The unmerged remote head was not merged because it is not the verified commit.
- Requested merge branch `fix/merge-bridge-batch-an-20261219` did not exist on origin; created locally from beta.

## Merge result

- `fix/pi-acp-initialize-smoke-20261218@5afbbb5`: no-op, already in beta.
- `fix/cred-install-rewrite-20261218@6141fcf`: skipped, remote ref differs (`d0f0321`).
- `fix/channel-health-failover-20261219@5af4f8b`: SKIPPED, conflict. `git merge-tree --write-tree 02131b5 5af4f8b` rc=1 with:
  - `CONFLICT (content): Merge conflict in cmd/acp-remote/migrate.go`
  - `CONFLICT (content): Merge conflict in cmd/acp-remote/migrate_preserve_source.go`

Per "skip conflict branches, report, do not force", no conflict resolution/force merge was done. Nothing landed, so beta was not pushed.

## Smoke evidence

Source branch `5af4f8b` (isolated worktree `/tmp/merge-batch-an-132096/ch`):

- `go test ./internal/channelhealth -count=1` -> rc 0: `ok github.com/stickland1101/bridge/internal/channelhealth 1.600s`
- `go build -o /tmp/merge-batch-an-132096/bridge-ch ./cmd/bridge` -> rc 0
- `bash test/channel_health_smoke.sh /tmp/merge-batch-an-132096/bridge-ch` -> rc 0, stderr empty, 638 stdout lines, final assertion: `SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed`

Post-merge baseline (no merge landed), beta worktree:

- `go build ./cmd/bridge` -> rc 0

## Branch deletion

- `git push origin --delete fix/pi-acp-initialize-smoke-20261218` -> rc 0, `[deleted]`.
- `fix/cred-install-rewrite-20261218` not deleted: remote head `d0f0321` is not merged into beta.
- `fix/channel-health-failover-20261219` not deleted: not merged (conflict).
- 403 list: none.

## New Issues

1. channel-health branch conflicts with beta in two `cmd/acp-remote` files; needs a rebase or a merge with conflict resolution in a dedicated lane.
2. cred-install-rewrite remote ref (`d0f0321`) differs from the requested commit (`6141fcf`); requested commit is already in beta, remote head is not.
3. Gate0 hostname was `b4d376242719`, not `hcss-ecs-47d5`; proceeded because `/work` and the configured checkout were present.
