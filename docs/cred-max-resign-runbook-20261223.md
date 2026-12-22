# Cred MAX resign-window runbook (2026-12-23)

Status: operational runbook, fail-first. Scope: a lease-bound `BRIDGE_CRED_*`
capability approaching its `BRIDGE_CRED_MAX_EXPIRES` hard deadline, including
that deadline itself and the one pre-expiry renewal window before it.

This runbook is read-only with respect to production until an operator
explicitly runs a renewal or bootstrap step on the designated lease host. It
never changes broker configuration, never calls broker admin routes from this
repo, never prints credential values, and never runs `issue`/`revoke` as a
side effect of diagnostics.

## 1. Facts to pin before scheduling anything

Two MAX values were observed for this window and must not be silently merged:

| Source | MAX value (UTC) | MAX value (CST, UTC+8) |
| --- | --- | --- |
| Task prose baseline | `2026-12-23T02:05:52Z` | `2026-12-23 10:05:52 CST` |
| Live lane env and lane env file (`2026-12-22T23:30Z` snapshot) | `2026-12-23T04:12:01Z` | `2026-12-23 12:12:01 CST` |

Delta: `+7569s` (live is later by 2h 06m 09s). The source of truth is the
broker-issued `BRIDGE_CRED_MAX_EXPIRES` in the target lane's live env, after
the owner confirms which source is authoritative. Until that confirmation:

1. Record both values.
2. Pin the resign window with `--expected-max <owner-confirmed-rfc3339>`.
3. If the values differ, the probe returns
   `FAIL time_source_conflict` and disposition `HOLD`. Do not "round" or pick
   the earlier/later value ad hoc.

A second, separate fact: at the same snapshot, this session's process env and
`/tmp/.colab-lab/cred-broker/lane.env` had different `ID`, `LANE`, `TOKEN`,
and `EXPIRES` values (lane file `EXPIRES=2026-12-23T00:12:19Z`; process env
`EXPIRES=2026-12-23T00:11:34Z`). Those are separate lane identities unless
proved otherwise. The probe fails closed on `identity_mismatch`; do not renew
using values mixed from two sources.

Also confirm the deployed binary version before attempting a renewal:

```sh
/usr/local/bin/bridge --version
```

The installed `4c29f40` binary observed on 2026-12-22 predates the fix that
returns the renewed `id` and a rotated `token` from `bridge cred lease renew`
(branch `fix/cred-resign-max-verify-20261223` @ `8689105`, not yet merged in
main as of this snapshot). With that old binary, a renewal response can have
an empty `id` or omit a rotated token. Treat that as `rotation_output_missing`
(see failure table), not success.

## 2. Fail-first rule

Run the probe before any action, and after any action. Interpret results as:

- `FAIL` / disposition `HOLD` (exit 1): stop. Do not renew, bootstrap, end,
  or edit env/token files. Classify using section 5, resolve the cause, then
  re-probe.
- `WARN` / `PROCEED_WITH_WARNINGS` (exit 0): local renewal prerequisites are
  not mounted on this host (expected on an executor in external-watcher mode),
  or an optional token file is unset. Verify who owns the watcher before
  acting.
- `PASS` / `PROCEED` (exit 0): no failures or warnings.
- Exit 2: usage or setup error; fix the command, do not retry blindly.

Never retry a rejected broker call in a tight loop. Retry only after the
server-provided `retry_after` or `renew_interval_s` has elapsed, and only while
the capability is still inside `EXPIRES` and sufficient time remains before
`MAX_EXPIRES`. Any unknown error, unparsable response, non-200 status, or
uncertain state defaults to `HOLD`.

Default probe lead thresholds (override only with owner approval):

- `BRIDGE_CRED_EXPIRES` <= 300s away, or already past: `FAIL`.
- `BRIDGE_CRED_MAX_EXPIRES` <= 900s away, or already past: `FAIL`.

## 3. Pre-expiry probe

All commands below are read-only and print metadata only. `--now` is only for
reproducible fixtures; omit it for live operation.

### 3.1 Target-lane context probe

Run in the target lane (or with the target lane's env loaded) and compare the
process env with the lane env file when both exist:

```sh
python3 scripts/cred-resign-window-probe-20261223.py \
  --env-file "${BRIDGE_CRED_LEASE_ENV_FILE:-$HOME/.local/state/bridge/cred-broker/lane.env}" \
  --expected-max "<owner-confirmed-rfc3339>" \
  --check-broker --json
```

If the lane env file is not mounted on this host, run process-only:

```sh
python3 scripts/cred-resign-window-probe-20261223.py \
  --process-only --expected-max "<owner-confirmed-rfc3339>" --check-broker --json
```

On the lease/admin host that may perform a renew or bootstrap, additionally
require local prerequisites (gate `BRIDGE_CRED_LEASE_BOOTSTRAP=on`, absolute
0600 admin unix socket, readable lease spec, safe token/env files):

```sh
python3 scripts/cred-resign-window-probe-20261223.py \
  --env-file "${BRIDGE_CRED_LEASE_ENV_FILE:-$HOME/.local/state/bridge/cred-broker/lane.env}" \
  --expected-max "<owner-confirmed-rfc3339>" \
  --require-local-renew --check-broker --json
```

The probe validates, without printing secret values:

- all seven required keys present, no duplicates, no empty values;
- token has `cbt_` prefix, length 47, no whitespace (value redacted);
- broker URL is http(s) with a host and no userinfo (path omitted from output);
- both timestamps parse as timezone-aware RFC3339 and `EXPIRES <= MAX_EXPIRES`;
- remaining `EXPIRES`/`MAX_EXPIRES` time against the lead thresholds;
- optional `--expected-max` equality (`time_source_conflict` on mismatch);
- process env vs lane env file identity (reports mismatching key names only);
- env/socket/token-file permission and symlink safety when present;
- optional read-only `GET <BRIDGE_CRED_URL>/healthz` with `--check-broker`.

The JSON output includes `summary.result`, `summary.disposition`,
`summary.rc`, counts, and per-check `name/status/class/detail`. It never
includes a token, key, or URL path.

### 3.2 CLI self-check

Capture output to a 0600 file and print only safe summary fields; do not paste
whole doctor output or env dumps into reports or chat:

```sh
/usr/local/bin/bridge cred doctor -json -capability-only -no-broker \
  > /tmp/cred-doctor.json 2>/tmp/cred-doctor.err
echo "doctor_rc=$?"
```

Read only `ok`, `ready`, `mode`, `version`, and check names/statuses from the
file, then remove it. The old `4c29f40` binary returned `ok=true` with mode
`full` in this snapshot even when `-capability-only` was passed; do not treat a
doctor pass as proof that the deployed binary has the expiry-alert or renewal
response fixes. Also confirm the deployed version explicitly.

## 4. Renewal and resign procedures

### 4.1 Preferred: watcher-owned renewal

When a single `bridge cred lease watch` (or `cred-lease watch`) owns the
lease:

1. Do not run a manual `renew` or a second watcher. The watcher claims a
   per-path lock and the broker watcher slot; a duplicate exits without
   touching the live env/token files.
2. Verify the live watcher owner and monitor at least one
   `renew_interval_s` cycle.
3. Watch for renewal refusal classes (`renew-too-soon`,
   `renew-cap-reached`, `lease-mismatch`, `lease-scope-denied`) and apply
   section 5.
4. On a successful slide, the watcher atomically rewrites the seven-key lane
   env file (0600), writes `-token-out` first when configured, and updates
   both token and expiry together. Re-run the pre-expiry probe and confirm
   `EXPIRES` advanced and `EXPIRES <= MAX_EXPIRES`.
5. Do not stop the watcher as a troubleshooting step: on SIGTERM/SIGINT the
   watch path revokes the capability it owns. Only stop it as an explicit
   rollback/end action with the rollback plan below.

If the watcher cannot renew before `EXPIRES` or reaches the MAX ceiling,
follow section 4.3 (new lease bootstrap/resign) rather than burning renews.

### 4.2 One-shot renew when no watcher owns the lease

Required preconditions: probe passes; deployed binary includes the
`id`/rotated-token response fix; admin socket/spec/gate prereqs pass;
`EXPIRES` is still in the future; `MAX_EXPIRES` is far enough away that the
slide can succeed; no watcher or other operator owns the lease.

1. Freeze risky lane work and record rollback point R0/R1 (section 4.4).
   Save a 0600 copy of the current env/token files outside the live paths and
   record metadata only (`ID`, `LEASE`, `LANE`, `EXPIRES`, `MAX_EXPIRES`).
2. Run renew without putting any token in argv. The token defaults to the
   current `BRIDGE_CRED_TOKEN` env value. Redirect stdout to a 0600 temp file
   so any rotated token never appears in terminal logs:

   ```sh
   umask 077
   out="$(mktemp /tmp/cred-renew.XXXXXX)"
   chmod 600 "$out"
   BRIDGE_CRED_LEASE_BOOTSTRAP=on /usr/local/bin/bridge cred lease renew \
     -lease "$BRIDGE_CRED_LEASE" \
     -lane "$BRIDGE_CRED_LANE" \
     -socket "$BRIDGE_CRED_ADMIN_SOCKET" \
     > "$out" 2>/tmp/cred-renew.err
   rc=$?
   ```

   `renew` is a one-shot call and does **not** rewrite the lane env file.
3. Inspect the response metadata programmatically, never by `cat`:

   - require rc 0 and non-empty `id`, `expires_at`, `max_expires_at`;
   - require `expires_at <= max_expires_at` and the new expiry is in the
     future and later than the previous expiry;
   - if the response includes `token`, it is a rotated token and must be
     applied; if the binary reports success with an empty `id` or drops a
     rotated token, stop at `rotation_output_missing`.
4. Atomically apply the full seven-key env file (0600) and token file
   (0600) using the lane's existing refresh/watcher path or a same-directory
   `mktemp`/`chmod 600`/`mv` swap. Never write partial keys and never echo the
   token. If the token rotated, the old token may already be invalid; ensure
   the lane refresh path loads the new token before resuming work.
5. Remove the temp response file securely after applying, re-run the probe
   (section 3) and doctor self-check, then unfreeze. If any check fails, go to
   rollback point R1/R2 and classify before further calls.

### 4.3 Bootstrap/resign fallback (new lease)

Use this when renewal is impossible or unsafe: `EXPIRES` passed, `MAX_EXPIRES`
reached/too close, `renew-cap-reached`, token revoked/expired,
`lease-mismatch`/`lease-scope-denied`, or the current lease cannot be renewed
within approved scope. A renewal can never slide past `MAX_EXPIRES`; plan the
resign before the `MAX_EXPIRES` lead threshold.

1. Obtain an owner-approved fresh lease declaration/spec (no invented grants;
   scope and TTL must be approved by the broker admin). This runbook does not
   issue admin requests itself.
2. On the designated lease host, verify local prereqs with
   `--require-local-renew` (gate on, 0600 admin socket, spec). Record rollback
   point R0/R2 by saving the old env/token pair (0600) and metadata.
3. Prefer the long-lived watcher so renewals and atomic file rewrites are
   owned by one process:

   ```sh
   BRIDGE_CRED_LEASE_BOOTSTRAP=on /usr/local/bin/bridge cred lease watch \
     -spec "$BRIDGE_CRED_LEASE_SPEC" \
     -socket "$BRIDGE_CRED_ADMIN_SOCKET" \
     -broker-url "$BRIDGE_CRED_URL" \
     -env-out "$BRIDGE_CRED_LEASE_ENV_FILE" \
     -token-out "$BRIDGE_CRED_LEASE_TOKEN_FILE"
   ```

   For a one-shot registration, use `bridge cred lease bootstrap` with the
   same flags. Do not use `-print-env` in captured logs. The command writes
   0600 files atomically; stdout summaries omit the token.
4. Probe the new identity (`ID`, `LEASE`, `LANE`, `EXPIRES`, `MAX_EXPIRES`)
   and confirm no `identity_mismatch`, no expiry/MAX failures, and no duplicate
   watcher. Start/refresh the lane on the new files and verify its credential
   path before retiring the old capability.
5. Only after new service is verified, end the old lease if still active,
   using the admin host and an explicit audit reason (never from this repo's
   diagnostics):

   ```sh
   BRIDGE_CRED_LEASE_BOOTSTRAP=on /usr/local/bin/bridge cred lease end \
     -lease "<old-lease>" -lane "<old-lane>" -reason "resign-replaced"
   ```

   If the old lease is already expired/revoked, `end` is a no-op; record that
   rather than treating it as rollback success. After ending it, rollback to
   the old capability is no longer possible (R3).
6. Remove old backups only after the approval window closes; keep metadata and
   redacted audit evidence.

## 4.4 Rollback points

Backups contain secrets: store them only in 0600 files, never in git, reports,
chat, or command lines. "Restore" below means an atomic file swap plus a
re-probe and lane refresh; it does not mean re-issuing a token.

| Point | Where | Safe rollback action | Limits |
| --- | --- | --- | --- |
| R0 | Before any broker call | None needed; delete temp files and leave lane untouched. | No state changed. |
| R1 | After one-shot renew response, before env/token swap | Discard response temp file and keep old files only if no token rotated and old `EXPIRES`/`MAX_EXPIRES` are still valid and not revoked. | If token rotated, the old token may be invalid; do not pretend restore works. Re-probe; forward-fix/bootstrap if invalid. |
| R2 | After env/token swap or new lease bootstrap, before old lease end | Stop/freeze the new lane, atomically restore the 0600 old env/token pair, refresh the lane, re-probe, verify old capability is still valid. | Restore is valid only while old `EXPIRES`/`MAX_EXPIRES` are in the future and old capability is not revoked. Stopping a new watcher revokes its own capability. |
| R3 | After old lease end or old capability expiry/MAX | No rollback to old. Forward-fix by bootstrapping a new approved lease or restoring a different still-valid lane. | Old tokens are revoked/expired; preserve audit and declare HOLD if no valid replacement exists. |
| R4 | Binary/config change | Revert deployment only via the approved change process; never disable capability-only/lease-bootstrap gates or expiry alerts to bypass a failure. | This runbook performs no binary/config rollback itself. |

## 5. Failure classification (fail-first)

Classify from the probe check `class` or the broker/CLI signal before acting.
If two classes apply, treat the more severe (terminal) one first. Any
unlisted failure is `HOLD`.

| Class / signal | Source | Meaning | Action |
| --- | --- | --- | --- |
| `env_file_missing`, `env_keys`, `duplicate_key`, `process_env_missing`, `no_complete_source` | probe | Missing/partial/duplicate local credential metadata. | HOLD. Re-select the complete authoritative env pair. Never mix sources. |
| `env_mode`, `env_file_symlink`, `env_file_not_regular` | probe | Lane env file is readable by group/other, a symlink, or not regular. | HOLD. Fix to regular 0600 via atomic write; re-probe. |
| `token_shape` | probe | Token is not `cbt_`, wrong length, or contains whitespace. | HOLD. Do not send it to the broker. Fix the source or request an approved new lease. |
| `broker_url` | probe | URL invalid, non-http(s), missing host, or contains userinfo. | HOLD. Fix config; never embed credentials in URLs. |
| `identity_mismatch` | probe | Process env and lane env file disagree (key names reported, values redacted). | HOLD. Identify the target lane authority and use one matching pair; do not renew with mixed values. |
| `timestamp_parse`, `expiry_order` | probe | Malformed timezone/timestamp or `EXPIRES > MAX_EXPIRES`. | HOLD. Correct metadata source; malformed values are not safe. |
| `expected_max_invalid`, `time_source_conflict` | probe | Task baseline and live `MAX_EXPIRES` disagree. | HOLD. Owner confirms authoritative live broker-issued MAX; pin schedule and re-probe. |
| `expired` | probe / broker 401 | Capability `EXPIRES` has passed. | Terminal for that capability. Do not retry renew with it; go to section 4.3 bootstrap/resign. |
| `expires_within_lead` | probe | Expiry inside the 300s fail lead. | Freeze risky work. Use preferred watcher renewal or approved one-shot path; re-probe. If no safe path, HOLD. |
| `max_within_lead`, `max_reached` | probe / `renew-cap-reached` | Hard MAX is within 900s or already past; renewal cannot pass it. | Terminal for slide; plan/execute new approved lease (4.3). Do not burn renews trying to pass MAX. |
| `renew-too-soon` (HTTP 429) | broker renew | Renewal arrived before `renew_interval_s`; response carries retry-after/hint. | Wait the stated interval. Repeated too-soon means duplicate/manual race: stop extra actor, verify single watcher. Never hammer. |
| `renew-cap-reached` (HTTP 429) | broker renew | `renew_count >= max_renews` or slide would pass `max_expires_at`. | Terminal for renewal. Keep old capability serving only while still valid; bootstrap/resign new lease. |
| `lease-mismatch` (HTTP 403) | broker renew/end | Token/lease/lane tuple does not match. | STOP. Do not retry with guessed IDs. Correct the matching tuple or bootstrap new lease; record identity. |
| `lease-scope-denied` (HTTP 403) | broker | Requested scope/grant denied. | STOP. Do not bypass or broaden scope; seek approved spec/lease. |
| `token-revoked`, `token-expired` (HTTP 401) | broker/data plane | Capability revoked or expired server-side. | Terminal. Do not reuse; bootstrap new lease if work must continue. |
| `lease-required` / capability-only refusal | server/CLI | `capability-only: lease binding required`, or `cred-lease` refusal on a static PAT (rc 2). | HOLD. Never disable capability-only/lease gating to bypass; fix lease binding on the authorized host. |
| `bootstrap_gate_off` | probe `--require-local-renew` / CLI disabled rc 0 | `BRIDGE_CRED_LEASE_BOOTSTRAP` is off, so local renew/bootstrap is disabled. | Use the designated lease host/watcher. Do not set gates casually; with capability-only on, the CLI refuses static PAT. |
| `local_renew_off`, `admin_socket_missing`, `spec_missing`, `token_file_missing` (WARN without `--require-local-renew`) | probe | Executor has no local renewal plane; expects external watcher. | Not a failure. Verify watcher ownership and do not start manual renew locally. |
| `admin_socket_missing`, `admin_socket_not_socket`, `admin_socket_insecure`, `spec_missing` | probe `--require-local-renew` / CLI error | No safe admin socket (must be absolute, unix socket, non-symlink, 0600) or no lease spec. | HOLD local renew/bootstrap. Restore approved socket/spec; never chmod a shared socket or invent grants. |
| `token_file_insecure`, `token_file_missing` | probe when token file configured | Token output file missing, symlink, non-regular, or group/other readable (rc 125-ish CLI refusal equivalent). | HOLD watcher/acp-remote path. Fix via 0600 atomic write; never print token to recreate it. |
| `rotation_output_missing` | operator check / old binary `4c29f40` | Renew succeeded but response lacks non-empty `id` or drops a rotated token. | HOLD. Do not apply partial response. Keep old files only if R1 preconditions hold; otherwise roll forward/bootstrap. Deploy fixed response handling (`8689105` or merged equivalent) first. |
| `broker_unreachable`, `broker_unhealthy` (5xx) | probe health/CLI | Broker unreachable or unhealthy. | Bounded retry only while capability remains valid and before leads; otherwise HOLD/escalate. Record de-identified rc/status. |
| duplicate watcher / lock refusal | CLI watch (`duplicate watcher for lease=...`) | Another watcher owns the paths/lease; rival exited without touching files. | Expected safety rejection. Do not kill the owner or run manual renew; verify live owner and re-probe. |
| `end` failure | CLI end | Old lease end did not confirm. | Do not assume revocation; record failure, keep rollback awareness, retry only with admin authority. |

Broker denial codes map to HTTP status per `docs/cred-broker-stage6-20261214.md`:
renewal codes (`renew-too-soon`, `renew-cap-reached`) -> 429; `lease-mismatch`
-> 403. Admin socket/client validation rejects non-0600, non-unix, or
non-absolute paths before any broker call.

## 6. Post-action verification and handoff

1. Re-run the target-lane probe with the owner-confirmed `--expected-max`.
   Any FAIL => execute the matching rollback point or HOLD.
2. Re-run `bridge cred doctor -json -capability-only -no-broker` capture; read
   only safe fields and check deployed version.
3. Verify exactly one watcher owner (no duplicate watcher), and verify the
   lane env/token files are 0600 and atomically complete (seven keys, rotated
   token applied when present).
4. Record in the settlement report: exact probe/test commands, de-identified
   raw result lines/rc, registry/dual-write/env surface, rollback point
   reached, and any new issue via `lane_notify` (never include tokens or
   `PI_CRED_KEY_*` values).

Marker for this runbook slice: `CRED-MAX-RESIGN-RUNBOOK-DONE`.
