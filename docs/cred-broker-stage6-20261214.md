# cred-broker Stage6 — lease-bootstrap capability issuance (20261214)

Lane branch: `fix/cred-broker-stage6-20261214`
Baseline: `origin/fix/cred-broker-stage5-20261214` @ `993ea011386e8ed9446f6befe8f9c77e2d29ca99`
(push only, no merge).

At cut time `origin/beta` @ `d0faa6f0931f663b6433856d33c23016a572fd62` already contained Stage4 but
**not** Stage5, so cutting from `beta` would have produced a Stage5-less tree and the branch was cut
from the Stage5 head instead. While this lane ran, `beta` advanced to
`a8eaf24ec4a0d9613b062a180575196fcf6d6ead` ("Merge … stage5 … into beta"), so the intended merge
order is now already satisfied: `993ea01` is an ancestor of `beta`, `beta` does **not** contain
Stage6, and a trial merge of this branch into `a8eaf24` is conflict-free (`git merge-tree
--write-tree` returns a tree).

Stage6 answers Stage5's first open prerequisite: a lane capability that is minted **at lease
bootstrap** and whose life is the lease's life, instead of one capability per dispatch. A lease (one
executor slot on a Kaggle/Colab-style host) runs several dispatches; minting per dispatch means a
new token every few minutes and a renewed reason for the lane to keep a long-lived secret around.
Stage6 mints once, binds it to `(lease, lane, backend, entries, branch pattern, expiry)`, slides it
under a rate limit and a hard deadline, and revokes every token of the lease when the lease ends.

The lane still receives **only** a capability token (`BRIDGE_CRED_TOKEN=cbt_…`) plus the broker
URL. The upstream credential stays inside the broker and is injected on redemption. No code in this
stage reads a credential value, and nothing here changes the existing lane credential path or the
production staged PAT.

Everything is additive and off by default. With `lease_bootstrap` absent/`false` the admin routes
are not mounted, so `/v1/lease/*` is the pre-existing 404, and the CLI is inert without
`BRIDGE_CRED_LEASE_BOOTSTRAP=on`.

---

## 1. What was added

| Piece | File | Summary |
| --- | --- | --- |
| Lease issuance | `internal/credbroker/leasebootstrap.go` (new) | `LeaseSpec` + validation, `LeaseIssuer.Bootstrap/Renew/End`, `Store.RenewLease`, `LaneEnvironment`, gate helper |
| Admin client | `internal/credbroker/leasebootstrap_client.go` (new) | 0600-unix-socket-only client, `LeaseSession` (`Environment`, `Renew`, `End`, `KeepAlive`), `LeaseClientError` |
| Admin routes | `internal/credbroker/leasebootstrap_http.go` (new) | `POST /v1/lease/bootstrap|renew|end`, denial mapping |
| Denial codes | `internal/credbroker/capability.go` | `lease-mismatch`, `renew-too-soon`, `renew-cap-reached`, `lease-scope-denied`; `LastRenewAt`, `RenewIntervalS`, `MaxRenews` on `Capability` |
| HTTP status map | `internal/credbroker/gitrelay.go` | `statusFor`: renewal codes → 429; lease mismatch falls through to 403 |
| Store | `internal/credbroker/store.go` | `IssueInput.LeaseRenewInterval/LeaseMaxRenews`; zero on every non-lease path |
| Config | `internal/credbroker/config.go` | `lease_bootstrap` (default **false**) |
| Wiring | `internal/credbroker/server.go` | `Server.Lease`, `EnableLeaseBootstrap()`, mount only when enabled |
| Broker entry point | `cmd/cred-broker/main.go` | enables the plane only when `cfg.LeaseBootstrap` |
| Lease-host CLI | `cmd/cred-lease/` (new) | `bootstrap` / `watch` / `renew` / `end`; writes the lane env file 0600 |
| Config example | `deploy/cred-broker.example.json` | `"lease_bootstrap": false` |
| Backtest | `internal/credbroker/leasebootstrap_test.go` (new), `cmd/cred-lease/main_test.go` (new) | see §6 |

No Stage1–5 file changed behaviour, only gained optional fields/cases: the git relay, AI relay, API
relay and bundle plane are otherwise untouched.

## 2. Lifecycle and trust flow

```
lease host (bootstrap script / cred-lease watch)
  │  1. POST /v1/lease/bootstrap over the 0600 admin unix socket
  ▼      { trace, lane, backend, lease, repo, grants[], ttl_s, max_ttl_s,
  broker   renew_interval_s, max_renews }        ← no credential in this request
  │  2. { token: cbt_…, id, expires_at, max_expires_at, renew_interval_s, max_renews }
  ▼
lease host writes BRIDGE_CRED_{URL,TOKEN,EXPIRES,MAX_EXPIRES,ID,LANE,LEASE} to a 0600 env file
  │
  ├─ lane process: sees only those seven values. Uses the relay (Stage1) or the
  │  bundle plane (Stage5) with the capability. It never sees an upstream secret.
  │
  ├─ every renew_interval_s: POST /v1/lease/renew {token, lease, lane, ttl_s}
  │     broker: binding → liveness → interval → count → hard deadline, then slide
  │
  └─ lease end (SIGTERM, watchdog, death): POST /v1/lease/end {lease, lane, reason}
        broker: revokeMatching(lease[, lane]) — every token of that lease dies
```

Properties the design enforces:

* **Binding is immutable.** `lease`, `lane`, `backend`, `repo`, entry set, branch pattern and kind
  are written on the capability at issuance and never change. Renew is refused unless the caller
  presents the same `(lease, lane)`; `end` with a foreign lane revokes nothing, so one lane cannot
  kill another lane's capability by guessing a lease id.
* **Renewal cannot become re-issuance.** A renewal must arrive at least `renew_interval_s` after
  the last accepted renewal (or after issuance for the first one), the count ceiling
  `max_renews` is absolute, and the new expiry may never pass `max_expires_at`. Whichever ceiling is
  hit first wins; the token then stays valid only until its current expiry.
* **Revocation is lease-scoped and idempotent.** `end` revokes by `(lease, lane)` or by `lease`
  alone; a second `end` reports `revoked: 0` and is not an error.
* **Audit before return.** Bootstrap and renew write their audit row before the token/expiry is
  handed back; if the audit write fails the token is revoked and the call fails (same fail-closed
  ordering as the other issue paths).
* **Admin plane only.** The routes are registered on `AdminHandler()` (unix socket), never on
  `DataHandler()`. A test asserts the data plane has no `/v1/lease/*`. The client refuses a socket
  path that is not absolute, not a socket, a symlink, or not `0600`.

## 3. Wire protocol

All three routes are `POST`, JSON, ≤1 MiB, and exist only when `lease_bootstrap` is true.

```
POST /v1/lease/bootstrap
{ "trace":"tr-1", "session":"s1", "lane":"lane-a", "backend":"colab-a",
  "lease":"lease-1", "repo":"owner/demo.git", "kind":"git",
  "ttl_s":300, "max_ttl_s":1800, "renew_interval_s":60, "max_renews":6,
  "grants":[ { "entry":"git/test", "ops":["fetch","push"],
               "ref_allow":["refs/heads/fix/*"],
               "ref_deny":["refs/heads/main","refs/heads/beta"] } ] }
→ 200 { "token":"cbt_…", "id":"…", "expires_at":"…", "max_expires_at":"…",
        "repo":"owner/demo.git", "lane":"lane-a", "lease":"lease-1",
        "kind":"git", "renew_interval_s":60, "max_renews":6 }

POST /v1/lease/renew
{ "token":"cbt_…", "lease":"lease-1", "lane":"lane-a", "ttl_s":300 }
→ 200 { "id":"…", "expires_at":"…", "max_expires_at":"…", "renew_count":1, "max_renews":6 }

POST /v1/lease/end
{ "lease":"lease-1", "lane":"lane-a", "reason":"lease-end" }
→ 200 { "revoked":1 }
```

Refusals use the existing `{"code","scope","hint"}` denial shape:

| Code | Status | When |
| --- | --- | --- |
| `lease-mismatch` | 403 | renew with a different lease/lane, or a token minted outside the lease path |
| `renew-too-soon` | 429 | renewal inside `renew_interval_s` |
| `renew-cap-reached` | 429 | `renew_count >= max_renews`, or the slide would pass `max_expires_at` |
| `token-expired` / `token-revoked` / `token-invalid` | 401 | liveness |
| `bad-request` | 400 | shape/validation error (names the field, never a secret) |

Declarations are validated against a closed set: identity bindings are mandatory, `force`/`delete`
are refused, only `refs/heads/fix/<topic>` and `refs/heads/feat/<topic>` may be named (never
`main`/`master`/`beta`), git declarations need a `repo`, every entry must exist in the broker and
match the capability kind, ≤16 grants, TTL ∈ [1m,1h], `max_ttl` ≤ 8h and ≥ TTL,
`renew_interval_s` ∈ [30s, TTL), `max_renews` ≤ 48.

## 4. Configuration and the lane side

Broker (`deploy/cred-broker.example.json`, default off):

```json
{ "lease_bootstrap": false }
```

Lease host:

```bash
export BRIDGE_CRED_LEASE_BOOTSTRAP=on            # gate; anything else is inert
export BRIDGE_CRED_ADMIN_SOCKET=/run/cred-broker/admin.sock

cred-lease watch \
  -spec /run/lease/lease.json \
  -broker-url https://<broker>/v1/cred \
  -env-out /run/lease/cred.env                   # 0600, atomic rename
```

`bootstrap` does the same once and exits; `renew` is a one-shot slide (token from
`$BRIDGE_CRED_TOKEN` by default, never from argv in the watch path); `end` revokes by lease and is
what a watchdog calls when a lease dies without a clean shutdown. The env file holds exactly the
seven `BRIDGE_CRED_*` keys — no entry name, no credential, no session secret. The JSON summary the
CLI prints to stdout never contains the token (asserted in the tests).

Stage4 compatibility: the wire/env names (`BRIDGE_CRED_URL/TOKEN/EXPIRES/…`) are the same ones
Stage4 uses, while the Go identifiers are distinct (`LeaseEnv*`, `leasebootstrap*.go`,
`Server.Lease`). Stage4's `dispatch.go` is **not** in this baseline (it lives in `7f71ba8`), so the
two stages can be merged into one package without renaming.

## 5. Off by default — zero regression

Three independent gates, each tested:

1. `config.lease_bootstrap=false` (and the key absent) → `EnableLeaseBootstrap` is not called →
   `Server.Lease == nil` → the admin mux has no `/v1/lease/*` handlers (404), and no capability can
   be minted for a lease.
2. `BRIDGE_CRED_LEASE_BOOTSTRAP` unset/off → `cred-lease` prints `cred-lease: disabled` and exits 0
   without opening a socket or a file.
3. `Store.RenewLease` only accepts tokens that carry `Lease != ""`; `Store.Renew` (the Stage1–5
   path) is untouched. Capability records minted outside the lease path have zero
   `LastRenewAt/RenewIntervalS/MaxRenews`, so their JSON is unchanged.

## 6. Backtest

All green on the lane host (`go1.27.0`, cached toolchain):

```
go build ./...                              ok
go vet ./...                                ok
go test ./...                               ok  (EXIT=0, 0 failures)
go test -race ./internal/credbroker/ ./cmd/cred-lease/   ok
```

New tests (all in `internal/credbroker/leasebootstrap_test.go` and `cmd/cred-lease/main_test.go`):

| Test | Covers |
| --- | --- |
| `TestLeaseBootstrapOffByDefault` | off ⇒ admin 404, data-plane 404, `Server.Lease == nil`, no tokens minted |
| `TestLeaseBootstrapConfigDefaultOff` | old config loads with both new planes off |
| `TestLeaseBootstrapGate` | env gate parsing, garbage value is an error |
| `TestLeaseSpecValidation` (28 cases) | mandatory bindings, unknown/kind-mismatched entries, force/delete, protected and non-topic branches, TTL/interval/renew bounds, grant cap |
| `TestLeaseBootstrapIssuesBoundCapability` | the issued token is bound to lease/lane/backend/trace/repo, knobs persisted, env has exactly 7 keys and no secret, bad URL/token/cap refused |
| `TestLeaseRenewBindingRateAndCap` | wrong lease/lane → `lease-mismatch`; immediate renew → `renew-too-soon`; sliding expiry; count ceiling → `renew-cap-reached`; hard deadline → `renew-cap-reached` |
| `TestLeaseRenewAfterExpiryAndRevoke` | expired/revoked tokens cannot renew; double `end` is a no-op |
| `TestLeaseEndScopesToLeaseAndLane` | foreign lane cannot revoke; lease-wide end revokes; other leases survive |
| `TestLeaseBootstrapAuditHasNoSecrets` | audit has `cap.bootstrap`/`cap.renew`/`cap.end`, no token/secret/token-shaped string, denied renew audited with its code |
| `TestLeaseBootstrapBundleFlow` | **full mock bootstrap flow**: bootstrap → clone through the relay with the capability → `fix/*` bundle push 200 → foreign lane 403 → `beta` 403 → lease end → same push 401 `token-revoked`; audit and lane tree clean |
| `TestLeaseClientSocketChecks` | empty/relative/missing/regular-file/0666 sockets refused, 0600 socket accepted |
| `TestLeaseStatsNoTokenOnRefresh` | a non-lease token cannot go through `RenewLease`, Stage1–5 `Renew` still works |
| `cmd/cred-lease` tests | disabled run is inert; bootstrap writes a 0600 env file with 7 keys and a token-free stdout; broker 404 leaves no env file and mints nothing; `end` revokes; malformed pair refused |

The mock flow uses a local bare repo as the upstream and a placeholder secret
(`bundleTestSecret`) registered with the audit sanitizer; no real credential and no real
Kaggle/Colab endpoint is contacted.

Merge check: a throwaway worktree at `origin/beta` (`a8eaf24`, which now carries Stage4 + Stage5) was
merged with this branch, then `go build ./...`, `go vet ./internal/credbroker/` and
`go test ./internal/credbroker/ ./cmd/cred-lease/` were run there — all green. Stage4's
`dispatch*.go` and Stage6's `leasebootstrap*.go` coexist in one package without renaming.

## 7. Residual prerequisites before the static lane PAT can be deleted

> Update 2026-12-14: two code items below were closed by Stage7
> (`docs/cred-broker-stage7-20261214.md`): Stage4 dispatch reuse
> (`BRIDGE_CRED_DISPATCH_MODE=lease`) and the abnormal-death watcher hook
> (`BRIDGE_CRED_LEASE_END=on`). The unchecked deployment steps still stand.

Stage6 is the issuer; it does not by itself remove the PAT. Checklist:

- [x] Lease-scoped capability minted at lease bootstrap, bound to lease/lane/backend/entries/
      branch set/expiry.
- [x] Sliding renewal with rate limit, count ceiling and hard deadline.
- [x] Revocation at lease end by lease (± lane), idempotent.
- [x] Lane environment carries only the capability; audit has no token or secret.
- [x] Bundle-push path (Stage5) works with a lease capability end to end (mock upstream).
- [x] **Merge order**: Stage5 (`993ea01`) is now merged into `beta` (`a8eaf24`); this branch sits on
      top of the Stage5 head and trial-merges cleanly. `beta` has no Stage6 yet.
- [ ] **Stage4 dispatch issuance** (`7f71ba8`, already in `beta` via `d0faa6f`) must be taught to
      *reuse* the lease capability instead of minting per dispatch — otherwise the lane still gets a
      fresh token per dispatch and there is no reason to drop the PAT. Stage6 deliberately names
      its symbols distinctly (`LeaseEnv*`, `leasebootstrap*.go`, `Server.Lease`) so that merge is
      mechanical; the trial merge above proves the two trees compile and test together.
- [ ] **Lease bootstrap hook**: the executor/lease registration path (Kaggle/Colab bootstrap)
      must actually call `cred-lease watch` (or the in-process `LeaseSession.KeepAlive`) and export
      `BRIDGE_CRED_*` into the lane. Today the CLI and library exist; no deploy unit invokes them.
- [ ] **Watcher lifecycle**: a supervisor must run `end` when the lease dies uncleanly (host
      kill loses the `KeepAlive` defer). Without it, the token survives until `max_expires_at`
      (≤8h). That is bounded but not lease-accurate.
- [ ] **Image change**: remove the static lane PAT from the Kaggle/Colab image and from any
      notebook bootstrap that still exports it; flip the lane's git helper to the capability.
      This is the actual PAT-removal step and is **not** done here.
- [ ] **Real-host validation**: run the same flow from a real Kaggle/Colab notebook against the
      mock upstream (and then a staging repo), with the PAT absent from the image. Per the task
      boundary, only the plan + local mock exist today.
- [ ] **Rate limiting per lane** on `/v1/lease/bootstrap` (an enabled admin socket is trusted, but
      a compromised lease host could mint up to the config's limits repeatedly). Not added in
      Stage6; the admin plane is unix-socket-only and `lease_bootstrap` is opt-in.

## 8. Credential items deliberately not performed

Named here rather than done on the user's behalf:

* **GitHub App** creation/installation, its private key, and the installation-token minting that
  would replace PATs for the upstream side — not created, not configured, no key material read.
* **GitHub PAT / fine-grained token** rotation or revocation of the currently staged lane PAT —
  not touched; the staged credentials file was used only as a git credential helper for this
  lane's own clone/push.
* **Broker master key / state encryption key** — not read, not rotated, not configured.
* **Kaggle/Colab account secrets** (API keys, notebook secrets) — not read or modified; the real
  hosts were not contacted.

## 9. Files

```
internal/credbroker/leasebootstrap.go        new  lease spec, issuer, store renewal, lane env
internal/credbroker/leasebootstrap_client.go new  unix-socket client + session/keepalive
internal/credbroker/leasebootstrap_http.go   new  admin handlers
internal/credbroker/leasebootstrap_test.go   new  unit + mock bootstrap E2E
internal/credbroker/capability.go            +4 denial codes, +3 capability fields
internal/credbroker/store.go                 +2 IssueInput fields
internal/credbroker/config.go                +LeaseBootstrap
internal/credbroker/server.go                +Lease, EnableLeaseBootstrap, conditional mount
internal/credbroker/gitrelay.go              statusFor: renewal codes → 429
cmd/cred-broker/main.go                      opt-in enable
cmd/cred-lease/main.go                       new  lease-host CLI
cmd/cred-lease/main_test.go                  new
deploy/cred-broker.example.json              "lease_bootstrap": false
docs/cred-broker-stage6-20261214.md          this document
```
