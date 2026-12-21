# Unicom canary prep package (2026-12-21)

Lane: `fix/unicom-canary-prep-20261221`

Marker: `UNICOM-CANARY-PREP-DONE`

Target: online idle cloud desktop `unicom-win` (executor reported 256/256, Node 22.24,
git 2.47.1, pi 1.8.0; old `bridge.exe` has no version; `backends` entry removed;
`codeg` pinned to `-backend colab`).

**Real-machine status: UNKNOWN.** This lane cannot reach `unicom-win` from its lease
(no WinRM/PowerShell, cred-lease bootstrap disabled, no `127.0.0.1:19024` relay).
Nothing here is a PASS on the real machine. Scripts were executed for real against a
local fixture; raw return codes are in
`reports/unicom-canary-prep-20261221.md`.

## Package contents

| Deliverable | File |
|---|---|
| exe update / backup / sha256 / version readback / rollback | `deploy/canary/unicom-canary/update-exe.mjs` |
| targeted canary task (Gate0, clone, fix/ push, lane_notify, 30m criteria) | `deploy/canary/unicom-canary/task.mjs` |
| Gate0 standalone checks | `deploy/canary/unicom-canary/gate0.mjs` |
| lane_notify thin wrapper over existing workspace module | `deploy/canary/unicom-canary/lane-notify-cli.py` |
| backends restore preflight checklist + checker | `docs/unicom-backends-restore-preflight-20261221.md`, `deploy/canary/unicom-canary/preflight-backends.mjs` |
| codeg spec plaintext-credential cleanup plan | `docs/codeg-spec-credential-cleanup-plan-20261221.md` |
| local-fixture acceptance (real subprocesses, raw rc) | `scripts/acceptance-unicom-canary-prep-20261221.sh` |
| shared scrubbing / run helpers | `deploy/canary/unicom-canary/common.mjs` |

No module was copied from an existing script: the package reuses
`deploy/codeg-mcp-workspace.py` (`lane_notify`), `deploy/lane_inbox.py` (reader
conventions), `deploy/windows/install-bridge.ps1` conventions (`install.json`,
task restart), and the accepted canary criteria in
`docs/unicom-codeg-auto-canary-20261220.md` /
`docs/unicom-pi-probe-canary-20261221.md`.

## 1. Executable exe update/rollback (run on `unicom-win`)

`update-exe.mjs` does, in order: validate 64-hex sha256 -> stop `bridge-serve`
task + stop matching exe processes -> copy old exe to
`C:\ProgramData\bridge\bridge.exe.bak-canary` -> verify backup sha256 -> stage new
exe + fsync + atomic replace -> verify installed sha256 -> start task -> run
`bridge.exe --version` and require exit 0 + non-empty stdout -> on any failure
after stop, automatically stop task, restore backup, verify restored sha256 and
start task. Rollback refuses to overwrite an existing backup (protects the rollback
point). On Windows it uses built-in `powershell.exe` scheduled-task cmdlets; no
extra PS module. The old exe's `--version` failure is recorded best-effort during
rollback and does not block restoring its sha256.

On `unicom-win` (PowerShell/WinRM, no VDI clipboard/token paste), from a checkout of
this branch:

```powershell
# 1. Read install config / task name (do not print token)
$cfg = Get-Content 'C:\ProgramData\bridge\install.json' -Raw | ConvertFrom-Json
$cfg.task_name

# 2. Verify the sidecar hash independently (optional extra check; script checks too)
Get-FileHash -Algorithm SHA256 'C:\work\bridge-canary.exe' | Format-List
Get-Content 'C:\work\bridge-canary.exe.sha256'

# 3. Dry run first: no task stop, no backup, no replace
node deploy\canary\unicom-canary\update-exe.mjs update `
  --install-dir 'C:\ProgramData\bridge' `
  --file 'C:\work\bridge-canary.exe' `
  --sha256 (Get-Content 'C:\work\bridge-canary.exe.sha256' -Raw).Split()[0] `
  --task-name $cfg.task_name `
  --expect-version '<expected-version>' `
  --dry-run

# 4. Real update (auto-rolls back if sha/version/start fails)
node deploy\canary\unicom-canary\update-exe.mjs update `
  --install-dir 'C:\ProgramData\bridge' `
  --file 'C:\work\bridge-canary.exe' `
  --sha256 (Get-Content 'C:\work\bridge-canary.exe.sha256' -Raw).Split()[0] `
  --task-name $cfg.task_name `
  --expect-version '<expected-version>'

# 5. Explicit rollback to the backup
node deploy\canary\unicom-canary\update-exe.mjs rollback `
  --install-dir 'C:\ProgramData\bridge' `
  --task-name $cfg.task_name
```

Expected terminal lines: `UPDATE-DRY-RUN-OK`, `UPDATE-OK`, `ROLLBACK-OK`.
`--url` downloads to an OS temp file before hashing; `--file` is preferred for an
offline canary. Never put a token in argv/logs; output is scrubbed.

## 2. Targeted canary task (control plane, once unicom relay exists)

Prerequisite: canary backend/agent registered per
`docs/unicom-pi-probe-canary-20261221.md`: canary `BRIDGE_CONFIG` points at
`/home/collin/.config/bridge/canary/backends-unicom-win.json`, `unicom-win` stays
only in that canary config, **no `-fallback`**, production `backends.json` and
`sched.json` `routing.order` untouched, and the loopback relay on `127.0.0.1:19024`
is confirmed to be this unicom relay. Prepare a fresh canary `serve.log` slice from
`unicom-win` (via WinRM copy/slice; no token paste) so historical errors do not
contaminate the observation window.

```bash
node deploy/canary/unicom-canary/task.mjs \
  --run-dir "/work/unicom-canary-$(date -u +%Y%m%dT%H%M%SZ)" \
  --work-root /work \
  --repo-url https://github.com/stickland1101/bridge.git \
  --branch "fix/unicom-canary-target-$(date -u +%Y%m%dT%H%M%SZ)" \
  --lane-id "lane-unicom-target-$(date -u +%Y%m%dT%H%M%SZ)" \
  --external-id "<codeg session/external_id>" \
  --marker UNICOM-6892-CANARY-ENTRY-DONE \
  --transcript "$HOME/.local/share/codeg/acp-transcripts/pi-unicom-probe/<external_id>.jsonl" \
  --serve-log /path/to/canary-serve-log-slice.log \
  --health-url http://127.0.0.1:19024/<confirmed-health-path> \
  --observe-seconds 1800 --sample-seconds 60
```

Behavior:
- Gate0 positive checks: hostname is not `hcss-ecs-47d5` (a 12-hex name is only a
  hint, never sandbox proof), `/work` exists, disk >= 20 GiB, target checkout is a
  real git repo, origin is rewritten by `insteadOf` to the `code.stickland.top`
  broker. If host is forbidden or `/work` is missing: `lane_notify blocked` and
  zero repo/config writes. If the checkout is missing: inspect `insteadOf`; if
  missing, add the GitHub->broker rewrite (https + ssh), clone in isolation with
  `--filter=tree:0` into a partial dir, verify origin/head, then promote; if clone
  still fails, blocked with no target/partial left. Direct `github.com` is
  refused — no anonymous direct connection.
- Creates a `fix/` branch (rejects `main`/`beta`/`master`), commits an empty marker
  commit, pushes only `HEAD:refs/heads/fix/...` (no force), self-checks head with
  `git ls-remote --heads`. `lane_notify start` is sent before branch work;
  `milestone` after push head verification; `done` only after observation plus a
  final `ls-remote` match.
- `lane-notify-cli.py` reuses `deploy/codeg-mcp-workspace.py` `lane_notify()` so
  validation/dedupe/atomic writes/done-field gates are the same as the MCP tool.
- Any failure after `start` sends `blocked` and never `done`.

### 30-minute observation criteria (scripted + operator)

The script enforces `observe-seconds` in `1..1800` (default 1800 = 30 min,
checkpoint cap), samples every 60 s by default, reads only appended/tail chunks
(no whole-log/whole-repo reads):

1. **Health**: baseline, every sample and final GET `--health-url` must return
   HTTP 200 JSON with `ok != false`; if `os` is present it must be `windows`.
   (Confirm the real relay health endpoint path/shape before relying on it; do not
   pass a fake URL to force PASS.)
2. **Transcript growth**: `--transcript` exists, never shrinks/disappears, and
   total byte growth over the window is >= 1; samples show strict growth.
3. **Serve log**: `--serve-log` exists, never shrinks, total growth >= 1; no
   forbidden pattern in baseline or appended chunks: `403 Forbidden`,
   `path outside allowed roots`, `decision=fallback`, `backend=colab|kaggle`,
   `ERR unauthorized|deregistered`, or token-like literals (`cbt_`, `gh*_`,
   `github_pat_`, `sk-`). Operator additionally confirms the slice has adapter
   spawn external on Windows `C:\work\...`, no local adapter process, and records
   exe/acp-remote sha256 + serve.log snippet.
4. **Branch head**: final `git ls-remote origin refs/heads/<branch>` equals pushed
   commit; `done` event carries branch + commit + marker.
5. Any violation before the checkpoint stops early, sends `blocked` with the
   failing class (no token values), and exits non-zero. `UNKNOWN != PASS`.

### Fixture acceptance

```bash
bash scripts/acceptance-unicom-canary-prep-20261221.sh
```

Runs the real scripts with a local file-backed broker fixture, loopback health
server, real task-control hook, and real `lane_notify` writes under temp `HOME`.
Checks positive and blocked paths, rollback, backends preflight, branch push /
ls-remote head, done fields, and forbidden-pattern blocking. Latest local run:
`pass=62 fail=0`, raw `ACCEPTANCE_RC=0` (see report).

## 3. Restoring `backends[]` entry

See `docs/unicom-backends-restore-preflight-20261221.md`. Checklist only; nothing
was applied to production. Run after real canary PASS and approval; restore only
the `unicom` backend entry in `backends.json`, **never** edit `sched.json`
`routing.order`, and validate with `preflight-backends.mjs`.

## 4. Codeg spec plaintext-credential cleanup

See `docs/codeg-spec-credential-cleanup-plan-20261221.md`. Plan only, no values
copied or rotated in this lane.
