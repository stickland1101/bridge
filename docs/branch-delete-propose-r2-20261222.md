# BRANCH-DELETE-PROPOSE-R2 (shadow only)

Date: 2026-12-22. Branch: `fix/branch-delete-propose-r2-20261222`.
No branch is deleted by this work. `execute` is always `false`.

## Surfaces

- Broker admin socket: `POST /v1/branch-delete/propose`
  `{repo, target, candidates:[{branch, expected_head}]}`.
  It reads live heads once with the broker credential, proves ancestry
  server-side (`git rev-list --left-right --count target...candidate`,
  `ahead_by=0` required), and returns a shadow manifest.
- Manifest: 24h TTL, one head lock per candidate, restore coordinates
  (`git push <remote> <head>:<ref>`), A-H classification, and counts.
- Kill switch: `BRANCH_DELETE_ENABLED`, default off. Off refuses before any
  upstream read.
- No execute endpoint exists. A lane token that calls
  `/v1/branch-delete/...` on the data plane gets an explicit `403`
  (`delete-denied`); the admin socket is the only propose surface.
- Unified DB: `branch_delete_manifests` and `branch_events` are created by
  timestamp migrations. Events carry repo/branch/ref/head/kind/source/
  external id/idempotency key/observed time. `create` after `delete` is
  normalized to `recreate`; a recreate invalidates old same-name manifests
  in the same transaction.

## A-H

| Tier | Meaning | Deletable |
|---|---|---|
| A | protected namespace (main/beta/backup/crawl/live, target itself) | no |
| B | merged: candidate is an ancestor of the target (`ahead_by=0`) | yes, shadow only |
| C | head moved from the locked `expected_head` | no |
| D | unmerged: candidate is ahead of the target | no |
| E | branch absent from the live snapshot | no |
| F | unknown/invalid/compare failure (fail-closed) | no |
| G | same-name recreate; old manifest incarnation invalid | no |
| H | recent in-flight event inside the window | no |

Compare results are cached by candidate head, so several branches on the
same commit cost one fetch and one ancestry check.

## Commands

```console
$ BRANCH_DELETE_ENABLED=on bridge branch shadow \
    -dir /work/bridge -remote origin -repo stickland1101/bridge.git \
    -target beta -db /tmp/branch-delete-shadow-bridge.db -json -keep
rc=0
manifest f16b33b718c478e5
repo stickland1101/bridge.git target refs/heads/beta d025e6931cb0
candidates 279 deletable 27 held 252 unknown 0
tiers {'A': 2, 'B': 27, 'C': 0, 'D': 250, 'E': 0, 'F': 0, 'G': 0, 'H': 0}
mirror_kept: /tmp/.pi/agent/sessions/tmp/bridge-shadow-mirror-647286876
```

Reconciliation with the live remote:

```console
$ git -C /work/bridge ls-remote --heads origin | wc -l
279
rc=0
```

Manifest rows in the unified DB for `f16b33b718c478e5`: `279`
(`select count(*) from branch_delete_manifests where manifest_id=...`), equal
to the ls-remote head count. The shadow fetch is commit-only
(`--filter=tree:0`, falling back only to `--filter=blob:none`; an unfiltered
fetch is refused).

## Ten-branch sample check

Mirror `M=/tmp/.pi/agent/sessions/tmp/bridge-shadow-mirror-647286876`, target
`refs/shadow/beta`. Command:
`git -C "$M" merge-base --is-ancestor refs/shadow/<branch> refs/shadow/beta; echo rc=$?`

| Tier | Branch | rc | extra |
|---|---|---|---|
| A | beta | 0 | protected target |
| A | main | 1 | protected |
| B | fix/bridge-beta-promote-decision-20261221 | 0 | merged |
| B | fix/cleanup-bridge41-20261221 | 0 | merged |
| B | fix/collect-solidify-enable-20261222 | 0 | merged |
| B | fix/cred-resign-precheck-20261221-1797822688 | 0 | merged |
| D | feat/deploy-version-handshake-20261217 | 1 | ahead=3 |
| D | feat/infra-perf-gpt62sol-20261216 | 1 | ahead=1 |
| D | feat/lane-queue-live-20261217 | 1 | ahead=2 |
| D | feat/second-deploy-gpt62sol-20261216 | 1 | ahead=3 |

For D rows, `git -C "$M" rev-list --count refs/shadow/beta..refs/shadow/<branch>`
printed the `ahead` value. All ten are consistent with their tier. Tier A is
decided by the protected-name policy, not by ancestry (main is not an ancestor
of beta, yet it is never deletable).

## Five-repo in-flight note (UNKNOWN, not PASS)

Only `bridge` is reachable with the current broker capability:

| Repo | ls-remote | Result |
|---|---|---|
| bridge | 279 heads, rc=0 | classified |
| colab-lab | rc=128 | 403 from broker |
| newapi | rc=128 | 403 from broker |
| okx | rc=128 | 403 from broker |
| one-agent | rc=128 | 403 from broker |

The `759±` five-repo total is therefore not claimed or reconciled. Four repos
remain UNKNOWN until a capability scoped to them is available; no anonymous
direct GitHub access was attempted.

## Registration surfaces

- registry: no new service or binary; the branch tables ride the existing
  `bridge.db` timestamp-migration registry.
- env: `BRANCH_DELETE_ENABLED` (default off) gates propose/shadow;
  `BRIDGE_DB` selects the unified DB for the CLI and broker store.
- schema: additive `branch_delete_manifests` and `branch_events` migrations;
  no destructive migration.
- dual-write: no legacy mirror for the branch tables; broker audit keeps the
  existing audit JSONL + cred-events sink path. Branch manifests/events are
  unified-DB-only.
- conflict: `(manifest_id, branch)` primary key, `branch_events.idempotency_key`
  unique, recreate invalidates the old same-name manifest, and bridgedb's
  cooperative writer lock serializes writers. There is no execute route to
  conflict over.
