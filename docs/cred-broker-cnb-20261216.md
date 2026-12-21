# CNB credentials through the broker + audit argv redaction (2026-12-16)

Lane: `lane-cnbcred0848` · branch: `fix/cnb-cred-broker-20261216`

## Problem

The 5411 investigation found three gaps:

1. `sync-interface/audit.log` records process `argv` verbatim. When a tool is
   invoked with a token as an argv element (`--token VALUE`, `--password=...`)
   or with URL userinfo, that value is persisted in plaintext.
2. CNB write credentials were not represented in the capability broker:
   `deploy/cred-broker.example.json` only declared `git/github`, and lanes had
   no CNB broker remote rewrite. A CNB token therefore had to be handled by the
   caller (env/file), not leased through `BRIDGE_CRED_URL`.
3. `.cnb.yml` `ifModify` lists only covered build inputs, so pure-doc commits
   (`docs/**`, `reports/**`) or `scripts/**` changes could skip verification.

## Changes

### 1. Retroactive argv redaction (`internal/auditredact`, `cmd/audit-redact`)

- `internal/auditredact` scans a JSONL audit log and replaces:
  - capability / CNB / GitHub / GitLab / JWT / API-key token literals,
  - URL userinfo (`scheme://user:pass@host`),
  - values next to secret-bearing keys (`token`, `password`, `secret`,
    `authorization`, ...) and argv flags (`--token VALUE`,
    `--password=VALUE`, including `cnb-token` / `gh-token`).
- Non-secret fields (timestamps, repos, refs, decisions, non-secret argv) are
  preserved; JSON rows stay valid JSON.
- The report and `-rotation` output contain only a one-way SHA-256 prefix,
  byte length, field path, line range and count. No credential value is ever
  returned, written to the report, or printed.
- `-write` replaces the target atomically via a same-directory temp file,
  `fsync`, rename, mode `0600`. Default is dry-run.

Run on the control host (after taking the normal backup) where the file lives:

```bash
# dry run + value-free rotation list
audit-redact -in /home/collin/.local/state/sync-interface/audit.log \
  -report /tmp/audit-redact-report.json \
  -rotation /tmp/audit-redact-rotation.json

# apply the scrub
audit-redact -in /home/collin/.local/state/sync-interface/audit.log \
  -write -report /tmp/audit-redact-report.json \
  -rotation /tmp/audit-redact-rotation.json
```

Rotation candidates are identified by `(path, reason, value_sha256, bytes,
first_line, last_line, count)`. Because this executor cannot reach the control
host's state directory, the actual historical file has not been rewritten from
this lane; the tool and its tests are committed so the operator can run it
where the file is accessible.

### 2. CNB write credential as broker keystore entry

- `deploy/cred-broker.example.json` adds entry `git/cnb`:
  - `kind: git`, `upstream: https://cnb.cool`, `username: cnb`,
  - `key_ref: git/cnb` (keystore reference; no `token_env` / `token_file`).
  The actual token is stored once in the broker keystore, encrypted with the
  broker master key; it is injected upstream by the broker on redemption and is
  never written to a lane file.
- `deploy/cred-lease.spec.example.json` adds a scoped `git/cnb` grant
  (`fetch` + `push`, only `refs/heads/fix/*`, `feat/*`, `investigate/*`) and
  fixes the existing grant to use the full entry name `git/github`.
- `internal/credtools/cnb.go` adds `BrokerCNBRemote` / `BrokerCNBRemotePrefix`.
  `InstallBrokerRemoteRewrite` now installs both GitHub and CNB `insteadOf`
  rewrites in the lane gitconfig, so `https://cnb.cool/<o>/<r>.git` and
  `git@cnb.cool:<o>/<r>.git` go through the broker relay. Only the rewrite URL
  is written to gitconfig; no token is stored on disk.
- The git credential helper is already broker-host-gated: a capability token
  is only offered to the broker host, never directly to `cnb.cool`.

### 3. `.cnb.yml` `ifModify` completion

Added to the main push Docker, main push Windows, and PR Docker jobs:

- `scripts/**` (all scripts that the pipelines invoke),
- `docs/**` and `reports/**` (pure-documentation commits no longer silently
  skip main/PR verification),
- `.cnb.yml` in the PR Docker job.

## Tests

| Command | Result |
| --- | --- |
| `go test ./internal/auditredact` | PASS |
| `go test ./internal/credtools` | PASS |
| `go test ./internal/credbroker` | PASS |
| `go test ./internal/auditredact ./internal/credtools ./internal/credbroker -count=1` | PASS |
| `go build ./cmd/audit-redact` | PASS |
| `python3 deploy/test_cnb_ifmodify.py` | PASS (3 tests) |
| `python3 deploy/test_dockerfile_control_git.py` | PASS (8 tests) |

Unit coverage includes:

- argv flag/value and `--flag=value` redaction, URL userinfo, preservation of
  non-secret repo/ref argv,
- JSON row shape/timestamp preservation and value-free findings,
- aggregation of repeated findings, mode `0600`, atomic write, idempotence,
- malformed-line textual fallback,
- broker audit `Sanitize` for `cnb_` tokens,
- example config `git/cnb` keystore entry and scoped lease grant,
- CNB remote rewrite URL forms, lookalike/credential/query rejection,
  idempotent `insteadOf` installation, and no capability token in gitconfig,
- `ifModify` coverage for scripts/docs/reports.

## Rotation recommendation list

No credential values are reproduced here. Rotate in this order, after running
`audit-redact -rotation` on the control-host log to map fingerprints to owners:

1. **Any value listed by `audit-redact -rotation`** from
   `sync-interface/audit.log` (argv / detail matches in that file). Revoke the
   old value first, issue a replacement, then store the replacement in the
   broker keystore; do not re-add it to shell history or argv.
2. **CNB write credential** staged into broker keystore as `git/cnb`
   (`bridge cred` admin/keystore install), and the CNB OCI/API token used by
   `.cnb.yml` if it is a long-lived CNB access token. Prefer a short-lived /
   pipeline-scoped token; never pass it as a command-line argument.
3. **GitHub credentials**: broker entry `git/github` (and `GHCR_PAT` in
   `cnb-keys` if the same PAT was ever exposed). Remove any `BRIDGE_RELEASE_PAT`
   or PAT from static lane files; keep only broker lease references.
4. **MCP/delegation token** stored as plaintext `--token` argv in
   `/work/bridge/.pi/mcp.json` (see 新问题): move to a protected file / stdin
   mechanism and rotate the current value.
5. After rotation, run `bridge cred doctor -json` and re-run `audit-redact` in
   dry-run mode to confirm the scrub report has no new findings.

## 新问题 (new problems / boundaries)

1. **Historical `sync-interface/audit.log` is outside this executor.** The file
   and the `sync-interface` source/binary are on the control host, not in the
   bridge repo or this sandbox. The scrubber is implemented and tested, but the
   actual historical file must be processed by an operator on the control host
   with the commands above. Impact: the historical plaintext rows remain until
   that command runs. Suggestion: run `audit-redact -in ... -write` during the
   next control-host maintenance window and keep the value-free rotation report.
2. **CNB OCI registry login cannot use the git relay.** `.cnb.yml` still logs in
   to the CNB OCI registry with the pipeline-native `CNB_TOKEN` (piped via
   stdin, not argv) and GHCR with `GHCR_PAT` from `cnb-keys`. Routing those OCI
   logins through the capability broker would require an OCI/registry relay
   entry in the broker; the current broker only relays git smart-HTTP and API
   headers. Impact: CI registry credentials remain pipeline-scoped rather than
   broker-leased. Suggestion: add a broker OCI login helper/relay if CI
   credentials must also be broker-only.
3. **MCP token in argv.** `/work/bridge/.pi/mcp.json` stores the codeg-mcp
   token as a plaintext `--token` argument (observed in the prior sandbox; not
   echoed here). Impact: process listings and any argv audit log can capture it.
   Suggestion: pass via environment/file descriptor, restrict file mode, and
   rotate.
4. **Control-plane MCP tools.** In the prior sandbox `workspace_control_bash`
   was denied (`sandbox-denied code=tool-blocked`) and
   `check_user_feedback`/`get_session_info` failed with
   `broker round-trip failed: No such file or directory (os error 2)`. This
   lane therefore could not inspect `/home/collin/.local/state` from the
   executor. Impact: verification of the live control-host file was not
   possible here. Suggestion: repair the control-plane MCP broker transport and
   allow the audit-redact command on the control host.
5. **Broker rejects the empty receive-pack probe sent by shallow-clone pushes.**
   Git 2.43 sends a first `POST .../git-receive-pack` with body `0000`
   (`Content-Length: 4`) when the client repository is shallow, before the
   real command/pack POST. The broker treats that as an empty command list and
   returns HTTP 400, aborting the push (the client may still print
   `Everything up-to-date`). Workaround for this lane: push the same commit
   from a fresh non-shallow full-history `--filter=tree:0` checkout. Impact:
   shallow checkouts cannot push through the broker. Suggestion: accept and
   forward the flush-only probe upstream, add a regression test, and deploy the
   broker fix.
