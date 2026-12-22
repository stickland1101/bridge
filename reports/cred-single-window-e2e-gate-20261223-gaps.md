# Gap list — credential single-window e2e chain (baseline 2026-12-22)

Target chain: `button -> GitHub confirmation/prefilled manifest -> private key straight into keystore (never on disk) -> repo selection + install -> auto-discover installation -> configure broker -> canary`.

Current tree checked: `main@12e81210` (same content as `origin/beta@62c645ad` for this area). Fail-first gate: `scripts/acceptance-cred-single-window-e2e-20261223.py`; run result `GATE_RC=1` (see `reports/cred-single-window-e2e-gate-20261223.md`).

## Stage gaps

| # | Chain stage | Current gate | What is missing / evidence | Where the partial work is |
|---|---|---|---|---|
| 1 | Button -> GitHub confirmation/prefilled manifest | **FAIL** | Dash returns page 200 but has no `#credManifestBtn`, no manifest input/same-window submit JS, and `POST /api/creds/manifest/start` returns 404; `manifest_window_enabled=false` in broker `/v1/keystore/list`. No `internal/dash/creds_manifest.go` or broker manifest route on main/beta. | R2 `origin/fix/cred-direct-manifest-window-r2-20261222@4e5c025c` has `manifest_window.go`, `creds_manifest.go`, page/route wiring. Not merged. |
| 2 | Private key -> encrypted keystore, never disk | **BLOCKED** (by stage 1) | No manifest conversion route in main; broker config has no `ManifestWindow`/`GitHubAPIBase`; main does not have `POST /app-manifests/{code}/conversions` (R2 admin-socket route). R2 conversion writes `git_app/<slug>` AppID + RSA PEM into encrypted keystore when `manifest_window: true` and `keystore: true`. | R2 `internal/credbroker/manifest_window.go`, `keystore_admin.go`, `config.go`; base `5460d015` conflicts with current `config.go`/`server.go`. |
| 3 | Repo selection + install | **FAIL** | No install transition on dash page (`installations/new` / install button absent); R2 `manifest/start` returns manifest without `setup_url`/`install_url`; R2 callback accepts only `code`+`state`, no `setup_action=install` / `installation_id` handling. No UI or API for choosing repos before/at install. | Needs design + implementation; not present in main, beta, or R2. |
| 4 | Auto-discover installation -> configure broker | **FAIL** | No installation lookup/discovery on setup completion. Main direct-fetch/mint use static config/constants: `githubAppID = 6345853` and `githubInstallationID = 196115378` in `internal/credbroker/directfetch.go`; `DirectAppID`/`DirectInstallID` are static config fields in `internal/credbroker/config.go` (`DirectFetch`/`DirectMint` validation requires keystore). R2 base predates these files entirely. Callback/setup leg must call GitHub (`GET /app/installations...` / repo installation) with the manifest app key and persist/config broker safely. | Requires rebase of R2 onto current main then new implementation; `s1-mint-r2@10491073` additionally conflicts in `internal/credtools/githelper.go` per batch 0033. |
| 5 | Canary e2e | **BLOCKED** (by stage 4) | No live broker/dash/8023 on this host; no deployed 8023 report found; hermetic gate cannot reach capability issue -> `/v1/capability/direct-fetch` -> mock installation token mint -> audit -> revoke while stages 1-4 are missing. Gate already implements those assertions for future use. | Gate script + existing direct-fetch/mint code on main; needs discovered install/config wiring. |

## Integration / merge gaps

- Merge batch 0033 (`origin/fix/merge-bridge-batch-20261223-0033@77241711`, report `reports/merge-bridge-batch-20261223-0033.md`) skipped both `fix/cred-direct-manifest-window-r2-20261222@4e5c025c` and `fix/cred-direct-s1-mint-r2-20261222@10491073` with `git merge --abort`; it did not merge either.
- `origin/beta@62c645ad` has no manifest files and its content is an ancestor of `main@12e81210`; beta being deployed does not imply manifest is present.
- R2 branch base `5460d015` predates direct-fetch/direct-mint; rebasing onto current main must resolve conflicts in `internal/credbroker/config.go`, `internal/credbroker/server.go` (possibly `internal/credtools/githelper.go` for s1-mint-r2) while keeping both keystore/manifest fields and direct-fetch/mint fields.
- Existing direct-fetch config is static; adding dynamic installation discovery must preserve keystore-only key handling (no private key write/log/response echo) and audit semantics.

## Suggested next sequence

1. Rebase R2 manifest branch onto current main/beta; resolve config/server conflicts and add `manifest_window`/`github_api_base` fields alongside direct-fetch/direct-mint.
2. Add setup/install URI + post-install callback (`installation_id`, `setup_action`, state binding) and repo-selection surface; verify app installation/repositories via GitHub API using app credentials.
3. Add installation auto-discovery + broker reconfiguration/state persistence (replace static install ID use for direct fetch/mint where required), without storing private key outside keystore.
4. Make `scripts/acceptance-cred-single-window-e2e-20261223.py` pass through all 5 stages locally, then merge via merge lane and deploy/verify 8023 on live host with the same evidence shape.
