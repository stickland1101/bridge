# relay_agents × disk-alert keeper snapshot union（2026-12-22）

Lane: `fix/relay-keepersnap-union-20261222`
Marker: `RELAY-KEEPERSNAP-UNION-DONE`

- Baseline (7754): `fix/disk-alert-multiwriter-20261222@6535ce8a61efa22cfe93c2cf6a6493af1f7c151c`
- Payload (7719): `fix/relay-agents-true-rows-20261222@f0cfe50e3b57fca0a457766a75be716c3d7eccce`
- Merge base: `beta 176a35c2306f5471f85a649a5bd854db14a2e241`
- Scope: only this branch is pushed; `beta`/`main` are not merged and nothing is deployed.
  The other lanes named on the same overlap surface (7724/7725) are not merged into this branch.

## 1. Gate0

| Check | Result |
|---|---|
| Hostname | `980b437307e5`, not control-plane `hcss-ecs-47d5` |
| `/work` | exists (`drwxr-xr-x 11 root root`) |
| Target repo | `/work/bridge` is a git repo |
| Remote | `code.stickland.top/.../stickland1101/bridge.git` via `url.*.insteadOf` GitHub -> broker |
| Disk | overlay 108G, 107G available (2% used) |
| Credentials | broker capability only; no credential value read, logged, or committed |

## 2. Conflict and resolution

`git merge --no-ff f0cfe50` on the 7754 baseline conflicted only in
`internal/keepersnap/keepersnap.go`.

- `Snapshot` field overlap: 7754 adds `DiskAlert diskalert.Status`; 7719 adds
  `RelayAgents supplyread.RelayAgentsSummary`. Resolution keeps both fields
  (plus both comments), with gofmt alignment.
- `Collect` additivity overlap: 7754 reads `diskalert.ReadConfig` from the
  lane-inbox truth source plus the status-file fallback; 7719 introduces one
  `nowMS` and uses it for `collectSupply` and
  `supplyread.ReadRelayAgents`. Resolution keeps the disk-alert block and the
  shared `nowMS` supply/relay block.
- Imports merged cleanly: `context`, `diskalert`, `supplyread` are all present.

Cross-check after resolution:

- `git diff 6535ce8 HEAD -- internal/keepersnap/keepersnap.go` contains only the
  7719 additions (RelayAgents field, shared nowMS, relay read).
- `git diff f0cfe50 HEAD -- internal/keepersnap/keepersnap.go` contains only the
  7754 additions (DiskAlert field/comment, DiskAlertStatusPath config/fallback,
  disk-alert read).

## 3. Verification (isolated worktree `/work/bridge-keepersnap-union`)

| Command | rc |
|---|---|
| `go build ./...` | 0 |
| `go vet ./...` | 0 |
| `go test ./internal/keepersnap ./internal/diskalert ./internal/supplyread ./internal/bridgedb` | 0 |
| `go test ./cmd/bridge ./internal/dash ./internal/laneinbox` | 0 |

Go test raw tails:

```text
ok  github.com/stickland1101/bridge/internal/keepersnap  0.320s
ok  github.com/stickland1101/bridge/internal/diskalert   0.015s
ok  github.com/stickland1101/bridge/internal/supplyread   0.158s
ok  github.com/stickland1101/bridge/internal/bridgedb     4.984s
test_rc=0
```

```text
ok  github.com/stickland1101/bridge/cmd/bridge      60.068s
ok  github.com/stickland1101/bridge/internal/dash    20.989s
ok  github.com/stickland1101/bridge/internal/laneinbox 0.022s
test2_rc=0
```

## 4. Cold-start smoke (real CLI / key path / real call)

### relay_agents true rows

Module: `bridge db collect-dash` -> `relay_agents` rows in unified DB ->
`bridge snapshot` -> `keepersnap.Collect` -> `supplyread.ReadRelayAgents`.

Exact command:

```bash
bash scripts/relay-agents-realrows-coldstart-smoke.sh
```

Raw evidence (trimmed to the assertions; full log kept in the lane session):

```text
db_before=ABSENT
collect_round_1_rc=0
count relay_groups=3
count relay_agents=5
count pool_watermark=3
relay_agents_by_pool={"colab": 2, "kaggle": 1, "resident": 2}
reader relay_agents={"age_s": 0, "by_pool": {"colab": 2, "kaggle": 1, "resident": 2}, "status": "ok", "total": 5, ...}
collect_round_2_rc=0
count_after_restart relay_agents=5
stale_reader relay_agents={"age_s": 1800, ..., "status": "stale"}
prune_dry={"deleted": 5, "dry_run": true, "matched": 5, "remaining": 5}
prune_real={"deleted": 5, "matched": 5, "remaining": 0}
post_prune_reader={"status": "no_data"}
missing_prune_db=true
RESULT=PASS relay_agents_realrows_coldstart
relay_smoke_rc=0
```

### disk alert multiwriter

Module: `bridge snapshot` -> `keepersnap.Collect` -> `diskalert.ReadConfig`.

Exact command:

```bash
bash scripts/acceptance/disk-alert-multiwriter-20261222/smoke.sh
```

Raw evidence:

```text
build_rc=0
case=multiwriter-status-done snapshot_rc=0
case=multiwriter-status-done state=critical source=lane-inbox fallback=None reconciled=None latest_seq=2 marker=DISK-WATERMARK-CRITICAL-ALERT
case=multiwriter-status-done assert_rc=0
case=same-writer-recovery-fallback snapshot_rc=0
case=same-writer-recovery-fallback state=ok source=status-file-recovery fallback=None reconciled=True latest_seq=1 marker=DISK-WATERMARK-RECOVERED
case=same-writer-recovery-fallback assert_rc=0
SMOKE_RC=0
disk_smoke_rc=0
```

## 5. 全流程

| Resource | This round | If missing/unreadable |
|---|---|---|
| `/work/bridge` | Gate0 read-only checks | Do not overwrite another lane; isolated worktree instead |
| `origin/fix/relay-keepersnap-union-20261222` | created and pushed checkpoints from this branch | Check `insteadOf` first; if still unreachable, blocked with zero writes |
| `internal/keepersnap/keepersnap.go` | union resolution of both parents | Conflict remains unresolved -> no done marker |
| lane-inbox `disk-watermark-alerts` | read-only consumer | Missing -> unknown/no_data, never synthesized 0 |
| disk watermark status file | read-only fallback channel | Missing -> lane source only; corrupt -> error but keep lane result |
| unified DB relay tables | read-only `relay_agents` summary | Missing/stale -> no_data/stale/UNKNOWN, no counts |
| production `beta`/`main`/deploy | untouched | This task does not merge or deploy them |

PLAN: there is no standalone PLAN file in this repo; no new debt was added by this
union. The residual contracts (status-file fallback ownership and stale relay
rows as UNKNOWN) remain documented in the merged code comments and the two lane
reports.

## 6. 新问题

No blocking new issue. Process note: the checkout was a shallow main snapshot;
the lane used broker fetches of the named branch heads and a separate worktree,
without `--unshallow`, `--no-filter`, `--find-object`, or bulk blob comparison.
