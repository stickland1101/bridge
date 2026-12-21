# Lane report: unicom canary next (2026-12-22)

- Lane: `fix/unicom-canary-next-20261222`
- Marker: `UNICOM-CANARY-NEXT-DONE`
- Repo: `bridge` (only this branch pushed; never `main`/`beta`)
- Base: `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21` (`main` at lane start)
- Real target `unicom-win` / production codeg: **UNKNOWN / not reachable from this lease**

## Gate0 (positive checks, before any write)

Commands and raw results:

```text
$ hostname
2dfe25e7c981
$ ls -ld /work
drwxr-xr-x 16 root root 4096 Dec 21 21:43 /work
$ git -C /work/bridge rev-parse --show-toplevel
/work/bridge
$ git -C /work/bridge remote -v
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (fetch)
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (push)
$ git -C /work/bridge config --get-regexp 'url\..*\.insteadof'
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
$ df -h /work | tail -1
overlay  108G  2.0G  106G   2% /
```

Host is not the control plane `hcss-ecs-47d5`; the 12-hex hostname is only a hint,
not sandbox proof. `/work` exists, `/work/bridge` is a real git checkout, origin is
rewritten to the `code.stickland.top` broker, disk is sufficient. **GATE0-OK.**

## Read-only inspection: codeg agent spec / installed cache / owner binding

No production codeg state exists in this sandbox, so live values are **UNKNOWN**,
not PASS:

```text
$ find / -maxdepth 6 \( -name codeg.db -o -name 'custom-agent-*.json' \
    -o -name agent-status.json -o -name acp-binaries \) \
    -not -path '/proc/*' -not -path '/sys/*' 2>/dev/null
(no output)
$ ls /home/collin/.local/state/bridge /home/collin/.config/bridge
(no such files)
$ command -v codeg
(not found)
```

What the repo establishes (read-only, no production change):

- **codeg agent spec** shape is `custom-agent-<id>.json` / `acp_save_custom_agent`
  body (`internal/agents/spec.go`, `internal/sched/customagents.go`). Reconcile
  compares only runtime `sha256` + `args` (`SameRuntime`), not `env`, so spec
  rewrites are not driven by credential values.
- **installed cache**: codeg keeps `installed_version` in server memory
  (`docs/codeg-ui-sdk-preflight-nginx-patch.md`); remote custom agents show
  `None` because the server probes locally and cannot see the remote adapter.
  The UI preflight then reports “SDK 尚未安装”. A separate downloader cache lives
  at `~/.local/share/codeg/acp-binaries/<agent>/<version>` (GC:
  `deploy/codeg-acp-binaries-gc.sh`). `internal/agents` also has a local prefix
  install check (`Installed` = stat of the adapter bin) and a status file
  (`agent-status.json`). Direct DB writes / restart / preferences API /
  re-register were already documented as ineffective; the API path
  (`acp_connect`) bypasses the UI preflight.
- **owner binding**: the nginx site is typically
  `sites-enabled/code.stickland.top -> sites-available/...`. The patch must follow
  the real target, keep the symlink, and preserve the target file owner/mode.
- **credential fields (key names only)**: `AGY_LLM_GATEWAY_API_KEY`,
  `ACP_REMOTE_ENV_FILE`, `BRIDGE_CONFIG`, `BRIDGE_MARK`, `PI_ACP_PI_COMMAND`,
  `GPTLOAD_AUTH_KEY`, `BRIDGE_CRED_TOKEN`, `BRIDGE_CRED_URL`, `BRIDGE_CRED_ID`,
  `BRIDGE_CRED_LANE`, `BRIDGE_CRED_LEASE`, `BRIDGE_CRED_EXPIRES`. Values were
  never printed, read into the report, or committed; env files were only listed
  with values redacted.

The only reachable “installed cache” artifacts in this sandbox are ephemeral
session files (`/tmp/codeg-acp/*` isolation tarballs, `/tmp/.acp-env/*` env files);
they are not production codeg state and were not modified.

## Minimal code fix: convergent nginx ensure

`deploy/apply-codeg-ui-nginx-patch.sh` previously skipped whenever the marker
existed, so a half-applied / stale / duplicated patch never converged, and it
always ran `nginx -t` + reload even when nothing changed. It is now a convergent
ensure:

- desired state = exactly one current snippet block before every `location /`;
- starts from 0 blocks, partial, stale content, duplicates or orphan blocks and
  converges to the same bytes;
- already converged -> no write, no reload;
- only on change: backup -> atomic replace (same owner/mode/SELinux-neutral
  rename) -> `nginx -t` -> reload; `nginx -t` failure restores the original;
- `--check` (read-only; 0 converged / 2 drift), `--dry-run`, `--revert`
  (removes all marked blocks; no-op when clean);
- follows the `sites-enabled` symlink to its real target and keeps the symlink,
  owner and mode;
- unknown args -> rc 2, zero writes.

No module was copied: the script reuses the existing snippet
`deploy/nginx/codeg-ui-preflight-patch.conf` and the documented nginx
`sites-enabled` layout; the fixture test reuses a stub subprocess pattern only.

## Smoke: exact command and raw rc

```bash
$ bash test/codeg_ui_nginx_patch_test.sh
...
===== codeg nginx patch cold-start: 通过 47 / 失败 0 =====
$ echo $?
0
```

`TEST_RC=0`, 47 checks passed. This is a real subprocess fixture: the actual
`apply-codeg-ui-nginx-patch.sh` runs with real `python3` parsing/atomic writes and
stub `nginx`/`systemctl` executables; it covers cold start, re-run no-op, partial,
stale, duplicate, `--check`, `--dry-run`, `nginx -t` rollback, revert/revert-again,
symlink + owner/mode preservation, bad arg, and zero targets. It is not
unit/build-only.

`bash -n deploy/apply-codeg-ui-nginx-patch.sh` and
`bash -n test/codeg_ui_nginx_patch_test.sh` both rc 0.

Real `nginx -t` / reload was **not** run: this sandbox has no nginx binary
(`command -v nginx` -> not found). That remains UNKNOWN, not PASS.

## New problems

1. **Production codeg/unicom state is unreachable from this lease.** No
   `codeg.db`, no `custom-agent-*.json`, no `agent-status.json`, no
   `/home/collin/.config/bridge` or `~/.local/state/bridge`, no codeg binary. The
   live `installed_version` cache, agent spec rows, owner binding, and the real
   `unicom-win` relay cannot be read or verified here.
2. **No nginx in this sandbox**, so the fix is proven only against fixture
   `nginx -t`/reload stubs. Real config parse and reload on the control plane are
   UNKNOWN.
3. **UI chunk match string may drift** after a codeg upgrade; the patch then
   silently stops matching (documented, non-destructive). It was not checked
   against the live 0.48.1 chunk from here.
4. **Two `location /` blocks are assumed** (the documented two server blocks).
   The ensure handles any number of targets, but the live site file was not read.

## Full process

### Resources touched

- `/work/bridge/deploy/apply-codeg-ui-nginx-patch.sh` (rewritten ensure)
- `/work/bridge/test/codeg_ui_nginx_patch_test.sh` (new cold-start fixture)
- `/work/bridge/docs/codeg-ui-sdk-preflight-nginx-patch.md` (behavior/commands)
- `/work/bridge/reports/unicom-canary-next-20261222.md` (this report)
- Read-only: `/work/bridge` git metadata/config, `internal/agents/*`,
  `internal/sched/customagents.go`, `deploy/nginx/*`, `docs/codeg-*`,
  `deploy/codeg-acp-binaries-gc.sh`, environment file **key names only**.
- Temp: `mktemp -d /tmp/codeg-nginx-fixture.*` with `trap` cleanup; stub
  `nginx`/`systemctl`; no production config, codeg DB, spec or credential was
  read into memory beyond key names or modified.
- Git: branch `fix/unicom-canary-next-20261222` from `2fc3e39c`; only this branch
  is committed/pushed. `main`/`beta` untouched.

### What if missing / blocked behavior

- Forbidden host or missing `/work`: stop with `lane_notify blocked` and zero
  writes (not hit: Gate0 passed).
- Missing checkout: check `insteadOf`; add GitHub->broker rewrite only if
  missing, then isolated clone and verify; still failing -> blocked, zero final
  writes (not hit: checkout present).
- Missing production codeg state: report UNKNOWN, never treat as PASS (hit).
- Missing nginx: run fixture smoke only and mark real nginx test UNKNOWN (hit).
- Script failures: `nginx -t` failure restores the original file and exits 2;
  malformed marked block fails closed with zero writes; unknown arg exits 2.

### PLAN debts

1. On the control plane, run the read-only `--check` against the real site file
   and record rc; inspect `codeg.db`/API `installed_version` and spec owner
   binding read-only (no DB writes, no codeg restart).
2. If drift exists, run ensure in a reversible window, verify `nginx -t`, reload,
   and confirm the codeg UI no longer reports SDK-missing; record raw rc and the
   before/after `--check`.
3. Re-check the UI chunk match string after every codeg upgrade.
4. Execute the real `unicom-win` canary (relay health, fresh serve.log slice,
   `fix/` push via broker, 30-minute observation) once the relay is reachable.
5. Implement the codeg spec/MCP plaintext credential cleanup plan and rotate
   exposed credentials; no values in logs/reports/commits.
