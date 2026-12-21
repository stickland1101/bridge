# MERGE-POOL-RETENTION-20261222 (checkpoint)

- Lane: `fix/merge-pool-retention-20261222`
- Planned marker: `MERGE-POOL-RETENTION-DONE` (pending merge/verification)
- Repo: `bridge`; target `beta` only (not `main`, no deploy)
- Checkpoint base: `beta` = `77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2`

## Checkpoint 1 — Gate0 + pre-merge verification

- hostname `1e48d5efc2f8` != control-plane `hcss-ecs-47d5`; 12-hex name not treated as sandbox proof.
- `/work` exists; `/work/bridge` is git worktree (`true`).
- `insteadOf` GitHub ssh/https -> `https://code.stickland.top/v1/cred/v1/git/git/github/`; origin is broker URL.
- `df -h /work`: overlay 108G, 103G avail.
- No credential value read/logged/copied; broker helper only.

### ls-remote heads (checked before merge)

| Source | Remote head | Matches task | Unique vs beta |
|---|---|---|---|
| `fix/pool-collapse-colaba-20261222` (7678) | `c4d7ab956b1cdbc0cb10be884351f4f8a1c304d9` | YES (`c4d7ab9`) | 10 |
| `fix/disk-retention-check-20261222` (7676) | `6aae45fdf2bbf5516ebf6440ca7a42d2a1860d6b` | YES (`6aae45f`) | 6 |
| `fix/migration-exhausted-terminal4-20261221` (7625) | `d81c654cb9681b6614fa90e06da90f1d38c64613` | check only | not ancestor of 7678 (rc=1); remains independent, not blind-merged |

- 7678 report contains marker `POOL-COLLAPSE-COLABA-DONE` and smoke section (real acpRunner + WS1006 path, exact command + rc=0 raw output).
- 7676 report declares marker `DISK-RETENTION-CHECK-DONE` and smoke section (retention tests, cron/systemd installer, no-ack apply rc=2 zero-write, exact commands + rc raw); production state UNKNOWN.
- Conflict precheck: beta changes since tree `6e16c99` touch only owner-race-A files; source branch changes do not overlap beta files. 7678 and 7676 overlap only `docs/lifecycle-registry.md` (to be merged/semantically resolved in integration).
- 7625 terminal4 branch is NOT an ancestor of 7678; 7678 imports equivalent suspend/pool fix chain while excluding `de4783b` checkpoint-autopush; terminal4 branch itself remains independent pending separate merge decision.

## Status

Checkpoint pushed; integration merge into `beta`, full-tree gates and module smoke pending.

## Checkpoint 2 — fresh Gate0 + per-source verification (pre-merge)

- Fresh executor hostname `9e8255c7ea1b` != `hcss-ecs-47d5`; `/work` exists; `/work/bridge` git repo; origin broker via `insteadOf`; `df -h /work` 107G avail. No credential values read/logged/copied.
- `git ls-remote origin` heads rechecked at 17:56Z:
  - `beta` = `77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2`
  - `fix/pool-collapse-colaba-20261222` = `c4d7ab956b1cdbc0cb10be884351f4f8a1c304d9`
  - `fix/disk-retention-check-20261222` = `6aae45fdf2bbf5516ebf6440ca7a42d2a1860d6b`
  - `fix/merge-pool-retention-20261222` baseline = `dc9e4ae09f31b9fcf08e368c43173b4b1b202f9f`
  - `main` = `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21` (untouched)
- Unique vs beta recomputed from fetched refs: pool-collapse `9` commits, disk-retention `5` commits (earlier checkpoint draft said 10/6; corrected to rev-list counts 9/5). Neither source is already an ancestor/merged in beta.
- Markers verified in trees: pool report has header + terminal `POOL-COLLAPSE-COLABA-DONE`; disk report declares `DISK-RETENTION-CHECK-DONE` in header line (no terminal separate line).
- Pre-merge source smoke in isolated `/tmp/wt-pool` and `/tmp/wt-ret`:
  - pool-collapse: `./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass` rc=0; targeted `go test ./cmd/acp-remote -run '^(TestColabaFourWayExhaustionDoesNotCollapseSuspendCap|TestNoAltSuspendEnvMappingAndCapRegistry|TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled)$' -count=1 -v -timeout 180s` rc=0 (real server/WS1006 migration/resume output).
  - disk-retention: 9 retention Python test suites all rc=0; installer `install.sh --check --cron-file /tmp/bridge-disk-retention.precheck.cron` rc=0 dry-run zero-write. Production state remains UNKNOWN.
- Merge integration into local beta, whole-tree build/vet + affected module smoke still pending; no main merge, no deploy.
