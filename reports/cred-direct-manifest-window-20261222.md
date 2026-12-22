# Cred direct manifest single-window wizard — settlement (2026-12-22)

- Branch: `fix/cred-direct-manifest-window-20261222`
- Marker: `CRED-DIRECT-MANIFEST-WINDOW-DONE`
- Base: `main` @ `5460d01` (repo `bridge`)
- Isolated worktree: `/work/bridge-cred-manifest-fe70417d` (unique suffix; session-private temp subdir; never `/work/bridge`)
- Status: pushed on fix branch only; beta merge deferred to merge batch; not merged yet

## Implementation

- Single-window GitHub App Manifest flow: dash serves one button (`GitHub App 一键接入`, no added secondary explanatory labels). Clicking it POSTs `api/creds/manifest/start` (`X-Bridge-Dash`, admin + CSRF), which allocates a random single-use 15-minute state and returns GitHub's manifest form target plus manifest JSON. The browser submits the manifest form to GitHub with one click, GitHub redirects back to `GET /api/creds/manifest/callback?code=...&state=...`, and dash exchanges `{actor, code}` with the broker's admin-socket route. The dashboard then returns to `#creds` (HTML) or JSON metadata. No manual App ID/private-key entry.
- Broker admin-only route `POST /v1/keystore/app-manifests/convert` (registered only when `manifest_wizard: true` and keystore is enabled): validates a bounded one-time code, calls configured `{manifest_api_base}/app-manifests/{code}/conversions` with no Authorization header and redirects refused, and seals the returned App ID + RSA PEM directly into the encrypted keystore as `kind=git_app` under the broker-config entry name (default `git/github-app`). The PEM is never returned by HTTP, logged, or written loose; upstream failures return 502 without storing anything. The route is absent from the data plane (404).
- `git_app` keystore kind stores `app_id` in policy metadata and validates PKCS#1/PKCS#8 RSA PEM in memory; list/check/grant paths expose metadata only, never the key.

## Registration surface checklist

| Surface | Location | Change |
|---|---|---|
| Broker config | `internal/credbroker/config.go` | opt-in `manifest_wizard` (default off), `manifest_api_base` (https; http only loopback), `manifest_entry_name` (validated fixed name) |
| Keystore model | `internal/credbroker/keystore.go` | `KindGitApp = "git_app"`, non-secret `AppID` in `KeyPolicy`/`KeyInput`/`KeyEntry`, RSA PEM validation |
| Broker wizard | `internal/credbroker/manifest_wizard.go` | conversion handler, upstream hardening, direct encrypted `Put` |
| Broker server | `internal/credbroker/server.go` | `Manifest *ManifestWizard`; mounts admin route only when enabled |
| Broker startup | `cmd/cred-broker/main.go` | wires `EnableManifestWizard` behind config flag and fails loud if misconfigured |
| Dash routing | `internal/dash/dash.go` | suffix routes `/api/creds/manifest/start` (POST) and `/api/creds/manifest/callback` (GET) before `/api/creds` |
| Dash wizard | `internal/dash/manifest_wizard.go` | origin validation, single-use state TTL, admin role/callback conversion bridge, audit |
| Dash creds bridge | `internal/dash/creds_broker.go`, `internal/dash/creds.go` | pass `app_id`, accept `git_app` list kind, expose non-secret `app_id` |
| Dash UI | `internal/dash/page.go` | one button; hidden manifest form submit; no extra explanatory labels |
| Tests / smoke | `internal/credbroker/manifest_wizard_test.go`, `internal/dash/manifest_wizard_test.go`, `scripts/smoke-cred-manifest-window.sh` | unit + full dash flow + real broker local-mock smoke |
| Not changed | DB schema, deploy defaults, production config, `main`/`beta`, rate-limit/nft policy | no schema or deployment default enabled; flag remains default off |

## Verification

- Whole tree: `go build ./...` → `BUILD_RC=0`; `go vet ./...` → `VET_RC=0`.
- Full package tests on final implementation:
  `go test ./internal/credbroker ./internal/dash -count=1` →
  `ok github.com/stickland1101/bridge/internal/credbroker 60.818s`, `ok github.com/stickland1101/bridge/internal/dash 22.561s`.
- Final targeted rerun after adding dashboard full-flow test:
  `go test ./internal/credbroker -run 'TestGitApp|TestManifest' -count=1` → `ok github.com/stickland1101/bridge/internal/credbroker 0.302s`;
  `go test ./internal/dash -run 'TestCredsManifest' -count=1` → `ok github.com/stickland1101/bridge/internal/dash 0.348s`.

## Smoke section

Module: `cmd/cred-broker` real binary + `internal/credbroker` manifest conversion route against a loopback mock GitHub conversion endpoint; ephemeral generated RSA key lives only in the mock/encrypted state.

Exact command:

```
bash scripts/smoke-cred-manifest-window.sh
```

Verbatim desensitized output (no real credentials; ephemeral fake conversion PEM never printed):

```
SMOKE_RESPONSE={"app_id":424242,"entry":{"name":"git/github-app","kind":"git_app","username":"x-access-token","upstream":"https://github.com","policy":{"ops":["fetch","push"],"refs":["refs/heads/fix/*","refs/heads/feat/*"],"app_id":424242},"app_id":424242,"version":1,"created_at":"2026-12-22T15:57:55.616254809Z","updated_at":"2026-12-22T15:57:55.616254809Z","expires_at":"0001-01-01T00:00:00Z","last_used_at":"0001-01-01T00:00:00Z","use_count":0,"status":"active"},"ok":true}

SMOKE_CONVERSION_HTTP=200
SMOKE_DATA_PLANE_ROUTE_HTTP=404
SMOKE_MOCK_HITS=1
SMOKE_MOCK_PATH=/app-manifests/smoke-code/conversions
SMOKE_MOCK_AUTHORIZATION_HEADER=false
SMOKE_PEM_IN_RESPONSE=false
SMOKE_PEM_IN_STATE_OR_LOG=false
SMOKE_RC=0
```

Additional module smoke: `TestCredsManifestDashboardFullFlow` starts a real broker admin unix socket with a mock loopback conversion endpoint, exercises dash one-POST start → GitHub-style GET callback → encrypted store, verifies `git_app`/`app_id=424242` metadata appears with no PEM, replay rejection, and viewer 403. Result: `ok github.com/stickland1101/bridge/internal/dash 0.249s`, `rc=0`.

## Urgent cred direct-fetch traffic status

The urgent direct-fetch track is present in separate pushed remote branches (`fix/cred-direct-fetch-canary-20261222`, `fix/cred-traffic-bytes-s0-20261222`, `fix/cred-traffic-verify-20261222`) and was not merged or modified by this manifest branch. Production canary measurement for >=90% git downlink reduction and rate-limit removal requires a host with observable `eth0`/`nft` and a live canary lane; this container has no `nft` and no production rollout access, so the rate limit remains in place and the removal is not claimed here.

## New problems

1. Production/live rollout of the manifest wizard (real GitHub App conversion and production broker/dash config) has not been performed in this isolated container; only the real broker binary plus loopback mock conversion smoke and full dashboard flow tests ran. `manifest_wizard` remains default off pending merge/deploy.
2. Urgent direct-fetch acceptance (>=90% git downlink drop and verified removal of the rate limit) remains unverified here because the container lacks `nft` and live production canary metrics; the existing rate-limit table must stay until that verification runs on the host with canary evidence.

## Self-check

Branch pushed only to `fix/cred-direct-manifest-window-20261222`; no push to `main`/`beta`, no branch deletion, no direct anonymous GitHub access, no secret/token/private key echoed or persisted in this report or logs. Remote head verified with `git ls-remote` before marker.

CRED-DIRECT-MANIFEST-WINDOW-DONE
