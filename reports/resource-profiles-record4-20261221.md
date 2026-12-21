# Resource profiles (Phase A) — lane record4 checkpoint

- Lane: `fix/resource-profiles-record4-20261221`
- Marker: `RESOURCE-PROFILES-RECORD4-DONE`
- Baseline: `53f7c50853d79db53b334b8c034315c16dfea26e` (`main` before this lane)
- Status: in progress (checkpoint; zero behavior change, branch-only)

## Scope being implemented

1. Collision-proof timestamp migration (`bridge-schema gen`) adding resource profile columns
   `estimate_ref`, `sample_source`, `censored`.
2. Local process-tree sampler + rusage aggregation.
3. Recomputable profile materialization with OOM censoring.
4. Query CLI (`bridge resource-profile ...`).
5. PLAN debt entries + full-flow ledger + smoke evidence.

## New problems

- (none so far; see final section)
