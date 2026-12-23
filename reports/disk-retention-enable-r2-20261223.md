# disk-retention enable R2 (production wiring) — 20261223

- Lane: `fix/disk-retention-enable-r2-20261223`
- Marker: `DISK-RETENTION-ENABLE-R2-DONE`
- Repo: `bridge`; isolated checkout `/work/bridge-retentionr2`
- Base: `origin/fix/disk-retention-apply-r2-20261223` (settled 8130)
- Also merged: `origin/fix/disk-retention-prod-gate-20261223` (settled 8141)
- Code head before this report: `eabf92d5`
- Settlement: **SETTLED-PENDING-MERGE** (已结算待合)
- Production enable: **UNKNOWN** (repo wiring is ready; control-plane scheduling/heartbeat evidence is still absent)

## Gate0 (passed before work)

- Lease host: lease credentials were supplied by the broker (`BRIDGE_CRED_*`, lease
  `lease-cred-prod-20261214`); values were never printed or written into the repo.
- `/work/bridge` is a git repo (`main 493e7246`).
- Origin is a capability-broker URL; git `insteadOf` rewrites route GitHub/CNB
  access through `code.stickland.top`. No anonymous direct `github.com` access.
- Disk: overlay 108G total, ~106G available (2% used) → passes the 20G gate.
- Hostname has a 12-hex prefix, but that alone was not treated as sandbox proof.
  Work used the unique isolated clone `/work/bridge-retentionr2` and the
  session-specific tmp dir `/tmp/retentionr2-41fc28e1`; the shared checkout
  `/work/bridge` was not modified.

## Scope

Exactly one production-wiring slice: make the apply timer/cron wiring prove a
real retention run (fail-first), and activate the systemd timer instead of only
writing unit files. No production configuration was changed; only the fix branch
was pushed. The settled apply-r2 and prod-gate branches were used as baselines,
not reworked.

## Changes

1. `deploy/disk-retention-cron/install.sh`
   - `--check --apply` now implicitly requires a fresh `mode=apply`,
     `apply_gate=passed` heartbeat, even without `--require-fresh`.
   - systemd `ExecStart` heartbeat `%h/...` is expanded to `$HOME` before the
     existence/freshness test (previously the literal `%h` path was tested and
     could never be fresh).
   - Managing the real user unit dir now runs `systemctl --user daemon-reload`
     and `enable --now bridge-disk-retention.timer`; failure is loud. New
     `--activate`, `--no-activate`, `--require-active-timer` flags.
   - `--check --apply` on the real owner dir (or with `--require-active-timer`)
     verifies the timer is enabled and active; `--disable` stops it.
2. `deploy/docker/run-control-compose.sh`, `deploy/docker/run-control-docker.sh`
   - apply mode always passes `--require-fresh`; it no longer skips freshness
     merely because the heartbeat file does not exist yet.
3. Docs/registry: `docs/disk-retention.md`, `docs/lifecycle-registry.md`
   (production-enable status corrected to UNKNOWN; hard expiry unchanged).
4. Tests: new `deploy/test_disk_retention_enable_r2.py`; adjusted
   `deploy/test_disk_retention_cron_install.py`,
   `deploy/test_retention_apply_prod.py`,
   `deploy/test_disk_retention_apply_gate.py`; Makefile target
   `test-retention-enable-r2`.
5. Disposable acceptance:
   `scripts/acceptance/disk-retention-enable-r2-20261223/run.sh`.

## Fail-first evidence

Against the pre-change base (`HEAD=daa3e749`, apply-r2), exporting the tree and
copying in the new test module:

```console
$ rm -rf /tmp/base-enable-r2 && mkdir -p /tmp/base-enable-r2
$ git archive HEAD | tar -x -C /tmp/base-enable-r2
$ cp deploy/test_disk_retention_enable_r2.py /tmp/base-enable-r2/deploy/
$ cd /tmp/base-enable-r2 && python3 deploy/test_disk_retention_enable_r2.py -v
...
Ran 5 tests in 0.642s
FAILED (failures=5)
```

All five failed for the intended reasons: apply check passed without a heartbeat,
`%h` was not expanded, the timer was never activated, an inactive timer was not
detected, and compose only conditionally passed `--require-fresh`. After the
changes the same module reports `Ran 5 tests ... OK`.

## Tests (final tree)

| Command | Result |
| --- | --- |
| `python3 deploy/test_disk_retention.py` | `Ran 19 tests ... OK` |
| `python3 deploy/test_disk_retention_cron_install.py` | `Ran 12 tests ... OK` |
| `python3 deploy/test_disk_retention_apply_r2.py` | `Ran 6 tests ... OK` |
| `python3 deploy/test_disk_retention_enable_r2.py` | `Ran 5 tests ... OK` |
| `python3 deploy/test_disk_retention_wiring.py` | `Ran 4 tests ... OK` |
| `python3 deploy/test_disk_retention_apply_gate.py` | `Ran 5 tests ... OK` |
| `python3 deploy/test_retention_apply_prod.py` | `Ran 8 tests ... OK` |
| `bash -n` install/compose/docker/acceptance scripts | rc=0 |
| `python3 -m py_compile deploy/test_disk_retention_enable_r2.py` | rc=0 |

## Smoke (real invocation, disposable paths)

Module: `scripts/acceptance/disk-retention-enable-r2-20261223/run.sh`

Exact command:

```console
$ bash scripts/acceptance/disk-retention-enable-r2-20261223/run.sh
SCRIPT_RC=0
```

It installs the real apply cron line into a temp target, executes that installed
line against an isolated HOME tree (old settled transcript + 10 session backups),
then runs the installer check with and without the resulting heartbeat, and a
systemd owner-dir enable/check with a fake `systemctl` (this executor has no
running user systemd). Raw result lines, temp path abbreviated as `$SMOKE`:

```text
APPLY_RC=0
ASSERT ok mode=apply reclaimed=34937 backups=3
heartbeat fresh: $SMOKE/home/.local/state/bridge/disk-retention-heartbeat.json age=1s
CHECK_WITH_HEARTBEAT_RC=0
CHECK_MISSING_HEARTBEAT_RC=1
heartbeat missing: $SMOKE/home/.local/state/bridge/disk-retention-heartbeat.json（从未真跑）
SYSTEMD_TIMER_SMOKE_RC=0
SMOKE_RC=0
```

The apply summary had `mode=apply`, `apply_gate=passed`, `tier=critical`,
`reclaimed_bytes=34937`, `actions=8`, `errors=0`, and kept exactly 3 backups.
The systemd check proved `%h` expansion and timer-active validation; the fake
`systemctl` log contained `--user daemon-reload` and
`--user enable --now bridge-disk-retention.timer`.

## Registration surface

- Registry: `docs/lifecycle-registry.md` row corrected from an unproven
  "production apply enabled" claim to **UNKNOWN pending control-plane
  evidence**, and documents implicit apply freshness, `%h`, and timer checks.
  Hard expiry remains 2026-12-28.
- Env: no new environment variable. New installer CLI flags only
  (`--activate`, `--no-activate`, `--require-active-timer`); real owner-dir
  installs activate by default, custom unit dirs do not.
- Dual-write surface: unchanged. `retention-converge.sh` still converges legacy
  writers; `disk-retention.py` remains the sole destructive writer; compose
  still installs one managed schedule.
- Conflict surface: merged prod-gate into this branch. The only conflict was
  `deploy/disk-retention.py`'s escape branch; resolution kept apply-r2's
  `_attach_policy_metadata(..., now)` and prod-gate's file-escape
  reason/`escape_file` fields. Install/compose edits did not overlap.
- Schema: no change to the retention policy schema or heartbeat schema
  (`bridge-disk-retention-heartbeat/v1`, `mode`/`apply_gate` unchanged).

## New issues

None unresolved. Fixed in this lane: literal `%h` heartbeat paths, timer units
that were written but never activated, and conditional apply freshness in the
compose/docker wrappers. The remaining **UNKNOWN** is the known production-state
gap: no control-plane heartbeat/log/state or timer/cron view was available to
prove the production schedule is enabled and running. This lane did not touch
production configuration to manufacture that evidence.

## Verdict

- Repo wiring/tests/disposable smoke: **PASS**
- Production enable (control-plane actual timer/cron + heartbeat): **UNKNOWN**

DISK-RETENTION-ENABLE-R2-DONE
