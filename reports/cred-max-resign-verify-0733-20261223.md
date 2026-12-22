# CRED-MAX-RESIGN-VERIFY-0733-DONE — settlement

Status: **settled, awaiting merge** (not complete until merged).

- Task: `CRED-MAX-RESIGN-VERIFY-0733`
- Branch: `fix/cred-max-resign-verify-0733-20261223`
- Base: `origin/main` @ `493e724` (`Merge pull request #68 from stickland1101/beta`)
- Isolated clone: `/work/bridge-credmax0733-a2f7945a`
- Session tmp: `/tmp/credmax0733-a2f7945a`
- Marker: `CRED-MAX-RESIGN-VERIFY-0733-DONE`
- Scope: **one slice only** of the pre-resign final check: **expiry actual read**.
  The runbook-executability slice (beyond the smoke below) and the
  failure re-dispatch-path slice were **NOT** exercised and remain `UNKNOWN`.

## Gate0 and isolation

| Gate | Result | Evidence |
| --- | --- | --- |
| Lease-host landing | PASS | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214` in the live lane env; workspace control host `hcss-ecs-47d5` with `/home/collin -> /work` mapping |
| `/work/bridge` is a git repo | PASS (read-only reference) | `main@493e724`; shared checkout was dirty (`M cmd/bridge/flags.go`, `M cmd/bridge/relay.go`, `M internal/dash/session_reconcile_test.go`, `M internal/relay/relay.go`, untracked `.bridge-preserve/`, `.pi/mcp.json`) and was never written |
| Remote via `insteadOf` -> broker | PASS | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; github/cnb `insteadOf` rewrites present in global and repo config |
| Disk >= 20G | PASS | `/work` overlay 108G total, 105G available at probe time |
| Isolated workspace | PASS | unique-suffix clone `/work/bridge-credmax0733-a2f7945a`; session-only tmp `/tmp/credmax0733-a2f7945a`; no shared checkout used |
| Hostname evidence | NOTE | hostname `c9dd51f89371` is 12 hex, but that alone is **not** treated as sandbox proof. The isolation claim rests on the workspace mapping, the unique clone/tmp paths, and the absence of writes to `/work/bridge`. |

No `/work`-missing or checkout-missing path was hit; no manual `insteadOf`
injection was needed. Clone used the broker-backed remote only (no anonymous
direct `github.com` access). No credential value appears in this report or in
any log. No branch was deleted; no push to `main`/`beta` was attempted.

## Runbook manifest re-check (先核其清单)

Source: `fix/cred-max-resign-runbook-20261223` @ `898e3dc`
(`docs/cred-max-resign-runbook-20261223.md`,
`reports/cred-max-resign-runbook-20261223.md`). The settlement was treated as
a claim list and each item was re-read against the repo/live state.

| Manifest item | Claim | Observed | Verdict |
| --- | --- | --- | --- |
| Branch head | `898e3dc` | `git ls-remote` -> `898e3dc5d40a...` | MATCH |
| Base | `main@493e724` | `origin/main` still `493e724` | MATCH (main unchanged) |
| Path set | four additive paths only | `git diff --name-status main..branch` -> `A` docs runbook, `A` settlement report, `A` probe, `A` probe tests | MATCH |
| Registry surface | `BRIDGE_CRED_MAX_EXPIRES` row exists | `docs/lifecycle-registry.md:45` (and `BRIDGE_CRED_EXPIRES` at `:44`) | MATCH |
| Referenced docs | stage6 + dispatch-lane-env exist | both present under `docs/` | MATCH |
| Env contract | seven required `BRIDGE_CRED_*` keys | process env 7/7, no duplicates; `/tmp/.colab-lab/cred-broker/lane.env` 7/7, no duplicates | MATCH (values not printed) |
| Dual-write surface | none; probe read-only | probe header says it never renews/bootstraps/revokes/issues/writes; only network call is `GET <broker>/healthz` (`urllib.request.Request(..., method="GET")`) | MATCH |
| Conflict surface | no overlap with in-flight cred branches | `fix/cred-direct-canary-r2-20261223` advanced `de6b81a` -> `db6646c`; fetched and path-checked: **no overlap** with the runbook's four paths. Other recorded heads unchanged (`e11d84b`, `92dd37c`, `3ebd636`, `8689105`) | MATCH; one stale head in the old table, no conflict |
| Schema | none | no database/wire/config schema in the four paths | MATCH |
| Probe tests | 17 hermetic tests | re-ran from `898e3dc`: `Ran 17 tests in 0.569s` / `OK` | MATCH |

The runbook settlement's isolated clone (`/work/bridge-credmax-8b8779c1`) was
**not** reused; this session used its own clone/tmp.

## Selected slice: expiry actual read (到期实读)

Observed live at `2026-12-22T23:52-23:54Z` (CST `2026-12-23 07:52-07:54`).
Metadata only; token values were never printed.

| Source | ID | LANE | LEASE | EXPIRES | MAX_EXPIRES |
| --- | --- | --- | --- | --- | --- |
| Session process env | `87fe0b529d1a` | `a2f7945a` | `lease-cred-prod-20261214` | `2026-12-23T00:49:44Z` (+3364s at probe) | `2026-12-23T04:12:01Z` (+15501s at probe) |
| `/tmp/.colab-lab/cred-broker/lane.env` | `0dfefbd8fcef` | `lane-cred-prod` | `lease-cred-prod-20261214` | `2026-12-22T23:52:18Z` (**expired 81s at probe**) | `2026-12-23T04:12:01Z` |
| Task prose | - | - | - | - | `2026-12-23 10:05:52 CST` = `2026-12-23T02:05:52Z` |

Facts:

- The broker was reachable and healthy during the read:
  `PASS broker.health healthz http=200 ok=true`.
- The live process env is still inside both leads: EXPIRES > 300s and
  MAX_EXPIRES > 900s. Probe: `SUMMARY result=WARN
  disposition=PROCEED_WITH_WARNINGS pass=8 warn=4 fail=0` (warnings are the
  expected executor-mode local-renew absences).
- The lane env file is a **different identity** and its capability is already
  expired: probe `FAIL lane_env.expires class=expired capability expired 81s
  ago` and `FAIL sources.identity class=identity_mismatch process_env differs
  from lane_env for keys: BRIDGE_CRED_TOKEN,BRIDGE_CRED_EXPIRES,BRIDGE_CRED_ID,BRIDGE_CRED_LANE`
  -> `SUMMARY result=FAIL disposition=HOLD pass=13 warn=4 fail=2`.
- The prose MAX and the live MAX still disagree by `+7569s`; pinning the prose
  value gives `FAIL process_env.max_source class=time_source_conflict
  expected_max=2026-12-23T02:05:52Z live_max=2026-12-23T04:12:01Z delta_s=+7569`
  -> `SUMMARY result=FAIL disposition=HOLD pass=8 warn=4 fail=1`.
- **Authoritative MAX is UNKNOWN** until the owner confirms which source is
  authoritative (runbook section 1/5). No value was rounded or chosen ad hoc.
- No renew, bootstrap, issue, revoke, `end`, or lane-file write was performed.

`cred:8181` note: **UNKNOWN**. `ss -ltnp` shows no listener on port 8181 in
this executor, and no reference to `8181` was found in the workspace manifests
or searched docs. `BRIDGE_CRED_URL` points at the broker host
`code.stickland.top` (path omitted). What `cred:8181` denotes cannot be
established from this host, so it is not assumed to be the broker.

## Smoke (real CLI, not unit/build only)

Module: `scripts/cred-resign-window-probe-20261223.py` from `898e3dc`
(read-only probe). Extracted with `git show` into `/tmp/credmax0733-a2f7945a`
as 0600 files (probe kept its original filename so the test import resolves).
All commands run from `/tmp/credmax0733-a2f7945a` with
`TMPDIR=/tmp/credmax0733-a2f7945a`.

```sh
python3 -m py_compile cred-resign-window-probe-20261223.py test_probe.py
# rc=0

TMPDIR=/tmp/credmax0733-a2f7945a python3 test_probe.py
# rc=0
# Ran 17 tests in 0.569s
# OK

python3 cred-resign-window-probe-20261223.py --process-only --check-broker
# rc=0
# PASS process_env.expires expires in 3364s > lead 300s (expires=2026-12-23T00:49:44Z)
# PASS process_env.max MAX in 15501s > lead 900s (max=2026-12-23T04:12:01Z)
# PASS broker.health healthz http=200 ok=true
# SUMMARY result=WARN disposition=PROCEED_WITH_WARNINGS pass=8 warn=4 fail=0

python3 cred-resign-window-probe-20261223.py \
  --env-file /tmp/.colab-lab/cred-broker/lane.env --check-broker
# rc=1
# FAIL lane_env.expires class=expired capability expired 81s ago (expires=2026-12-22T23:52:18Z)
# FAIL sources.identity class=identity_mismatch process_env differs from lane_env for keys: BRIDGE_CRED_TOKEN,BRIDGE_CRED_EXPIRES,BRIDGE_CRED_ID,BRIDGE_CRED_LANE
# PASS broker.health healthz http=200 ok=true
# SUMMARY result=FAIL disposition=HOLD pass=13 warn=4 fail=2

python3 cred-resign-window-probe-20261223.py --process-only \
  --expected-max 2026-12-23T02:05:52Z --check-broker
# rc=1
# FAIL process_env.max_source class=time_source_conflict expected_max=2026-12-23T02:05:52Z live_max=2026-12-23T04:12:01Z delta_s=+7569; pin the live broker-issued value only after owner confirmation
# SUMMARY result=FAIL disposition=HOLD pass=8 warn=4 fail=1
```

Read-only binary context: `/usr/local/bin/bridge --version` -> `bridge 4c29f40`
(rc=0). That binary predates the renewal `id`/rotated-token response fix on
`fix/cred-resign-max-verify-20261223@8689105` (carried-over dependency, not
re-proved here). `bridge cred doctor` was not part of this one-slice run.

## Registry, env, dual-write, conflict, schema (登记面)

- **Registry:** none added or changed by this slice. The existing
  `BRIDGE_CRED_MAX_EXPIRES` / `BRIDGE_CRED_EXPIRES` rows in
  `docs/lifecycle-registry.md` were verified, not edited.
- **Env:** no new env vars. The probe reads the seven required
  `BRIDGE_CRED_*` keys plus optional local-renew keys
  (`BRIDGE_CRED_LEASE_BOOTSTRAP`, `BRIDGE_CRED_ADMIN_SOCKET`,
  `BRIDGE_CRED_LEASE_SPEC`, `BRIDGE_CRED_LEASE_ENV_FILE`,
  `BRIDGE_CRED_LEASE_TOKEN_FILE`). No value was written or logged.
- **Dual-write surface:** none. The probe is read-only (`GET /healthz` only
  with `--check-broker`); tests write only under tempfile dirs. This branch
  changes no production file, only adds this report.
- **Conflict surface:** one additive path,
  `reports/cred-max-resign-verify-0733-20261223.md`; no shared code, script,
  config, or runbook path is modified. Base `main@493e724` is unchanged. The
  runbook branch remains unmerged at `898e3dc`.
- **Schema:** none. No database, wire, config, or validation schema changed;
  the probe's JSON document is ephemeral diagnostic output.

## New-issues section

**No new issue class.** Carried-over N1 (MAX source conflict + process/lane
env identity mismatch) was re-confirmed and escalated by this read: the
`lane.env` capability is now already expired (`23:52:18Z`, 81s past at probe)
while the process env remains valid to `00:49:44Z`. Impact: renewing from the
lane file is terminal, and mixing the two sources can renew the wrong
identity. Recommendation: owner confirms the authoritative live
broker-issued MAX and the target lane identity before scheduling the resign;
do not renew from `lane.env` as-is.

`lane_notify` milestone sent: lane
`cred-max-resign-verify-0733-20261223`, seq 1,
`2026-12-22T23:55:52Z`, path
`/home/collin/.local/state/bridge/lane-inbox/cred-max-resign-verify-0733-20261223/1-milestone-20261222T235552Z.json`.

## UNKNOWN / not run

- Authoritative MAX value (owner confirmation pending; prose vs live differ).
- Meaning of `cred:8181` (no listener and no reference on this host).
- Authority/staleness of `/tmp/.colab-lab/cred-broker/lane.env` (identity
  mismatch; expired at read time).
- Failure re-dispatch path: not exercised in this slice.
- Production renewal/bootstrap/resign: not run; no broker admin call made.
