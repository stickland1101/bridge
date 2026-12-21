# Lane report: unicom canary prep (2026-12-21)

- Lane: `fix/unicom-canary-prep-20261221`
- Marker: `UNICOM-CANARY-PREP-DONE`
- Base commit: `53f7c50853d79db53b334b8c034315c16dfea26e`
- Repo: `bridge` (target branch pushed separately; never `beta`/`main`)
- Real target `unicom-win`: **UNKNOWN / not executed from this lease**

## Status

| Deliverable | State |
|---|---|
| exe update: backup old exe, sha256 verify, version readback, auto/explicit rollback | delivered `deploy/canary/unicom-canary/update-exe.mjs`; local fixture real rc verified |
| targeted canary task: clone, `fix/` push, `lane_notify`, 30-min observation | delivered `deploy/canary/unicom-canary/task.mjs` + `gate0.mjs` + `lane-notify-cli.py`; local fixture real rc verified |
| backends restore preflight checklist | delivered `docs/unicom-backends-restore-preflight-20261221.md` + `preflight-backends.mjs`; fixture verified |
| plaintext credential cleanup plan for codeg spec / MCP | delivered `docs/codeg-spec-credential-cleanup-plan-20261221.md`; plan only, no values copied |
| executable canary package doc | `docs/unicom-canary-prep-20261221.md` |
| acceptance script | `scripts/acceptance-unicom-canary-prep-20261221.sh`; real run `pass=62 fail=0`, raw `ACCEPTANCE_RC=0` |

Real-machine exe update, real 30-minute observation, production `backends[]`
restore, and credential rotation were **not** run and remain UNKNOWN (not PASS).

## Local acceptance: exact command and raw rc

Command:

```bash
bash scripts/acceptance-unicom-canary-prep-20261221.sh
```

Raw summary from the executed run:

```text
ACCEPTANCE SUMMARY pass=62 fail=0
ACCEPTANCE_RC=0
```

Key raw return codes printed by that run (all actual child return codes, not
synthesized):

| Case | Raw rc |
|---|---:|
| Gate0 local host (host `016f5b2af899`, `/work` present, broker rewrite present, df 103.2 GiB, `GATE0-OK`) | 0 |
| Gate0 forbidden host `hcss-ecs-47d5` (`GATE0-BLOCKED reason=forbidden-host`, zero config/target writes) | 2 |
| Gate0 missing `/work` (`GATE0-BLOCKED reason=work-root-missing`, zero writes) | 2 |
| Gate0 existing repo origin effective `github.com` (`direct-github-forbidden`) | 2 |
| Gate0 missing checkout, missing rewrite -> add https+ssh rewrite -> isolated clone + verify (`rewrite_added=yes cloned=yes`) | 0 |
| Gate0 clone failure (`clone-failed`, no target/partial) | 2 |
| update dry-run (`UPDATE-DRY-RUN-OK`, no task/backup change) | 0 |
| update wrong sha256 (`SHA256_MISMATCH`, no task/backup change) | 2 |
| update success (`UPDATE-OK`, backup old sha, installed new sha, `VERSION_READBACK rc=0 version="bridge v9.9.9-canary"`, task stop/start) | 0 |
| explicit rollback (`ROLLBACK-OK`, old sha restored, task stop/start) | 0 |
| update bad version auto rollback (`ERROR_CLASS=VERSION_READBACK_FAILED` + `ROLLBACK-OK`, old sha restored) | 2 |
| preflight valid fixture (`PREFLIGHT-OK`, token content not printed) | 0 |
| preflight entry with plaintext secret field (`PREFLIGHT-BLOCKED ... plaintext-secret-field`) | 2 |
| preflight `sched.json` routing.order contains `unicom` (`PREFLIGHT-BLOCKED`) | 2 |
| preflight token mode 644 (`PREFLIGHT-BLOCKED ... token-file-mode=644`) | 2 |
| task success: Gate0 auto-rewrite+clone, `fix/` push, ls-remote match, start/milestone/done events, 2s observation growth+health, final ls-remote, `TASK-OK` | 0 |
| task forbidden host (`error_class=gate0:forbidden-host`, blocked event, zero target/config writes) | 2 |
| task missing `/work` (`error_class=gate0:work-root-missing`, blocked event, zero writes) | 2 |
| task existing direct-github repo (`error_class=gate0:direct-github-forbidden`, repo/config unchanged, blocked event) | 2 |
| task forbidden pattern in serve log (`forbidden_pattern:403-forbidden:serve_log`, blocked event, no done) | 2 |
| `deploy/lane_inbox.py --root <fixture inbox> --lane lane-unicom-fixture-ok --json` (reader sees 3 events, decision done) | 0 |

Acceptance also asserted: pushed branch head equals local commit; `main` untouched
and `beta` absent; done fields `branch`+`commit`+`marker` valid; fixture sentinel
`BRIDGE_CRED_TOKEN` never appears in output/inbox/commit; token fixture value never
printed by preflight.

## Module / real smoke statement

No production Go module or existing daemon binary was modified. Changes are the
new canary scripts/docs/report plus acceptance script. All changed executable
pieces were exercised as real processes (not unit/build-only):

- `deploy/canary/unicom-canary/update-exe.mjs`: real file backup/replace/readback/
  rollback and real task-control hook subprocess; raw rc above.
- `deploy/canary/unicom-canary/gate0.mjs`: real git config/remote/effective URL
  checks and real local clone with real git process; raw rc above.
- `deploy/canary/unicom-canary/task.mjs`: real git clone/branch/commit/push/
  `ls-remote`, real loopback HTTP health calls, real apps/log growth sampling,
  real `lane-notify-cli.py` -> `deploy/codeg-mcp-workspace.py` `lane_notify()`
  writes, real `deploy/lane_inbox.py` read; raw rc above.
- `deploy/canary/unicom-canary/preflight-backends.mjs`: real JSON/stat checks,
  read-only, token content never read/printed; raw rc above.
- Pure-report/documentation changes: `docs/unicom-canary-prep-20261221.md`,
  `docs/unicom-backends-restore-preflight-20261221.md`,
  `docs/codeg-spec-credential-cleanup-plan-20261221.md`, this report. No live
  config or credential state was changed.

## New problems

1. **`unicom-win` is unreachable from this lease.** No WinRM/`pwsh`/PowerShell
   locally, `cred-lease` reports disabled (`BRIDGE_CRED_LEASE_BOOTSTRAP` off), and
   there is no local `127.0.0.1:19024` unicom relay. Real exe update/rollback,
   canary clone/push via broker, 30-minute observation, and Windows Task Scheduler
   path remain UNKNOWN.
2. **Live control-plane config is absent in this environment.** `/home/collin/.config/bridge`
   and `~/.local/state/bridge` do not exist here, and no `codeg.db`/`custom-agent-*.json`
   was found; backends/spec checks ran on local fixtures only. Real preflight and
   codeg API save path (`:3080`) are unverified.
3. **Pre-existing plaintext MCP token argv remains.** `/work/bridge/.pi/mcp.json`
   (untracked) and other `.pi/mcp.json` locations contain a plaintext `--token`
   argument (values not read/copied). This package only delivers the cleanup plan;
   none of those files or specs were changed or rotated.
4. **Real relay health endpoint shape unconfirmed.** `task.mjs` requires a loopback
   JSON health endpoint (`ok != false`, `os` windows if present) and a fresh
   canary serve-log slice. The exact health path/response on the real `unicom-win`
   relay must be confirmed by the executing lane; using a fake/fixture URL as a
   real PASS would be invalid.
5. **Shallow/grafted checkout risk.** The local checkout is a single grafted
   commit; the task clones non-shallow with `--filter=tree:0` in isolation and
   pushes only `fix/`. Real broker clone/push under credential helper/flush
   protection was not exercised (local file broker fixture only); do not use
   `--no-filter`, `--no-shallow`, `--find-object`, or bulk blob comparison.
6. **Unrelated untracked workspace files were observed** (`/work/bridge/.pi/mcp.json`,
   `/work/bridge/.bridge-preserve/`, `/work/bridge/internal/heavycmd/`). They were
   left untouched and not staged/committed by this lane; any other process/owner
   should account for them.

## Full process

### Resources touched

- Repo files added (all under `/work/bridge`):
  - `deploy/canary/unicom-canary/common.mjs`
  - `deploy/canary/unicom-canary/gate0.mjs`
  - `deploy/canary/unicom-canary/update-exe.mjs`
  - `deploy/canary/unicom-canary/task.mjs`
  - `deploy/canary/unicom-canary/lane-notify-cli.py`
  - `deploy/canary/unicom-canary/preflight-backends.mjs`
  - `scripts/acceptance-unicom-canary-prep-20261221.sh`
  - `docs/unicom-canary-prep-20261221.md`
  - `docs/unicom-backends-restore-preflight-20261221.md`
  - `docs/codeg-spec-credential-cleanup-plan-20261221.md`
  - `reports/unicom-canary-prep-20261221.md`
- Read-only inspections: `/work/bridge` git metadata/config, `/tmp/.gitconfig`
  rewrite/credential helper config, existing docs/scripts/spec templates, executor
  state, lease status. No production `backends.json`/`sched.json` existed or was
  written; no credential value was read into reports/commits.
- Real lane inbox: `lane_notify start` was sent for real lane
  `lane-unicom-1833` (path under `/home/collin/.local/state/bridge/lane-inbox/...`).
  Local acceptance wrote fixture inboxes only under temp `HOME` directories.
- Temp resources: `mktemp -d` under `${BRIDGE_SESSION_TMP:-/tmp}` with `trap`
  cleanup; local bare git fixture, loopback HTTP health server, background fixture
  writer, and task-control hook all stopped and temp dir removed after run.
- Git: branch `fix/unicom-canary-prep-20261221` created from `53f7c50`; commit and
  push only this branch, then `git ls-remote` head self-check; `main`/`beta` never
  pushed or rewritten. No forbidden git flags used.
- Other untracked workspace paths (`.pi/mcp.json`, `.bridge-preserve/`,
  `internal/heavycmd/`) were not modified or staged.

### What if missing / blocked behavior

- Host `hcss-ecs-47d5` or `/work` missing: Gate0/task immediately `GATE0-BLOCKED`
  -> task sends `lane_notify blocked`, zero repo/config writes.
- Target checkout missing: check `insteadOf`; if missing add GitHub->broker https
  and ssh rewrites, clone in isolation with partial dir + verification; on failure
  remove partial and report blocked with zero final target writes.
- Effective origin direct `github.com` (anonymous direct private access) or not
  broker: blocked, no clone/push.
- Missing `node`/`git`/`python3`, missing install dir/old exe/source, backup already
  exists, sha mismatch, task stop/start failure, version readback failure: fail
  closed with `ERROR_CLASS`; post-stop failures attempt rollback and report rollback
  result; update never overwrites an existing rollback backup.
- Observation files missing/unreadable/shrank, health failure, forbidden log
  pattern, transcript/serve-log no growth, final `ls-remote` mismatch: task sends
  `blocked` (never `done`) and exits non-zero.
- Backends preflight missing/unreadable files, unsafe/missing token file, wrong
  roots/fields, plaintext secret field, or `sched.json` routing containing `unicom`:
  `PREFLIGHT-BLOCKED reasons=...`; never creates tokens/configs.
- Real `unicom-win` unreachable or any unverified real-machine criterion:
  documented UNKNOWN, not PASS.

### PLAN debts

1. Execute exe update/rollback on real `unicom-win` via WinRM/PowerShell Remoting
   with sidecar SHA256 and real Scheduled Task; record raw rc + before/after
   version + backup sha. (Not done here — UNKNOWN.)
2. Register/run real `pi-unicom-probe` canary with canary `BRIDGE_CONFIG`, confirm
   loopback `127.0.0.1:19024` relay + health endpoint, capture fresh serve.log
   slice, run 30-minute observation and `fix/` branch push via broker credential
   helper; record raw rc and evidence. (UNKNOWN.)
3. After real canary PASS + approval, execute backends restore checklist, verify
   `sched.json` routing untouched, reload and smoke dispatch; codeg API on `:3080`
   availability/reload semantics need confirmation.
4. Implement codeg spec/MCP plaintext credential cleanup plan and rotate exposed
   credentials per `docs/cred-broker-cnb-20261216.md`; fix `internal/agents`
   merge/env behavior and MCP token indirection; add value-free CI scanner; scrub
   stale backups/logs.
5. Confirm real broker clone/push behavior on non-shallow isolated checkout with
   existing credential helper; keep no `--no-filter`/`--no-shallow`/`--find-object`
   /bulk blob comparison; checkpoint <=30 min.
6. Reconcile unrelated untracked workspace paths (`.pi/mcp.json`,
   `.bridge-preserve/`, `internal/heavycmd/`) with their owner outside this lane.
