# Trunk T1: queue, combination gate, and shadow lander (2026-12-22)

Status: shadow-first design/implementation on branch
`fix/trunk-queue-gate-20261222` (baseline `origin/main@7b63ea2e`).

## Gate0 (executor-side evidence)

- hostname: `63f2969ae00b` (not the control plane `hcss-ecs-47d5`).
- `/work` exists; `git rev-parse --show-toplevel` = `/work/bridge`.
- origin = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`.
- `git config --get-regexp '^url\..*\.insteadOf$'` has both GitHub rewrites:
  `https://github.com/` and `git@github.com:` -> broker credential gateway.
- `credential.helper=!cred-git-helper`; credential material is supplied by the
  capability broker and never read/logged/copied.
- `df -h /work`: overlay 108G total, 105G avail (5% used).
- Verdict: PASS (executor is not control plane, target repo present, remote
  uses credential broker, disk sufficient). No anonymous `github.com` access.

## Reuse and schema collision check

- Existing tables: `changes`, `trains`, `pipeline_events` from migration
  `20261221214736_pipeline_tables`; `lanelledger` owns `lanes`, `lane_events`.
- Schema truth changed on 2026-12-22: migration
  `20261222072121_train_changes` added the explicit `train_changes` join row,
  and `internal/bridgedb/pipeline_test.go` now locks that relation plus
  reconciliation against `trains.change_id`. This design therefore keeps the
  derived train/change relation for current state, reconciles the explicit
  `train_changes` row in the same batch, and stores ordered train membership
  (`change_ids`, `position`, `depends_on`, candidate/tree coordinates) in
  `trains.metadata_json`, with every transition appended to `pipeline_events`.
- New additive tables only (generated via `bridge-schema gen`, never hand-picked):
  - `gate_runs`: immutable per-run evidence and tree-hash gate cache keyed by
    `(repo, tree_hash)` with verdict `GREEN|RED|UNKNOWN`.
  - `branch_refs`: last observed main/ref tree + the per-repo single active
    train land lock (`locked_train_id`, `lock_acquired_at_ms`).
- No existing DDL is edited; existing applied migration checksums stay valid.

## Queue state machine and train formation (pipeline owner)

Change states: `QUEUED -> IN_TRAIN -> LANDED | GATE_RED` (a `GATE_RED` branch is
kicked from the train; remaining healthy changes return to `QUEUED`).

- Trigger a train when the oldest ready queued change is older than 15 minutes
  (`BRIDGE_TRUNK_OLDEST_AGE`, default 15m) OR at least `B` changes are waiting
  (`BRIDGE_TRUNK_BATCH`, default 3, minimum 3 when configured).
- P0 priority forms a single-change train immediately (one branch per train),
  never batched behind other changes.
- `depends_on` is read from change metadata (`metadata_json.depends_on`) and
  the train order is a deterministic topological order (stable by queued time
  then change id); a change is not ready while a dependency is queued,
  in another train, or gate-red, until that dependency lands.
- Train size cap comes from the runner-measured parameter
  (`-train-cap` / `BRIDGE_TRUNK_TRAIN_CAP`): `0` means unlimited. The measured
  circuit breaker reads persisted `gate_runs` durations/outcomes; when the
  recent failure/UNKNOWN rate or measured duration exceeds the configured
  breaker budget, formation stops instead of growing an unbounded train.
- One active train per repo holds the `branch_refs` land lock
  (`locked_train_id`); a second train cannot land or form concurrently for the
  same repo.

## Candidate construction, whole-tree gate, and cache

- Candidate is `main_tip` plus each change squashed linearly in dependency
  order (`git diff <merge-base> <head>` applied with `git apply --index`, then a
  local commit). The resulting commit and tree are recorded; the tested tree
  hash is `git rev-parse HEAD^{tree}`.
- Runner executes the single-source-of-truth `scripts/merge-gate.sh -C tree`
  (whole-tree build/vet; exit 0 PASS, 1 RED, 2 UNKNOWN, 3 config/UNKNOWN;
  ESCAPED is never PASS), followed by affected package smoke tests derived from
  the candidate diff.
- Every run is persisted in `gate_runs` and cached by tree hash.
- RED: bisect the ordered train to isolate the offending change; mark only that
  change `GATE_RED` (kick its branch), return the remaining changes to
  `QUEUED`. No healthy branch is kicked.
- UNKNOWN: never PASS and never kick a branch. The engine swaps to the next
  configured runner; if every runner is UNKNOWN the train stays `UNKNOWN` for
  retry with changes still `IN_TRAIN`.

## Broker lander `land(train_id)` and shadow exit

- Admin unix socket only (`POST /v1/land`), mirrors `Promote`'s trust model:
  whitelist `{"stickland1101/bridge": "git/github"}`, no capability token
  accepted, lane/data-plane callers get 403/not-found and no push.
- Self-verifies: train is GREEN; candidate parent is the train's recorded
  `candidate_parent_sha` AND equals current live main (CAS
  `expected_main_head` when supplied); candidate tree equals the GREEN tested
  tree in `gate_runs`; whitelist; non-zero hex OIDs.
- Kill switch `TRUNK_LAND_ENABLED` defaults **off** (denied closed). Shadow is
  the default even when enabled: it records `would-land` audit/response and
  performs **zero** real fast-forward pushes. Real FF push requires an explicit
  separate operator switch (`TRUNK_LAND_REAL=1`) and is not used by this
  batch's smoke.
- Shadow reconciliation compares `would-land` trains with the actual
  main/beta merge state and reports a consistency rate without writing remote
  refs.

## Failure-first fixtures and smoke

- Fixtures: unverified tree reject; tree-mismatch reject; main-advanced
  FF-invalid/CAS reject; lane token calling land -> 403; red-train bisect kicks
  only red branch; UNKNOWN swaps runner and does not kick; shadow does zero
  real FF.
- Smoke: real >=3-change train in shadow constructs a candidate tree, runs the
  whole-tree gate for real, reports would-land vs existing beta train
  reconciliation consistency rate, and includes one artificial red change
  bisected/kicked out.
- `delete-merged` remains enabled as approved at 14:28; this batch does not
  flip any new live switch and does not merge/deploy.
