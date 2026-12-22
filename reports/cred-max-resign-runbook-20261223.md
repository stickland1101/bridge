# CRED-MAX-RESIGN-RUNBOOK-DONE — settlement

Status: **settled, awaiting merge**.

- Task: `CRED-MAX-RESIGN-RUNBOOK-DONE`
- Branch: `fix/cred-max-resign-runbook-20261223` (pushed to origin; checkpoint `48797f3`)
- Base: `origin/main` @ `493e724` (`Merge pull request #68 from stickland1101/beta`)
- Isolated clone: `/work/bridge-credmax-8b8779c1`
- Session tmp: `/tmp/credmax-8b8779c1`
- Marker: `CRED-MAX-RESIGN-RUNBOOK-DONE`

## Gate0 and isolation

| Gate | Result | Evidence |
| --- | --- | --- |
| Lease-host landing | PASS | hostname `85b9a96b6098`; workspace control host `hcss-ecs-47d5` |
| `/work/bridge` is git repo | PASS (read-only reference) | `main@493e724`; untracked `.bridge-preserve/` and `.pi/mcp.json` untouched |
| Remote via `insteadOf` -> broker | PASS | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; github/cnb insteadOf rewrites present |
| Disk >= 20G | PASS | `/work` overlay 108G total, 104G available at probe time |
| Isolated workspace | PASS | clone `/work/bridge-credmax-8b8779c1`; tmp `/tmp/credmax-8b8779c1`; shared checkout never written |
| Clone transport note | PASS | HTTP/2 attempt failed (`INTERNAL_ERROR`/early EOF); succeeded with `git -c http.version=HTTP/1.1 clone --filter=blob:none --single-branch --branch main --depth=1 <broker URL>` |

No `--unshallow`, `--no-filter`, or `--find-object` used. No writes to `/work/bridge`.
Only branch `fix/cred-max-resign-runbook-20261223` was pushed; no branch was
deleted and no forced push was attempted.

## In-flight overlap check

Remote refs inspected at checkpoint (path-level tree comparison because the
clone is blobless/depth 1; whole-tree diffs are not meaningful):

| Remote branch | Head | Path overlap with this slice |
| --- | --- | --- |
| `fix/cred-direct-canary-r2-20261223` (lane 8154) | `de6b81a` | none; left untouched |
| `fix/cred-resign-max-verify-20261223` | `8689105` | none |
| `fix/cred-max-recheck-prep-20261223` | `3ebd636` | none |
| `fix/cred-max-prod-verify-20261223` | `92dd37c` | none |
| `fix/cred-canary-successor-verify-20261223` | `e11d84b` | none |

This slice adds only new files and does not modify shared code, scripts, or
config, so its repo conflict surface is the four new paths below (runbook,
probe, tests, and this settlement report).

## New-issues section

### N1 — MAX expiry source conflict (observed live in this slice; filed via lane_notify)

- Task prose baseline: `2026-12-23 10:05:52 CST` = `2026-12-23T02:05:52Z`.
- Live session process env and `/tmp/.colab-lab/cred-broker/lane.env` snapshot
  at `2026-12-22T23:30Z`: `BRIDGE_CRED_MAX_EXPIRES=2026-12-23T04:12:01Z`
  (`12:12:01 CST`).
- Delta: `+7569s` (live is 2h 06m 09s later).
- Same snapshot showed the session process env and lane env file differ in
  `ID`, `LANE`, token value, and `EXPIRES` (`00:11:34Z` vs `00:12:19Z`):
  separate lane identities until proved otherwise.
- Impact: a resign schedule hard-coded to the prose time fires early or
  against the wrong authority; mixing the two sources can renew with a
  mismatched identity.
- Runbook response: section 1 pins both values; probe fails closed with
  `time_source_conflict` / `identity_mismatch`; section 5 requires owner
  confirmation of the live broker-issued MAX before pinning the schedule.
- Notification: `lane_notify` milestone sent, lane id
  `cred-max-resign-runbook-20261223`, seq 1 (2026-12-22T23:24Z), containing
  this issue. No new issue beyond N1 was found in this slice.

Carried-over dependencies already reported by prior lanes (not new):
deployed `/usr/local/bin/bridge` is `4c29f40`, predating the expiry-alert and
renew `id`/rotated-token fix on `fix/cred-resign-max-verify-20261223@8689105`;
prior prod verification is `FAIL/HOLD` with production renew `UNKNOWN/NOT RUN`.
No production renew/bootstrap/issue/revoke was executed by this slice.

## Deliverables

| Path | Purpose |
| --- | --- |
| `docs/cred-max-resign-runbook-20261223.md` | Fail-first resign-window runbook: source-of-truth pinning, pre-expiry probe, watcher/one-shot renewal steps, bootstrap/resign fallback, rollback points R0-R4, failure classification table |
| `scripts/cred-resign-window-probe-20261223.py` | Read-only probe; PASS/WARN/FAIL + HOLD exit policy; redacts tokens/URL paths; validates env/source identity, timestamps/MAX conflict, file/socket/spec permissions, optional broker `/healthz` |
| `scripts/test-cred-resign-window-probe-20261223.py` | 17 hermetic fail-first tests covering good/bad fixtures, redaction, identity/max conflict, local renew prerequisites, broker health |
| `reports/cred-max-resign-runbook-20261223.md` | This settlement report (registry/env/dual-write/conflict/schema, tests, smoke, new issues N1) |

Runbook coverage: pre-expiry probe (section 3), renewal steps (4.1 watcher,
4.2 one-shot, 4.3 bootstrap/resign), rollback points (4.4), fail-first failure
classification (section 5), post-action verification (section 6). Thresholds:
FAIL when `EXPIRES <= 300s` or `MAX_EXPIRES <= 900s` away (or past).

## Tests

Exact commands (run from `/work/bridge-credmax-8b8779c1`):

```sh
python3 -m py_compile scripts/cred-resign-window-probe-20261223.py scripts/test-cred-resign-window-probe-20261223.py
# rc=0

TMPDIR=/tmp/credmax-8b8779c1 python3 scripts/test-cred-resign-window-probe-20261223.py
# rc=0
# Ran 17 tests in 0.685s
# OK
```

No secrets in fixtures; test token values are synthetic and never asserted in
output except via redaction checks. Secret scan of all four paths:
synthetic/real token value present = false; long raw token literal = false;
unrelated session env prefix present = false.

## Smoke

Module: `scripts/cred-resign-window-probe-20261223.py` (read-only CLI) plus the
deployed read-only `bridge cred doctor`. No production renew/bootstrap/issue/
revoke was run. All commands run from `/work/bridge-credmax-8b8779c1`; never
printed env dumps or raw credential values.

1. Probe, session process env + live broker health (expected PASS/WARN):

```sh
python3 scripts/cred-resign-window-probe-20261223.py \
  --process-only --now 2026-12-22T23:30:00Z --check-broker
# rc=0
# WARN renew.gate ... BRIDGE_CRED_LEASE_BOOTSTRAP is off; relying on external watcher
# WARN renew.admin_socket ... not mounted on this host (external watcher mode)
# WARN renew.spec ... no lease spec configured on this host
# WARN renew.token_file ... BRIDGE_CRED_LEASE_TOKEN_FILE unset
# PASS broker.health healthz http=200 ok=true
# SUMMARY result=WARN disposition=PROCEED_WITH_WARNINGS pass=8 warn=4 fail=0
```

2. Probe, lane env file + task-prose expected MAX (expected fail-first HOLD):

```sh
python3 scripts/cred-resign-window-probe-20261223.py \
  --env-file /tmp/.colab-lab/cred-broker/lane.env \
  --now 2026-12-22T23:30:00Z \
  --expected-max 2026-12-23T02:05:52Z --check-broker
# rc=1
# PASS lane_env.file /tmp/.colab-lab/cred-broker/lane.env mode=0600 regular
# FAIL lane_env.max_source class=time_source_conflict expected_max=2026-12-23T02:05:52Z live_max=2026-12-23T04:12:01Z delta_s=+7569
# FAIL sources.identity class=identity_mismatch process_env differs from lane_env for keys: BRIDGE_CRED_TOKEN,BRIDGE_CRED_EXPIRES,BRIDGE_CRED_ID,BRIDGE_CRED_LANE
# PASS broker.health healthz http=200 ok=true
# SUMMARY result=FAIL disposition=HOLD pass=14 warn=4 fail=2
```

3. Deployed read-only doctor (captured to temp, only safe summary printed):

```sh
/usr/local/bin/bridge --version
# rc=0
# bridge 4c29f40

/usr/local/bin/bridge cred doctor -json -capability-only -no-broker > /tmp/credmax-8b8779c1/doctor.json
# rc=0; stderr bytes=0
# doctor_summary {"mode": "full", "ok": true, "ready": true, "version": "4c29f40"}
# token_leak=false; unrelated session secret prefix leak=false
```

Smoke interpretation: the probe's recommended path works end-to-end against
the real broker health endpoint and real lane metadata without printing
secrets, and correctly holds on the live MAX/identity conflict (N1). The
installed binary is stale (`4c29f40`), so the runbook explicitly requires
confirming/merging the renewal response fix before one-shot renewal; this is a
documented carried-over dependency, not a failure of this runbook slice.

## Registry, env, dual-write, conflict, schema

- **Registry:** none added or changed. Documentation/registry surfaces
  referenced by the runbook already exist: `docs/lifecycle-registry.md`
  (`BRIDGE_CRED_MAX_EXPIRES` env row), `docs/cred-broker-stage6-20261214.md`
  (denial codes/status map), `docs/cred-dispatch-lane-env-20261214.md`
  (seven-key env contract), `internal/credtools/doctor.go` (feature dispatch
  env), `internal/credtools/lease.go` (lease env names). This slice modifies
  none of them.
- **Env:** no new env vars. Probe reads existing keys: the seven required
  `BRIDGE_CRED_URL`, `BRIDGE_CRED_TOKEN`, `BRIDGE_CRED_EXPIRES`,
  `BRIDGE_CRED_MAX_EXPIRES`, `BRIDGE_CRED_ID`, `BRIDGE_CRED_LANE`,
  `BRIDGE_CRED_LEASE`; optional local prereq keys
  `BRIDGE_CRED_LEASE_BOOTSTRAP`, `BRIDGE_CRED_ADMIN_SOCKET`,
  `BRIDGE_CRED_LEASE_SPEC`, `BRIDGE_CRED_LEASE_ENV_FILE`,
  `BRIDGE_CRED_LEASE_TOKEN_FILE`. No env rows
  added; no values written or logged.
- **Dual-write surface:** none. Probe is read-only (`GET /healthz` only with
  `--check-broker`); tests write only under tempfile dirs. Runbook describes
  existing atomic watcher/manual swap behavior and rollback backups but
  implements no production writes and changes no broker/proxy behavior.
- **Conflict surface:** four additive paths only; path-level check against
  the five in-flight cred branches shows no overlap; no shared files modified;
  no expected merge conflict with `main@493e724`.
- **Schema:** none. No database, wire, config, or validation schema changed.
  The probe's `--json` document is ephemeral diagnostic output (summary +
  check `name/status/class/detail`), not persisted or consumed by services.
