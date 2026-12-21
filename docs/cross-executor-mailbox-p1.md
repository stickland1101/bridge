# Cross-executor mailbox — phase 1 storage core

- Branch: `fix/cross-executor-mailbox-20261216`
- Baseline: `origin/beta` @ `faf48f5eab15dfba517d26efcf10fd9574d11d06`
- Design input: `docs/cross-executor-interaction.md` (cherry-picked from `origin/fix/cross-executor-interaction-20261216` @ `a34bb76`)
- Task marker: `CROSS-EXECUTOR-MAILBOX-1318-DONE`
- Scope: phase 1 (PLAN §5.1 P1) control-plane mailbox storage core only. No network/API, no push/wake, no point-to-point transport.

## 1. What was implemented

The control-plane unified DB (`internal/bridgedb`, schema v1 from the unified-DB implementation already in `beta`) gains a forward-only migration **v2** (`cross_executor_mailbox_v1`) and a new transport-free domain store, `internal/mailbox`.

| Area | Implementation |
|---|---|
| Persistent mailbox tables | `lane_bindings`, `messages`, `message_deliveries`, `message_acks`, `topic_subscriptions`, `mailbox_cursors` in `internal/bridgedb/schema.go` (`schemaV2`), plus indexes for due deliveries, streams, rate counting, dead-letter auditing and cursors. |
| Unified DB alignment | `CurrentSchemaVersion = 2`; v1 checksum is untouched so existing unified DBs upgrade in place. `bridgedb.Store` exports `SQL()`, `WithTx()`, `NowMS()` and `DegradedReason()` so sibling stores share the same file, WAL/busy-timeout/foreign-key pragmas, one-writer `BEGIN IMMEDIATE` transactions, and newer-schema/degraded handling. |
| Send + idempotency | `mailbox.Send` validates direct (`to_lane`) vs topic (`topic`) destinations and persists `messages` + snapshot `message_deliveries` in one transaction. `(from_lane, idempotency_key)` is unique: a replay returns the original message with `Duplicate=true` and does not allocate a new sequence or fan out deliveries. |
| Per-stream sequence | `seq` is allocated inside the write transaction as `MAX(seq)+1` per `(from_lane, channel_key)` where `channel_key` is `lane:<to_lane>` or `topic:<topic>`; `UNIQUE(from_lane, channel_key, seq)` enforces it across processes. |
| At-least-once delivery | `Poll` never deletes or hides an unacked message. It sweeps terminal states first, returns due deliveries in per-stream `(seq)` order, sets deliveries to `sent` and increments `attempts`. Repeated polls return the same unacked message(s). |
| Idempotent ack | `message_acks` is keyed by `(message_id, lane_id)`. First ack commits `state=acked`, `acked_at_ms`, cursor `last_seq_acked`. Replaying the same `result` + `detail_ref` returns the original ack with `Idempotent=true`; a different result/detail returns `ErrAckConflict` and preserves the first ack. |
| Lease identity / fencing | `lane_bindings` separates stable `lane_id` from ephemeral `lease_id`, `lease_epoch`, `session_id`, `trace`, `capability_id`. `BindLane` rejects lower epochs and same-epoch lease swaps; `RebindLane` increments the epoch and requeues active deliveries to the new lease while preserving `attempts`. Poll and Ack with an old/mismatched lease epoch return `ErrStaleLeaseEpoch`; old-epoch acks never overwrite an existing or later ack. |
| Handoff package | `kind=handoff` is first-class. `HandoffPackage` carries `task_id`, `state_ref`, `from_lane`, `branch`, `commit`, optional `cursor` map and `created_at_ms`; `SendHandoff` validates and marshals it into `metadata_json`, and `ParseHandoffPackage` validates the stored package. Sender identity in metadata must match the message's `from_lane`. |
| Dead-letter / TTL | `messages` and `message_deliveries` carry a `dead_letter` flag (`0/1`), with `dead_letter_reason` / `dead_letter_at_ms` / `last_error`. `Sweep` moves TTL-overdue active deliveries to `state=expired` and retry-exhausted deliveries to `state=dead`, setting the dead-letter flag on both delivery and message while preserving distinct state/reason for audit. Control and handoff messages are not dead-lettered by the retry cap; they remain until TTL expiry or explicit `MarkDeadLetter`. Acked deliveries reject dead-lettering. |
| Cursors / subscriptions | `Subscribe`/`Unsubscribe` manage snapshot fan-out subscriptions. Poll updates consumer cursor `last_seq_seen`; Ack updates `last_seq_acked`. `State` returns lane binding, cursors, subscriptions and delivery counts for handoff/restart recovery. `DetectSequenceGaps` reports missing seq numbers per `(from_lane, channel_key)` stream so consumers do not silently skip a gap. |
| Limits / secret hygiene | Body ≤ 4096 bytes; payload_ref ≤ 512 bytes and only `git://`, `bundle://`, `object://`, `artifact://`; metadata_json valid JSON ≤ 16384 bytes; lane/topic ≤ 128 bytes; idempotency key ≤ 512 bytes. Secret-like patterns (capability tokens, `ghp_`/`github_pat_`/`sk-`, URL userinfo, PEM private key markers) are rejected before any SQL write. Defaults: 30 sends/minute/sender rolling window, 256 pending/sent deliveries per recipient, 5 attempts, poll limit 20 (max 50). |
| Tests | `internal/mailbox/mailbox_test.go` covers concurrent sends across two DB handles, duplicate key/no extra fan-out, repeated poll/at-least-once, idempotent ack + conflict, stale epoch before/after rebind, TTL expiry, retry-exhausted dead-letter, control retention until TTL, manual dead-letter, handoff round-trip/validation, topic fan-out/unsubscribe, cursor/gap detection, rate/pending caps, and secret non-persistence. `internal/bridgedb/mailbox_migration_test.go` covers in-place v1→v2 upgrade with data preservation; existing bridgedb/lanequeue/relayctl tests were updated for schema version 2. |

## 2. Schema v2 summary

- `lane_bindings(lane_id PK, lease_id, lease_epoch>=1, session_id, trace, capability_id, updated_at_ms)`
- `messages(id PK, idempotency_key, from_lane, to_lane?, topic?, channel_key, kind CHECK(request,response,event,control,handoff), correlation_id, reply_to, payload_ref, body, body_bytes<=4096, seq, created_at_ms, expires_at_ms, ack_required, trace, metadata_json, dead_letter, dead_letter_reason, dead_letter_at_ms, CHECK exactly one of to_lane/topic, UNIQUE(from_lane,idempotency_key), UNIQUE(from_lane,channel_key,seq))`
- `message_deliveries(message_id FK, lane_id, state CHECK(pending,sent,acked,expired,dead), lease_id, lease_epoch, attempts, next_attempt_at_ms, first_sent_at_ms, acked_at_ms, last_error, dead_letter, dead_letter_at_ms, PK(message_id,lane_id))`
- `message_acks(message_id FK, lane_id, lease_id, lease_epoch, acked_at_ms, result CHECK(accepted,done,rejected,failed,ok), detail_ref, PK(message_id,lane_id))`
- `topic_subscriptions(lane_id, topic, capability_id, created_at_ms, last_seq, PK(lane_id,topic))`
- `mailbox_cursors(lane_id, channel_key, last_seq_seen, last_seq_acked, updated_at_ms, PK(lane_id,channel_key))`

`branch_locks` from design §2.3 is intentionally deferred to the branch-lock/merge-lane work (P4); phase 1 only adds mailbox storage. The migration is additive and forward-only, so a future v3 can add branch locks without rewriting v2.

## 3. Store API (internal/mailbox)

- `Open(ctx, Options)` / `Close()` — opens the unified DB (or attaches via `Options.DB`), runs migration v2, defaults limits; a degraded/newer-schema DB rejects writes via `WithTx`.
- `BindLane(ctx, Binding)`, `RebindLane(ctx, laneID, leaseID, sessionID, trace)` — lease/epoch binding and requeue.
- `Send(ctx, SendInput) (SendResult, error)` — direct/topic persist + idempotent replay.
- `SendHandoff(ctx, HandoffInput)`, `ParseHandoffPackage(Message)` — typed handoff package.
- `Poll(ctx, PollInput) (PollResult, error)` — at-least-once due delivery + cursor seen.
- `Ack(ctx, AckInput) (AckResult, error)` — idempotent ack with lease fencing + cursor acked.
- `Sweep(ctx) (SweepResult, error)`, `MarkDeadLetter(ctx, messageID, laneID, reason)` — TTL/retry exhaustion/manual dead-letter.
- `Subscribe`, `Unsubscribe`, `State`, `GetMessage`, `GetDelivery`, `DetectSequenceGaps`.

Error values are sentinel errors suitable for `errors.Is`: `ErrInvalid`, `ErrNotFound`, `ErrConflict`, `ErrStaleLeaseEpoch`, `ErrAckConflict`, `ErrRateLimited`.

## 4. Intentionally out of scope (phase boundaries)

- **No point-to-point lease↔lease connection**: no dialer, direct DB access, listener, tunnel or transport code exists in this package.
- **P2**: control-plane HTTP API, capability token issuance/validation, `from_lane` derivation from token, MCP `mailbox_*` tools.
- **P3**: push wake helper, relay tunnel wake hints, long-poll API (`wait_ms`), push worker/backoff/coalescing.
- **P4**: request/response patterns, `bridge.control`/control epoch state, branch locks, merge-lane serialization, backtest→fix templates.
- **P5**: standalone spool/feature flags/retention cleanup, dash views, load/fault-injection hardening.

## 5. Backtest notes for post-deploy verification

Phase 1 ships no runtime endpoint and requires no deploy/restart/config change. Once a control-plane binary containing schema v2 is deployed:

1. **Pre-deploy backup**: copy the unified DB (`BRIDGE_DB` or default unified path) and verify free disk before migration; migration v2 only adds tables/indexes and does not rewrite v1 tables.
2. **Schema verification**:
   - Check `schema_migrations` has versions `1` (`initial_unified_schema`) and `2` (`cross_executor_mailbox_v1`).
   - Check tables `lane_bindings`, `messages`, `message_deliveries`, `message_acks`, `topic_subscriptions`, `mailbox_cursors` exist with indexes `idx_messages_due`, `idx_messages_topic`, `idx_messages_rate`, `idx_messages_dead_letter`, `idx_deliveries_due`, `idx_deliveries_lane_state`, `idx_deliveries_lease_epoch`, `idx_message_acks_lane_time`, `idx_topic_subscriptions_topic`, `idx_mailbox_cursors_channel`, `idx_lane_bindings_lease`.
   - Check existing counts (lanes, leases, lane_queue, events, relay groups) are unchanged and the v1 checksum line is unchanged.
3. **Rollback safety**: the migration is forward-only; an older binary sees max schema 2 as `schema_newer` and opens read-only/degraded (no drop, no writes). Roll back binary only if degraded read-only mode is acceptable, or restore the DB backup while the control plane is stopped.
4. **Secret check**: rejected sends (body/metadata/payload_ref/detail_ref/handoff fields containing token-like material) must leave `messages` row count unchanged; never log test token values.
5. **Functional checks (store layer now, API layer after P2)**:
   - `go test ./internal/mailbox ./internal/bridgedb`
   - Two different leases bound to lanes A/B: send request, poll B, ack accepted, duplicate send same key returns duplicate/no second delivery, repeated poll before ack redelivers, duplicate ack same result idempotent, conflicting ack 409/conflict, rebind B epoch+1 requeues and old-epoch ack rejected.
   - TTL expiry and retry exhaustion set `dead_letter=1` and preserve `expired`/`dead` states; control/handoff remain deliverable until TTL.
   - Handoff round-trip keeps `task_id`, `state_ref`, branch/commit and cursor map.
   - After P2 API deploys, rerun the same checks through MCP/HTTP with token-derived `from_lane` and verify old-epoch tokens return 409 `stale_lease_epoch`.

CROSS-EXECUTOR-MAILBOX-1318-DONE
