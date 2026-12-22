# cred MAX production renewal-path verification (CRED-MAX-PROD-VERIFY-DONE)

- Status: **FAIL / HOLD (read-only verification); production real renew = UNKNOWN / NOT RUN**
- Lane/branch: `fix/cred-max-prod-verify-20261223`
- Base: `main@493e724` (isolated clone `/work/bridge-credmaxprod`, session tmp `/tmp/credmaxprod-a676dc7e`)
- Marker: `CRED-MAX-PROD-VERIFY-DONE`
- Snapshot time (UTC): `2026-12-22T21:35:09Z` (live checks); report written `2026-12-22T21:45Z` approx.
- Credential handling: only key names, lengths, sha256-12 fingerprints, timestamps, scheme/host and paths appear here. No token/key/secret value (broker base URL and non-secret key names/paths only).

## 1. Gate0 (positive evidence)

| Gate | Evidence | Verdict |
|---|---|---|
| lease host / sandbox | `hostname=98ae976dd658` (12-hex alone NOT accepted); `workspace_info` maps control `/home/collin` -> executor `/work`; root, `overlay 108G total / 106G avail`. | PASS |
| `/work/bridge` git repo | `git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge`; shallow `main@493e724` with untracked `.pi/mcp.json` (untouched). | PASS |
| broker remote / insteadOf | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; global+`/tmp/.gitconfig` rewrite `https://github.com/` and `git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`; `credential.helper=!cred-git-helper`. | PASS |
| disk | `df` overlay 108G total, 106G available (>=20G). | PASS |
| isolated checkout | cloned from broker origin into unique `/work/bridge-credmaxprod`; no shared checkout writes; no anonymous GitHub; no `BRIDGE_CRED_DIRECT_FETCH`. | PASS |

## 2. Read-only production shape (current)

### 2.1 Installed binary and doctor

- `/usr/local/bin/bridge`: 18,342,048 B, mode 755, mtime `2026-12-22T20:57:53Z`, version **`4c29f40`** (old; predates `8689105` expiry-alert / renew id+token fix and this lane's renew-path checks).
- `cred-git-helper` / `cred-lease`: shims exec `/usr/local/bin/bridge cred git-helper|lease`.
- `bridge cred doctor -json` (installed old binary, read-only):
  `ok=true ready=true mode=full version=4c29f40 features=[dispatch-env,git-helper,lease]`;
  checks: `env` 7/7 keys, `helpers`, `gitconfig`, `broker-remote`, `staged-pat` (none), `static-token-env` (none), `version`, `broker` (HTTP 200 healthz).
  **Gaps in old doctor**: no expiry alert, no renewal-path check, no lease token file check, no lane.env-vs-process comparison. A synthetic near-expiry env also passes old doctor with `ok=true ready=true rc=0` (fail-first evidence; fixed only on unmerged `8689105`).
- Old `bridge cred doctor -strict -json -no-broker` on real session env: `ok=true ready=true` (many checks are non-fatal by design; strict makes core checks fatal). New branch binary same command: `ok=true ready=true`, new `renew-path` and `lease-token` checks are `skipped` (external-watcher mode), so no false failure.
- `bridge cred lease renew -lease x -lane y` with bootstrap unset: `cred-lease: disabled (BRIDGE_CRED_LEASE_BOOTSTRAP is off)` rc=0 (inert; no production change).

### 2.2 Caller env keys (session/pi process)

Present (values read only for metadata/length/hash):
`BRIDGE_CRED_URL=https://code.stickland.top/v1/cred`, `BRIDGE_CRED_EXPIRES=2026-12-22T22:26:16Z`,
`BRIDGE_CRED_MAX_EXPIRES=2026-12-23T04:12:01Z`, `BRIDGE_CRED_ID=326c8bd22bfe`,
`BRIDGE_CRED_LANE=a676dc7e`, `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`,
`BRIDGE_CRED_TOKEN` len=47 sha256-12 `326c8bd22bfe` (value not printed); plus `BRIDGE_TRACE_ID=a676dc7e`, `BRIDGE_TASK_ID=a676dc7e`.

Absent from session env (all confirmed): `BRIDGE_CRED_LEASE_ENV_FILE`, `BRIDGE_CRED_LEASE_TOKEN_FILE`,
`BRIDGE_CRED_LEASE_BOOTSTRAP`, `BRIDGE_CRED_ADMIN_SOCKET`, `BRIDGE_CRED_LEASE_SPEC`,
`BRIDGE_CRED_DECLARATION_FILE`, `BRIDGE_CRED_LEASE_VERSION`, `BRIDGE_CRED_CAPABILITY_ONLY`,
`BRIDGE_CRED_EXPIRY_ALERT*`. `HOME=/tmp`.

### 2.3 Process / filesystem observations

- Process tree: pid 1 `/datalab/run.sh`; pid 533 `colab_kernel_launcher`; pid 3615 `bridge serve -connect wss://colab.uglycat.cc/v1/tunnel/register ...` (started 21:03:01Z); pid 15930 `pi` (21:26:17Z). **No `cred-broker`/`cred-lease`/watcher process.**
- `bridge serve` (pid 3615) env carries `BRIDGE_CRED_LEASE_ENV_FILE=/tmp/.colab-lab/cred-broker/lane.env`,
  `BRIDGE_LEASE_STATUS=active`, `BRIDGE_LEASE_EXPIRES_AT=1798012623` (= `2026-12-23T07:57:03Z`, bridge runtime lease deadline, distinct namespace from cred MAX).
- At snapshot `21:35:09Z`: `/tmp/.colab-lab/cred-broker/` mode 700 held five 0600 env files (`lane.env` + lane-colab-lab/newapi/okx/one-agent), all staged ~`21:25:13Z`; **no `lease.token`, no `admin.sock`**.
- `lane.env` (306 B): `EXPIRES=2026-12-22T22:22:06Z`, `MAX=2026-12-23T04:12:01Z`, `ID=0dfefbd8fcef`, `TOKEN` len=47 sha256-12 `0dfefbd8fcef`, `LANE=lane-cred-prod`, `LEASE=lease-cred-prod-20261214`.
- Cross-lane `MAX_EXPIRES`: colab-lab `04:12:03Z`, newapi `04:12:03Z`, okx `04:12:04Z`, one-agent `04:12:03Z` (leases `...-20261216`); seconds-level drift even within same snapshot.
- **During this verification** `/tmp/.colab-lab/cred-broker/` disappeared at `21:38:44Z` (only empty `/tmp/.colab-lab`), then **reappeared at `21:40:56Z`** with five fresh 0600 env files (same ID/token/MAX; `lane.env` EXPIRES refreshed `22:22:06Z` -> `22:32:06Z`). Still no `lease.token`/`admin.sock` on recheck at `21:45:11Z`. Recorded as transient staging/refresh churn (N5); numeric table above is the 21:35Z snapshot unless labeled.
- Search across `/tmp /root /home /work /run /var/run`: no `lease.token`, no `admin.sock`; documented default dirs (`/home/colab/.local/state/...`, `/home/collin/.local/state/...`, `/root/.local/state/...`, `/tmp/.local/state/...`) absent; `/home` only `collin` (700 root) and `ubuntu`.

### 2.4 Renewal call chain (code shape vs live readiness)

- Caller (`/work/colab-lab/harness/gitcred_capability.py`): `ensure_fresh` -> `_renew_via_cli` -> `bridge cred lease renew -lease <BRIDGE_CRED_LEASE> -lane <BRIDGE_CRED_LANE>`; child env passes seven `pairs`, sets `BRIDGE_CRED_LEASE_BOOTSTRAP=1` if absent, resolves `BRIDGE_CRED_ADMIN_SOCKET` (explicit or default candidates). Fallback `_bootstrap_via_cli` needs declaration spec (`BRIDGE_CRED_LEASE_SPEC`/declaration file) plus admin socket. `collect()` picks process env when seven keys present and lane.env `EXPIRES` is not newer; else lane.env.
- CLI (`internal/credtools/lease.go`): `cmdRenew` -> `credbroker.LeaseSession.Renew` POST `/v1/lease/renew` over **0600 unix admin socket**.
- Broker (`internal/credbroker/leasebootstrap.go`): `RenewLeaseForWatcher` checks lease/lane binding, active, renew interval (`renew-too-soon` 429 with `retry_after`), `max_renews`, and hard `max_expires_at` (`renew-cap-reached` 429); **will not pass MAX**.
- Deploy manifest (`deploy/docker/compose.control.yml`, `containers.spec.json`) expects control-plane container `cred-lease` with `BRIDGE_CRED_LEASE_BOOTSTRAP=on`, admin socket, spec, and `/home/bridge/.local/state/bridge/cred-broker/{lane.env,lease.token}` 0600. **Not observable from this executor; prod watcher status UNKNOWN.**
- Live executor has none of the local renewal prerequisites (no admin socket, no spec/declaration, no lease.token, bootstrap unset) -> local self-renew path **FAIL**; only git use of current capability works until EXPIRES. The actual production renew on the control plane was **NOT RUN** (forbidden) and remains **UNKNOWN**.

## 3. Fail-first proofs N1 / N2 / N4

### N1 - MAX / expiry time sources inconsistent (confirmed FAIL)

| Source | MAX / deadline observed | CST (UTC+8) | Delta vs prose |
|---|---|---|---|
| task prose | `2026-12-23 10:05:52 CST` = `2026-12-23T02:05:52Z` | 10:05:52 | baseline |
| `lane.env` + session env live (21:35Z) | `2026-12-23T04:12:01Z` | 12:12:01 | **+2h06m09s** |
| `8689105` report §6 earlier lane.env read | `2026-12-23T03:13:29Z` | 11:13:29 | +1h07m37s |
| `3ebd636` prep report snapshot (20:00Z) | `2026-12-23T03:13:29Z` (live then) | 11:13:29 | +1h07m37s |
| sibling lane envs at same snapshot | `04:12:03Z`..`04:12:04Z` | 12:12:03..04 | drift |
| `bridge serve` `BRIDGE_LEASE_EXPIRES_AT=1798012623` | `2026-12-23T07:57:03Z` | 15:57:03 | different namespace (runtime lease, not cred MAX) |

Also three different `BRIDGE_CRED_EXPIRES` at 21:35Z: session `22:26:16Z`, lane.env `22:22:06Z`, bridge serve `21:52:05Z`; at 21:40:56Z lane.env refreshed to `22:32:06Z` (ID/token/MAX unchanged), so it is now the newest source while session/serve remain older. **Impact**: a disposition schedule pinned to prose or an old snapshot fires/expires at the wrong time; a renew check comparing only process env can miss the on-disk/watcher source. **Suggestion**: treat live broker-issued `MAX_EXPIRES` (from watcher-written lane.env / fresh lease.token) as authoritative, confirm CST meaning and ownership, and record both live MAX and EXPIRES before every action.

### N2 - process env vs lane.env identity mismatch (confirmed FAIL)

| Field | session/pi process env | lane.env | `bridge serve` pid 3615 |
|---|---|---|---|
| TOKEN sha256-12 / len | `326c8bd22bfe` / 47 | `0dfefbd8fcef` / 47 | `0dfefbd8fcef` / 47 |
| ID | `326c8bd22bfe` | `0dfefbd8fcef` | `0dfefbd8fcef` |
| LANE | `a676dc7e` | `lane-cred-prod` | `lane-cred-prod` |
| EXPIRES | `2026-12-22T22:26:16Z` | `2026-12-22T22:22:06Z` | `2026-12-22T21:52:05Z` |
| URL / LEASE / MAX | same | same | same (serve alone has `LEASE_ENV_FILE`) |

This matches the broker's documented one-hop `Derive` behavior (child capability shares lease, gets its own token/id/lane), so it can be legitimate dispatch derivation, **but** it is an unmarked split identity: at 21:35Z `ensure_fresh` would use process env because its EXPIRES was newer, after the 21:40:56Z lane.env refresh it would switch to lane.env (the parent), while this session still holds the child; an operator or script reading lane.env renews/bootstraps a different capability. `doctor` never compares the two. **Impact**: mixed-source renew/resign can act on the wrong lane/token; authority ambiguous. **Suggestion**: document/explicitly select the authoritative source per process; have control-plane watcher refresh lane.env and re-issue child capabilities, and add a read-only consistency indicator before cutover.

### N4 - `lease.token` missing (confirmed FAIL)

- No `lease.token` anywhere under `/tmp /root /home /work /run /var/run`; no `admin.sock`.
- `BRIDGE_CRED_LEASE_TOKEN_FILE` absent from session and lane env; documented default paths absent; observed dir held only 0600 seven-key env files.
- **Impact**: `cmd/acp-remote` lease-mode (`BRIDGE_CRED_LEASE_TOKEN_FILE`) derivation and any local `cred-lease` watcher/token-file consumer cannot work on this host; production lease-mode wiring cannot be confirmed from executor. **Suggestion**: confirm/populate the control-plane watcher outputs (lane.env + lease.token 0600) and surface their paths via existing env; do not store token in lane.env only and assume token-file path works.

## 4. Minimal fix (this branch)

`internal/credtools/doctor.go` adds two read-only checks (no new env var, never reads credential contents or prints values):

1. `renew-path`:
   - `BRIDGE_CRED_LEASE_BOOTSTRAP` off/absent -> `skipped` (external watcher mode; existing lanes stay ready).
   - invalid value -> fatal config error (value not echoed).
   - `on` -> requires absolute `BRIDGE_CRED_ADMIN_SOCKET` path that is an existing **0600 unix socket**; missing/non-absolute/unsafe mode -> `ok=false, fatal=true`, doctor rc=1.
2. `lease-token`:
   - `BRIDGE_CRED_LEASE_TOKEN_FILE` unset -> `skipped`.
   - set -> requires absolute, existing regular file mode **0600**; missing/loose -> `ok=false, fatal=true`, rc=1. Content is never read.

Docs: `docs/cred-dispatch-lane-env-20261214.md` adds the two check semantics. Tests: `internal/credtools/renew_path_test.go` covers default-skip, bootstrap-on/missing socket fail, valid 0600 socket pass, world-writable socket fail, missing/loose/valid lease token.

### 4.1 Fail-first smoke (real CLI, sanitized)

Synthetic env: valid seven keys (`cbt_fixture...`, `https://code.stickland.top/v1/cred`, future EXPIRES/MAX, fixture ID/lane/lease) + `BRIDGE_CRED_LEASE_BOOTSTRAP=on`, no `BRIDGE_CRED_ADMIN_SOCKET`, `BRIDGE_CRED_LEASE_TOKEN_FILE=/nonexistent/fixture/lease.token`.

| Binary | Command | Result |
|---|---|---|
| installed old `4c29f40` | `bridge cred doctor -json -capability-only -no-broker` | **rc=0, ok=true ready=true**, no renew-path/lease-token checks (gap reproduced) |
| branch build | same command | **rc=1, ok=false ready=false**, `renew-path` fatal missing `BRIDGE_CRED_ADMIN_SOCKET`, `lease-token` fatal missing token file |
| branch build | `bridge cred doctor -json -strict -no-broker` on real session env | **rc=0, ok=true ready=true**, renew-path/lease-token skipped (external watcher), no false positive |
| branch build | `env -u BRIDGE_CRED_LEASE_BOOTSTRAP bridge cred lease renew -lease fixture-lease -lane fixture-lane` | rc=0 `cred-lease: disabled (BRIDGE_CRED_LEASE_BOOTSTRAP is off)` |

Unit: `TMPDIR=/tmp/credmaxprod-a676dc7e go test ./internal/credtools -run 'TestDoctorRenewPathAndLeaseToken|TestDoctorHealthyLane|TestDoctorBootstrapGrading' -count=1 -timeout 3m` -> `ok ... 0.011s`. Full relevant packages: `go test ./internal/credtools ./internal/credbroker ./cmd/cred-lease -count=1 -timeout 4m` -> all ok (`credtools 16.484s`, `credbroker 52.433s`, `cred-lease 1.181s`).

## 5. 登记面 (registry / env / dual-write / conflict / schema)

| Surface | Change | Reason |
|---|---|---|
| registry | **none** | Read-only doctor checks + report; no persistent state, DB, lifecycle row or ownership change. |
| env | **no new env var**; reads existing `BRIDGE_CRED_LEASE_BOOTSTRAP`, `BRIDGE_CRED_ADMIN_SOCKET`, `BRIDGE_CRED_LEASE_TOKEN_FILE` in doctor only; defaults unchanged. | Surface renewal prerequisites without changing deploy config. |
| dual-write | **none** | No file/socket/token write; doctor only stats paths; report static. |
| conflict surface | **low**: doctor checks added after `helpers`; `8689105` adds expiry check after env. If both merge, keep both check names (`expiry-alert`, `renew-path`, `lease-token`). Operational: N1/N2 authority conflict remains open. | Report and isolate. |
| schema | **none** | No DB/API schema change; doctor JSON only gains two `checks[]` entries. |

## 6. New issues (also sent via lane_notify)

- **N1 MAX time-source conflict** — symptom: three+ MAX values (prose 02:05:52Z, old snapshot 03:13:29Z, live 04:12:01Z, sibling seconds drift). Evidence §3. Impact: wrong renewal deadline. Suggestion: single authoritative watcher-written source, confirm CST and owner.
- **N2 process env vs lane.env identity mismatch** — symptom: TOKEN/ID/LANE/EXPIRES differ; URL/LEASE/MAX same. Evidence §3. Impact: mixed-source renew/resign risk. Suggestion: explicit authority + refresh watcher output, verify before cutover.
- **N3 installed binary stale** — symptom: `/usr/local/bin/bridge` `4c29f40` lacks expiry-alert (`8689105`) and new renew-path/lease-token checks. Evidence §2.1. Impact: production doctor still false-ready near expiry/without renewal path. Suggestion: merge/release and deploy via normal pipeline (not done here).
- **N4 missing `lease.token`** — symptom: none on host; env path unset; no admin socket/spec. Evidence §2.3. Impact: token-file lease mode/local renew impossible from executor. Suggestion: verify control-plane watcher outputs, provision 0600 token file/path.
- **N5 lane.env staging disappeared then refreshed during verification** — symptom: `/tmp/.colab-lab/cred-broker/{lane.env,...}` present 21:35Z, directory gone 21:38:44Z, recreated 21:40:56Z with lane.env EXPIRES extended (`22:22:06Z` -> `22:32:06Z`), same ID/token/MAX; still no lease.token/admin.sock. Evidence §2.3. Impact: on-disk source moves/switches source under running clients; long jobs can read different env mid-flight. Suggestion: owner identify staging/refresh agent and confirm expected refresh cadence; re-read fresh values before any action.

## 7. Pre-expiry disposition checklist (到期前处置清单)

Snapshot reference: live at 21:35Z (lane.env refreshed 21:40:56Z), session EXPIRES `22:26:16Z` (~51 min at 21:35Z), lane.env EXPIRES now `22:32:06Z` (was `22:22:06Z`), serve EXPIRES `21:52:05Z`; live MAX `2026-12-23T04:12:01Z` (= 12:12:01 CST). Times move; re-read live values before each step. **No step below was executed against production by this lane.**

1. **T-0 (now, owner)**: re-read live lane.env + process env + broker-issued metadata; pin authoritative MAX/EXPIRES. Do not use task prose `10:05:52 CST` or old report values. Record owner confirmation of CST meaning.
2. **Before 22:26Z (session expiry)**: if current session capability is needed past expiry, re-dispatch/refresh from control plane with a fresh derived capability; verify `EXPIRES > now` and `MAX_EXPIRES` after refresh. Do not let a near-expiry token fail mid-job.
3. **Before any renew**: fix N2 authority (process env vs lane.env); do not run `ensure_fresh` renew with ambiguous source. Renewal must run where the **0600 admin socket + bootstrap gate + lease/lane** exist (control-plane `cred-lease` container), not in this read-only lane; monitor `renew_too_soon` (429 retry_after; do not burn `MaxRenews`) and stop before `renew-cap-reached`.
4. **Before MAX `2026-12-23T04:12:01Z` (minus 15m buffer)**: if the lease must outlive MAX, schedule a new bootstrap/new lease **before** MAX (renew cannot pass hard cap). Ensure `lane.env` and `lease.token` both written 0600 by watcher; verify paired files.
5. **Deploy**: merge fixes (existing `8689105` expiry alert + renew id/token; this branch's `renew-path`/`lease-token` checks) and release `/usr/local/bin/bridge` through pipeline (manual replacement not done). Then run `bridge cred doctor -strict -json -no-broker` in a fresh session and require `ok=true ready=true`; confirm expiry-alert is present and no longer falsely ready.
6. **Acknowledge/close**: N1 (owner/time source), N2 (source authority), N4 (lease.token), N5 (lane.env disappearance) must be either fixed or explicitly waived by owner before cutover. Otherwise disposition = **HOLD**.

## 8. Conclusion

- Read-only production shape verification: **PASS** (captured).
- Fail-first N1 (MAX sources), N2 (env/lane.env identity), N4 (`lease.token` missing): **FAIL (confirmed)**.
- Local production renewal path readiness on this host: **FAIL** (no admin socket/spec/bootstrap/lease.token; old binary misses checks).
- Production real renewal / resign: **UNKNOWN / NOT RUN** (read-only constraint; control-plane watcher status not observable).
- Minimal fix + tests + CLI fail-first: **PASS** (branch only).
- Overall disposition: **FAIL / HOLD until N1/N2/N4/N5 ownership and control-plane watcher verification**; pre-expiry checklist above.
