# cred-broker Stage4 — dispatch-time capability issuance (20261214)

Branch: `fix/cred-broker-stage4-20261214`
Baseline: `origin/beta` @ `c80c70f43f4966c4493adb77bf0f8a6f773b11a4` (Stage3 merge)
Target: `beta` (branch only; not merged by this lane)

Stage4 connects the Stage1–3 broker to the actual dispatch path. When a lane is
dispatched, `acp-remote` turns the task's credential declaration into one
short-lived capability bound to that dispatch's trace/lane/backend/lease, repo
and ref scope. The lane receives only the capability (`cbt_…`), the broker URL
and expiry metadata; the upstream credential never leaves the broker.

**Default OFF.** With no `BRIDGE_CRED_DISPATCH`, no admin client is created, no
declaration is read and no `BRIDGE_CRED_*` variable is appended. The existing
lane credential path is unchanged.

## 1. Wiring

| Piece | File | Summary |
| --- | --- | --- |
| Dispatch spec + env | `internal/credbroker/dispatch.go` | `DispatchSpec.Validate/Normalize`, dispatch-only force/delete/protected-ref refusals, `DispatchEnv`, `DispatchHandle` |
| Admin client | `internal/credbroker/dispatch_client.go` | issue/renew/revoke over the **0600 unix socket only**; no TCP admin path |
| acp-remote config | `cmd/acp-remote/cred_dispatch.go` | default-off parser, declaration decoding, issuer, issue/replace/revoke |
| Issue point | `cmd/acp-remote/main.go` | after target/lease binding, immediately before `buildArgv` uploads the 0600 env file |
| Migration | `cmd/acp-remote/migrate.go` | one capability per lease; the new handle is committed only after its env file is uploaded, so a failed attempt does not revoke the still-serving lease |

Issue flow:

```
dispatch target/lease bound
  → parse declaration (entry, ops, ref scope, ttl)
  → POST /v1/capability over unix socket
  → append BRIDGE_CRED_* to the env pairs
  → buildArgv writes the 0600 env file
  → session runs with only the capability
  → settle/cancel/exit revokes
```

If issuance fails, the lane continues without a capability (the design keeps
credential issuance from blocking dispatch); the failure is logged without the
declaration body or token.

## 2. Enablement

```
BRIDGE_CRED_DISPATCH=on
BRIDGE_CRED_ADMIN_SOCKET=/run/cred-broker/admin.sock   # 0600 unix socket
BRIDGE_CRED_URL=https://cred.example/v1                # lane-facing broker URL
BRIDGE_CRED_DECLARATION='{"repo":"owner/demo.git","ttl_s":1800,"max_ttl_s":28800,
  "grants":[{"entry":"git/github","ops":["fetch","push"],
             "ref_allow":["refs/heads/fix/*"],
             "ref_deny":["refs/heads/beta","refs/heads/main"]}]}'
```

`BRIDGE_CRED_DECLARATION_FILE` may replace the inline JSON.
`BRIDGE_CRED_TTL_S` / `BRIDGE_CRED_MAX_TTL_S` / `BRIDGE_CRED_REPO` override the
declaration. `-env-file` is mandatory when dispatch is enabled: without it
`buildArgv` would place the token in argv, so the wiring refuses to inject.

Lane-facing variables: `BRIDGE_CRED_TOKEN`, `BRIDGE_CRED_URL`,
`BRIDGE_CRED_EXPIRES`, `BRIDGE_CRED_MAX_EXPIRES`, `BRIDGE_CRED_ID`,
`BRIDGE_CRED_LANE`.

## 3. Policy boundaries (enforced at issue time)

* dispatch grants are **never** `force`, **never** `delete`;
* every push grant must carry a full `refs/…` pattern;
* protected integration refs (`beta`, `main`, `master`, …) are refused in a
  declaration, in addition to the data-plane denial;
* TTL must be in `[1m, 4h]`; `max_ttl` must not exceed the store's `8h`
  `MaxTokenLife` and is explicitly required to stay below 24h;
* a capability is bound to one trace, lane, backend, lease and repo; migration
  reissues for the new lease and revokes the previous one;
* renewal slides the expiry but is capped by the immutable `max_exp` returned at
  issue time, so repeated renewal cannot extend a capability past 24h;
* audit uses the existing secret-free JSONL path (`0600`); `assertNoSecrets`
  proves neither the capability nor the upstream placeholder appears in it.

The lane never sees an upstream value: `DispatchEnv` emits only the capability
and metadata, and the Stage1–3 relay continues to inject the real credential
server-side.

## 4. Backtest evidence

All commands run in `/work/bridge-cred-stage4` with the isolated Go 1.27.5
toolchain (`/tmp/lane-cred-stage4/go`).

| Check | Command | Result |
| --- | --- | --- |
| Build | `go build ./...` | exit 0 |
| Vet | `go vet ./...` | exit 0 |
| Full suite | `go test ./...` | exit 0 (all packages `ok`) |
| Race | `go test -race ./internal/credbroker/ -count=1` | `ok … 29.411s` |

New tests:

| Test | Proves |
| --- | --- |
| `TestCredDispatchConfigDefaultOff` | unset/off creates no client and no config |
| `TestCredDispatchDefaultOffIsNoop` | the dispatch env slice is byte-identical when off; revoke on a nil issuer is a no-op |
| `TestCredDispatchConfigParsesDeclaration` | declaration/env overrides become the expected TTL/max/grants |
| `TestCredDispatchConfigRejectsWidening` | force, delete, protected ref, 24h cap, missing `ref_allow` are refused |
| `TestCredDispatchNeedsEnvFile` | enabled dispatch without `-env-file` refuses injection |
| `TestDispatchIssueBindsSettlesAndAudits` | issue over the real unix admin plane; trace/lane/backend/lease/repo/grant binding; fix branch allowed; beta/main protected; out-of-scope branch and other entry denied; settle revokes and is idempotent; audit has issue+revoke and no secret |
| `TestDispatchExpiryAndRenewCap` | expired token is denied; first renewal inside `max_exp` succeeds; renewal past `max_exp` fails; `MaxTokenLife < 24h` |
| `TestDispatchDeclarationRestrictions` | force/delete/no pattern/protected ref/24h cap/max<ttl/missing repo/mixed kinds all fail validation |
| `TestE2EDispatchIssuedCapability` | a dispatch-issued token pushes `fix/*`; direct `beta`/`main` denied (`protected-ref`); `release/*` denied (`scope-exceeded`); force push denied (`non-fast-forward`) and the remote ref is unchanged; after settle the same token is denied (`token-revoked`); lane env and audit contain no upstream credential |

The e2e test uses the real git relay and a mock upstream configured with a
placeholder credential. Only the placeholder is accepted upstream; the lane
environment carries `BRIDGE_CRED_TOKEN` only. No production staged PAT, real
credential value or production deployment was touched.

## 5. Not in this stage

* No production rollout or default flip: enabling remains an explicit
  `BRIDGE_CRED_DISPATCH=on`.
* Renewal is exposed on the handle and capped by the store, but not yet driven
  by a heartbeat. Long sessions therefore rely on the issued TTL/max TTL; a
  follow-up can call `renewDispatchCred` from the existing liveness loop.
* The broker's staged PAT / entry configuration is unchanged.
