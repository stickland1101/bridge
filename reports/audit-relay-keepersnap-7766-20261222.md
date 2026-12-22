# Audit 7766: relay_agents × disk-alert keeper snapshot union

Lane: `fix/audit-relay-keepersnap-7766-20261222`
Marker: `AUDIT-RELAY-KEEPERSNAP-7766-DONE`
Status: FINAL — **B-** (conditional pass; no functional reject)

- Audited head: `fix/relay-keepersnap-union-20261222@002e5463472d04343ab6924816176bdd726b3700`
  (`git ls-remote origin` returned the same `002e5463…`).
- Stated merge base: `beta 176a35c2306f5471f85a649a5bd854db14a2e241`
  (`git merge-base --is-ancestor 176a35c2 HEAD` rc=0; 15 commits in `176a35c2..HEAD`).
- Union merge commit: `1c9e500f` with parents `6535ce8a` (disk-alert side)
  and `f0cfe50e` (relay-agents side).
- Current remote at audit time: `beta=ea2d3d7a`, `main=d45605af`;
  merge base with `origin/beta` is `9d76a0fb`.
- Auditor is not the author. Read-only deep check of the audited tree; only
  this audit branch is pushed. No merge into `beta`, no deploy.

## Gate0

| Check | Result |
|---|---|
| Hostname | `1b9f38729f53`, not control-plane `hcss-ecs-47d5` |
| `/work` | exists; `/work/bridge` is a git work tree |
| Remote | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` via `url.*.insteadOf` GitHub -> broker |
| Disk | overlay 108G, 104G available (4% used) |
| Credentials | broker capability only; no credential value read, logged, or committed |

## Verdict

**B-** — the union is correctly resolved and both feature paths are functionally
sound, but the branch is not directly mergeable into the advanced `beta` without
one conflict resolution, and one lifecycle-registry exit row is still missing.

B- conditions (not code rejects):

1. **Merge conflict**: simulated merge of `origin/beta@ea2d3d7a` with
   `HEAD@002e5463` exits rc=1 on `internal/keepersnap/keepersnap.go`
   (merged-file conflict lines 268-286). The conflict is additive, not semantic:
   beta's stale-supply alert block (`origin/beta` lines 254-260) versus this
   branch's `nowMS` / `ReadRelayAgents` / `RelayAgents` block (`HEAD` lines
   263-274). A throwaway local worktree that kept both blocks passed
   `go build ./...`, `go vet ./...`, the relevant Go tests, and both smokes.
2. **Registry completeness**: the relay_agents dual-write exit is registered
   (`docs/lifecycle-registry.md:117`), but the disk-alert lane ↔ status-file
   fallback has no dedicated dual-write/exit row; only the existing cap row was
   annotated (`docs/lifecycle-registry.md:96`). The fallback exit is documented
   in `docs/session-archive-retention.md:53` and in `internal/diskalert`, but not
   registered. `scripts/validate-lifecycle-registry.py` is GREEN and cannot
   detect an unregistered channel.

No `退回`: I did not find an incorrect union, a writer/reader regression, or a
cold-start row that was faked.

## Evidence

### 1. Union resolution

- Re-merging the two parents independently:
  `git merge-tree --write-tree --messages 6535ce8a f0cfe50e` rc=1 with exactly
  one `CONFLICT (content): Merge conflict in internal/keepersnap/keepersnap.go`.
- Cross-diffs of the resolved merge commit against each parent show only the
  other parent's semantic additions in `internal/keepersnap/keepersnap.go`
  (the diff also re-aligns struct/DefaultConfig literals): the
  `DiskAlert` field/`ReadConfig` block from `6535ce8a` and the
  `RelayAgents` field/`ReadRelayAgents` block from `f0cfe50e`, with a shared
  `nowMS`.
- `revOf` hashes the whole `Snapshot`, so both new fields participate in `Rev`.

### 2. relay_agents writer / reader / reconciliation

- Single writer `syncRelayAgentsTx` is shared by `PublishRelaySnapshot` (owner
  path) and `SyncRelayGroups` (direct mirror path), both inside the existing
  transaction with relay_groups. Upsert is keyed on
  `(relay_group_id,name)`; absent rows are pruned after 60 s; explicit
  `PruneRelayAgents` defaults to 5 min retention.
- Reader `supplyread.ReadRelayAgents` is passive (`immutable=1`): missing
  DB/table/rows -> `no_data`; stale rows -> `status=stale` with no top-level
  counts (UNKNOWN); fresh rows -> `status=ok` plus `by_pool` and `total`.
- Wired into `keepersnap.Collect` (`snap.RelayAgents`) and
  `dash.Collector.Snapshot` (`relay_agents`), exposed by
  `/api/keeper/snapshot`.
- No tokens or remote secrets are stored; metadata carries pool, by_pool,
  observation time and freshness only.
- `relay_agents` already existed in `internal/bridgedb/schema.go`; the branch
  adds no table or DB path (`git diff 176a35c2..HEAD -- internal/bridgedb/schema.go`
  is empty), so there is no new DB/table collision.

### 3. disk-alert multiwriter non-regression

- `internal/diskalert` aggregates the newest event per `external_id`; a `done`
  from one writer cannot close another writer's still-open `blocked`.
- The status-file fallback is applied only when it is strictly newer and does
  not belong to another open writer: a `blocked` status needs explicit fallback
  evidence, while a `done` status can close a stale lane critical only for the
  writer that recorded it (or, with no lane evidence, only when it explicitly
  records `alert_recovery_fallback`).
- Real-CLI smoke: governor `done` with retention still blocked stays
  `state=critical`; same-writer recovery fallback becomes `state=ok`.

### 4. Deployment form (real entrypoints, not subcommand self-test)

- `deploy/test_disk_retention_wiring.py` extracts the real systemd `ExecStart`
  and the active `/etc/cron.d` line, runs both in isolated state, and separately
  installs the apply owner and executes the installed line (actual reclaim,
  watermark heartbeat, alert).
- `run-control-compose.sh` / `run-control-docker.sh` install the managed cron
  target, pass `--apply` only with `BRIDGE_DISK_RETENTION_APPLY_ACK`, and make
  `--check` failure fatal.
- Relay cold start runs the real `bridge db collect-dash -once` and
  `bridge snapshot` entrypoints; disk smoke runs the real `bridge snapshot`.

### 5. Gates re-run

| Gate | Command | Result |
|---|---|---|
| Build | `go build ./...` | rc=0 |
| Vet | `go vet ./...` | rc=0 |
| Go tests | `go test ./internal/keepersnap ./internal/diskalert ./internal/supplyread ./internal/bridgedb ./internal/dash ./internal/laneinbox` | rc=0 |
| CLI tests | `go test -count=1 ./cmd/bridge` | rc=0, 54.842s (one earlier transient FAIL, not reproduced in two reruns) |
| Python retention | `python3 deploy/test_disk_retention.py` | 13 tests OK |
| Python cron install | `python3 deploy/test_disk_retention_cron_install.py` | 12 tests OK |
| Python wiring | `python3 deploy/test_disk_retention_wiring.py` | 3 tests OK |
| Python governor | `python3 deploy/test_disk_watermark_governor.py` | 10 tests OK |
| Lifecycle | `python3 scripts/validate-lifecycle-registry.py` | `GREEN registry=docs/lifecycle-registry.md rows=93 cap=41 dead-code=7 dual-write=11 kill-switch=13 shadow=13 workaround=8` |
| Whitespace | `git diff --check 176a35c2..HEAD` | rc=0 |

Go toolchain: `go1.27.5`.

### 6. Smoke raw results

Exact cold-start command:

```sh
cd /work/audit-7766 && bash scripts/relay-agents-realrows-coldstart-smoke.sh
```

Raw result (rc=0):

```text
relay_smoke_rc=0
count relay_agents=5
relay_agents_by_pool={"colab": 2, "kaggle": 1, "resident": 2}
reader relay_agents={"age_s": 0, "by_pool": {"colab": 2, "kaggle": 1, "resident": 2}, "observed_at_ms": 1797901484000, "pools": {"colab": {"age_s": 0, "count": 2, "observed_at_ms": 1797901484000, "status": "ok"}, "kaggle": {"age_s": 0, "count": 1, "observed_at_ms": 1797901484000, "status": "ok"}, "resident": {"age_s": 0, "count": 2, "observed_at_ms": 1797901484000, "status": "ok"}}, "status": "ok", "total": 5}
count_after_restart relay_agents=5
stale_reader relay_agents={"age_s": 1800, "observed_at_ms": 1797899684000, "pools": {"colab": {"age_s": 1800, "observed_at_ms": 1797899684000, "status": "stale"}, "kaggle": {"age_s": 1800, "observed_at_ms": 1797899684000, "status": "stale"}, "resident": {"age_s": 1800, "observed_at_ms": 1797899684000, "status": "stale"}}, "status": "stale"}
prune_dry={"cutoff_ms": 1797901184997, "deleted": 5, "dry_run": true, "matched": 5, "max_age_ms": 300000, "remaining": 5}
prune_real={"cutoff_ms": 1797901185080, "deleted": 5, "matched": 5, "max_age_ms": 300000, "remaining": 0}
post_prune_reader={"status": "no_data"}
RESULT=PASS relay_agents_realrows_coldstart
```

Exact multiwriter smoke command:

```sh
cd /work/audit-7766 && bash scripts/acceptance/disk-alert-multiwriter-20261222/smoke.sh
```

Raw result (rc=0):

```text
disk_smoke_rc=0
case=multiwriter-status-done state=critical source=lane-inbox fallback=None reconciled=None latest_seq=2 marker=DISK-WATERMARK-CRITICAL-ALERT
case=multiwriter-status-done assert_rc=0
case=same-writer-recovery-fallback state=ok source=status-file-recovery fallback=None reconciled=True latest_seq=1 marker=DISK-WATERMARK-RECOVERED
case=same-writer-recovery-fallback assert_rc=0
SMOKE_RC=0
```

Throwaway merge-resolution validation (no ref updated; worktree removed):

```text
merged_relay_smoke_rc=0 merged_disk_smoke_rc=0
RESULT=PASS relay_agents_realrows_coldstart
SMOKE_RC=0
```

### 7. Residual risks (documented, non-blocking)

- `openPassive` uses SQLite `immutable=1`. A long-lived writer holding fresh rows
  only in WAL can make the reader report stale/UNKNOWN until checkpoint. This is
  the existing passive-read contract; stale is explicit UNKNOWN, never a fake
  count. Documented in the code comments and lane report.
- `cmd/bridge` showed one transient test failure (session destroy output) and
  then passed twice; no branch-specific failure was reproducible.
