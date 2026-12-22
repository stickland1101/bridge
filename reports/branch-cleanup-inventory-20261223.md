# BRANCH-CLEANUP-INVENTORY-20261223

- Lane: `fix/branch-cleanup-inventory-20261223`
- Repo: `bridge`
- Branch: `fix/branch-cleanup-inventory-20261223`
- Base: `main` @ `493e724629e2f02c3265e2dbcece36e639317e60`
- Remote snapshot: `2026-12-22T21:38Z` (`git ls-remote --heads origin` -> 356 heads)
- Isolated checkout: `/work/bridge-branchinv`; scratch: `/tmp/branchinv-20261223-a067bc0`
- Marker: `BRANCH-CLEANUP-INVENTORY-DONE`

## Gate0

- Lease host is the current sandbox host. The 12-hex hostname is **not** treated as proof of the sandbox by itself.
- `/work/bridge` is a git checkout; `origin` is `https://code.stickland.top/.../stickland1101/bridge.git` (broker).
- `git config --get-regexp insteadOf` rewrites GitHub HTTPS/SSH (and CNB) to the broker. No anonymous direct `github.com` access was used.
- `df -h /work`: 108G total, 106G available (>= 20G).
- Isolated checkout has a unique suffix (`bridge-branchinv`); the scratch directory is session-specific. No shared checkout was used.
- Credentials came only from the broker capability path; no credential value appears in this report, a log, or a commit.

## Method

- Full scan: `git ls-remote --heads origin` -> 356 remote heads.
- Isolated clone: `git clone --filter=blob:none --no-checkout <broker-url> /work/bridge-branchinv`. It is **not** shallow and has the full commit graph. `--no-filter`, `--unshallow` and `--find-object` were never used.
- Ancestry/containment used only local objects from that graph plus the ls-remote snapshot. No lazy fetch was performed for comparison. At snapshot time the live and local head maps had zero diff.
- Content-level merge conflicts need blobs; they are marked `UNKNOWN`, never guessed as pass.
- Prior accounting: 24 existing `branch-*`/`cleanup-*`/`audit-*` TSVs were streamed through a parser (rg-style, no full report read). 121 of the 356 branches appear in them.

## Classification counts

Exclusive dispositions (sum = 356):

| Class | Count |
|---|---:|
| protected refs (`main`, `beta`) | 2 |
| merged-not-deleted (ancestor of `main`; 0 beta-only) | 48 |
| superseded (tip contained in another non-protected branch) | 24 |
| in-flight (unmerged unique, tip date >= 2026-12-21) | 161 |
| unmerged valuable (unmerged unique, older) | 121 |
| UNKNOWN ancestry (live tip not in local graph) | 0 |
| **total** | **356** |

Requested dimensions (non-exclusive, so they do not sum to 356):

| Dimension | Count | Definition |
|---|---:|---|
| 已合未删 | 48 | ancestor of `main`, still present, not protected |
| 未合有价值 | 121 | unmerged, unique, not superseded, outside the in-flight window |
| 冲突 | UNKNOWN 306 / risk 123 | content conflict cannot be decided without blobs; 123 of the 306 unmerged branches touch a code file that `main` also changed since merge-base |
| 被取代 | 24 | tip is an ancestor of another non-protected branch |
| 报告已入账 | 121 | latest prior status: 41 `protected`, 80 `unmerged-valuable` |
| 保护在飞 | 163 | 2 protected refs + 161 in-flight branches |
| UNKNOWN | 0 ancestry / 306 content-conflict | see above |

The 39 branches whose latest prior report says `protected` are kept out of every delete list even though they are now older than the in-flight cutoff.

## Conflict surface

- Actual content merge result: `UNKNOWN` for all 306 unmerged branches. A merge-tree attempt with lazy fetch disabled fails on a missing blob (rc=128), which is the expected blobless-clone limitation.
- File-overlap risk against `main`: 123/306 (15 superseded, 50 in-flight, 58 unmerged-value). Top repeated code files: `internal/dash/dash.go` (19), `internal/bridgedb/store.go` (19), `internal/lanequeue/dispatcher.go` (16), `internal/bridgedb/schema.go` (16), `cmd/acp-remote/main.go` (16).
- File overlap is only a risk signal. No branch is reported as a confirmed conflict.

## Broker delete shadow: batch 1 (propose-only, nothing executed)

Policy: only branches proven ancestors of `main`, with a cooling window (`tip date <= 2026-12-21`), excluding protected refs and anything prior-reported as protected. `expected_head` is mandatory so the broker's propose endpoint can refuse a moved tip.

| Branch | expected_head | tip date |
|---|---|---|
| `fix/bridge-beta-promote-decision-20261221` | `3d9473a069ed7eb5385f0581d326fc22223495fd` | 2026-12-20 |
| `fix/cleanup-bridge41-20261221` | `d7847e40723a06cfa32e2fc6a07ec839c2d4918e` | 2026-12-20 |
| `fix/dash-bypool-verify2-20261221` | `e1314872622e62228d9a6ef1b7a0534810fd15bd` | 2026-12-20 |
| `fix/lease-supply-watermark-verify-20261221` | `971f062aa4480030a99c6bfa1b905147ec021b61` | 2026-12-20 |
| `fix/lease-watermark-alert-20261221` | `e27651b2bae71574d6799fe4f7a241f42c195dfe` | 2026-12-20 |
| `fix/merge-bridge-batch-ep-20261221` | `b029b680ab5369dd4879c0ec3f1d19d4144a0b65` | 2026-12-20 |
| `fix/okx-spawn-rootfix-20261221` | `2b6356a7806bfbb5f4c8485584a349d544561a81` | 2026-12-20 |
| `fix/spawn-rootfix-deploy-precheck-20261221` | `226ba83a5dfa1cddb96e376b943f11636f51287c` | 2026-12-20 |
| `fix/cred-resign-precheck-20261221-1797822688` | `f3d96344f2c4161f9efa5454f066d4bbc948657c` | 2026-12-21 |
| `fix/lifecycle-registry-env-20261222` | `28c14f5a8ab35c2ab16a1a66f9071d268a43c8cc` | 2026-12-21 |
| `fix/lifecycle-registry-env-b-20261222` | `0ef766987a98e480691ebd8e41bcb8fb7f2776fa` | 2026-12-21 |
| `fix/mem-admit-cgroup-psi-b-20261222` | `449736a8cd2aeabe0eeb88a5629d6b57d283c679` | 2026-12-21 |
| `fix/merge-bridge-batch-ez-20261221` | `d9c1f0bc63b4d4605e413b6bd41f3cdba11cc817` | 2026-12-21 |
| `fix/migration-exhausted-terminal-20261222` | `1be08e26d9d491559488e74425452c61e522c5d4` | 2026-12-21 |
| `fix/pipeline-tables-owner-20261222` | `ea0321c41ea931bc4ce722dee9f1ee43cb1d999f` | 2026-12-21 |
| `fix/pipeline-tables-owner-b-20261222` | `1db40fb33f6e42aa149efd2903f658b7968851d5` | 2026-12-21 |
| `fix/queue-bindings-prod-rows-20261222` | `febb697fab28f527cee82ed3109e2997e1b40543` | 2026-12-21 |
| `fix/reconciler-owner-wiring2-20261221` | `25067a60c960e3f74fbde3c1eadc9ae9cfd61052` | 2026-12-21 |
| `fix/resource-profiles-record-20261221` | `f3d96344f2c4161f9efa5454f066d4bbc948657c` | 2026-12-21 |

- Machine-readable list: `reports/branch-cleanup-inventory-20261223-delete-shadow-batch1.tsv`.
- Held for batch 2: 29 merged branches dated 2026-12-22 (cooling window).
- The 24 superseded branches are phase 2, not batch 1: they need their keeper branch to stay stable first.
- No branch was deleted. No `beta` merge and no `main`/`beta` push was made. The 403/refusal path was not exercised because no delete was attempted.

## Smoke / verification

Module: branch inventory (real git CLI on the broker-backed blobless clone). No production code changed, so there is no unit/build target for this lane.

```text
$ git ls-remote --heads origin | wc -l
356
$ git rev-list --all --count
3326
$ # batch1 loop: live head equality, then git merge-base --is-ancestor <head> origin/main
$ BATCH1_CHECK pass=19 fail=0 moved=0 rc=0
$ GIT_NO_LAZY_FETCH=1 git merge-tree --write-tree origin/main origin/fix/acp-sync-limit-20261217
fatal: could not fetch <object> from promisor remote
rc=128
```

The last command is the evidence that content conflict is `UNKNOWN` without a lazy fetch, not a silent pass.

## Registration-surface inventory

| Surface | Change | Reason |
|---|---|---|
| registry | none | pure inventory/report lane: no new switch, env, lifecycle state, or consumer |
| env | none | reuses the existing broker URL / `insteadOf` / capability environment |
| dual-write | none | writes only report and TSV artifacts; no state or DB writes |
| conflict surface | read-only inventory | concurrent branch-delete/cleanup lanes exist: `fix/branch-delete-propose-r2-20261222`, `fix/branch-delete-propose2-20261222`, `fix/branch-delete-shadow-20261223`, `fix/branch-delete-trueswitch-gate-20261223`, `fix/merge-delete-branch-checkpoint-20261222`, `fix/merge-delete-branch-next-20261222`, plus other `branch-metrics`/`branch-naming`/`cleanup-bridge` branches. Remote refs mutate, so batch 1 must be re-checked with `expected_head` at propose time. |
| schema | none | no DB, migration, table, or ledger change |

## Full-process

- Resources touched: `/work/bridge-branchinv` (isolated checkout), `/tmp/branchinv-20261223-a067bc0` (scratch), and only the remote branch `fix/branch-cleanup-inventory-20261223`.
- Not touched: `main`, `beta`, any other remote branch, no worktree shared with another lane.
- If the checkout or scratch is absent later, regenerate from the broker clone recipe in this report; the remote branch is the authoritative record.
- Settlement is settled-pending-merge, not complete until this fix branch is merged.

## New problems

1. **Session migration wiped the isolated checkout and scratch.** Evidence: the gateway error, a changed host id, and both paths missing afterwards. Impact: the inventory had to be recomputed; nothing durable was lost because no result had been pushed yet. Recovery: re-ran Gate0, re-cloned from the broker (356 heads, zero live/local diff), recomputed. Recommendation: keep pushing checkpoints; no blocked state remains.
2. **Prior branch reports are stale as protection evidence.** 39 branches last reported `protected` are now older than the 2-day in-flight window; 75 last reported `unmerged-valuable` are still unmerged. Impact: naive age-based deletion would be wrong. Mitigation: prior `protected` is treated as keep; this inventory only proposes proven ancestors of `main`. Recommendation: refresh protection reasons/expiry in a later lane.
3. **Content conflict cannot be verified in a blobless clone without a lazy fetch.** Impact: 306 unmerged branches are `UNKNOWN`, with 123 carrying a file-overlap risk signal. Recommendation: run the real merge check in a full-object merge lane or with explicit approval, never by silently fetching here.

No blocked issue was left open.

## Self-check

```text
$ git ls-remote --heads origin refs/heads/fix/branch-cleanup-inventory-20261223
ef16e8e82d52248db5b74fe26fd261300e906d77  refs/heads/fix/branch-cleanup-inventory-20261223
```

`ef16e8e8` is the pushed checkpoint; this report commit is on top of it. The final pushed head is re-read with `git ls-remote` immediately before the `lane_notify` done event, and that head is the one passed to the event. Branch pushed; marker below.

BRANCH-CLEANUP-INVENTORY-DONE
