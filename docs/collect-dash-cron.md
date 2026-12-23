# collect-dash schedule: systemd timer first, cron fallback

Single truth for the command: `deploy/cron/bridge-collect-dash.cron`. The
systemd service runs the same `flock -n ... docker exec bridge-dash ...
collect-dash -once` command; the regression test asserts both carry the same
tokens.

## Preferred wiring

| Scheduler | Files | When |
|---|---|---|
| systemd user timer (preferred) | `deploy/systemd/bridge-collect-dash.{service,timer}` | user systemd manager is available |
| cron fallback | `deploy/cron/bridge-collect-dash.cron` -> `/etc/cron.d/bridge-collect-dash` | no user manager |

`deploy/collect-dash-cron/deploy-ensure.sh` is the single deploy entrypoint.
It probes `systemctl --user show-environment`; only when that fails does it
install the cron file. Installation is idempotent (`--ensure`):

- target missing: create once;
- target already byte-identical: silent no-op;
- target exists with different content: conflict, never overwritten
  (audit the diff, then use `--enable` explicitly).

A failed write, a failed `systemctl --user enable --now`, or an inactive timer
is a deployment error. There is no success line and no silent fallback after
the systemd path was chosen: the deploy scripts run with `set -e` and stop.

Production has exactly one collector: this external per-minute schedule.
The dash deployment entrypoints (`compose.control.yml`,
`run-control-docker.sh`, `bridge-dash.service`, `dash-keepalive.sh`,
`containers.spec.json`) do not pass `-collect-interval`/`-collect-timeout`.
Those flags default to 0 (off) and remain a manual diagnostic opt-in only;
`cmd/bridge/dash_deploy_test.go` guards the deployment files against
re-enabling a second in-process collector on a rebuilt host.

## No double run (migration order)

1. Install/activate the new scheduler and prove it is fresh:
   `install.sh --check` (or `scripts/verify-collect-cron-freshness.py`).
   Freshness is read from the DB, not from the presence of a file:
   - dash reads `source_observations` (components/leases/sessions/events);
   - keeper reads `pool_watermark` (supply watermark written in the same
     collect pass).
2. Only after step 1, remove the old scheduler. In the systemd path the
   deploy wrapper removes the managed `/etc/cron.d/bridge-collect-dash` after
   the timer is active. `--keep-cron` opts out for a manual window.
3. Hand-installed crontab lines are never deleted automatically. After step 1,
   `install.sh --adopt-crontab` backs up the crontab and removes only active
   `collect-dash` lines (all other lines are kept). A missing new scheduler,
   an inactive timer, or an unreadable crontab makes it refuse.

`--check` fails when both the timer and the managed cron file exist (dual
scheduler), and when a hand-installed crontab entry is still present.

## Escape switch

`BRIDGE_COLLECT_DASH_CRON_DISABLED=1|true|yes|on` removes the managed target
and stays off; unset/0/false/no/off keeps it enabled. The switch is applied by
the installer at deploy time (the cron file cannot read env). `deploy-ensure.sh`
forwards the variable explicitly through sudo (`sudo env ...`) so sudo's
`env_reset` cannot silently drop it; `--check` is read-only and does not invoke
sudo, so it inspects the invoking user's crontab/systemd state.

## Registration surface

- schema: none; reuse the existing `source_observations` and `pool_watermark`.
- registry: `docs/lifecycle-registry.md` env row, workaround row, kill-switch.
- env: `BRIDGE_COLLECT_DASH_CRON_DISABLED` (deploy-time escape);
  `BRIDGE_DASH_COLLECT_INTERVAL`/`BRIDGE_DASH_COLLECT_TIMEOUT` are manual dash
  diagnostics only and must not be set by deployment artifacts (single
  external collector).
- dual-write: timer vs cron file (check fails), hand crontab (warn/adopt).
- conflict surface: `internal/dash` read-side lanes may change dash readers,
  not this schedule wiring.

## Rollback

- systemd: `install.sh --disable --systemd-dir ~/.config/systemd/user` then
  `systemctl --user daemon-reload`.
- cron: `install.sh --disable` (removes only the managed file).
- restore a hand crontab from the backup printed by `--adopt-crontab`.
