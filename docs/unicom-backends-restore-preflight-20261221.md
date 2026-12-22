# Preflight checklist: restore `unicom` backend entry (2026-12-21)

Status: **checklist only, not applied.** Production
`~/.config/bridge/backends.json` and `~/.config/bridge/sched.json` were not
modified in lane `fix/unicom-canary-prep-20261221`.

Goal: after the real `unicom-win` canary is PASS and approved, restore one
`backends[]` entry (`name: unicom`) while keeping routing unchanged. Canary alias
`unicom-win` stays only in the canary config; never add it or `unicom` to
`sched.json` `routing.order` as part of this change.

## Resources touched (planned)

| Resource | Action | Guard |
|---|---|---|
| `~/.config/bridge/backends.json` | read, backup, add one `unicom` entry | 0600; no plaintext credential fields |
| `~/.config/bridge/sched.json` | read + hash before/after only | must remain byte-identical; `routing.order` does not gain `unicom` |
| `~/.config/bridge/unicom.token` | `stat` only (regular file, mode 0600, size 1..8192) | never `cat`/read value; never copy via clipboard/env/log |
| `~/.config/bridge/canary/backends-unicom-win.json` | read-only reference for relay URL/alias | canary config, not production |
| loopback relay `127.0.0.1:<port>` (reported `19024` for unicom) | confirm listening process maps to unicom relay | no public bind; no port guessing |
| `~/.config/bridge/backups/unicom-restore-<UTC>/` | hold 0600 backups + sha256 manifest | don't commit; don't print secrets |
| `deploy/canary/unicom-canary/preflight-backends.mjs` | read-only check | prints `PREFLIGHT-OK` or `PREFLIGHT-BLOCKED reasons=...` |

## Stop / BLOCKED conditions (do not edit anything)

- Real canary PASS not recorded (branch pushed + `ls-remote` verified + done
  marker + observation criteria satisfied); real-machine result is UNKNOWN.
- Any `-fallback` found in the canary agent spec/args.
- Host is `hcss-ecs-47d5` or `/work` missing on the verifying host (Gate0).
- `backends.json` or `sched.json` missing/unparseable; do not create partial files.
- `~/.config/bridge/unicom.token` missing, symlink/non-regular, mode has group/
  other bits, empty, or oversized; do not invent a token from logs/env/VDI.
- Relay port is not listening, or listening process cannot be confirmed as the
  unicom relay.
- `sched.json` `routing.order` already contains `unicom` unexpectedly, or any
  other file in the planned change differs from its recorded hash.

## Preflight steps

1. **Freeze and fingerprint** (control plane, no secret printing):

   ```bash
   TS=$(date -u +%Y%m%dT%H%M%SZ)
   BK="$HOME/.config/bridge/backups/unicom-restore-$TS"
   install -d -m 700 "$BK"
   cp -p "$HOME/.config/bridge/backends.json" "$BK/backends.json"
   cp -p "$HOME/.config/bridge/sched.json" "$BK/sched.json"
   chmod 600 "$BK/backends.json" "$BK/sched.json"
   sha256sum "$HOME/.config/bridge/backends.json" "$HOME/.config/bridge/sched.json" \
     > "$BK/manifest.sha256"
   cat "$BK/manifest.sha256"   # hashes/paths only, no values
   ```

2. **Confirm canary PASS evidence** (read report/lane inbox only; no values):
   branch pushed, `ls-remote` head matches, lane `done` has
   `branch`+`commit`+`marker`, 30-minute observation passed, no fallback.

3. **Confirm token file without reading it**:

   ```bash
   stat -c '%F %a %s %n' "$HOME/.config/bridge/unicom.token"
   # must be regular file, mode 600, size 1..8192
   ```

4. **Confirm relay loopback listener** (exact relay port from canary config):

   ```bash
   ss -lntp | rg ':19024\b'   # or the actual configured relay port
   ```

   Confirm PID/command belongs to the unicom relay; do not expose it publicly.

5. **Propose edit** to `backends.json` only: append/insert the entry below if no
   `name: unicom` exists. Do not modify other entries, especially `pi-remote`
   args/specs. Keep `token_file` as a path reference; never inline token values.

   ```json
   {
     "name": "unicom",
     "url": "http://127.0.0.1:19024",
     "kind": "resident",
     "token_file": "~/.config/bridge/unicom.token",
     "priority": 200,
     "session": true,
     "exec": true,
     "max_concurrent": 4,
     "allowed_roots": ["C:\\work", "C:\\Windows\\Temp"]
   }
   ```

   Port must be the actual unicom relay loopback port; `allowed_roots` are
   Windows executor roots. Do not add `token`/headers/password fields.

6. **Confirm `sched.json` untouched**:

   ```bash
   cmp -s "$BK/sched.json" "$HOME/.config/bridge/sched.json"
   # and confirm routing.order does not include "unicom"
   ```

7. **Run read-only preflight** before and after applying (atomic temp file +
   rename preserving mode; no `-fallback`; no route change):

   ```bash
   node deploy/canary/unicom-canary/preflight-backends.mjs \
     --backends "$HOME/.config/bridge/backends.json" \
     --sched "$HOME/.config/bridge/sched.json" \
     --token-file "$HOME/.config/bridge/unicom.token" \
     --backend-name unicom
   ```

   Expected: `PREFLIGHT-OK ... routing_clean=yes ...` and `RC=0`. It rejects:
   missing/duplicate backend, non-loopback URL, wrong kind/priority/session/exec/
   max_concurrent/token_file ref, wrong/non-Windows `allowed_roots`, any
   secret-looking field in the entry, `routing.order` containing `unicom`, and
   unsafe/missing token file. It never reads token contents.

8. **Reload and smoke** using the existing control-plane reload procedure after
   this change (do not invent a new reloader). Verify health/dispatch selects
   `unicom` only according to the unchanged routing policy; if health fails or
   dispatch falls back, restore immediately. Record commands + raw rc.

9. **Rollback**:

   ```bash
   cp -p "$BK/backends.json" "$HOME/.config/bridge/backends.json"
   cp -p "$BK/sched.json" "$HOME/.config/bridge/sched.json"
   chmod 600 "$HOME/.config/bridge/backends.json" "$HOME/.config/bridge/sched.json"
   sha256sum -c "$BK/manifest.sha256"   # compare restored files
   ```

   Restart/reload via the existing procedure; remove the added `unicom` entry if
   rollback to pre-change backup is required. Never roll back to a config with
   plaintext credential fields.

## What if resources are missing

- `backends.json`/`sched.json` absent or unreadable: stop; do not create from
  memory or partial copy; recover from known-good backup with approval.
- `unicom.token` absent/unsafe: stop; recover via the existing device/token
  provisioning path; never derive from logs/env/VDI clipboard or print it.
- Relay not listening / wrong process: stop; do not point `url` at a random port.
- Canary evidence absent / still UNKNOWN: stop; restoring backends does not
  substitute for a canary PASS.
- Preflight fails any reason: fix or stop; do not use `--force` or bypass checks.

## Debts into PLAN

- Real backends restore and reload/dispatch smoke are not executed in this lane;
  only fixture preflight ran locally.
- Confirm the actual relay health endpoint path/shape and codeg reload semantics
  before production restore.
- Add production restore/reload as a separate approved step after real canary
  PASS; keep `sched.json` routing out of scope.
- Implement the credential cleanup plan in
  `docs/codeg-spec-credential-cleanup-plan-20261221.md` so restored/probed configs
  never carry plaintext credential fields.


## 2026-12-23 alignment: shared preflight modules

- `deploy/canary/unicom-canary/preflight-backends.mjs` now validates the real
  bridge schema: `allowed_roots` is a **top-level** map keyed by backend entry
  name; an entry-level `allowed_roots` is rejected as
  `allowed-roots-misplaced-entry` because `internal/router` ignores it.
- `deploy/canary/unicom-canary/preflight-unpin.mjs` is the read-only gate before
  removing the codeg `-backend colab` pin: real `TRUE-CANARY-PASS` evidence
  (fixture evidence rejected), explicit approval, backends/sched clean,
  API/local spec equality, enabled codeg agent, and `installed_version` from API
  or converged nginx UI preflight patch. It never flips or writes.
- Fixtures: `test/unicom_canary_align_test.sh` and
  `scripts/acceptance-unicom-true-canary-20261222.sh` (fixture-only; never
  production evidence).
