# Credential enable-readiness re-audit (2026-12-14)

- Branch: `fix/cred-enable-reaudit-20261214`
- Marker: `CRED-ENABLE-REAUDIT-20261214-DONE`
- Audit baseline: bridge `beta` @ `401a005` (merge of `fix/cred-broker-ingress-bootstrap-20261214`)
- Beta head observed after clone: `1872bed`; rechecked immediately before push: `0fa9b20`
  (windows/executor-exe work only; no credential-plane files).
- Mode: read-only audit. No deploy, no merge to `beta`/`main`, no credential-value reads,
  no real entry migration, no staged-PAT deletion.
- Isolated clone: `/work/bridge-cred-reaudit-1797252667-27696`
  (`--single-branch --branch beta`, then one targeted `--deepen` fetch to reach `401a005`;
  no `--unshallow`, no lazy blob fetch, no full-tree blob comparison).

## 0. Gate0 and credential hygiene

| Check | Result |
|---|---|
| Host is control-plane host `hcss-ecs-47d5`? | No. Hostname is `0bc417d8a2aa`; `/work` exists. |
| 12-hex hostname treated as sandbox proof? | No. Gate0 passed on `/work` + hostname inequality + writable isolated dir, not on the hex form alone. |
| Free disk | ~107G available, above the 20G floor. |
| Staged credential | Used only as the git credential-helper **path** (`/work/gitcred-stage/.git-credentials`) for the clone. Its contents were never read and are not quoted here. |
| Production staged PAT | Not modified, not read, not deleted. |
| Secret values in logs/report | No token, PAT, key, or credential file body appears in this report or the saved logs. |

One caveat worth recording: the first full-suite run used a long `TMPDIR`; three tests that
bind Unix sockets failed with `bind: invalid argument` because the temp path exceeded the
socket path limit. Re-running with `TMPDIR=/tmp/cr` made the full suite green. This is
environmental, not a code regression.

## 1. Baseline drift from `401a005`

`git ls-remote origin refs/heads/beta` returned `1872bedf5e78bd1720026639dceeb7a478b6a1ce`
at clone time, so beta had already moved after the task's stated baseline. Immediately before
push it moved again to `0fa9b202e5bef6b7b02240615a85134127db5b0e` (merge of
`fix/executor-exe-unit-20261214`). The clone was taken at `1872bed`; `401a005` is in its
history and `96ce59b` is an ancestor.

`git diff --name-only 401a005..1872bed` touches only:

- `cmd/bridge/dash.go`
- `docs/runtime-policy.md`
- `internal/dash/*`
- `internal/execstate/prune*`
- `internal/executor/prune*`
- `internal/relayctl/prune*`
- `reports/dash-backend-identity-20261214.md`

`git diff --name-only 1872bed..0fa9b20` touches only `.cnb.yml`, the Windows build
workflow/scripts, `Makefile`, `deploy/windows/*`, `docs/windows-serve.md`, and
`reports/executor-exe-unit-20261214.md`.

No file under `internal/credbroker/`, `cmd/cred-*`, `cmd/acp-remote/`, `deploy/docker/`,
or the nginx canonical config changed in either range. The credential-plane conclusions
below therefore apply to `401a005`, `1872bed`, and `0fa9b20`.

## 2. Item-by-item verdict on the 4882 gaps

The 4882 report itself is not in the beta tree; the only in-repo reference is
`docs/cred-ingress-bootstrap-20261214.md:6` ("closes the two remaining production gaps
from the 4882 audit"). The verdicts below use the task's G1/G2/G4 definitions, plus G3
from the same ingress-bootstrap document.

### G1 — image / compose did not contain the broker: **closed at code level**

Evidence:

- `deploy/docker/Dockerfile:43-55` builds `cred-lease`, `cred-git-helper`, `cred-key`,
  and `cred-broker`.
- `deploy/docker/Dockerfile:293-304` installs the three control-plane credential
  binaries (`cred-key`, `cred-broker`, `cred-lease`) into the control image and
  explicitly does **not** install the lane-side `cred-git-helper`.
- `deploy/docker/Dockerfile:332-346` `chmod 0755` + executable/`--help` smoke tests for
  all three binaries.
- `deploy/docker/compose.control.yml:371-389`: `cred-broker` service, profile
  `["cred-broker"]` (default off), explicit config path, loopback `/healthz`, read-only
  config mount, writable state mount, no `BRIDGE_CRED_*` enable switch.
- Static contract tests: `deploy/test_dockerfile_control_cred_image.py:176-207`
  (`_compose_errors`), `:296-300` (broker/lease service contracts), `:302-330`
  (mutation detection). Run result: 6 tests OK.

Caveat: this lane has no Docker daemon (`docker` is not installed), so the image was
not actually built here. "Closed" means the Dockerfile/compose contract is present and
covered by static tests; production build/deploy is still an operator step.

### G2 — no `/v1/cred` ingress to the broker: **closed in-repo for the nginx path; external CF route remains open**

Evidence:

- `internal/credbroker/server.go:107-132`: `DataHandler` binds `/healthz`, `/v1/git/`,
  `/v1/ai/`, `/v1/api/`, conditional `/v1/bundle/`, and a catch-all that audits and
  returns 404. `/healthz` is liveness only (no entry count/names).
- `internal/credbroker/server.go:135-169`: `DataPathPrefix = "/v1/cred"` and
  `stripDataPrefix`; both prefixed and bare spellings work, and the admin plane is never
  behind the prefix.
- `deploy/watchdog/canonical/code.stickland.top:64-100` (and the second server block at
  `:184-210`): `location = /v1/cred` → 308, `location /v1/cred/` → `127.0.0.1:18996`,
  request/connection limits with 429, path preserved, no admin rule.
- `internal/credbroker/ingress_test.go:12-77` proves health 200 with and without prefix,
  git 401 with and without prefix, admin/unknown prefixed routes 404, audit rows
  `token-missing` and `route-not-found`, and no token/secret in the audit log.
- Targeted test `TestDataPlaneIngressPrefix`: PASS.

Still open: the Cloudflare `build_ingress` rule for `colab.uglycat.cc` lives outside this
repo (`colab-lab/harness/deploy_cf.py`, see `deploy/watchdog/canonical/code.stickland.top:72-81`
and `docs/cred-ingress-bootstrap-20261214.md:8-12`). Lanes using `code.stickland.top`
are covered; lanes that must reach the broker through the CF direct hostname are not
covered until that external change is applied.

### G3 — no deploy unit ran `cred-lease bootstrap/watch`; no production `BRIDGE_CRED_DISPATCH*` template: **closed at code level**

Evidence:

- `deploy/docker/compose.control.yml:391-435`: `cred-lease` service, profile
  `["cred-lease"]` (default off), `depends_on: cred-broker`, `BRIDGE_CRED_LEASE_BOOTSTRAP=on`,
  `BRIDGE_CRED_CAPABILITY_ONLY=on`, admin socket, lease spec, lane env file, token file,
  `command: ["watch"]`, and a healthcheck requiring both token and env files to be
  non-empty.
- Same block, lines 401-402 and 428-429: token never in argv/logs; only a 0600 file.
- `deploy/acp-remote.env.example:10-33`: production template with
  `BRIDGE_CRED_DISPATCH=off` by default, and a mutually exclusive lease block
  (`on`, `lease`, `capability_only`, admin socket, URL, declaration file, lease token
  file, lease end). Lines 35-38 explicitly forbid putting the PAT, master key,
  `keys.json`, admin socket copy, or any `cbt_` token in this file.
- Static contract: `deploy/test_dockerfile_control_cred_image.py:210-235` and
  `:299-300`; mutation cases at `:318-322` catch an unprofiled lease service and a token
  in argv.

### G4 — `capability_only` did not require keystore / `key_ref`: **closed**

Evidence:

- `internal/credbroker/config.go:297-300`: `capability_only` without `lease_bootstrap`
  is a hard error.
- `internal/credbroker/config.go:302-305`: `keystore` without `key_file` is a hard error.
- `internal/credbroker/config.go:307-312`: `capability_only` without `keystore` is a hard
  error, with the comment that the GitHub entry must use `key_ref`.
- `internal/credbroker/config.go:359-370`: an entry/header `key_ref` with `keystore` off
  is refused, rather than silently falling back to env/file.
- `internal/credbroker/config.go:372-376`: in `capability_only` mode, a GitHub entry
  without `key_ref` is refused; no env/file fallback remains.
- `internal/credbroker/capability_only_test.go:51-118` covers the four guard cases:
  `capability_only` off keeps the legacy GitHub entry; keystore off is refused; GitHub
  entry without `key_ref` is refused; keystore + `key_ref` passes.
- `internal/credbroker/server.go:242` (lease-required deny) keeps the request path
  fail-closed with 401 when no lease is present.
- Targeted tests `TestCapabilityOnlyConfigGuards`, `TestCapabilityOnlyRefusesUnboundIssue`,
  `TestCapabilityOnlyLeaseE2E`: PASS (E2E 2.31s).

## 3. Remaining gaps before `capability_only` can be opened

Legend: **B** = blocks opening `capability_only` in production; **D** = must be closed
before deleting the static PAT, but does not by itself block the enable canary.

| # | Gap | B/D | Evidence / why |
|---|---|---|---|
| R1 | `deploy/gitcred_guard.py` (staged-credential fingerprint guard) is still shipped and wired into the control image / relay env. | D | `deploy/docker/Dockerfile:320-325`; `deploy/docker/compose.control.yml:232-243` sets `CODEG_MCP_RELAY_GITCRED_DECL/AUDIT/HMAC_KEY`. Stage8 §6.1 still lists retirement. It guards a file that should disappear, so it is cleanup, not an enable blocker. |
| R2 | `internal/relay/policy.go` still contains the legacy staged-file guard. | D | File exists in the tree; grep shows no non-test deployment caller. Mark legacy or remove before PAT deletion. |
| R3 | No per-lane rate limit on `/v1/lease/bootstrap` and `/v1/lease/derive`. | D | `internal/credbroker/leasebootstrap_http.go:19-48` and `:98-120` decode and issue without a limiter; renewal has its own rate limit. The admin plane is unix-socket-only, but a compromised lease host can still mint up to configured limits. Stage8 §6.1 explicitly leaves this open. |
| R4 | External `colab-lab` still owns the static-PAT writer (`GIT_CREDENTIALS_SRC/DST`, `/work/gitcred-stage`, `/root` + `/tmp` `.gitconfig` writes). | D | Outside this repo; `docs/cred-broker-stage8-20261214.md:159-160` marks it open. The 4911 capability support does not by itself remove this writer. |
| R5 | CF direct ingress (`build_ingress` for `colab.uglycat.cc`) is external. | B for CF-direct lanes; not for `code.stickland.top` lanes | Nginx route is in-repo and tested; CF rule is in `colab-lab/harness/deploy_cf.py` per `docs/cred-ingress-bootstrap-20261214.md:8-12`. |
| R6 | No real-host E2E (Kaggle/Colab with the PAT absent from image and notebook bootstrap). | B | `docs/cred-broker-stage8-20261214.md:161`; `docs/cred-broker-stage7-20261214.md:175-176`. Only the local mock exists. |
| R7 | Production wiring is default off: broker config and `acp-remote.env` are not flipped. | B | `deploy/docker/compose.control.yml:357-370` and `deploy/acp-remote.env.example:10-33` are deliberately default-off; flipping is an operator action. |
| R8 | Broker master key / encrypted keystore and entry migration are not provisioned or exercised with the real credential. | B | `cred-key init-key` / `migrate-staged` exist (`cmd/cred-key/main.go:40-56,75-83`; `internal/credbroker/migrate_staged.go:86-128`), but this lane did not read or migrate the real value. |
| R9 | Control image containing the broker has not been built/deployed on the control host by this lane. | B | No Docker daemon here; G1 is code-level only. Build/deploy is an operator step. |
| R10 | Staged PAT has not been rotated/revoked, and the delete pass has not run. | D | `docs/cred-broker-stage8-20261214.md:165-172`; deliberately a user-action item. |

Short answer: the 4882 **code** gaps G1/G2/G3/G4 are closed (G2 only for the nginx path),
but `capability_only` should **not** be flipped in production yet. The remaining blockers
are deployment/credential actions (R5 depending on lane base, R6, R7, R8, R9), not a
missing code guard. R1/R2/R3/R4/R10 must be closed before the staged PAT is deleted.

## 4. Exact deployment order (default-off files first, enable last)

All commands assume the merged beta checkout on the control host. Use the repository's
`deploy/docker/control.env` (0600), never put secret values on the command line.

0. Preflight:
   - confirm beta commit and that `cred-broker`/`cred-lease` are in the built image;
   - run `python3 deploy/test_dockerfile_control_cred_image.py`,
     `python3 deploy/test_cred_ingress_config.py`,
     `python3 deploy/test_gitcred_guard.py`;
   - confirm `control.env` is 0600 and contains only paths/versions, no secrets.
1. Build the control image:
   - `docker build -f deploy/docker/Dockerfile --target control -t "$BRIDGE_CONTROL_IMAGE" .`
2. Recreate the control services **with the env file**:
   - `docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env up -d --build`
   - The `--env-file` is mandatory. Without it, `${BRIDGE_CONTROL_IMAGE:-bridge-control:local}`
     and `${BRIDGE_VERSION:-dev}` (`compose.control.yml:53-60`) fall back to defaults, so
     the relay may keep running an older image while the new one is built. If only the
     relay is being rolled, use `... --env-file deploy/docker/control.env up -d --no-deps relay`.
3. Keep `mcp-relay` exactly as it is:
   - do **not** set `CODEG_MCP_RELAY_BLOCKED_TOOLS`; the default is
     `workspace_bash,workspace_sync,workspace_control_bash`
     (`deploy/codeg-mcp-relay.py:36-50`), and `lane_notify` is intentionally not blocked
     (comment at line 43; test `deploy/test_codeg_mcp_relay_filter.py:19-21`).
   - keep the workspace override mount and binary path unchanged:
     `CODEG_MCP_BIN=/home/collin/.local/bin/codeg-mcp-workspace`,
     `/home/collin/.local/bin/codeg-mcp-workspace:ro`,
     `/home/collin/bridge/deploy/codeg-mcp-workspace.py:ro`
     (`compose.control.yml:227,258-261`).
   - verify with `docker compose ... config` and `docker inspect bridge-mcp-relay` before
     and after the roll; the credential change must not alter these values.
4. Install broker state/config (0600, paths only):
   - master key at `~/.local/state/bridge/cred-broker/master.key`;
   - `cred-broker.json` with `lease_bootstrap:true`, `capability_only:true`, `keystore:true`,
     `key_ref` for the GitHub entry, admin socket only;
   - start only the broker profile:
     `docker compose ... --profile cred-broker up -d cred-broker`;
   - verify `curl -fsS http://127.0.0.1:18996/healthz` = `{"ok":true}`, an unbound
     `/v1/git/...` request is 401, and `/v1/cred/v1/capability` is 404.
5. Install the nginx route and reload:
   - install `deploy/watchdog/canonical/code.stickland.top` to the canonical path,
     `nginx -t`, reload;
   - verify `https://code.stickland.top/v1/cred/healthz` = 200, no-token git = 401,
     `/v1/cred/admin/entries` = 404;
   - if the lane uses the CF direct hostname, apply the external `build_ingress` change
     separately; do not add CF Access to this path.
6. Start the lease unit after the broker is healthy:
   - install `cred-lease.json` (0600, path-only, grants narrowed to `refs/heads/fix/*`
     for the canary);
   - `docker compose ... --profile cred-broker --profile cred-lease up -d cred-broker cred-lease`;
   - verify `lease.token` and `lane.env` are 0600, `lane.env` has exactly the seven
     `BRIDGE_CRED_{URL,TOKEN,EXPIRES,MAX_EXPIRES,ID,LANE,LEASE}` keys, and renew logs
     advance.
7. Canary one lane with the PAT still present but unused:
   - run the real-lane backtest in §6 with a synthetic/short-lived token first;
   - confirm clone/fetch/push on `fix/*` work and the deny matrix is correct;
   - only then enable `acp-remote`:
     `BRIDGE_CRED_DISPATCH=on`, `BRIDGE_CRED_DISPATCH_MODE=lease`,
     `BRIDGE_CRED_CAPABILITY_ONLY=on`, `BRIDGE_CRED_LEASE_TOKEN_FILE`,
     `BRIDGE_CRED_LEASE_END=on`, then restart the runner.
8. Roll out lane by lane. Do not delete the staged PAT until every lane reports
   capability-only and the §7 preconditions are met.

Rollback order: set `BRIDGE_CRED_DISPATCH=off` and restart the runner → end leases
(`cred-lease end` or kill the unit, which calls `/v1/lease/end`) → stop `cred-lease`,
then `cred-broker` → restore the previous nginx file/reload → keep the encrypted state
for forensics. Do not restore a staged PAT copy; use the operator secret store.

## 5. Entry migration checklist (real credential — **user operation**)

This is the part that touches the actual PAT. It was **not** executed by this audit.
The commands below are the reviewed procedure; the operator must run them with the real
value under the control-plane credential policy.

1. Generate the master key once:
   `cred-key init-key -key-file ~/.local/state/bridge/cred-broker/master.key`
   - confirm 0600, 32 bytes, never overwrite an existing key;
   - back it up offline and test a restore before importing anything.
2. Report-only migration (no deletion):
   `cred-key migrate-staged -store <store> -key-file <master.key> -staged <staged-PAT-path> -name github -search-roots /home/collin -upstream https://github.com -expires 90d -rotate-days 30`
   - review `usable`, `warnings`, and that `deleted` is empty;
   - `internal/credbroker/migrate_staged.go:128` intentionally errors when no
     `-delete-roots` is given: report-only never removes files.
3. Review the target set:
   - confirm every path is an expected staged copy, no `/root`/`/tmp` `.gitconfig`
     helper still points at a copy, and no unexpected file is listed;
   - `cred-key list -store <store>` shows the GitHub entry and `git/github` v1 active.
4. Delete pass (after review only):
   `cred-key migrate-staged ... -replace -delete-roots /home/collin`
   - verify the report shows v2 and only the reviewed paths under the delete roots;
   - `underRoots` is the boundary (`migrate_staged.go:252`), so anything outside the
     supplied roots is refused.
5. Switch the broker entry to `key_ref` (git/github), restart the broker, and issue a
   capability. If `capability_only` is on without `key_ref`, startup must fail
   (`config.go:372-376`).
6. Scrub the lease-side copies only after the external writer is stopped:
   `find / -xdev -name '.git-credentials' -o -name 'git-cred*'` (paths only), then remove
   the known copy and the now-empty `/work/gitcred-stage`.
7. Rotate/revoke the PAT at the provider only after every lane is on capability-only
   and the backtest is green. Unlink is not secure erase; rotation is the real control.

**Explicitly not done here:** reading the real PAT, running `migrate-staged` against it,
deleting any staged copy, revoking the PAT, creating the GitHub App, or installing the
master key. Those are credential-owner operations.

## 6. Real-lane backtest checklist

Run from a real lane/lease host, with the PAT absent from the image and notebook
bootstrap. Use a short-lived canary token first.

Environment checks:

- [ ] `/usr/local/bin/cred-git-helper` is executable and `git config --local credential.helper`
      points at it; no `store`/`cache` helper remains.
- [ ] The lane process sees exactly seven `BRIDGE_CRED_*` variables; no
      `GH_TOKEN`/`GITHUB_TOKEN`/PAT variable is set.
- [ ] `curl -fsS "$BRIDGE_CRED_URL/healthz"` returns `{"ok":true}`.
- [ ] No `.git-credentials` exists in the lane home/work tree (check paths only).

Allowed operations:

- [ ] clone through `$BRIDGE_CRED_URL/v1/git/git%2Fgithub/stickland1101/bridge.git`;
- [ ] fetch an existing branch;
- [ ] push a commit to `refs/heads/fix/*`;
- [ ] renew a lease and continue using the same capability;
- [ ] end the lease and confirm the token stops working.

Deny matrix (expect 403 + stable code, no upstream call):

- [ ] push to `beta`/protected ref → `protected-ref`/policy deny;
- [ ] push to a ref outside `ref_allow` → scope/grant deny;
- [ ] force-push / non-fast-forward where disallowed → deny;
- [ ] delete a ref → deny;
- [ ] unknown entry → deny;
- [ ] missing token → 401 `token-missing`;
- [ ] expired token → 401/403 `token-expired`;
- [ ] revoked token after `lease end` → `token-revoked`;
- [ ] derived child outside the parent lane / after parent end → deny.

Audit checks:

- [ ] audit has allow/deny rows with trace/lane/lease/entry, no token or upstream secret;
- [ ] no `Authorization` value, `ghp_`/`github_pat_`, `cbt_`, or `Basic` in the log;
- [ ] `gitcred_guard verify` is not required for the capability path (and is retired or
      left unconfigured).

Recovery checks:

- [ ] kill the lane/lease unit; the supervisor calls `/v1/lease/end` and the capability
      is revoked;
- [ ] broker restart does not resurrect an ended lease;
- [ ] previous image can be restored without a staged PAT (rollback uses the operator
      secret store, not a copy).

Record: lane id, lease id, commit, exact timestamps, status codes, audit excerpts (no
secrets), and pass/fail per row.

## 7. Preconditions for deleting the staged PAT

All must be true; the first false item stops the deletion.

- [ ] Master key generated, 0600, backed up offline, restore tested.
- [ ] `migrate-staged` report-only reviewed: only expected copies, `deleted` empty,
      no warnings that imply an unreadable or unexpected source.
- [ ] Delete pass produced the expected v2 entry and removed only paths under the
      reviewed `-delete-roots`.
- [ ] Broker config is `keystore:true`, `lease_bootstrap:true`, `capability_only:true`,
      and the GitHub entry uses `key_ref`; broker starts clean and denies unbound issues.
- [ ] Nginx `/v1/cred` route (and external CF route if used) is live; `/healthz` 200,
      no-token 401, admin 404.
- [ ] `cred-lease` is healthy: token/env files 0600, seven keys, renew advancing.
- [ ] `acp-remote` is on lease mode with `CAPABILITY_ONLY=on`; all lanes restarted and
      reporting capability-only.
- [ ] Real-lane backtest §6 is green for allow and deny rows, with the PAT absent.
- [ ] External `colab-lab` writer is stopped/removed: no `GIT_CREDENTIALS_SRC/DST`, no
      `/work/gitcred-stage` copy, no `/root` + `/tmp` `.gitconfig` helper writes.
- [ ] Audit log has no plaintext credential; `find` on the lease shows only reviewed
      paths (or nothing).
- [ ] Rollback plan is written and does not depend on the PAT copy being deleted.
- [ ] Only now: rotate/revoke the PAT at the provider; then delete the remaining copies
      and the empty stage dir.

Until then, keep `capability_only` **off** in production where the static PAT is still
the fallback, and keep the staged file 0600. The audit does not authorize deletion.

## 8. Backtest evidence (this lane)

Toolchain: Go 1.27.0 from `/work/bridge-promote-401a005-20261214/toolchain/go`;
`GOCACHE`, `GOMODCACHE`, `GOPATH`, `TMPDIR` under `/tmp` only. Python 3.13.18.

| Check | Command (abridged) | Result |
|---|---|---|
| Build | `go build ./...` | rc=0 |
| Vet | `go vet ./internal/credbroker/ ./cmd/cred-lease/ ./cmd/cred-git-helper/ ./cmd/cred-broker/ ./cmd/cred-key/ ./cmd/acp-remote/` | rc=0 |
| Cred packages | `go test -count=1 ./internal/credbroker/ ./cmd/cred-lease/ ./cmd/cred-git-helper/ ./cmd/cred-broker/ ./cmd/cred-key/ ./cmd/acp-remote/` | all `ok`, 0 fail. credbroker 32.9s (separate run), cred-lease 0.16s, cred-key 9.8s, acp-remote 82.1s; helper/broker have no test files. |
| G1/G2/G4 targeted | `go test ./internal/credbroker/ -run 'TestCapabilityOnlyConfigGuards|TestCapabilityOnlyRefusesUnboundIssue|TestCapabilityOnlyLeaseE2E|TestDataPlaneIngressPrefix|TestMigrateStaged...' -v` | all PASS; `ok ... 2.996s` |
| Full suite | `TMPDIR=/tmp/cr go test ./... -count=1` | rc=0, 56 `ok`, 0 `FAIL` |
| Dockerfile/compose | `python3 deploy/test_dockerfile_control_cred_image.py` | 6 tests OK |
| Ingress config | `python3 deploy/test_cred_ingress_config.py` | 5 tests OK |
| Lane image | `python3 deploy/test_dockerfile_lane_image.py` | 6 tests OK |
| Dockerfile install | `python3 deploy/test_dockerfile_install.py` | 2 tests OK |
| Gitcred guard | `python3 deploy/test_gitcred_guard.py` | rc=0, `OK: gitcred guard probes passed` |

Saved logs (host-local, not committed):
`/tmp/lane-cred-reaudit-20261214/go-test-all-shorttmp.log`,
`go-test-g1g4.log`, `go-test-credbroker.log`, `py-gitcred-guard.log`.

Transparency note: the first `go test ./...` with `TMPDIR=/tmp/lane-cred-reaudit-20261214/tmp`
failed three Unix-socket tests (`internal/archive`, `internal/client`) with
`bind: invalid argument` and one `internal/server` tombstone test. Rerunning the three
packages with `TMPDIR=/tmp/cr` passed, and the full suite with `/tmp/cr` was green.
No credential-package test failed in either run.

## 9. Verdict

- **G1**: closed at code/test level (image + compose contain broker/lease; default off).
- **G2**: closed in-repo for nginx; external CF ingress remains an operator/external-repo
  item.
- **G3**: closed at code/test level (default-off compose lease unit + acp-remote env
  template).
- **G4**: closed (config fail-closed guards + tests).
- **Before opening capability-only**: do R5 (if CF-direct), R6, R7, R8, R9; R1/R2/R3/R4/R10
  are prerequisites for deleting the PAT, not for the first canary.
- **Credential/entry migration and staged-PAT deletion remain user operations.** This
  audit did not perform them and does not authorize them.

Marker: `CRED-ENABLE-REAUDIT-20261214-DONE`
