# Credential broker — Stage8: static-PAT pre-assessment and capability-only switch

Date: 2026-12-14
Branch: `fix/cred-broker-stage8-20261214` (push only, not merged)
Marker: `CRED-BROKER-STAGE8-20261214-DONE`
Baseline: `fix/cred-broker-stage7-20261214` @ `cb6d182` (`beta` @ `96f5224` is an ancestor)
Scope: audit every bridge-side read/dependency point of the staged static PAT, add an off-by-default
capability-only switch that fails closed on a missing capability, and prove both paths with mock E2E.

Explicitly **not** done: deleting or rotating a production PAT, reading any real credential value,
staging/deploying anything, creating a GitHub App, entering account secrets, or touching the broker
master key. The real staging writer is in the external `colab-lab` repo documented by
`docs/lane-gitcred-internal-20261214.md`; this repo has no static-PAT writer.

---

## 1. What changed

| Layer | Switch | Default | Effect when on |
| --- | --- | --- | --- |
| Broker config | `capability_only` (JSON bool) | `false` | Requires `lease_bootstrap`; `POST /v1/capability` without `lease` returns 403 `lease-required` and mints nothing |
| Broker startup | same field | off | `Server.CapabilityOnly = true`; startup banner only, no route change |
| Runner | `BRIDGE_CRED_CAPABILITY_ONLY=on` | off | Requires `BRIDGE_CRED_DISPATCH=on` and a valid declaration at startup; any issuance/lease-token error returns a fatal error instead of continuing with the base env |
| Runner env | same | off | Before issuance it removes static-PAT pointers (`GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM`, `GIT_CONFIG_COUNT/KEY_*/VALUE_*`, `GIT_ASKPASS`, `SSH_ASKPASS`, `GIT_CREDENTIAL_HELPER`, `GIT_CREDENTIALS`) from the lane environment |
| Lease helper | `BRIDGE_CRED_CAPABILITY_ONLY=on` | off | If `BRIDGE_CRED_LEASE_BOOTSTRAP` is off, `cred-lease` exits 2 with “refusing to continue on a static PAT” instead of the legacy inert exit 0 |

Default-off is byte-identical: with all Stage8 values absent/false, no broker route/field is read, no
env entry is removed, and every Stage4-7 return value is unchanged.

The runner's fail-closed path covers initial dispatch and migration:
`issueDispatchCredential` now returns `([]string, error)`; `migrate.go` propagates the error and
discards only the never-uploaded handle. A capability that cannot be issued therefore stops the lane
instead of leaving it on a pre-staged credential.

---

## 2. Full-repo audit and coverage matrix

Method: `rg` over the whole tree for `git-credentials`, `gitcred-stage`, `GITCRED_*`,
`credential.helper`, `GIT_CONFIG_GLOBAL`, `GITHUB_TOKEN`/`GH_TOKEN`/`GIT_TOKEN`, followed by reading
each non-report hit. Credential files were only `stat`-ed (mode/owner/size); no content was read.
Reports under `reports/` are historical records, not executable dependencies.

Legend: **direct** = reads or verifies the staged file; **pointer** = writes/selects a helper or env
that points at it; **consumer** = consumes a capability today.

| # | Kind | Dependency point | Current dependency | Can the capability path replace it? | What is missing |
| --- | --- | --- | --- | --- | --- |
| 1 | direct | `deploy/gitcred_guard.py` — `fingerprint`, `build_declaration`, `verify`, `render_scoped_gitconfig`, `copy_candidates`, `scrub`, `end_session` | Opens/stat the staged file, hashes it, renders a `store --file=` helper, scrubs copies | **Not yet.** The guard is entirely path/file-based; a capability has no file to fingerprint. | Add a token/capability verification mode, or retire the guard after the staging writer is removed. |
| 2 | direct | `deploy/test_gitcred_guard.py` | Tests fixed staged paths and file-level HMAC declarations | Not yet (mirrors #1) | Replace with capability-path tests or delete with the guard. |
| 3 | direct | `deploy/codeg-mcp-relay.py` — `GITCRED_DECL/SOURCE/FINGERPRINT/HMAC`, `_gitcred_decl_verify`, `verify_staged_credential` | On each `tools/call`, reads the staged file and compares sha256/scope/expiry; absent declaration is deliberately lazy | **Partially.** With no staged file the guard is inert (fail-open by design), but the relay cannot verify a lease capability. | Either remove the GITCRED_* env wiring in the capability-only deployment, or add a capability-aware check. Leaving the current wiring is safe (no file ⇒ lazy), but is dead code. |
| 4 | pointer | `deploy/docker/compose.control.yml` — `CODEG_MCP_RELAY_GITCRED_DECL/AUDIT/HMAC_KEY` | Enables the relay's staged-file guard | Yes: unset/empty returns to legacy behavior; eventually remove | Deployment change only; not done here. |
| 5 | pointer | `deploy/docker/Dockerfile` — installs `gitcred_guard` | Ships the file-based guard in the control image | Yes, once #1/#2 are retired | Remove the COPY/symlink in the image change. |
| 6 | consumer | `cmd/cred-git-helper/main.go` | Reads `BRIDGE_CRED_TOKEN` when git asks for a credential; never reads a PAT | **Already capability-only.** | Install the binary on the lane and point `credential.helper` at it (no deploy unit yet). |
| 7 | consumer | `cmd/cred-lease/main.go` | Writes the seven `BRIDGE_CRED_*` values to a 0600 env file; `bootstrap/watch/renew/end` | **Already capability-only.** | A deploy unit must invoke `bootstrap`/`watch`, export the file, and run `end` on death. Stage8 only adds the fail-closed gate. |
| 8 | consumer | `cmd/acp-remote/cred_dispatch.go`, `main.go`, `migrate.go` | Issues a per-dispatch capability or reuses/derives the lease capability; reads `BRIDGE_CRED_LEASE_TOKEN_FILE` (0600) | **Yes, now switchable.** Stage8 adds fail-closed mode and static-pointer stripping. | Production must set the switch on only after the lease bootstrap hook exists; token file provisioning is still deployment. |
| 9 | consumer | `cmd/cred-broker/main.go`, `internal/credbroker/*` | Broker holds upstream token refs (`token_env`/`token_file`) and mints capabilities; never stages a lane PAT | **Yes — this is the issuer.** Stage8 refuses unbound issue under `capability_only`. | Real upstream credential/App and deployment remain user-action items. |
| 10 | direct | `internal/relay/policy.go` — `CredentialFingerprint`, `FingerprintFile`, `VerifyStagedCredential`, `CredentialGuard`, `ErrCredentialMismatch` | Reads/hashes a staged file before “use” | **Yes: retire it.** No non-test caller was found in this repo; the relay currently uses the Python guard. | Remove the Go guard + `policy_test.go` entries, or leave inert and document as legacy. |
| 11 | docs | `docs/lane-gitcred-internal-20261214.md` | Documents the staging paths, two HOME helpers, residual risks, and the P0/P1 plan | Yes, but the doc still describes the PAT as current state | Rewrite the “current state” as historical and mark the capability path as the target. |
| 12 | docs | `docs/lane-gitcred-oss-20261214.md` | Survey references the staged file as the baseline | Yes, as background only | No code change; keep as research history. |
| 13 | docs | `docs/cred-broker-stage6-20261214.md`, `docs/cred-broker-stage7-20261214.md` | Residual-delete checklist | Yes, updated by this report | Keep the old checklists for history; this file is the current one. |
| 14 | docs | `reports/gitcred-hygiene-step1-2-20261214.md` | Records file-level fingerprints/permissions | N/A (audit history) | Keep as evidence; do not rewrite. |
| 15 | non-path | `internal/dash/queue.go` PAT redaction | Redacts token-shaped strings in output | N/A | No dependency; redaction stays useful for capability tokens too. |
| 16 | external | `colab-lab/harness/executor_lease.py` staging (`GIT_CREDENTIALS_SRC/DST`, two `.gitconfig` writes) | Copies the PAT to `/work/gitcred-stage/.git-credentials` and points `/root` + `/tmp` at it | Yes, by removing the copy and exporting `BRIDGE_CRED_*` instead | Outside this repo: not audited line-by-line, not modified. This is the actual staging writer. |

**Audit conclusion.** Every bridge-side *consumer/verifier* of the static PAT is now either replaced
by the capability path (#6-#9) or has a clear retirement/inert path (#1-#5, #10). No bridge code writes a
static PAT at all; the only writer is the external `colab-lab` bootstrap. What remains is therefore
split cleanly into repo code cleanup and user-action credential/deployment items.

No secret values, token prefixes, or credential fingerprints were copied into this report or into the
lane environment. The only observed credential fact is the pre-existing `stat`: regular file, mode
0600, root-owned, 128 bytes.

---

## 3. Capability-only behavior (fail-closed)

```
broker: capability_only=true                       runner: BRIDGE_CRED_CAPABILITY_ONLY=on
  issue request without lease ──► 403                startup: dispatch/declaration/lease token
  issue request with lease    ──► capability           │
                                                       ├─ invalid/missing ──► exit 1, no lane
                                                       └─ valid ──► strip static git env pointers
                                                                     └─ issue/derive
                                                                          ├─ error ──► exit 1, no env
                                                                          └─ ok ──► 0600 env file
cred-lease: capability_only=on + lease_bootstrap=off ──► exit 2 (“refusing … static PAT”)
```

There is no PAT fallback branch in capability-only mode: the error is returned to the caller before
`buildArgv` uploads an env file, and the migration path returns the same error to its retry loop.

---

## 4. Mock end-to-end

`internal/credbroker/capability_only_test.go` (`TestCapabilityOnlyLeaseE2E`) uses a real `git`
client, a real `git http-backend` upstream and the broker relay:

1. lease bootstrap with `CapabilityOnly` + lease plane enabled;
2. lane environment contains exactly the seven `BRIDGE_CRED_*` values, no upstream secret;
3. clone, upstream advance + fetch, and `fix/*` push all succeed with only the capability;
4. push to `beta` is denied (`protected-ref`), and no upstream ref is created;
5. broker clock +2 h denies the same token (`token-expired`);
6. a fresh lease capability is denied after `EndLease` (`token-revoked`);
7. audit log contains neither the upstream secret nor either capability token.

`cmd/acp-remote/cred_stage8_test.go` covers default-off, startup gating, missing-capability
fail-closed, static-pointer stripping, and the unchanged base env when off.
`cmd/cred-lease/main_test.go` covers the helper's fail-closed gate and the legacy inert exit.
Existing Stage4-7 tests continue to pass unchanged.

---

## 5. Backtest

Environment: `go1.27.5`, `GOROOT=/tmp/lane-bridge-merge-0826/go`, short `GOTMPDIR` (Unix-socket
tests need a path under 108 bytes). Commands run in `/work/bridge-cred-stage8-8f3a`.

| Command | Result |
| --- | --- |
| `go build ./...` | PASS, no output |
| `go vet ./...` | PASS, no output |
| `go test ./...` | PASS: 51 packages `ok`, 8 packages without tests, 0 FAIL |
| `go test -race ./internal/credbroker/` | PASS: `ok … 9.883s` |
| `go test ./internal/credbroker/ -run CapabilityOnly -v` | PASS: config, unbound-issue, lease E2E (1.67 s) |
| `go test ./cmd/acp-remote/` | PASS: includes Stage8 + Stage4-7 dispatch/lease tests |
| `go test ./cmd/cred-lease/` | PASS: includes the new capability-only gate |

Default-off regression is covered by the unchanged full suite, including
`TestLeaseBootstrapOffByDefault`, `TestCredDispatchDefaultOffIsNoop`,
`TestCredDispatchLeaseModeDefaultOff`, and `TestCapabilityOnlyDefaultOffKeepsBaseEnv`.

An initial full run failed only `internal/client` because `GOTMPDIR` made a Unix-socket path longer
than the 108-byte limit; rerunning with `/tmp/lc8t` passed. That failure is environmental, not code.

---

## 6. Remaining checklist before deleting the static PAT

### 6.1 Repo code items (no credential values required)

- [ ] Retire `deploy/gitcred_guard.py` and `deploy/test_gitcred_guard.py`, or add a capability-token
      mode; remove the `COPY` in `deploy/docker/Dockerfile`.
- [ ] Remove `internal/relay/policy.go`'s staged-file guard and its tests, or mark it legacy and
      ensure no deployment constructs it.
- [ ] Remove or empty `CODEG_MCP_RELAY_GITCRED_DECL/AUDIT/HMAC_KEY` in
      `deploy/docker/compose.control.yml` once the staged file is gone.
- [x] Add a deploy unit that runs `cred-lease bootstrap|watch`, imports the 0600 `BRIDGE_CRED_*`
      file into the lane, runs `cred-lease end` on death, and installs `cred-git-helper` as the git
      `credential.helper`. See `docs/cred-ingress-bootstrap-20261214.md` (compose profile
      `cred-lease`, default off).
- [ ] Flip the production wiring last: broker `lease_bootstrap:true` + `capability_only:true`;
      runner `BRIDGE_CRED_DISPATCH=on`, `BRIDGE_CRED_DISPATCH_MODE=lease`,
      `BRIDGE_CRED_LEASE_TOKEN_FILE`, `BRIDGE_CRED_LEASE_END=on`, `BRIDGE_CRED_CAPABILITY_ONLY=on`.
- [ ] Add per-lane rate limiting on `/v1/lease/bootstrap` and `/v1/lease/derive` (still open from
      Stage6/7; a trusted admin socket can otherwise mint up to the configured limits).
- [ ] In the external `colab-lab` repo, remove `GIT_CREDENTIALS_SRC/DST`, the `/work/gitcred-stage`
      copy, and the `/root` + `/tmp` `.gitconfig` helper writes; export the capability env instead.
- [ ] Run a real-host E2E (Kaggle/Colab) with the PAT absent from the image and notebook bootstrap.

### 6.2 User-action credential / deployment items (deliberately not performed)

- [ ] Rotate and revoke the existing lane PAT after all lanes are on capabilities (ordering matters:
      revoke only after the image/notebook no longer references it).
- [ ] Create/install the GitHub App (or choose another short-lived issuer), store its private key on
      the control plane, and wire installation-token minting for the upstream side.
- [ ] Remove the PAT from image build args, CI secret stores, notebook secrets, and any operator
      shell history/config that still exports it.
- [ ] Broker master key / state encryption key: generate, store, and rotate as a separate credential
      task.
- [ ] Deploy/merge: this branch is push-only; merging to `beta`, deploying, or deleting the branch
      is an operator decision.

Until 6.1 and 6.2 are done, keep `capability_only` **off** in production: Stage8 proves the
capability-only path and provides the switch, but it does not remove the last staged copy or rotate
the credential.

CRED-BROKER-STAGE8-20261214-DONE
