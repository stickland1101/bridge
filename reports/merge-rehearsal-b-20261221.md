# Merge Rehearsal B (2026-12-21, next-departure dry run)

Status: **IN PROGRESS (checkpoint 1)** — rehearsal only; no merge to beta/main, no push to shared branches, no deploy.
Branch: `fix/merge-rehearsal-b-20261221`
Marker: `MERGE-REHEARSAL-B-DONE` (not yet claimed)
Pinned at: 2026-12-21T11:47Z
Isolation: `/tmp/lane-rehearsal-1933/repo`

## Gate0 (positive checks)
- hostname: `e1a1f574e39e` (not control-plane host `hcss-ecs-47d5`); 12-hex hostname is NOT by itself proof of sandbox.
- `/work` exists; `/work/bridge` is a git repo (shared checkout left untouched).
- `origin` resolves via `insteadOf` to broker `https://code.stickland.top/...`; credential helper through capability broker; no anonymous direct private GitHub access.
- `df` on `/work`/`/tmp`: overlay 108G, ~107G available.
- Isolated clone created with `--filter=blob:none --no-tags` via GitHub URL rewritten to broker. `git rev-parse --is-shallow-repository` = `false`.

## Pinned remote heads at 2026-12-21T11:47Z (UTC)
- `origin/beta` = `402346e627d1f36a06bb71e3b1a52b61c66a3d58`
- `origin/main` = `53f7c50853d79db53b334b8c034315c16dfea26e`
- `git rev-list --left-right --count origin/main...origin/beta` = `1 0`
- `merge-base(main,beta)` = `402346e...`; main ahead 1 (PR #51 "Merge beta into main"), beta ahead 0.
- Consequence: beta is already contained in main; "next departure" rehearsal targets branches **ahead of main/beta** (new fixes queued after the batch), not a fresh beta promotion.

## Pending candidates / task mapping
- Queue task ids `7540/7544/7554/7555` from the prompt have **no direct hits** in repo reports/branches by `rg`. Mapping is currently **UNKNOWN** (do not infer PASS). Rehearsal will enumerate remote heads ahead of pinned main and map by branch/report evidence; any unmapped id stays UNKNOWN and is listed in red-pen list.

## Work remaining
- Enumerate remote candidate branches ahead of `53f7c50`.
- Dry-run combined-tree merge (`git merge-tree --write-tree` on temp refs only) + whole-tree gate (`scripts/merge-gate.sh`) + conflict prediction + red-pen list.
- Final departure/removal recommendation, resource/PLAN section, new-issues section.
