# Disk retention production wiring (P0) — 2026-12-22

Lane: `fix/disk-retention-prod-wire-20261222`
Marker: `DISK-RETENTION-PROD-WIRE-DONE`
No merge into beta/main, no deploy, no real transcript touched.

## Gate0 (landing point)

- Executor hostname: `bac56fae86d7` (not control plane `hcss-ecs-47d5`).
- `/work` exists; `/work/bridge` is the target git repo; work is done in
  `/work/bridge-disk-retention-prod-wire` (isolated worktree because another
  lane switched branches in the shared checkout).
- `origin` rewrites through `insteadOf` to the `code.stickland.top` broker.
- `df -h /work`: overlay 108G, 1.7G used, 107G available (2%).

## Ancestry audit (local objects + ls-remote only)

```
$ git ls-remote origin refs/heads/beta refs/heads/fix/disk-retention-wire2-20261221
176a35c2306f5471f85a649a5bd854db14a2e241	refs/heads/beta
d874fb2e8f5c1dfdd1b0c1b3f866705262a6d101	refs/heads/fix/disk-retention-wire2-20261221
ls_remote_rc=0

$ git merge-base --is-ancestor 6aae45f 176a35c; echo $?   # 7676 payload
0
$ git merge-base --is-ancestor d874fb2 176a35c; echo $?   # 7585 payload head
1
$ git merge-base 176a35c d874fb2
eaa6eb2bd01622328dbdd8fadeec44c4647a4c23
```

Verdict:

- 7676 (`disk-retention@6aae45f`) **is** an ancestor of frozen beta
  `176a35c`: the payload is already in beta; production status is a separate
  runtime question (see root cause below).
- 7585 (`retention-wire2@d874fb2`) head is **not** an ancestor (it is based on
  an older main). Its payload is nevertheless already in beta via 7676: every
  retention file is byte-identical except
  `deploy/test_disk_retention_wiring.py` and `docs/lifecycle-registry.md`,
  where beta is newer/better. No 7585 payload needed porting.

## Root cause of "production UNKNOWN"

The retention tool genuinely archives/trims/writes alerts when run, but the
deployment form could never reclaim and could never prove it ran:

1. The checked-in cron/systemd owner was dry-run only; there was no supported
   activation path (the installer overwrote the apply line with the dry-run
   source on every deploy).
2. There was no per-run evidence. A cron entry that silently stopped (or was
   never enabled) looked exactly like a healthy install.
3. `--check` did not look at freshness, and the compose deploy treated a failed
   check as a warning rather than a failed deployment.
4. The alert writer produces `disk-watermark-alerts` lane-inbox events, but no
   in-repo consumer/owner reads that lane (open debt, below).

## Fix

- `deploy/disk-retention.py`: `--heartbeat FILE` writes an atomic per-run
  heartbeat (mode, tier, watermark, reclaimed bytes, alert status) for dry-run
  and apply rounds. Heartbeat failure is reported in the summary, never hides
  the retention result.
- `deploy/disk-retention-cron/install.sh`: `--apply --apply-ack` installs
  exactly one apply schedule (ack must match policy); `--check` is mode-aware
  and rejects an unexpected apply line; `--require-fresh` fails when the
  heartbeat is missing (never ran) or older than
  `--max-heartbeat-age-minutes` (default 45); `--status` reports heartbeat age.
  Same semantics for the systemd owner path.
- `deploy/cron/bridge-disk-retention.cron` and
  `deploy/systemd/bridge-disk-retention.service`: pass the heartbeat path.
- `deploy/docker/run-control-compose.sh` and `run-control-docker.sh`: install
  apply only when `BRIDGE_DISK_RETENTION_APPLY_ACK` is explicitly set; a failed
  post-install check now aborts the deployment.
- Tests/docs/registry/Makefile updated, including a wiring fixture that takes
  the active line back out of the **installed** cron target and runs it against
  a synthetic old transcript + backup tree.

## Red first

Before the fix (checkpoint `2cc3eba6`):

```
$ python3 deploy/test_disk_retention_wiring.py
FAILED (failures=1)          # installer rejects --apply (usage, rc=2)
$ python3 deploy/test_disk_retention_cron_install.py
FAILED (failures=2)          # no apply activation, no heartbeat freshness
```

After the fix both suites pass (see acceptance).

## Acceptance (verbatim commands and rc)

```
$ make test-disk-retention test-disk-retention-cron test-disk-retention-wiring test-disk-watermark-governor
Ran 12 tests ... OK
Ran 12 tests ... OK
Ran 3 tests ... OK
Ran 8 tests ... OK
RC=0

$ go build ./...
go build rc=0

$ go vet ./...
go vet rc=0
```

Cold-start smoke: install the apply owner into a temp cron target, extract its
active line, run it on an isolated HOME with a 30-day-old settled transcript and
10 backup dirs, injected critical free space (`--disk-free-gib 8.0`):

```
RUN /usr/bin/python3 /work/bridge-disk-retention-prod-wire/deploy/disk-retention.py --heartbeat /home/collin/.local/state/bridge/disk-retention-heartbeat.json --apply --apply-ack keeper-reviewed-dryrun --index /tmp/.../index.jsonl --lock /tmp/.../lock --state /tmp/.../state.json --heartbeat /tmp/.../heartbeat.json --disk-free-gib 8.0 --lane-inbox-root /tmp/.../lane-inbox
RC=0
SUMMARY mode=apply tier=critical actions=5 reclaimed_bytes=22638 alert_written=True watermark={"critical_below_gib": 8.5, "free_bytes": 8589934592, "low_below_gib": 9.5, "measure_path": "/", "source": "injected-gib", "thresholds_source": "policy:.../deploy/disk-retention-policy.json:watermark", "tier": "critical"}
BACKUPS kept=6 ['20261214-000000', ..., '20261219-000000']
TRANSCRIPT archived_gz=True original_exists=False
STATE mode=apply watermark_tier=critical
HEARTBEAT schema=bridge-disk-retention-heartbeat/v1 tier=critical
ALERTS=1 ['1-blocked-20261221T203209Z.json']
SMOKE_RC=0
```

(Paths abbreviated only in the `--index/--lock/--state/...` temp tail; the
module, apply flags and rc are exact.)

## Touched resources / what if missing

| Resource | Why | If missing |
|---|---|---|
| `deploy/disk-retention.py` heartbeat | per-run evidence for dry-run and apply | stopped/never-run owner stays invisible; retention itself still works |
| `deploy/disk-retention-cron/install.sh` apply + freshness | only supported single-owner apply activation and staleness gate | deployment can only install dry-run, back to UNKNOWN |
| cron/systemd source lines | heartbeat is part of the real entrypoint, not a manual add-on | heartbeat only exists when an operator passes it by hand |
| `run-control-compose.sh` / `run-control-docker.sh` | opt-in apply via env + fatal check | production silently remains dry-run and deploy still "succeeds" |
| tests | red-first proof and regression guard | future edits can re-break activation/cleanup silently |
| docs/registry/Makefile | operator path, ownership and debt visibility | enablement stays tribal knowledge |

## Debts into PLAN

1. **Alert consumer missing**: `disk-watermark-alerts` lane-inbox events are
   written by the retention/governor code, but no in-repo reader or owner lane
   consumes them. A critical alert can sit unread. Needs a consumer (main
   session/keeper or a dedicated lane) or an explicit alert sink.
2. **Host file not visible from executor**: actual `/etc/cron.d` on the control
   plane must be checked on the host with
   `install.sh --check --apply --apply-ack ... --require-fresh` after deploy.
3. **systemd apply path**: the unit stays dry-run by default; apply is via a
   documented drop-in, not installer-managed activation (cron is the deploy
   path).
4. **First real apply round**: must be reviewed on the control plane; this lane
   did not deploy or touch real transcripts.

## Settlement

Branch `fix/disk-retention-prod-wire-20261222`, marker
`DISK-RETENTION-PROD-WIRE-DONE`. Head is pushed and self-verified via
`ls-remote` (head != baseline `176a35c`, unique commits > 0).
