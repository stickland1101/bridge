# Single-window credential e2e gate — fail-first baseline (2026-12-22)

- Lane: `cred-single-window-e2e-gate-20261223`
- Branch: `fix/cred-single-window-e2e-gate-20261223`
- Base: `12e81210` (`origin/main`, Merge PR #67 from beta; `origin/beta` = `62c645ad`, content ancestor of main)
- Deliverable: fail-first acceptance gate + gap list, not a chain implementation
- Marker: `CRED-SINGLE-WINDOW-E2E-GATE-DONE`
- Result: **expected FAIL** (`rc=1`) against the current tree; no chain stage was faked or marked PASS.

## Premise check (repo/live evidence)

The premise "Manifest 已合入部署待 dash 端到端实证" is **false** on the current shape:

- `main@12e81210` and `beta@62c645ad` contain **no** `manifest_window`/`creds_manifest` implementation (`git ls-tree` grep found no manifest files; `internal/credbroker/config.go` has no `ManifestWindow`; `internal/dash` has no manifest route/page button).
- `origin/fix/cred-direct-manifest-window-r2-20261222@4e5c025c` exists but was **skipped** by merge batch 0033 (`origin/fix/merge-bridge-batch-20261223-0033@77241711`, report `reports/merge-bridge-batch-20261223-0033.md`) with conflicts in `internal/credbroker/config.go` and `internal/credbroker/server.go`; `s1-mint-r2@10491073` was skipped with the same plus `internal/credtools/githelper.go`.
- R2's base `5460d015` predates the direct-fetch/direct-mint code now on main (static `githubAppID=6345853` / `githubInstallationID=196115378` in `internal/credbroker/directfetch.go`), so the R2 branch cannot be treated as deployable as-is.
- No live broker/dash/8023 listener is present on this host (host probe showed only kernel_manager 6000, jupyter 9000, node 8080, sshd 2222, python 36563, 127.0.0.11:41019). No 8023 report exists in the checked refs.
- A milestone `lane_notify` for this premise mismatch was sent (seq 1, `2026-12-22T19:25:31Z`).

## Smoke section (mandatory)

- Module: `cred-broker` + `bridge dash` + fail-first gate script `scripts/acceptance-cred-single-window-e2e-20261223.py` against a loopback mock GitHub API.
- Exact command (isolated clone, session tmp):
  ```
  cd /work/bridge-credwindow-20261222-c18bdfcc && python3 scripts/acceptance-cred-single-window-e2e-20261223.py --repo-root /work/bridge-credwindow-20261222-c18bdfcc --temp-dir /tmp/bridge-credwindow-20261222-c18bdfcc --summary-out /tmp/bridge-credwindow-20261222-c18bdfcc/gate-summary.json
  ```
- What actually started/was invoked (not unit/build alone): built and started real `./cmd/cred-key`, `./cmd/cred-broker` (loopback data addr + admin Unix socket + temp keystore), and `./cmd/bridge dash` (loopback, trust-proxy-auth, temp creds DB/state), plus an in-process loopback mock GitHub API. Called dash `GET /` and `POST /api/creds/manifest/start` over HTTP, then tore everything down. Generated app test key stayed in the script's process memory; no key/token was printed.
- Result (raw gate lines, already redacted by construction; `rc` captured with `PIPESTATUS`):
  ```
  GATE_CHECK {"evidence": {"df_at_least_20g": true, "free_gib": 103.62, "github_rewrite_present": true, "hostname": "1bec8bc3dd96", "insteadof_entries": 4, "is_git_repo": true, "lease_env_present": true, "origin_host": "code.stickland.top", "origin_is_broker": true, "repo_root": "/work/bridge-credwindow-20261222-c18bdfcc"}, "result": "PASS", "stage": "gate0_env"}
  GATE_CHECK {"evidence": {"build_rc": {"bridge": 0, "cred-broker": 0, "cred-key": 0}, "init_key_rc": 0, "master_key_mode": "0o600", "mock_health_http": 200, "mock_upstream": "loopback", "root": "/work/bridge-credwindow-20261222-c18bdfcc"}, "result": "PASS", "stage": "build_bins"}
  GATE_CHECK {"evidence": {"broker_list_http": 200, "broker_started": true, "dash_health_http": 200, "direct_fetch_enabled": false, "manifest_window_enabled": false}, "result": "PASS", "stage": "broker_dash_start"}
  GATE_CHECK {"evidence": {"action_is_github_new_app": false, "action_state_matches": false, "has_manifest_button": false, "manifest_has_install_url": false, "manifest_has_setup_url": false, "manifest_name_present": false, "manifest_permissions_prefilled": false, "manifest_public_false": false, "manifest_redirect_is_callback": false, "manifest_url_present": false, "missing": ["has_manifest_button", "page_has_start_endpoint", "page_has_manifest_input", "page_submits_same_window", "start_http", "start_ok", "state_len>0", "action_is_github_new_app", "action_state_matches", "manifest_name_present", "manifest_url_present", "manifest_redirect_is_callback", "manifest_public_false", "manifest_permissions_prefilled"], "page_has_manifest_input": false, "page_has_start_endpoint": false, "page_http": 200, "page_submits_same_window": false, "secret_marker_in_page_or_start": false, "start_has_install_url": false, "start_http": 404, "start_ok": false, "state_len": 0}, "result": "FAIL", "stage": "step1_button_github_confirm"}
  GATE_CHECK {"evidence": {"error": "blocked: no manifest state from step1"}, "result": "FAIL", "stage": "step2_privkey_keystore_memory"}
  GATE_CHECK {"evidence": {"has_install_url": false, "has_setup_url": false, "install_url_path": "", "manifest_keys": [], "missing": "no setup_url/install_url and no repo-install transition surface", "page_install_signals": {"cred_manifest_install": false, "installations_new": false, "manifest_setup_path": false}, "setup_url_path": ""}, "result": "FAIL", "stage": "step3_repo_select_install"}
  GATE_CHECK {"evidence": {"error": "no local setup/discovery callback target; manifest has no setup_url/install workflow", "install_url_present": false, "mock_installation_lookups": [], "setup_url_present": false, "used_fallback_callback": false, "used_setup_url": false}, "result": "FAIL", "stage": "step4_discover_config_broker"}
  GATE_CHECK {"evidence": {"error": "blocked: step4 installation discovery/config did not PASS"}, "result": "FAIL", "stage": "step5_canary"}
  GATE_FAILED step1_button_github_confirm,step2_privkey_keystore_memory,step3_repo_select_install,step4_discover_config_broker,step5_canary
  GATE_RESULT FAIL
  GATE_RC=1
  RUN_RC=1
  ```
- Interpretation: Gate0 env, build and real process startup PASS; the five chain stages fail/block at the first missing surface. The script exits 0 only if every stage PASSes. Secret-scan stages after step1 were not reached because the manifest start flow is absent; the script is written to scan runtime files and admin responses for PEM headers/body probe, conversion code and fake token whenever those stages become reachable.

## Registration-surface checklist

- Registry (`docs/lifecycle-registry.md`): **无** — this lane adds only an acceptance script, a baseline report and a gap list; no runtime service/shadow registration, no production config, no deployment.
- Env: **无** — no new or changed production env var. The gate consumes existing `BRIDGE_CRED_LEASE` (presence only, value never printed) and session `TMPDIR`; all test ports/keys/state live in the per-run temp dir.
- Dual-write: **无** — isolated loopback broker + temp keystore; no shared DB, state dir, or dual-write path touched.
- Conflict: **无新增冲突** — worktree is isolated `/work/bridge-credwindow-20261222-c18bdfcc`; concurrent lane's path `/work/bridge-credcanary-ae337a78-r2` and branch `fix/cred-direct-canary-gate-20261223` were not modified. Integration conflicts for R2/s1-mint-r2 are documented in the gap list; this branch does not merge them.
- Schema: **无** — no schema/API/production route changes. Required future setup/discovery contract is documented only.

## New issues

- No new issue beyond the already-notified premise mismatch. The gate run confirms the expected missing stages and adds the concrete gap list in `reports/cred-single-window-e2e-gate-20261223-gaps.md`: missing dash manifest wizard/button/start route (404), R2 not mergeable onto current main without rebase conflicts, no repo-selection/install leg (`setup_url`/`install_url` absent in R2), no installation auto-discovery or broker reconfiguration, and no live 8023 deployment.
- Existing issue reference: `lane_notify` milestone seq 1 (premise mismatch, evidence and next step).

## Settlement

已结算待合（branch pushed + marker recorded; not complete until merged to main/beta through the merge lane).
