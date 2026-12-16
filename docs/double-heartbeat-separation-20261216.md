# Double heartbeat separation — phase 1 (2026-12-16)

Phase 1 separates two signals that were previously conflated around lane
claims and resource leases:

| Domain | Meaning | Extends | Expiry consequence |
| --- | --- | --- | --- |
| Lease / liveness heartbeat | Worker or lease process is alive | `lease_expires_at` only | Liveness expiry **alone does not release the claim** |
| Lane progress heartbeat | Useful lane work is still advancing | `progress_expires_at` only | Progress expiry **releases the claim** |

A claim remains valid while progress is fresh even if its liveness heartbeat
has lapsed. Reporting progress after liveness expiry is allowed and renews
only the progress deadline. When the progress heartbeat expires, ownership and
the claim token hash are cleared and the ticket returns to `queued` (or to
`unknown` if the dispatch ledger already has a started row, preserving the
existing no-blind-retry rule).

## Distinct fields and Go types

The two domains are deliberately not interchangeable at the type or schema
level:

- `internal/bridgedb` (`lane_queue`, schema migration v3 — renumbered after the
  cross-executor mailbox landed as v2 on beta; v2 checksum/name unchanged)
  - `LeaseHeartbeat` type + `lease_heartbeat_at` / `lease_expires_at`
  - `ProgressHeartbeat` type + `progress_heartbeat_at` / `progress_expires_at`
  - APIs: `HeartbeatLane` (liveness), `HeartbeatLaneProgress` (progress),
    `ClaimLaneWithTTLs`, `SweepLaneClaims`.
- `internal/lanequeue` (`tickets`, additive in-place column migration;
  pre-existing DBs are upgraded with `ALTER TABLE ... ADD COLUMN` regardless
  of the meta `schema_version`, which stays at beta's guarded v3 upsert)
  - `LeaseHeartbeatMS` type + `lease_heartbeat_at_ms` / `lease_expires_at_ms`
  - `ProgressHeartbeatMS` type + `progress_heartbeat_at_ms` /
    `progress_expires_at_ms`
  - APIs: `HeartbeatLease`, `HeartbeatProgress`, `ClaimNextWithTTLs`,
    `ClaimTicketWithTTLs`, `RecoverStaleClaims`.
  - `Engine` now has independent `LeaseTTL` and `ProgressTTL`
    (`DefaultProgressHeartbeatTTL = 2m`), and reports
    `LivenessExpiredOnly` separately from `Recovered`.
- Raw claim tokens are still returned only once to the claimer; only
  `sha256(token)` is stored (`claim_token_hash`). Releasing or completing a
  claim clears the token hash and both heartbeat/expiry pairs.

## Compatibility

- `bridgedb` schema version is now `3` (`CurrentSchemaVersion = 3`); opening a database from a newer binary
  still enters read-only degraded mode (`schema_newer`).
- Legacy `RecoverStale(ctx, ttl)` and `RecoverStaleDispatched(ctx, ttl)`
  remain available. `RecoverStale` keeps the progress-release behavior using
  `ttl` as the progress window; `RecoverStaleDispatched` is unchanged and
  still sends receipt-less dispatched tickets to `unknown`, never auto-retry.
- Existing databases are migrated automatically on `Open` (bridgedb migration
  checksum table; lanequeue column inspection + additive migration).

## Acceptance and post-deploy verification (backtest notes)

1. Unit tests:
   `go test ./internal/lanequeue ./internal/bridgedb ./internal/sched ./internal/dash ./cmd/bridge`
2. Build: `CGO_ENABLED=0 go build ./cmd/bridge`.
3. In a temp DB, claim a ticket with independent TTLs, advance past the
   liveness window only, and confirm sweep reports `liveness_expired_only`
   while the ticket stays `granted` and a progress heartbeat succeeds.
4. Advance past the progress window and confirm the claim is released to
   `queued` with token hash and heartbeat fields cleared, and that re-claiming
   issues a new token and increments attempts.
5. After deploy, watch dash/laneq views for both `lease_heartbeat_at_ms` and
   `progress_heartbeat_at_ms`; a liveness lapse should not trigger a requeue
   spike, while stale progress should requeue (or mark `unknown` when the
   ledger shows a started dispatch). Verify no plaintext claim token appears
   in DB rows, API responses other than the one-time claim response, or logs.
