# artifacts ensure exec-bit fix — lane settlement (2026-12-13)

- Lane: `fix/artifacts-ensure-execbit-20261213`
- Marker: `ARTIFACTS-EXECBIT-20261213-DONE`
- Base: `origin/beta` @ `d27ed48`
- Fix commit: `36e87ca` (`fix(artifact): enforce exec bit for file artifacts on ensure`)
- Scope: **fix branch only**; no merge into `beta`/`main` was performed.
- Gate0: **PASS** on lease host `1bb373d13b26` (not the control-plane `hcss-ecs-47d5`): `/work` present, `/work/gitcred-stage/.git-credentials` present (128 bytes, mode 0600), `df` free 108G. Start notification was written before any write.

## 1. Root cause

### 1.1 Wrong manifest mode for an executable file artifact

`internal/artifact/agents.json` declared the `pi-acp-pkg` file artifact with:

```json
"mode": "0644"
```

`pi-acp-pkg` is the pi ACP adapter bundle, not data; a fresh `bridge artifacts ensure` therefore installed `/work/pi-acp-pkg.cjs` as `-rw-r--r--`. The neighboring `pi-acpinator` artifact was already `0755`, which is why the failure looked selective.

Blame: the `0644` value was introduced by `05b7497` (okx-crawler lane, 2026-11-27), not by the Kaggle probe lane.

### 1.2 `ensure_file` skipped permission repair on a verify hit

In `internal/artifact/artifact.go`, `ensure_file()` did:

```sh
if verify "$dest" "$sha"; then echo "ok $name $dest"; return 0; fi
```

If the content hash matched, ensure returned success without applying the declared mode. This made the bug sticky:

- an old install or out-of-band staging left the file at 0644;
- every later ensure saw a matching SHA and reported `ok`;
- the lane still failed with `code=126`.

### 1.3 `ensure_tar` skipped the chmod list on a marker hit

`ensure_tar()` only applied its `chmod` list during a fresh unpack. When the `.bridge-artifact-<name>.sha256` marker matched, it returned early. A tar artifact whose executable had been changed to 0644 stayed non-executable forever. This is the same class of bug for file-kind and tar-kind artifacts.

### 1.4 Why the Kaggle probe reproduced it

`bridge artifacts ensure -backend kaggle-balsercamps-3/-5` installed all 9 artifacts, but file-kind artifacts landed without an exec bit. On colab the same binaries were `-rwxr-xr-x` because of a different staging history; manually running `chmod +x` made the probe pass, and new kernels reproduced it because ensure re-applied the manifest mode / trusted an existing 0644 file.

## 2. Fix

- `internal/artifact/agents.json`: `pi-acp-pkg` mode `0644` -> `0755`.
- `internal/artifact/artifact.go`:
  - `ensure_file()` on a verify hit compares `stat -c %a` with the declared mode (`${mode#0}`) and runs `chmod "$mode"` when they differ.
  - `ensure_tar()` on a marker hit re-applies `chmod 0755` to every path in the manifest chmod list, failing if a listed path is missing (broken install is no longer reported as `ok`).
- `internal/artifact/artifact_test.go`:
  - `TestEnsureFileRepairsMissingExecBit`: pre-plants a 0644 destination with the correct SHA, runs ensure, asserts it is repaired to 0755 and `mode & 0111 != 0`.
  - `TestAgentsManifestFileArtifactsAreExecutable`: every `kind=file` artifact in `agents.json` must declare an exec bit.
  - `TestEnsureTarAndLinks`: after a marker-hit ensure, changes chmod-list files to 0644 and asserts a second ensure repairs them without re-installing.

The fix is general for all file-kind artifacts (and tar chmod lists), not a special case for `pi-acp-pkg.cjs` / `pi-acpinator`.

## 3. Verification

Commands run on the lease host with Go 1.27.5:

```text
go test -count=1 ./internal/artifact ./internal/agents ./cmd/bridge ./cmd/acp-remote
ok  github.com/stickland1101/bridge/internal/artifact  0.840s
ok  github.com/stickland1101/bridge/internal/agents    0.138s
ok  github.com/stickland1101/bridge/cmd/bridge         24.995s
ok  github.com/stickland1101/bridge/cmd/acp-remote     76.509s

go test -count=1 -v ./internal/artifact
PASS (11/11 tests, including the two new regression tests)

go vet ./internal/artifact ./internal/agents ./cmd/bridge ./cmd/acp-remote
rc=0
```

`gofmt` was applied; `git diff --check` is clean.

Branch push was verified with `git ls-remote`:

```text
36e87ca7920f78ca8519f1228d640f3ac56ec389  refs/heads/fix/artifacts-ensure-execbit-20261213
```

No merge, rebase, or write to `beta`/`main` was done. A settlement report commit is the only additional commit on the branch.

## 4. Gitcred staging investigation (investigation only; no implementation)

### 4.1 Observed state on this lane

- `/work/gitcred-stage/.git-credentials`: 128 bytes, mode 0600, sha256 `93e3b1af...` (fingerprint only; content never read into a report/log).
- `/root/.config/git/credentials`: same sha256 as the staged file, mode 0600, copied at 01:40:20.
- `/work/gitcred-stage` file mtime was refreshed at 02:37:40, i.e. the staging path is periodically rewritten, not a one-shot baked image.
- `/work/.colab-lab/pi-acp-pkg.sha256` exists; the runtime is a Colab runtime (colab-lab harness), not a Kaggle kernel.

### 4.2 Bridge repository: consumers only, no writer

Searching the bridge tree for `gitcred-stage`, `git-credentials`, and `credential.helper` found only verification/consumption code:

- `deploy/codeg-mcp-relay.py`: `credential_policy()` + `verify_staged_credential()`; default path `/work/gitcred-stage/.git-credentials`; fingerprint env `CODEG_MCP_RELAY_GITCRED_FINGERPRINT`, source env `CODEG_MCP_RELAY_GITCRED_SOURCE`.
- `internal/relay/policy.go`: `FingerprintFile()`, `VerifyStagedCredential()`, `CredentialGuard` (refuses to use a credential whose source/hash changed).
- `internal/relay/policy_test.go`, `deploy/test_codeg_mcp_relay_sandbox.py`: tests for that verifier.

No bootstrap, claim, or artifact-install code in this repository writes a credential file. `bridge artifacts ensure` handles public artifact URLs and SHA256 values only. This is consistent with the documented rule that executor bootstrap metadata contains no token.

### 4.3 Who stages credentials for Colab leases

The staging writer lives in the external `colab-lab` repository (read-only cross-check at `16554be44a8d2d9e720f5bce803334c17853be75`), in two layers.

1. **Controller-side writer (actual creator of `/work/gitcred-stage`)**
   - `harness/executor_lease.py`:
     - `GIT_CREDENTIALS_SRC = "newapi/.secrets/git-credentials"`
     - `GIT_CREDENTIALS_DST = "/work/gitcred-stage/.git-credentials"`
     - `_sync_git_credentials()` reads the local source, base64-encodes it into a Colab `execute_code` cell, writes the destination, and `chmod 0600`; it then configures the default helper for both root and lane HOMEs.
   - It is called after workspace unpack (`workspace_synced`), and the create/bootstrap pre-sync path passes `strict=True`, so a missing local source aborts lease creation instead of silently producing a credential-less lease.

2. **Bootstrap-side consumer/verifier**
   - `harness/colab_templates.py::_GIT_CRED_STAGE_TEMPLATE` and `ensure_git_credentials()`:
     - candidate roots `/work/credstage` and `/work/gitcred-stage`;
     - candidate files `.git-credentials`, `.config/git/credentials`, `credentials`;
     - copies the first hit to `~/.config/git/credentials`, `chmod 0600`, sets the store helper, runs `GIT_TERMINAL_PROMPT=0 git ls-remote <explicit remote> HEAD`, and records only `rc`;
     - missing staging raises `RuntimeError("gitcred staging missing: ...")` and bootstrap exits non-zero.
   - `harness/provider_bootstrap.py` embeds the same template and only runs it when `BootstrapSpec.git_cred_stage_roots` is non-empty. No shipped config currently sets that field, so this generic path is not the Colab lease's source of `/work/gitcred-stage`.

So for Colab: controller writes `/work/gitcred-stage`; bootstrap copies it to the runtime HOME and hard-fails Gate0 if absent. The `/work` file is not created by bridge.

### 4.4 Why Kaggle lacks staging

- `harness/kaggle_lease.py` uses Kaggle kernel push plus `kaggle/bootstrap.py`. It has no `_sync_git_credentials`, no Colab `execute_code` call, and no equivalent push of a credential file.
- `kaggle/bootstrap.py` is a separate single-file bootstrap. It reuses parts of the Colab logic but **does not embed `_GIT_CRED_STAGE_TEMPLATE`**. Its claim sources are env / Kaggle Secrets / private `bridge-claim.json`, and they carry relay claim fields only.
- Therefore a Kaggle kernel has no `/work/gitcred-stage/.git-credentials`; a real merge lane there is correctly BLOCKED at Gate0. Simply setting `BootstrapSpec.git_cred_stage_roots` would not fix it, because the Kaggle path does not call the generic provider bootstrap.

### 4.5 Options and recommendation

**Recommended option (parity, no credential in artifacts/kernel source):** add Kaggle credential staging in `colab-lab`'s Kaggle controller/bootstrap, using a dedicated Kaggle Secret (the same `UserSecretsClient` mechanism already used for claim nonce) that holds a **repo-scoped, short-lived token** (GitHub App installation token preferred; fine-grained PAT only if App tokens are unavailable). Bootstrap would:

1. read the secret without printing it;
2. atomically write `/work/gitcred-stage/.git-credentials` with mode 0600 (temp file + `os.replace`);
3. configure the store helper only for the executor HOME;
4. run `GIT_TERMINAL_PROMPT=0 git ls-remote <explicit bridge URL> HEAD` and record only `rc`;
5. hard-fail before declaring the lease ready if staging or `ls-remote` fails;
6. remove the staged file on teardown (or let the lease's `/work` lifecycle do so).

This keeps the credential out of the artifact manifest, kernel `script.py`, Kaggle datasets, argv, logs, and reports, and gives the same Gate0 behavior as Colab.

**Fallback if per-account Kaggle Secrets cannot be provisioned:** push a short-lived token from the control plane over the already-authenticated relay tunnel after executor registration, through a narrow write-only endpoint that:

- accepts the secret on stdin (never argv), authenticated to the lease;
- writes only `/work/gitcred-stage/.git-credentials`, atomically, 0600;
- records/verifies the fingerprint through the existing `relay.CredentialGuard` / `VerifyStagedCredential` path;
- logs only path, byte count, and fingerprint, never the content;
- expires/rotates the token and clears staging on teardown.

This is a bridge design change and was **not implemented** in this lane.

**Rejected / unsafe:** embedding credentials in `agents.json` or any artifact URL, putting them in the Kaggle kernel script or a dataset, passing them in argv, logging them, using a long-lived personal token, or falling back to anonymous clone (which cannot access the private repo and would hide the Gate0 failure).

**Residual risk to record:** all lanes on a leased host currently run as root and share `/work`. A 0600 file does not isolate one root-run lane from another. The existing Colab model already accepts this trust domain; the Kaggle implementation should not widen it. Prefer per-lane, repo-scoped, short-TTL tokens rather than a shared long-lived credential.

## 5. Scope guard

- Credential staging was **investigated and reported only**; no credential staging code was added in this lane, and no credential value was printed, copied into the repo, or included in this report.
- Only the fix branch was pushed. `beta`/`main` were not modified.

`ARTIFACTS-EXECBIT-20261213-DONE`
