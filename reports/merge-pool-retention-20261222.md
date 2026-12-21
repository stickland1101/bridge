# MERGE-POOL-RETENTION-20261222 (settlement)

- Lane branch: `fix/merge-pool-retention-b-20261222`
- Marker: `MERGE-POOL-RETENTION-B-DONE`
- Continuation from checkpoint branch `fix/merge-pool-retention-20261222@dc9e4ae` (checkpoint update `90b09a3f`)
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

## Status (historical checkpoint 1)

Checkpoint pushed; integration merge into `beta`, full-tree gates and module smoke were pending at checkpoint time (now completed below).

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

## Checkpoint 3 — settlement: merge to beta, whole-tree gates, module smoke

### 3.1 Beta pre/post and merge commits

- Pre-merge remote `beta` = `77e0890eb6fdac014be4b4c01e546ce9ca2fe1a2` (matches task minimum `77e0890` or newer).
- `main` remote stayed `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`; not merged, not deployed.
- Neither source branch was already merged into beta before this lane (unique counts 9 and 5, branches not ancestors).
- Merge commits on beta (local `beta`, pushed once):
  - `763f2126f1b2a535f24321a7b040f70f3382992f` — merge `fix/pool-collapse-colaba-20261222@c4d7ab95` (7678, unique 9).
  - `47def9e9c0c848ca440365cfcbebc3263e521db4` — merge `fix/disk-retention-check-20261222@6aae45fd` (7676, unique 5).
  - Second merge had one content conflict in `docs/lifecycle-registry.md` at the shadow row insertion point (pool `colab-pool-last-selected-rotation` vs disk `disk-retention-dryrun-owner`); resolved semantically by keeping both rows, then `python3 scripts/validate-lifecycle-registry.py` rc=0 rows=92. No conflict marker remains.
- Exactly one beta push: `77e0890e..47def9e9 beta -> beta`, rc=0. Final remote `beta` head = `47def9e9c0c848ca440365cfcbebc3263e521db4` (keeper report target).
- No other branch pushed except the task lane branch and the pre-existing checkpoint branch update noted above.

### 3.2 Post-merge whole-tree gates (commands + raw rc)

Environment prefix for Go: `cd /work/bridge && export GOCACHE=/tmp/.cache/go-build GOPATH=/tmp/go GOMODCACHE=/tmp/go/pkg/mod TMPDIR=/tmp BRIDGE_SESSION_TMP=`

| Command | rc | Raw result summary |
|---|---|---|
| `go build ./...` | `0` | no output |
| `go vet ./...` | `0` | no output (first 300s wrapper timeout on cold cache; rerun with 900s rc=0) |
| `go test ./cmd/acp-remote -count=1 -timeout 480s` | `0` | `ok github.com/stickland1101/bridge/cmd/acp-remote 126.240s` |
| `go test ./internal/sched ./internal/preflight -count=1 -timeout 360s` | `0` | `ok internal/sched 6.815s`; `ok internal/preflight 23.914s` |
| `./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass` | `0` | all F2P-1..3 + PROBE-1..2 pass; `acceptance: 全部符合期望（mode=expect-pass）` |
| `python3 scripts/validate-lifecycle-registry.py` | `0` | `GREEN registry=docs/lifecycle-registry.md rows=92 ...` |
| 9 retention Python suites (`deploy/test_disk_retention.py`, `..._cron_install.py`, `..._wiring.py`, `test_session_backups_retention.py`, `test_session_archive_retention.py`, `test_disk_watermark_governor.py`, `test_transcript_retention.py`, `test_image_retention.py`, `test_provider_status_retention.py`) | each `0` | all `OK` |

### 3.3 Affected-module real smoke (module + exact command + raw rc)

1) Module `cmd/acp-remote` migration/suspend (real `acpRunner.runTargets`, two real `server.Server` executors, real adapter child, WS close 1006 kill, suspend wait, `session/load` resume):
`go test ./cmd/acp-remote -run '^(TestColabaFourWayExhaustionDoesNotCollapseSuspendCap|TestNoAltSuspendEnvMappingAndCapRegistry|TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled)$' -count=1 -v -timeout 180s` -> rc=`0`; raw key lines: `dispatch-decision ... stage=spawn outcome=migrate error_code=transport_abnormal_close ... websocket: close 1006`, `MIGRATE phase=noalt-wait`, `MIGRATE phase=resume ... continue prompt injected`, `MIGRATE phase=done ... result=resumed`, `--- PASS: TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled`, `PASS`.

2) Module `deploy/disk-retention` wiring + CLI/apply gate/installer (isolated `/tmp`, no production writes):
- `python3 deploy/test_disk_retention_wiring.py` -> rc=`0` (`Ran 2 tests ... OK`).
- `python3 deploy/disk-retention.py --root /tmp/merge-ret-smoke/missing-root --lane-inbox-root /tmp/merge-ret-smoke/inbox --disk-free-bytes 0 --now "$NOW"` -> rc=`0`; raw summary includes `"mode": "dry-run"`, `"tier": "critical"`, `"alert_written": true`, `"missing_roots": 4`, `"reclaimed_bytes": 0`; real alert row written at `/tmp/merge-ret-smoke/inbox/disk-watermark-alerts/1-blocked-20261221T181326Z.json` with `marker=DISK-WATERMARK-CRITICAL-ALERT`, `host=9e8255c7ea1b`, `seq=1`.
- Same command + `--apply` (no ack) -> rc=`2`; raw `event=apply_gate reason=missing-ack state=blocked`, summary `apply_gate=blocked`, `reclaimed_bytes=0`, `halted=true` (zero writes).
- Same command + `--apply --apply-ack keeper-reviewed-dryrun` -> rc=`0`; raw summary `apply_gate=passed`, `apply_gate_source=cli:--apply-ack`, `mode=apply`, `reclaimed_bytes=0`.
- `cp deploy/cron/bridge-disk-retention.cron /tmp/bridge-disk-retention.merge.cron && bash deploy/disk-retention-cron/install.sh --check --cron-file /tmp/bridge-disk-retention.merge.cron` -> rc=`0`; `installed: ... default dry-run`, `dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)`.
- `bash deploy/disk-retention-cron/install.sh --enable --systemd-dir /tmp/merge-ret-sysd` -> rc=`0`; `--check` rc=`0` with `dry-run smoke: ok`; `--disable` rc=`0`.
- Note: one earlier explicit CLI invocation used invalid ISO text for `--now` (argparse rc=2 usage error); rerun with epoch seconds above succeeded. Not counted as acceptance evidence.

### 3.4 Production state (honest UNKNOWN, not PASS)

- This executor hostname `9e8255c7ea1b` is not control-plane `hcss-ecs-47d5`; no control-plane production data, `/etc/cron.d`, systemd user units, or database access. Executor `/work` free was ~107G, not the production `df 3.3G` host state.
- Therefore production disk retention wiring, cron/systemd installation, actual dry-run reclaim inventory, whether `--apply` is enabled, and production df/backpressure/canary status are **UNKNOWN**. Isolated wiring/CLI/real alert-row/apply-gate smoke proves the merged code path only; do not treat it as production mitigation.

### 3.5 Source branch deletion attempts (truthful actual outcome)

- `git push origin --delete fix/pool-collapse-colaba-20261222` -> rc=`0`, raw `- [deleted] fix/pool-collapse-colaba-20261222`.
- `git push origin --delete fix/disk-retention-check-20261222` -> rc=`0`, raw `- [deleted] fix/disk-retention-check-20261222`.
- Follow-up `git ls-remote --heads origin ...` returned empty for both. Actual outcome was successful deletion rc=0, **not 403** (no 403 was observed).

### 3.6 New issues (separate section)

1. **Source deletions did not return 403**: both source branches were actually deleted rc=0 after beta push; recorded truthfully (task expected likely 403, actual broker allowed delete). If rollback needed, commits remain reachable from beta merge history `763f2126`/`47def9e9`.
2. **Registry merge conflict**: only `docs/lifecycle-registry.md` conflicted between 7678/7676; resolved by retaining both shadow rows, validator rc=0 rows=92. No conflict markers remain.
3. **Production retention/df3.3G state UNKNOWN**: cannot verify control-plane cron/systemd/real reclaim/apply gate from this executor; requires keeper-side control-plane check before enabling `--apply` or claiming disk mitigation.
4. **Mapping debt still open**: 7470/7554/7585 retention payload mapping remains UNKNOWN per source report; needs authoritative PLAN mapping.
5. **Checkpoint branch update**: pre-settlement checkpoint update `90b09a3f` was already pushed to existing checkpoint branch `fix/merge-pool-retention-20261222`; settlement/marker is on task branch `fix/merge-pool-retention-b-20261222`.
6. **No main merge / no deploy**: beta only; main `2fc3e39c` unchanged; deployment/backpressure/canary remain UNKNOWN.

### 3.7 Full process — resources, missing handling, PLAN debts

| Resource | Touched how | If missing/abnormal |
|---|---|---|
| `/work/bridge` git repo | Gate0, read/write report, local beta merges, commits | Missing `/work` -> BLOCKED zero-write stop; checkout missing -> inspect/fix insteadOf then isolated clone verify; still blocked stop |
| `origin` broker remote | `ls-remote`, fetch, push beta once, push lane branch, delete attempts | Missing rewrite -> add GitHub->broker insteadOf then verify; forbidden anonymous github private access; credential values never logged/copied |
| `fix/pool-collapse-colaba-20261222@c4d7ab95` | Verified head/unique9/marker/smoke, merged into beta, deleted rc0 | Missing/unreachable -> report blocked for that branch, do not fabricate; actual branch existed and merged |
| `fix/disk-retention-check-20261222@6aae45fd` | Verified head/unique5/marker/smoke, merged into beta, deleted rc0 | Missing/unreachable -> report blocked for that branch; actual branch existed and merged |
| `beta` remote | Pushed exactly once `77e0890e..47def9e9` | If non-fast-forward/conflict -> stop/skip without force push; actual fast-forward rc0 |
| `docs/lifecycle-registry.md` | Semantic two-row conflict resolution | Conflict unresolvable -> skip conflicting merge and report; actual resolved + validated rc0 |
| `/tmp/wt-pool`, `/tmp/wt-ret` | Isolated pre-merge worktrees | Missing -> recreate from fetched refs; cleaned after use |
| `/tmp/merge-ret-smoke`, `/tmp/merge-ret-sysd`, `/tmp/bridge-disk-retention.merge.cron` | Isolated real CLI/installer smoke and alert row | Missing -> recreate temp dirs; no production paths touched |
| Go/Python caches under `/tmp` | Build/test acceleration | Missing -> re-download/rebuild allowed; no repo write |
| `PLAN` source | Not present in repo (`PLAN.md` absent; env not set) | Debts recorded in this report for keeper sync |

PLAN debts (to sync when PLAN source available): (a) control-plane verify/install retention owner and review dry-run before any `--apply`; (b) reconcile 7470/7554/7585 mapping; (c) decide terminal4 independent branch disposition; (d) observe merged pool rotation shadow row and clean old manual dispersion assumption after canary; (e) retain/cleanup shadow rows per registry expiry; (f) deployment/canary/backpressure verification remains outside this lane.

### 3.8 Settlement declaration

- Merged 7678 + 7676 into `beta` only; pushed beta exactly once to `47def9e9c0c848ca440365cfcbebc3263e521db4`; did not merge `main`, did not deploy.
- Whole-tree build/vet and affected module real smoke all rc=0 as listed; production retention/df3.3G/apply state honestly **UNKNOWN** (not PASS).
- Source branch delete attempts actual rc=0 (no 403), reported truthfully.
- Lane branch final head self-check via `git ls-remote` after push: head != baseline `dc9e4ae` and unique commits > 0.

`MERGE-POOL-RETENTION-B-DONE`
