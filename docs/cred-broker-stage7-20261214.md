# Credential broker — Stage7: dispatch reuses the lease capability; lease death ends it

Date: 2026-12-14
Branch: `fix/cred-broker-stage7-20261214` (push only, not merged)
Marker: `CRED-BROKER-STAGE7-20261214-DONE`
Scope: the two residual Stage6 items that were code, not deployment:

1. Stage4 dispatch/bootstrap must **reuse** the lease capability instead of minting a fresh token per
   dispatch (the reason the static lane PAT could not be dropped yet).
2. A supervisor must call `cred-lease end` when a lease dies **uncleanly** (host kill, relay loss,
   lease expired/stopped), so the token does not survive until `max_expires_at` (≤8h).

Everything is additive and **off by default**: both wiring points are additional env switches
(`BRIDGE_CRED_DISPATCH_MODE=lease`, `BRIDGE_CRED_LEASE_END=on`). With them unset the dispatch path
issues exactly the Stage4 capability it issued before, the migration loop makes no credential call,
and no broker route/field is added.

Explicitly **not** done here: deleting the PAT from the lane images, reading or rotating any real
credential, deploying, contacting Kaggle/Colab, or any GitHub App/PAT/master-key work.

---

## 1. What was added

| Piece | File | Summary |
| --- | --- | --- |
| Derivation | `internal/credbroker/leasebootstrap.go` | `DeriveSpec`, `LeaseIssuer.Derive` (share / one-hop child), `grantsWithinParent` narrowing proof |
| Admin route | `internal/credbroker/leasebootstrap_http.go` | `POST /v1/lease/derive` (mounted with the lease plane only) |
| Client | `internal/credbroker/leasebootstrap_client.go` | `LeaseClient.Derive`, `LeaseClient.EndLease`, `shared`/`derived_from` in the response |
| Dispatch | `internal/credbroker/dispatch.go`, `dispatch_client.go` | `DispatchHandle.Shared/DerivedFrom`; `AdminClient.DeriveFromLease`; shared handles do not revoke on settle and renew through the lease plane |
| Store | `internal/credbroker/store.go`, `capability.go` | `IssueInput.AbsoluteMaxExpiresAt/DerivedFrom`, `Capability.DerivedFrom` (both zero/empty on every pre-Stage7 path) |
| Runner | `cmd/acp-remote/cred_dispatch.go` | `BRIDGE_CRED_DISPATCH_MODE=lease` + `BRIDGE_CRED_LEASE_TOKEN_FILE` (0600 file, re-read per dispatch) |
| Death hook | `cmd/acp-remote/cred_lease_end.go` (new) | `BRIDGE_CRED_LEASE_END=on` supervisor: one idempotent `end` per terminally dead lease |
| Call site | `cmd/acp-remote/migrate.go`, `main.go` | the migration loop's dead-lease classification feeds the hook |
| Tests | `internal/credbroker/leasebootstrap_derive_test.go`, `cmd/acp-remote/cred_stage7_test.go` (new) | see §5 |

No Stage1–6 behaviour changed: the only edits to existing code add optional fields/cases, and every
new branch is gated by an env value or by the lease record carrying `Lease != ""`.

## 2. Dispatch/bootstrap reuse: share vs derive

Dispatch used to call `POST /v1/capability/issue` and get a token unrelated to the lease. In lease
mode it calls `POST /v1/lease/derive` with the parent token read from the 0600 token file:

```
cred-lease bootstrap ──► token T (lease L, lane A, grants G, hard deadline M)
                              │
acp-remote (lane A) ──────────┤ derive(lane=A) → {token: T, shared: true}
acp-remote (lane B) ──────────┤ derive(lane=B) → {token: T_B, derived_from: id(T),
                              │                  lease: L, grants: G, max_expires_at: M}
                              └ derive(lane=B, grants=G'⊆G) → narrower child
```

* **Same lane = share.** No record is created; the dispatch uses the lease capability itself. The
  handle is marked `Shared`, and settling it is a deliberate no-op — revoking here would end the
  lease that is still serving other dispatches.
* **Other lane = one-hop child.** A new capability bound to the same `lease`, `backend` and `repo`,
  with `DerivedFrom` set, the parent's renewal knobs, and `max_expires_at` clamped to the parent's
  hard deadline. A child cannot derive again (`DerivedFrom != ""` → `lease-mismatch`), so fan-out is
  exactly one hop.
* **Grants may only narrow.** `grantsWithinParent` requires every child grant to resolve to a parent
  grant for the same entry with a subset of ops; ref/model/host scope may shrink (trailing-`*` globs
  are subsumed only when the parent prefix contains the child prefix; other glob shapes are refused
  rather than guessed); a parent `ref_deny` may not be dropped; quotas may only tighten, and 0
  (“unlimited”) is wider than any parent limit; `force`/`delete` can never be added. Empty grants
  inherit the lease's set unchanged.
* **A dead lease cannot be reused.** Derive refuses a token that is revoked or expired, and the
  child's expiry is clamped into the lease's remaining window, so a dispatch never gets a token that
  outlives the lease. Lease end (`cred-lease end --lease L`, no `--lane`) revokes the parent and every
  derived child, because they all carry the same `Lease`.
* **Renewal stays on the lease plane.** Both handle kinds renew through `POST /v1/lease/renew`
  (rate-limited and counted by the inherited knobs), never through the per-dispatch
  `/v1/capability/renew` path.

The token file is validated (absolute path, regular file, not a symlink, mode `0600`, exactly one
token) at startup and re-read on every dispatch, so rotating the lease token does not need a runner
restart. `BRIDGE_CRED_LEASE_TOKEN_FILE` without `BRIDGE_CRED_DISPATCH_MODE=lease` is a configuration
error rather than a silently ignored knob.

## 3. Abnormal lease death: the supervisor hook

`cred-lease watch` ends the lease on a clean SIGTERM. If the lease host is killed the defer never
runs, so a supervisor has to end it. Three signals are in play and their coverage after Stage7:

| Path | Who ends the lease |
| --- | --- |
| clean shutdown | `cred-lease watch` → `end` (Stage6) |
| lease host killed / relay lost / lease expired or stopped | `cmd/acp-remote` migration loop → `leaseEnd.leaseDied` (Stage7, `BRIDGE_CRED_LEASE_END=on`) |
| never noticed | the lease's `max_expires_at` (≤8h) still bounds it |

The hook is `acpRunner.noteDeadLeaseCred`, called next to the existing dead-lease classification in
`migrationTargetLedger`:

* **Terminal only.** `leaseDeathTerminal` excludes `draining` and `degraded` (recoverable, a live lane
  may still be serving) and ignores an empty reason.
* **Lease-wide.** It calls `EndLease(lease, "", reason)`: lease death ends every lane's capability,
  derived children included. (The `cred-lease end --lane` flag keeps its Stage6 narrowing semantics
  for operators.)
* **Idempotent, twice over.** The supervisor records a lease once it is ended and drops in-flight
  duplicates, so N scheduler passes and a concurrent duplicate produce one call; and the broker's
  `/v1/lease/end` re-reports `revoked: 0` instead of failing on a second end. A failed call is not
  recorded as done and is retried on the next pass.
* **Never blocking.** The broker call runs on its own goroutine with a 5s timeout; a stalled admin
  socket cannot stall scheduling. Failures are logged as `CRED-LEASE-END-ERR` and never fatal.

Configuration is fail-closed on typos: `BRIDGE_CRED_LEASE_END` that is neither on nor off is an error
(logged as `CRED-LEASE-END-OFF`), and `=on` without `BRIDGE_CRED_ADMIN_SOCKET` is refused.

## 4. Off by default — zero regression

| Switch | Default | When unset |
| --- | --- | --- |
| `BRIDGE_CRED_DISPATCH_MODE` | `issue` | `credDispatchLeaseMode()` false; `Issue` path byte-identical to Stage4; token file rejected |
| `BRIDGE_CRED_LEASE_TOKEN_FILE` | empty | invalid without lease mode |
| `BRIDGE_CRED_LEASE_END` | off | `newLeaseEndSupervisor` → nil; `noteDeadLeaseCred` returns immediately |
| broker `lease_bootstrap` | `false` | `/v1/lease/derive` is not mounted (404), like the other `/v1/lease/*` routes |

The embedded `acpRunner` with a nil `leaseEnd`/`credDispatch` is the same struct as before; the added
fields are pointers, so the zero value performs no I/O.

## 5. Backtest

`go build ./...`, `go vet ./...`, `go test ./...` and `go test -race ./internal/credbroker/` are green
(Go 1.27.5, see §7 for the exact commands).

Broker (`internal/credbroker/leasebootstrap_derive_test.go`):

| Test | Proves |
| --- | --- |
| `TestLeaseDeriveOffByDefault` | disabled plane: `/v1/lease/derive` 404, store stays empty |
| `TestLeaseDeriveShareOnLeaseLane` | same-lane derive returns the identical token and mints no record |
| `TestLeaseDeriveChildIsNarrowAndBound` | child keeps lease/backend/repo, sets `derived_from`, inherits the hard deadline and renewal knobs, works only inside the lease scope |
| `TestLeaseDeriveRefusesWidening` | foreign entry, extra privilege, wider ref, dropped `ref_deny` → `lease-scope-denied`, nothing minted; a genuine narrowing is accepted |
| `TestLeaseDeriveOneHopOnly` | child cannot derive; a Stage1–5 token cannot derive |
| `TestLeaseDeriveEndRevokesParentAndChildren` | lease-wide end revokes 2, both tokens are `token-revoked`, second end = 0 |
| `TestLeaseDeriveExpiredParentAndAudit` | expired (and hard-expired) parent refused; audit holds `cap.derive` and no token/secret |

Runner (`cmd/acp-remote/cred_stage7_test.go`, real broker on a 0600 unix socket):

* `TestCredDispatchLeaseModeDefaultOff` / `TestCredDispatchLeaseModeConfig` — mode default is `issue`;
  lease mode parses, allows empty grants, and rejects bad mode, missing/relative/symlink/0644 token
  files, and a token file without lease mode.
* `TestCredDispatchLeaseModeSharesAndDerives` — bootstrap → same-lane share (settle does **not** revoke
  the lease) → other-lane child (`derived_from`, deadline ≤ lease) → lease end revokes both → the next
  dispatch falls back to the unmodified base env with no handle.
* `TestLeaseEndSupervisorDefaultOff` — every off spelling creates no client; `on` without a socket and
  an unrecognised value fail closed; a nil hook is a no-op even for a dead lease.
* `TestLeaseEndSupervisorHookIdempotent` — 8 concurrent notifications produce 1 `EndLease`, a later
  pass adds none; draining/degraded/empty-reason never qualify.
* `TestLeaseEndSupervisorRetriesAfterFailure` — a failed end is not recorded and is retried.
* `TestLeaseEndSupervisorEndsRealBrokerLease` — hook with a real lease + child revokes both, and a
  second end is `revoked: 0`.

## 6. Residual prerequisites before the static lane PAT can be deleted

Stage7 closes the two code items Stage6 listed. Updated checklist:

- [x] Lease-scoped capability minted at lease bootstrap (Stage6).
- [x] Sliding renewal with rate limit, count ceiling, hard deadline (Stage6).
- [x] Revocation at lease end by lease (± lane), idempotent (Stage6); lease-wide end revokes derived
      children (Stage7).
- [x] Lane environment carries only the capability; audit has no token or secret (Stage6 + Stage7).
- [x] Bundle-push path works with a lease capability end to end (Stage6).
- [x] **Stage4 dispatch reuse** — `BRIDGE_CRED_DISPATCH_MODE=lease` shares the lease capability on the
      lease's lane and derives a one-hop child elsewhere, with narrowing-only grants and a deadline
      clamped to the lease (Stage7). Default remains per-dispatch issuance.
- [x] **Watcher lifecycle** — `BRIDGE_CRED_LEASE_END=on` ends a terminally dead lease from the
      supervisor, idempotently, so the capability no longer waits for `max_expires_at` (Stage7).
- [ ] **Lease bootstrap hook** — the executor/lease registration path (Kaggle/Colab bootstrap) must
      actually call `cred-lease bootstrap/watch` and export `BRIDGE_CRED_*` into the lane; no deploy
      unit invokes it yet. Unchanged by Stage7.
- [ ] **Image change** — remove the static lane PAT from the Kaggle/Colab image and any notebook
      bootstrap that still exports it; flip the lane's git helper to the capability. This is the
      actual PAT-removal step and is **not** done here.
- [ ] **Real-host validation** — run the flow from a real Kaggle/Colab notebook against the mock
      upstream and then a staging repo with the PAT absent. Only the local mock exists.
- [ ] **Rate limiting per lane** on `/v1/lease/bootstrap` / `/v1/lease/derive` — the admin plane is
      unix-socket-only and opt-in, and derivation is bounded by the parent (one hop, deadline clamp),
      but a compromised lease host can still mint up to the configured limits. Not added.

## 7. Baseline, verification commands, and files

**Baseline.** At task start `origin/beta` was `a8eaf24`, which does **not** contain Stage6
(`bbd5b80`), so this branch was cut from the Stage6 head `bbd5b80` and `origin/beta` (`a8eaf24`,
which already carries Stage4 dispatch `7f71ba8`/`d0faa6f` and Stage5) was merged in (`--no-ff` ort
merge, clean). Stage7 therefore contains Stage4+5+6+7; that merge is the proof that the two trees
compose.

While Stage7 was in flight, `beta` advanced to `96f5224` (Stage6 merged in). The branch was then
merged with `96f5224` as well; the resulting tree is exactly Stage7-on-Stage6, and `beta` is now an
ancestor, so the branch merges fast-forward-clean into `beta`.

```sh
export GOROOT=/tmp/lane-bridge-merge-0826/go
export PATH=$GOROOT/bin:$PATH
export GOPATH=/tmp/lane-cred-stage7/gopath GOCACHE=/tmp/lane-cred-stage7/gocache
cd /work/bridge-cred-stage7-40511ca8

go build ./...
go vet ./...
go test ./...
go test -race ./internal/credbroker/
go test ./cmd/cred-lease/ ./cmd/acp-remote/ -run 'Lease|CredDispatch'
```

```
internal/credbroker/leasebootstrap.go         + DeriveSpec, Derive, narrowing proof
internal/credbroker/leasebootstrap_client.go  + Derive, EndLease, derive wire types
internal/credbroker/leasebootstrap_http.go    + POST /v1/lease/derive
internal/credbroker/leasebootstrap_derive_test.go  new
internal/credbroker/dispatch.go               + DispatchHandle.Shared/DerivedFrom
internal/credbroker/dispatch_client.go        + AdminClient.DeriveFromLease, lease-plane renew
internal/credbroker/store.go                  + IssueInput.AbsoluteMaxExpiresAt/DerivedFrom
internal/credbroker/capability.go             + Capability.DerivedFrom
internal/credbroker/server.go                 + mount /v1/lease/derive with the lease plane
cmd/acp-remote/cred_dispatch.go               + lease mode, 0600 token file
cmd/acp-remote/cred_lease_end.go              new  lease-death supervisor + call site
cmd/acp-remote/cred_stage7_test.go            new
cmd/acp-remote/migrate.go, main.go            + hook call site / construction
docs/cred-broker-stage7-20261214.md           new
```

Stage7 does not delete the lane PAT, does not touch `deploy/` units or images, and adds no new broker
config key (the lease plane and its derive route remain behind `lease_bootstrap`, default `false`).

CRED-BROKER-STAGE7-20261214-DONE
