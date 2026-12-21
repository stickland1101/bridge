# MERGE-PIPELINE-BATCH0 (checkpoint 2)

- Lane branch: `fix/merge-pipeline-batch0-20261222`
- Repo: `bridge` (`stickland1101/bridge.git`)
- Target: `beta` only; `main` and deploy untouched
- Status: in progress (no final marker yet)

## Gate0

- hostname `0a0596986cbd` (not control-plane `hcss-ecs-47d5`; 12hex alone not sandbox proof)
- `/work` exists; `/work/bridge` is a git repo
- broker insteadOf rewrites present for `https://github.com/` and `git@github.com:`
- df `/work`: 107G avail
- isolated full clone: `/work/lane-merge-pipeline-batch0-20261221T182435Z-9040` (non-shallow)

## Pre-merge verification

- beta baseline: `47def9e9c0c848ca440365cfcbebc3263e521db4`
- main: `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21` (untouched)
- 7688 `fix/pipeline-batch0-delete-merged-20261222@0776e34a`: head matches; 2 unique commits; marker `PIPELINE-BATCH0-DELETE-MERGED-DONE` present in report; real broker smoke present; merge-tree clean.
- 7693 `fix/pipeline-batch0-deploy-agent-b-20261222@a3d54c43`: head matches; 19 tests; PIPELINE_ENABLED escape hatch; merge-tree clean; 1 new commit atop 79c3e1b (plus main merge commit with identical tree to beta base). No report/marker file embedded in branch (recorded as observation).
- conflict dry-run: both clean.

## Pending

- merge both sources into beta in isolated clone
- post-merge whole-tree build/vet and real deploy_agent smoke
- push beta once, delete sources, final report + marker

- checkpoint probe
