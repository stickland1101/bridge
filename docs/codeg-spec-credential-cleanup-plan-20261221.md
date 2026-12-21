# Plan: remove plaintext credential fields from codeg specs and MCP config (2026-12-21)

Status: **plan only.** No codeg spec, codeg DB row, MCP config, or credential was
modified or rotated in lane `fix/unicom-canary-prep-20261221`. No credential values
were read into or copied into this plan/report/commits; existing references are by
field path/fingerprint only.

Scope: `~/.local/state/bridge/custom-agent-*.json`, codeg `custom_agent` records
(API `acp_list_custom_agents` / `acp_save_custom_agent` on `:3080`, not `:44313`),
`deploy/canary/pi-unicom-probe.json`/generated canary specs, and plaintext
`--token` argv in `mcp.json` (notably `/work/bridge/.pi/mcp.json`, which is
untracked). Build on, do not duplicate:

- `docs/cred-broker-cnb-20261216.md` (rotation findings/order, `audit-redact`,
  `bridge cred doctor -json`)
- `docs/acp-remote-control-image-20261214.md` (API backup/save flow; preserve
  `spec.binary[*].sha256` and `-adapter`/`-env`/`-set` args except the planned
  credential changes)
- `scripts/update-remote-specs.py` (9 specs, truth sha256, `--check` mode,
  key-order/indent-preserving atomic writes)
- `internal/agents/spec.go` (secret values belong in
  `~/.config/bridge/acp-remote.env` via `ACP_REMOTE_ENV_FILE`, not in spec)
- `deploy/codeg-mcp-workspace.py` / `deploy/lease-token-map.example.json` /
  `deploy/cred-lease.spec.example.json` (capability-broker references instead of
  inline tokens).

## 1. Value-free inventory and audit (first, read-only)

1. Freeze and fingerprint, never print values:
   - store copies of spec/API snapshots under a 0700 dir with 0600 files;
   - record `sha256(path)` and per-file schema, plus a manifest of field paths.
2. Enumerate only the known bounded locations (no whole-repo/whole-file dumps):
   - local `custom-agent-*.json` files (including specs for `pi-remote` and the
     canary probe), codeg API list output, canary template
     `deploy/canary/pi-unicom-probe.json`, and known `.pi/mcp.json` files.
3. For each candidate field, print only: path, key name, value type, value length,
   `sha256(value)[:12]` fingerprint, and classification
   (`SECRET_ENV_VALUE` / `SECRET_ARGV` / `SECRET_HEADER` / `NONSECRET`). Never
   print the value, first/last chars, or a reversible encoding.
4. Candidate detection:
   - keys matching secret names (`pass*`, `secret`, `token` except path-only
     `token_file`, `api_key`, `cookie`, `authorization`, `credential`) and known
     non-secret allowlist (`ACP_REMOTE_ENV_FILE`, `BRIDGE_CONFIG`, `GOMEMLIMIT`,
     `HOME`, `IS_SANDBOX`, `BRIDGE_MARK`, etc. from `spec.go`);
   - value patterns for credential shapes without echoing the match;
   - argv fields containing `--token`, `--api-key`, `--password`, or
     `-set TOKEN=...`;
   - MCP config args/env containing inline tokens.
5. Produce a table of `{resource, field_path, key, length, fingerprint, category}`
   in the lane report. Zero actual credential values in logs/commits/reports.
   Verify with grep for allowlisted secret-pattern names after producing the table
   (searching our output files, not dumping configs).

## 2. Target design (single source of truth)

- Credential **values** live only in the capability broker / provider secret
  store, or in `~/.config/bridge/acp-remote.env` (0600, not in git) as the
  remote adapter's runtime env file. Specs contain only paths/pointers, env
  variable **names** (forwarding/whitelist), and non-secret settings.
- `custom-agent-*.json` `spec.binary[*].env` must not carry secret values; use
  `ACP_REMOTE_ENV_FILE=~/.config/bridge/acp-remote.env` and `-env NAME` forwarding
  names. Do not place tokens in `args`, `-set`, headers, or MCP `--token` argv.
- `.pi/mcp.json` must not contain inline tokens in `args`. Prefer the credential
  broker/helper or env/file indirection supported by the MCP client; if the
  current client cannot do that, rotate the token and isolate a 0600 per-user
  config as a time-boxed interim with a PLAN debt, never commit `mcp.json`.
- Preserve `spec.binary[*].sha256`, `-adapter`, `-cwd`, `-backend`, and existing
  non-secret `-set` arguments; canary remains without `-fallback`.

## 3. Execution phases (separate approved change, after audit)

1. **Backup**: export via `acp_list_custom_agents` and copy local specs to 0600
   backup dir with fingerprints; do not print specs to terminal logs.
2. **Move values out**:
   - merge required env values into `~/.config/bridge/acp-remote.env` atomically
     (0600, fsync, temp rename) via a non-echoing helper/credential broker command;
   - remove secret values from spec env rows (keep/forward variable names via
     `-env`), add pointer `ACP_REMOTE_ENV_FILE` where needed;
   - update specs via codeg API only on the `:3080` control plane using
     `acp_list_custom_agents` -> modify only the target fields ->
     `acp_save_custom_agent`; re-read and verify fingerprint list has zero secret
     values in specs while non-secret fields/args/sha are unchanged;
   - remove plaintext `--token` from `mcp.json` and wire broker/helper or env/file
     path; keep file 0600 and untracked.
3. **Rotate exposed credentials** (values only in broker/keystore, never logs):
   follow the order/checklist in `docs/cred-broker-cnb-20261216.md` — start from
   `audit-redact -rotation` findings, rotate affected CNB/GitHub/provider/MCP/
   delegation credentials, update broker/env references, then run
   `bridge cred doctor -json` and `audit-redact` dry-run and verify no plaintext
   remains. If rotation order conflicts, the existing cred-broker doc wins.
4. **Purge stale copies**: old spec exports, DB backups, transcripts/control-plane
   logs containing the old plaintext values are exposure surface; scrub or delete
   per retention policy with fingerprints recorded (no values). Do not keep old
   plaintext spec backups as rollback after rotation.

## 4. Verification / real smoke (no fake PASS)

- Value-free audit re-run over specs, API list, canary template, `.pi/mcp.json`
  must report zero `SECRET_*` findings (failed output must not echo values).
- Confirm `scripts/update-remote-specs.py --check` behavior for remote specs and
  sha256 truth unchanged; check codeg API readback preserves spec shape/args.
- Real smoke for every modified agent/config: real start, key path, real
  interface call; capture module/spec, exact command, raw rc. Unit/build-only does
  not count. If auth relies on broker, confirm broker injects it without putting
  values in argv/logs.
- Negative checks: start with missing env value fails with clear error, no
  fallback to colab/kaggle; grep diff/logs/reports for known secret shape names
  returns zero actual values.

## 5. Rollback

- Keep pre-change backup only long enough to revert pointer/spec config; if
  values were already rotated, rollback must point at the new broker/env values,
  never back to exposed plaintext.
- If a moved agent fails smoke: restore previous non-secret spec structure and
  correct the env var name/whitelist/pointer; if env file is corrupt, restore
  from 0600 backup and retry; if still failing, remove only the new agent entry
  (canary) rather than weakening production auth to plaintext.
- If exposure is suspected during migration: rotate immediately, purge old
  backups/logs, and record fingerprints only.

## 6. Debts into PLAN

- **Driver root fix**: `internal/agents` env/spec merge behavior that can fall
  back to writing/retaining secret values in spec/root env should be removed or
  guarded so plaintext cannot reappear; add regression test without real secrets.
- **MCP argv auth**: support env/file/broker indirection for MCP tokens so
  `--token` argv is unnecessary; until then rotate + isolate 0600 config as debt.
- **Codeg API**: consider redaction/masking on list/export endpoints and explicit
  secret-field rejection in `acp_save_custom_agent`.
- **CI guard**: add a value-free secret-field scanner (allowlist + key/pattern
  check) to spec/template/MCP validation; ensure output only fingerprints.
- **Backup/log retention**: scrub old spec exports, codeg DB backups, and
  transcripts that contain pre-rotation plaintext; document retention/purge.
- **Apply after canary**: execute this plan only after the unicom canary PASS and
  backends restore preflight; do not combine with production routing changes.
