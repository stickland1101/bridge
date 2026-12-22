# CRED-MAX-RECHECK-PREP-20261223

- Lane/branch: `fix/cred-max-recheck-prep-20261223`
- Marker: `CRED-MAX-RECHECK-PREP-DONE`
- Nature: **prep/evidence + fail-first acceptance script only**. No production
  code/config change, no broker admin call, no renew/issue/revoke, no branch
  deletion, no push to `main`/`beta`.
- Base: `origin/main = 12e81210` (cloned through the capability broker).
- Isolated checkout: `/work/bridge-credmax-58baf261` (unique suffix; shared
  `/work/bridge` untouched).
- Session temp dir: `/tmp/credmax-session/run.GCWmegHa`.
- Read-only status snapshot (UTC): `2026-12-22T20:00Z` (approx; `date -u` at run).
- Credential handling: only key names, value lengths, timestamps and
  `scheme://host` were read/printed. No token, key or URL path appears here.

## 1. Gate0 (positive evidence, not hostname alone)

| Gate | Evidence | Verdict |
|---|---|---|
| lease host / sandbox | `hostname=6e0505822068`; 12-hex name is **not** accepted alone. `workspace_info` maps control `/home/collin` -> executor `/work`; control host `hcss-ecs-47d5` is a control-plane name, not this executor. `/work` exists and is writable. | PASS |
| `/work/bridge` is a git repo | `git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge`; `HEAD=main@12e81210`. | PASS |
| broker remote via insteadOf | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/` (and `git@github.com:`), plus CNB rewrites. `credential.helper=!cred-git-helper`. | PASS |
| disk >= 20G | `df -h /work` -> overlay 108G total, **106G available** (3% used). | PASS |
| isolated clone | `git clone <broker origin> /work/bridge-credmax-58baf261` rc=0; new branch from `12e81210`. No anonymous GitHub access, no shared checkout. | PASS |

## 2. Read-only lane.env / cred status evidence

Primary observed file (documented lane path is
`$HOME/.local/state/bridge/cred-broker/lane.env`; on this executor the only
`lane.env` found is `/tmp/.colab-lab/cred-broker/lane.env`):

```bash
stat -c 'mode=%a owner=%U:%G size=%s mtime=%y' /tmp/.colab-lab/cred-broker/lane.env
# mode=600 owner=root:root size=306 mtime=2026-12-22 19:40:45.495017197 +0000
# key names only (values never read out):
sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' /tmp/.colab-lab/cred-broker/lane.env | sort
# BRIDGE_CRED_EXPIRES BRIDGE_CRED_ID BRIDGE_CRED_LANE BRIDGE_CRED_LEASE
# BRIDGE_CRED_MAX_EXPIRES BRIDGE_CRED_TOKEN BRIDGE_CRED_URL
```

Observed facts (no secret values):

| Fact | lane.env file | Process env (this session) |
|---|---|---|
| `BRIDGE_CRED_*` key count | 7, no duplicates, none empty | 7 names |
| token shape | `cbt_` prefix, len=47, no whitespace | present (value not compared in report) |
| broker URL | `scheme=https host=code.stickland.top` (path not printed) | same |
| `BRIDGE_CRED_EXPIRES` | `2026-12-22T20:33:30Z` | `2026-12-22T20:54:46Z` |
| `BRIDGE_CRED_MAX_EXPIRES` | `2026-12-23T03:13:29Z` | `2026-12-23T03:13:29Z` (same) |
| `BRIDGE_CRED_LEASE` | same value as process env (compared in memory) | same |
| `BRIDGE_CRED_TOKEN` / `_ID` / `_LANE` | **differ** from process env (values not printed) | **differ** |
| companion `lease.token` | absent beside `lane.env` | n/a |
| file mode | `600` (no group/other bits) | n/a |

Sibling files in the same directory (`lane-colab-lab.env`, `lane-newapi.env`,
`lane-okx.env`, `lane-one-agent.env`) were **not read**, only listed by name.
A name-only comparison (values never printed) shows all share
`MAX_EXPIRES` around `2026-12-23T03:13:31Z` but have a different lease from
this session; `lane.env` is the only file sharing this session's lease and MAX.

## 3. Time discrepancy (task statement vs observed)

- Task statement: cred MAX expires `2026-12-23 10:05:52 CST`.
- Interpreted as China Standard Time (UTC+8): `2026-12-23T02:05:52Z`.
- Observed live MAX: `2026-12-23T03:13:29Z` = `2026-12-23 11:13:29 CST`.
- Difference: observed is **+1h07m37s later** than the stated time.
- `CST` as US Central (UTC-6) would be `2026-12-23T16:05:52Z`, which is later
  than every observed MAX and is therefore not consistent with the live files.

Conclusion: the stated time is stale relative to the current lease snapshot
(or refers to a different/earlier lease). The script/report use the live
`MAX_EXPIRES` value, not the prose time; this needs an owner answer before a
scheduled re-sign window is pinned (new issue N1).

## 4. Re-sign precondition checklist

| # | Precondition | Check | Verdict |
|---|---|---|---|
| 1 | lane env file readable, private | regular file, mode 600 | PASS |
| 2 | seven-key contract, no duplicates/empties | exactly 7 `BRIDGE_CRED_*`, required set complete | PASS |
| 3 | capability token shape | `cbt_` prefix, len 47, no whitespace (value not printed) | PASS |
| 4 | broker data-plane host | `https://code.stickland.top` | PASS |
| 5 | timestamps parse, order sane | `EXPIRES <= MAX_EXPIRES` | PASS |
| 6 | MAX not elapsed | MAX remaining `26016s` (> 7200s lead) | PASS |
| 7 | current capability still valid | EXPIRES remaining `2017s` (~34 min) | PASS (near expiry) |
| 8 | process env and lane.env describe the same capability | MAX/LEASE/URL agree; TOKEN/ID/LANE differ | **FAIL (fail closed)** |
| 9 | git helper installed | `credential.helper` -> capability helper | PASS |
| 10 | GitHub -> broker rewrite | `insteadOf https://github.com/` present | PASS |
| 11 | broker health (read-only) | `GET https://code.stickland.top/v1/cred/healthz` HTTP 200 `{"ok":true}` | PASS |
| 12 | companion lease token | no `lease.token` beside `lane.env` | WARN |
| 13 | output redaction | token not present in script output (in-memory check) | PASS |
| 14 | actual re-sign (renew/bootstrap) | **not executed**: this lane must not change production cred state | NOT RUN |

Re-sign readiness: **HOLD**. All MAX/lease/time/broker preconditions pass, but
the on-disk `lane.env` identity disagrees with the live process env, so an
operator must decide which capability is authoritative before any re-sign.
No re-sign was performed, so post-re-sign state is UNKNOWN.

## 5. Fail-first script

Added `scripts/acceptance-cred-max-recheck-prep-20261223.sh` (read-only,
never prints token/key/URL path).

- `--mode preflight` (default): checks the checklist above on a real env file.
  Exit 0 = no FAIL (WARN allowed), 1 = at least one FAIL, 2 = usage/setup.
- `--mode self-test`: builds synthetic fixtures under the session TMPDIR and
  asserts every bad fixture **fails** while the good fixture passes. Fixtures
  use fake `cbt_fixture...` values only; no real credential is read.
- Flags: `--env-file PATH`, `--resign-lead SECONDS`, `--no-broker`,
  `--no-process-env`, `--quiet`. No new environment variable is introduced.

Real run (sanitized, no values):

```bash
cd /work/bridge-credmax-58baf261
TMPDIR=/tmp/credmax-session/run.GCWmegHa \
  ./scripts/acceptance-cred-max-recheck-prep-20261223.sh --mode self-test
# PASS good-fixture ... PASS max-elapsed ... (9 cases)
# SELFTEST PASS 9/9 fixtures behaved fail-first
# rc=0

TMPDIR=/tmp/credmax-session/run.GCWmegHa \
  ./scripts/acceptance-cred-max-recheck-prep-20261223.sh \
    --env-file /tmp/.colab-lab/cred-broker/lane.env
# PASS env-perm mode=600 ...
# PASS token-shape cbt_ prefix, len=47, no whitespace
# PASS expiry-parse expires=2026-12-22T20:33:30Z max=2026-12-23T03:13:29Z
# PASS resign-window MAX remaining 26016s > lead 7200s
# PASS capability-expiry EXPIRES remaining 2017s
# FAIL process-env 3 key(s) differ from lane.env (values not printed)
# WARN lease-token-file no lease.token beside lane.env ...
# PASS broker-health GET https://code.stickland.top/v1/cred/healthz HTTP 200
# PASS redaction no token value in output
# SUMMARY pass=15 warn=1 fail=1
# rc=1
```

The preflight's rc=1 is intentional fail-closed behavior for the identity
conflict in checklist #8, not a script error. Self-test proves the checker
really fails on bad input (max elapsed, max<expires, missing key, bad token,
bad broker host, duplicate key, insecure mode, missing file) and passes good
input.

## 6. Smoke section (module / exact command / sanitized result)

| Module | Exact command | Result |
|---|---|---|
| shell syntax | `bash -n scripts/acceptance-cred-max-recheck-prep-20261223.sh` | `rc=0` |
| fail-first checker | `./scripts/acceptance-cred-max-recheck-prep-20261223.sh --mode self-test` (session TMPDIR) | `SELFTEST PASS 9/9`, `rc=0` |
| checker on live lane env | `./scripts/acceptance-cred-max-recheck-prep-20261223.sh --env-file /tmp/.colab-lab/cred-broker/lane.env` | `pass=15 warn=1 fail=1`, `rc=1` (identity conflict, see #8) |
| real cred CLI | `bridge cred doctor -json -capability-only` (installed `bridge 4c29f40`) | `rc=0`, `ok=true ready=true mode=full`; checks env 7/7, helpers, gitconfig, broker-remote, staged-pat, static-token-env, version, broker healthz HTTP 200 |
| broker health | `curl -sS -o /dev/null -w '%{http_code}' https://code.stickland.top/v1/cred/healthz` | `200` |
| Go tests | `go test ./internal/credtools ./internal/credbroker ./internal/credgate -count=1` | see §7 (run in session TMPDIR) |

No unit/build result is presented as an end-to-end smoke: the real CLI
(`bridge cred doctor`) and the real broker health endpoint were invoked above.

## 7. Test log

`go test ./internal/credtools ./internal/credbroker ./internal/credgate -count=1`
was run in the isolated checkout with `TMPDIR=/tmp/credmax-session/run.GCWmegHa`
(`rc=1` overall):

```text
--- FAIL: TestCredDoctorBootstrapSubprocess (120.06s)
    doctor_bootstrap_test.go:273: build real bridge for subprocess test: signal: killed
FAIL	github.com/stickland1101/bridge/internal/credtools	130.051s
ok  	github.com/stickland1101/bridge/internal/credbroker	215.773s
ok  	github.com/stickland1101/bridge/internal/credgate	2.192s
```

The single failure is the test's own 2-minute `go build ./cmd/bridge` subprocess
timeout on a cold build cache (`context.WithTimeout(..., 2*time.Minute)` in
`doctorTestBuildBridge`), not a code assertion. Isolated retry with a warm
cache and a 10-minute test timeout:

```text
$ go test ./internal/credtools -run '^TestCredDoctorBootstrapSubprocess$' -count=1 -timeout 10m
ok  	github.com/stickland1101/bridge/internal/credtools	44.310s   # rc=0
```

No test result is hidden: the cold-cache timeout is recorded as FAIL above,
and the retry PASS is recorded separately.

## 8. Registry / surface checklist (登记面清单)

| Surface | Change | Reason |
|---|---|---|
| registry | **none** | No production behavior, lifecycle item or owner change; this lane adds a read-only report/script. No `docs/lifecycle-registry.md` row is warranted. |
| env | **none new** | No new env var. The script reads the existing `BRIDGE_CRED_*` names and optional `BRIDGE_CRED_LEASE_ENV_FILE`; it writes nothing. |
| dual-write | **none** | No store/table write path; read-only file and git-config inspection. |
| conflict surface | **none for merge** | Only new files; no shared code region. Operational conflict: `lane.env` vs process env capability identity (N2), not a git conflict. |
| schema | **none** | No DB/DDL/schema version change. |

## 9. New issues

- **N1 - stated MAX time is stale/mismatched**: task says
  `2026-12-23 10:05:52 CST`; live MAX is `2026-12-23T03:13:29Z`
  (`11:13:29 CST`), +1h07m37s. Evidence: lane.env and process env both carry
  the live value; all sibling lane files are ~03:13:31Z. Impact: a re-sign
  scheduled from the prose time would fire ~1h early (safe but surprising) or
  be judged already-missed under a different CST reading. Suggestion: pin the
  window from live `MAX_EXPIRES` and have the owner confirm the CST timezone
  and source of the stated timestamp.
- **N2 - lane.env and process env disagree on capability identity**:
  `TOKEN`, `ID`, `LANE` differ; `URL`, `LEASE`, `MAX_EXPIRES` agree;
  `EXPIRES` in process env is newer. Impact: a re-sign that reads lane.env
  could act on a different lane/capability than the live session. Suggestion:
  before re-sign, refresh lane.env from the authoritative lease watcher or
  explicitly select the source; do not mix the two.
- **N3 - `bridge cred doctor` does not check expiry**: it reports
  `ok=true ready=true` (rc=0) while EXPIRES is only ~34 min away and without
  comparing lane.env; it also ignores MAX. Re-confirmed from the earlier
  CRED-RESIGN-REFRESH-E2E report. Suggestion: add expiry/MAX and on-disk
  lane.env consistency checks (the new script is a stopgap).
- **N4 - no companion `lease.token`**: `/tmp/.colab-lab/cred-broker/lane.env`
  has no `lease.token` beside it (the documented cred-lease pair is
  lane.env + lease.token). Seven-key capability git still works, but a
  renew path that expects the token file may fail. Suggestion: confirm the
  re-sign path used (renew via lease id vs cred-lease watcher) before cutover.
- **N5 - no `/work/.local/state/.../lane.env`**: the documented control path
  is absent on this executor; only `/tmp/.colab-lab/cred-broker/lane.env`
  exists. Impact: scripts using the documented default path see "missing"
  here. Suggestion: pass `--env-file` explicitly in the sandbox, or provision
  the documented path.

## 10. UNKNOWN / not verified

- Actual re-sign against the production broker: **UNKNOWN / NOT RUN** (lane
  must not change production cred state).
- Post-re-sign MAX/EXPIRES and whether renew or bootstrap is used: UNKNOWN.
- Whether `lane.env` or process env is authoritative for this session: open
  (N2).
- Full production deploy canary: out of scope.

## 11. Settlement

Prep artifacts are committed and pushed on the fix branch only. This is a
settlement **pending merge**, not a claim that the re-sign was performed or
that the lane is complete. Re-sign readiness remains **HOLD** on N2.
