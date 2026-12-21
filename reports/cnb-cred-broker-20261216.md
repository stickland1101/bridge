# Settlement report — CNB credential broker + audit argv redaction

Lane: `lane-cnbcred0848`  
Marker: `CNB-CRED-BROKER-0848-DONE`  
Branch: `fix/cnb-cred-broker-20261216` (base `beta` @ `f8607c2`)  
Checkout: `/work/bridge-lane-cnbcred0848`  
Temp dir: `/tmp/lane-cnbcred0848`

## Gate0 / precheck

- `/work` exists on an overlay filesystem with ~107 GiB available (> 20 GiB);
  no writes were made before this check passed.
- The sandbox hostname is a 12-hex executor id, not the control-plane host
  `hcss-ecs-47d5`; Gate0 was positively satisfied by verifying `/work` exists
  and the target repo is reachable through the capability credential broker
  (`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`).
- Fresh isolated checkout at `/work/bridge-lane-cnbcred0848`:
  `git init`, single-branch explicit-refspec `--depth=1 --filter=tree:0` fetch
  of `beta`, checkout `f8607c2 docs: record beta merge batch
  MERGE-BRIDGE-BETA4-0900-DONE`, then branch
  `fix/cnb-cred-broker-20261216`.
- During this lane remote `beta` advanced to `964fb22`; `f8607c2` is an
  ancestor (merge-base check passed), so the branch stays based on the lane's
  starting beta and was not rebased.
- Reachability verified with `git ls-remote` (no anonymous clone; broker
  credential helper supplied the capability). No `--unshallow`,
  `--no-filter`, `--find-object`, or bulk blob comparison was used.

## Delivered changes

1. **Audit argv redaction** — `internal/auditredact/auditredact.go`,
   `cmd/audit-redact/main.go`, `internal/auditredact/auditredact_test.go`.
   - Scrubs JSONL audit rows: credential literals (capability/CNB/GitHub/
     GitLab/JWT/API-key), URL userinfo, secret key-value pairs, and argv
     flag/value pairs including `--token VALUE`, `--password=VALUE`,
     `--cnb-token`, `--gh-token`.
   - Report/rotation output contains only SHA-256 prefix, byte length, field
     path, line range and count; no credential value is echoed.
   - `-write` performs same-directory atomic rename with mode `0600`;
     malformed rows get a textual fallback.
   - Also extended `internal/credbroker/audit.go` `Sanitize` to cover `cnb_`
     tokens while preserving the token prefix in the placeholder.
2. **CNB write credential through broker capability**
   - `deploy/cred-broker.example.json`: `git/cnb` entry with
     `upstream: https://cnb.cool`, `username: cnb`, `key_ref: git/cnb`
     (keystore only; no env/file reference).
   - `deploy/cred-lease.spec.example.json`: scoped `git/cnb` grant
     (fetch/push, topic refs only) and corrected GitHub entry name to
     `git/github`.
   - `internal/credtools/cnb.go`, `internal/credtools/cnb_test.go`:
     CNB remote parser/rewriter, broker-path construction, rejection of
     lookalike hosts/userinfo/extra path/query; `InstallBrokerRemoteRewrite`
     installs both GitHub and CNB `insteadOf` rewrites idempotently with no
     token in gitconfig.
   - Broker keystore `git/cnb` holds the actual credential encrypted at rest;
     it is injected upstream by the broker, never written to lane disk.
3. **`.cnb.yml` `ifModify` completion**
   - Main Docker push, Windows main push, and PR Docker jobs now include
     `scripts/**`, `docs/**`, `reports/**`; PR Docker job also includes
     `.cnb.yml`.
   - Added `deploy/test_cnb_ifmodify.py` static coverage tests.
4. **Documentation** — `docs/cred-broker-cnb-20261216.md` (operator commands,
   rotation list, boundaries).

## Verification commands and results

All commands were run inside `/work/bridge-lane-cnbcred0848` on the final
working tree:

- `go test ./internal/auditredact ./internal/credtools ./internal/credbroker -count=1`
  → **PASS** (`ok` for all three packages).
- `go test ./cmd/audit-redact ./internal/auditredact ./internal/credtools ./internal/credgate -count=1`
  → **PASS** (`cmd/audit-redact` no test files; all test packages `ok`).
- `go test ./internal/credbroker -run 'TestExampleConfigHasCNBKeystoreEntry|TestExampleLeaseGrantNamesCNBEntry' -count=1`
  → **PASS**.
- `go test ./internal/credbroker -run TestAuditSanitizePatterns -count=1`
  → **PASS**.
- `go build ./cmd/audit-redact` → **PASS**.
- Synthetic CLI smoke run (under `/tmp/lane-cnbcred0848`, fake fixture values;
  no real credential):
  - dry-run report: 3 lines, 2 redacted, rotation entries emitted without
    values;
  - `-write` run: plaintext token values absent after rewrite, file mode
    `0600`, 3 valid JSONL rows remained.
- `python3 deploy/test_cnb_ifmodify.py` → **PASS** (3 tests).
- `python3 deploy/test_dockerfile_control_git.py` → **PASS** (8 tests).
- Branch pushed and head verified after push with `git ls-remote origin
  refs/heads/fix/cnb-cred-broker-20261216` (implementation commit `60e1400`;
  the final report commit is pushed on top). The push used the non-shallow
  fallback described in 新问题 5 because the original shallow checkout is
  rejected by the broker's empty receive-pack preflight handling.

## Rotation recommendation list

No credential values are reproduced here. Run `audit-redact -in <audit.log>
-rotation <path>` on the control host to obtain the value-free fingerprint list
(path, reason, SHA-256 prefix, length, line range, count), then rotate:

1. Every value identified in `sync-interface/audit.log` (argv/detail matches):
   revoke first, issue replacement, store replacement in the broker keystore;
   never place it in argv, shell history, or a lane file.
2. CNB write credential: install the replacement as broker entry `git/cnb`
   (`key_ref: git/cnb`); rotate any long-lived CNB/OCI access token used by
   `.cnb.yml` if it was ever exposed, preferring pipeline/short-lived tokens.
   The CI login path pipes `CNB_TOKEN` via stdin, not argv.
3. GitHub credentials: broker `git/github` keystore entry and `GHCR_PAT` in
   `cnb-keys` if it overlaps with anything exposed; clear any static
   `BRIDGE_RELEASE_PAT` from lane files and use broker leases.
4. MCP/delegation token found as plaintext `--token` argv in
   `/work/bridge/.pi/mcp.json`: move to a protected file/stdin mechanism and
   rotate the current value.
5. After rotation run `bridge cred doctor -json` and an `audit-redact` dry run
   to confirm no new findings.

## 新问题

1. **Historical `sync-interface/audit.log` is not reachable from this
   executor.** The file and `sync-interface` source/binary live on the control
   host, not in the bridge repo or this sandbox. Evidence: `/home/collin` in
   the executor has only a dangling `bridge -> /work/bridge` symlink, and the
   prior sandbox's `/home/collin/.local/state` artifacts were lost on session
   migration. Impact: historical plaintext argv rows remain until an operator
   runs the committed `audit-redact` tool where the file exists. Suggestion:
   run dry-run then `-write` on the control host in the next maintenance
   window; file is atomically replaced mode `0600` and rotation is recorded
   value-free.
2. **CNB OCI registry login is not proxied by the capability broker.**
   `.cnb.yml` still logs in to the CNB OCI registry using the pipeline-native
   `CNB_TOKEN` (stdin, not argv) and to GHCR using `GHCR_PAT` from `cnb-keys`.
   The broker currently relays git smart-HTTP and API headers, not an OCI
   registry login. Impact: CI registry credentials remain pipeline-scoped, not
   broker-leased. Suggestion: add an OCI login relay/entry if CI registry
   credentials must also be broker-only.
3. **MCP token stored in argv.** Prior evidence: `/work/bridge/.pi/mcp.json`
   contains the codeg-mcp token as a plaintext `--token` argument (value not
   echoed). Impact: process listings and argv audit logs can capture it.
   Suggestion: move to protected file/file-descriptor/env and rotate.
4. **Control-plane MCP transport failures observed in the prior sandbox.**
   `workspace_control_bash` returned `sandbox-denied code=tool-blocked`, and
   `check_user_feedback`/`get_session_info` failed with `broker round-trip
   failed: No such file or directory (os error 2)`. Impact: live control-host
   state could not be inspected from the executor. Suggestion: repair the MCP
   broker transport and permit the audit scrub command on the control plane.
5. **Shallow-clone pushes are rejected by the broker receive-pack relay.**
   With a shallow checkout, Git 2.43 sends a preflight `POST
   .../git-receive-pack` whose body is only the empty flush pkt-line
   (`Content-Length: 4`, `0000`) before uploading the pack. The broker answers
   HTTP 400 (`empty receive-pack command list`), so `git push` aborts and then
   misleadingly prints `Everything up-to-date`. Evidence: `GIT_TRACE_CURL=1`
   showed the `0000` POST and HTTP 400; `GIT_TRACE_PACKET=1` showed the full
   66-ref advertisement and the subsequent `shallow`/update command was never
   accepted. Pushing the identical commit from a non-shallow full-history
   `--filter=tree:0` checkout succeeded; no `--unshallow`/`--no-filter` was
   used. Impact: any lane with a shallow checkout cannot push through this
   broker. Suggestion: accept and forward an empty `0000` receive-pack probe
   (or return the upstream 200), add a regression test, and deploy the broker
   fix; until then push from a non-shallow clone.
