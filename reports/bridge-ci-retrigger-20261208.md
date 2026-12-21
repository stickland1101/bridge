# BRIDGE-CI-RETRIGGER 2026-12-08

Task: re-trigger GitHub Actions for bridge main after `bc9376c` produced zero runs and no GHCR manifests.
Remote (explicit, not inferred): `https://github.com/stickland1101/bridge.git`.

## Gate0 evidence

- Created `~/.config/git`; copied `/work/credstage/credentials` to `~/.config/git/credentials`; `chmod 600` (mode `600`, owner `root`).
- Configured `credential.helper=store` (`git config --global --get credential.helper` → `store`).
- Credential contents were never printed, written to this report, or committed.
- `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main`, rc=0, raw output:

```text
bc9376c3250da732d64d819762e0c2f8ab631299	refs/heads/main
```

- Exact match to required `bc9376c3250da732d64d819762e0c2f8ab631299` → GATE0-PASS.

## Checkout evidence

- Fresh clone of the explicit remote into `/work/bridge-checkout`, `git checkout main`, `git fetch origin main --prune`, `git reset --hard origin/main`.
- `git rev-parse HEAD` → `bc9376c3250da732d64d819762e0c2f8ab631299`.
- `git status --porcelain=v1` produced no output (clean worktree).

## Empty commit

Command: `git commit --allow-empty -m "ci: retrigger docker build (bc9376c push produced no Actions run)"`

- Empty commit SHA: `9b28466ab0c8bbc2a5cc1df7536cbd18417121d5`
- No files changed; no workflow/spec edits; no local image build or pack.

## Push and recheck

`git push origin main` raw output:

```text
To https://github.com/stickland1101/bridge.git
   bc9376c..9b28466  main -> main
```

Post-push `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main`, rc=0, raw output:

```text
9b28466ab0c8bbc2a5cc1df7536cbd18417121d5	refs/heads/main
```

## Actions run evidence

Polled `GET /repos/stickland1101/bridge/actions/runs?head_sha=9b28466ab0c8bbc2a5cc1df7536cbd18417121d5&per_page=100`. Token was read in-process only via `git credential fill`; never printed or persisted.

- `total_count`: `1` (was `0` for `bc9376c` per task background).
- Run id: `47905605835`
- Name: `Docker images`
- Status transitions: `queued` → `in_progress` → `completed`
- Conclusion: `success`
- `created_at`: `2026-12-07T19:57:06Z`
- `updated_at`: `2026-12-07T20:00:31Z`
- `head_sha`: `9b28466ab0c8bbc2a5cc1df7536cbd18417121d5`
- URL: `https://github.com/stickland1101/bridge/actions/runs/47905605835`

## GHCR manifest evidence

Packages REST API was unavailable with the supplied credential: `GET /orgs/stickland1101/packages/container/{pkg}/versions` returned HTTP 404, `GET /users/stickland1101/packages/container/{pkg}/versions` returned HTTP 403 (`Resource not accessible by personal access token`). `docker` CLI is absent. Fallback used the GHCR Distribution v2 manifest endpoint with the token held only in memory (`git credential fill` → token → `ghcr.io/token` exchange → authenticated manifest GET); no token was printed or stored.

Tag queried: `9b28466` (short 7 of the empty-commit SHA). Both manifest GETs returned HTTP `200` with `Content-Type: application/vnd.oci.image.index.v1+json`:

| Package | Tag | `Docker-Content-Digest` |
| --- | --- | --- |
| `ghcr.io/stickland1101/bridge-control` | `9b28466` | `sha256:5e22300f2fe2682878769329c2a4fb72ed57736e6c2fba83f3c1c59362980c97` |
| `ghcr.io/stickland1101/bridge-relay` | `9b28466` | `sha256:92389a7fe896da044f6cadfe3adfd220888431aeeb2c9096102f426e141ded49` |

Returned manifest bodies also hash to the same digests (sha256), confirming tag→manifest resolution.

## Final main head

- Last verified head before this report commit: `9b28466ab0c8bbc2a5cc1df7536cbd18417121d5` (from the post-push `ls-remote` above).
- This report commit itself moves `main` and is expected to trigger one additional Actions run; the **final head after this report commit is to be taken from `git ls-remote` performed after the push of this report** (recorded in the task handoff response, since a commit cannot contain its own SHA). The GHCR car step should be executed by the pool against that final head.

BRIDGE-CI-RETRIGGER-DONE
