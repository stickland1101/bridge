# Bridge unified state DB

2026-12-16 · beta candidate · `feat/unified-db-gpt62sol-20261216`

## Decision and scope

Target one local SQLite WAL database **per control plane**, with a single writer
process behind a Unix socket. Keep current rows separate from append-only
history. Dash is an observer, not a publisher or a maintainer. Legacy sources
remain authoritative during migration. A remote executor/provider may buffer an
outbox, but must never mount this DB or call its local socket over the network.

This branch implements an opt-in **relay-only owner pilot** and passive dash
readers. The other domains below have schemas and/or phase-1 adapters, not
owner APIs. Do not point the pilot at a shared DB with live direct writers.

## Schema and source contracts

Executable DDL and migration checks are in
[`internal/bridgedb/schema.go`](../internal/bridgedb/schema.go): v1 base,
v2 mailbox, v3 lane attempt epoch, v4 `source_observations(source PRIMARY KEY,
revision, observed_at_ms, row_count, fingerprint)`, v5
`deploy_canary_results(run_id PRIMARY KEY, observed_at_ms, tag, sha256,
overall, checks_json, rollback_json, alarm_json)` with bounded JSON checks and
the owner route `GET/POST /v1/deploy-canary`, v6 executor memory telemetry,
v7 lane ledger evaluations, and v8 lane queue authority
(`native`, `legacy_mirror`, or `unclassified`). v8 does not change relay
observations or writer ownership; see the [fencing migration gates](attempt-epoch-fencing-gpt62sol-20261216.md#5-activation-and-rollback-gates). Later additive migrations are v13 `lane_events`, v14 pipeline tables — `changes` (current change per lane), `trains` (current train per change, related by `trains.change_id -> changes.change_id`), and append-only `pipeline_events` (immutable `event_key`, carrying `change_id`/`train_id`) — and v15 `train_changes` (explicit `(train_id, change_id)` join with a `payload_json` snapshot of the linked train row). The reconciler owner writes all four pipeline tables in one transaction by default (`BRIDGE_OWNER_PIPELINE` unset/1/on; `0` is the escape switch), and the canary reads and reconciles the explicit join (`train_changes` rows must match `trains`/`changes`, with valid non-empty payload). The legacy `trains.change_id` relation remains a compatibility mirror with the same exit date as the dual-write window (2027-01-04); retire it only after readers cut over to the explicit join.
The credential metadata tables have a separate, forward-only ledger in
[`internal/credevents/schema.go`](../internal/credevents/schema.go).

| Domain / legacy authority | Current projection / stable key | History / verification | Candidate status |
|---|---|---|---|
| Relay actual: `relay-status.json`; desired: `relay-control.json` | `relay_groups` keyed by stable ID derived from the port; `source_observations('relay')`; individual `relay_agents` reserved | `events` kind `relay.snapshot_changed` | Typed socket PUT/GET for actual state. Desired state and detailed diagnostics stay in files. |
| Sessions: `sessions.jsonl`; independent Codeg connection API | `sessions(session_id)`, linked by trace, lane, executor/backend, lease epoch; index state/heartbeat | Session lifecycle in `events`; heartbeat updates current time only | Bounded file/API observation, not a DB publisher. Transcript union is presentation only. |
| Dispatch: `dispatches.jsonl`, `receipts*.jsonl` | `dispatches(dispatch_id)` correlated by trace, ticket, session, attempt | `receipts(receipt_id)` and `events`, no prompt/transcript bodies | Schema only for the owner. Unknown outcomes stay unknown, never inferred as failure or success from a gap. |
| Executors: `executors.json`, dead-state and executor event files | `executors(executor_id)` with state, backend, last seen | Lifecycle in `events`; compare membership and staleness | Passive registry view; pruning belongs to an explicit maintenance actor. |
| Providers: `provider-status/*.json` and lease publishers | `provider_status(source,provider,backend)` with health, load, age, lease | `provider_status_history` samples + transition `events` | Phase-1 import, no owner ingestion; legacy publication wins. |
| Lane inbox: `lane-inbox/<lane>/<seq>-<kind>-<ts>.json` | `lanes(lane_id)`; proposed per-consumer cursor, not a GET side effect | `lane_inbox(lane_id,seq)`, dedupe by stable source identity; retain read/unread separately | File inbox still authoritative. Lane **queue** is separate: `lane_queue(ticket_id)`, audit `events`, legacy SQLite first. |
| Scheduler: leases, admission, affinity, placement, exec queue | `leases(lease_id)`, `lease_queue`, `affinity`, `placement_pins`, typed/allowlisted `runtime_state(namespace,state_key)`; exec tickets via `lane_queue(queue_kind='exec')` later | `lease_transitions`, structural events; no history row for each poll | Passive file reads for exec queue, leases and affinity. Reaping/claims remain writer duties. |
| Credentials: broker/keystore and broker audit | Public `cred_capabilities(capability_id)` metadata only | `cred_events` sanitized audit (base schema also has `cred_audit`) | Metadata GET without opening a writer. Live audit DB queries require compatibility opt-in; no credential socket API. |
| Deploy canary | `deploy_canary_results(run_id)` with four probe verdicts, rollback and alarm | Bounded JSON columns, no credential/transcript bodies | Owner GET/POST `/v1/deploy-canary`; CLI record/list. |

Use stable IDs and source-scoped de-duplication; names are labels except where
legacy projection identity is defined by them (relay port/provider alias).
`events.seq` is a monotonic pagination cursor, separate from the event UUID,
dedupe key, occurred/received times and source/trace/session/lane/lease indexes.
For future domains use typed transitions or complete snapshots with producer
identity, generation/sequence or stable event ID, observation time, and a
coverage marker. Commit current state, watermark and history in the same
transaction. Backfills must not regress newer versions; missing coverage is
never inferred to be empty. Dedupe imports by domain identity, not by job run.

No credentials, credential verification hashes, passwords, master keys,
ciphertext, relay/enrollment secrets, resume tokens, environment dumps, raw
prompts or transcripts may enter the owner API. Use explicit typed field
allowlists, opaque references and sanitized enumerations, not arbitrary JSON
pass-through. Older phase-1 tables have compatibility fields (e.g.
`claim_token_hash`, `resume_token`); keep them unused by new ingestion and
verify/remediate existing DB contents before reuse. Prompt hashes in the lane
shadow are content metadata, not authentication material. Auth/config files
remain external and the DB does not distribute deployment policy.

## Implemented writer and reader interfaces

- `bridge db serve -db PATH -socket PATH` (`BRIDGE_DB_SOCKET` supplies the
  socket default). Unix only. Clean absolute socket path in a real private
  directory owned by the service UID; socket `0600`. The peer boundary is
  filesystem permissions: **all peers able to connect can PUT**. A single
  trusted relay publisher; no TCP proxy, arbitrary SQL, or remote identities.
- `PUT /v1/relay` with `application/json`, for example
  `{"observed_at_ms":1797433200000,"groups":[{"port":18881,"enabled":true,"agents":1,"members":["node-a"],"backends":[]}]}`
  (use the actual producer clock). Full replacement, not a patch. `[]` is
  observed zero; `null` is invalid. Positive clock within 30s of the future,
  unique ports, bounded nonnegative counts, canonical allowlisted aliases;
  max 64 groups, 128 aliases/list, 4 KiB/group and 256 KiB/body. 400/413 for
  invalid/oversize, 409 for older timestamps or same-time conflicts, 503 when
  storage is unavailable. Response `{"revision":N}` only after commit.
- `GET /v1/relay` returns the same projection plus `revision`; 404 if never
  observed. Startup reads/validates committed row count and fingerprint. GET
  serves an immutable in-memory observation and does not open a SQL cursor,
  acquire filesystem locks, repair permissions or checkpoint. Exact retries
  leave durable state unchanged; a heartbeat updates the watermark but not
  structural revision or history. The structural revision is not a global
  cursor and can reset on re-seeding. The dashboard transports heartbeat
  times in a delta; appearance, topology, freshness class or provenance change
  can produce a full update.
- `stateowner.Client` supplies `PublishRelay` and `ReadRelay`. `bridgedb.Store`
  provides `PublishRelaySnapshot`, `ReadRelayObservation` and `WithTx` for
  storage code, not externally exposed SQL. One Go/SQLite connection, WAL,
  `synchronous=NORMAL`, 5s SQLite busy timeout, `_txlock=immediate`, foreign keys
  and ~4 MiB SQLite page cache. Socket listener capped at 16 connections; bounded
  request and write deadlines. Only the owner should write its pilot DB.
- The owner takes an exclusive `<canonical-db>.writer.lock`; participating
  embedded Bridge/credential writers take shared locks. Close SQLite before
  releasing the lock and never unlink the lockfile. This is cooperative, not
  a fence for old binaries, external tools, hard links or mount aliases. Use
  a local filesystem, one canonical file and isolated storage/credentials.
  Startup refuses a newer schema or invalid committed observation. Do not
  blindly delete a leftover socket; verify no owner is listening first.

## Dual-write, staged read, and rollback

1. Inventory writers, mounts, service UIDs and live compatibility consumers.
   Back up via SQLite-consistent tooling or a quiescent checkpoint, not by
   copying a live main file without its WAL. For this candidate use a **new
   relay pilot DB** passed with `db serve -db`, separate from lane/credential
   and any phase-1 shared `bridge.db`. Production relay and dash may run as
   different UIDs; resolve that boundary (or implement separate authenticated
   reader/publisher endpoints) before enabling. Do not widen socket permissions
   or grant observation processes DB-volume write access as a workaround.
2. Set `-bridge-db-socket` (or `BRIDGE_DB_SOCKET`) on the single
   `bridge executor relay -all` publisher and, separately, `bridge dash`.
   Do not share the socket across single-group publishers: each observation
   replaces the entire set. Check policy alias limits before enabling.
   Relay commits the complete JSON first, then calls the socket; JSON
   failure skips the mirror, socket failure leaves JSON authoritative and
   doesn't trigger embedded SQLite fallback. Next full heartbeat self-heals
   the mirror; no backfill or empty seeding is needed. `db import-relay` is
   **offline/phase-1** direct SQL only and invalidates owner coverage; don't
   run it against an active owner. `BRIDGE_DB_MODE=service` by itself does not
   configure this socket. Old `BRIDGE_DB_{ENABLE,DUAL_WRITE,WRITE,READ}` switches
   govern the embedded paths, not the opt-in relay socket.
3. Check JSON/owner parity before preferring the owner. Dash can use fresh
   observed zero from the owner. With fresh JSON, newer or same-second
   divergent JSON wins; matching JSON supplies richer diagnostics. Missing,
   stale or unavailable owner observations fall back to legacy JSON, with
   provenance exposed. Missing is `no_data`, malformed/unreadable is `error`,
   stale is `stale`, and initialized empty is `ok`. No direct DB fallback
   when a socket is configured. Default dash does not open lane/credential
   live DBs; existing unsupported stores are explicitly unavailable, not zero.
   `-legacy-sqlite-reads` and `-legacy-state-writer` are independent compatibility
   opt-ins and do not satisfy passive acceptance. Explicit admin mutations
   and rejected privileged access can still emit security audit writes.
4. Extend one source at a time. Backfill from a consistent artifact, record
   its watermark, replay only later source updates, then compare key sets,
   counts, age, hashes and events before enabling reader preference. The lane
   importer exports legacy tickets and audit rows in one read transaction and
   strips prompt bodies; phase-1 lane shadow reads lack a coverage marker and
   may read counts/rows separately. Never cut over from an empty shadow or
   claim passive behavior for `laneq list`'s legacy writable fallback. Keep
   SQLite administrative import/prune/dry-run and compatibility reads off any
   observer path: `mode=ro` can create WAL/SHM even without a SQL write.
5. Roll back the reader socket first (return to legacy), then unset both
   relay's socket and its embedded mirror opt-ins, stop the pilot owner in a
   planned change, and retain the DB for diagnosis. This needs no reverse
   migration because the legacy source was written first throughout. For any
   future authoritative cutover, require all writers fenced, reconciliation
   green, a tested restore and a reverse-shipping or freeze/replay plan before
   turning off legacy writes. Never open a newer schema writable with an old
   binary. No production cutover is part of this change.

## Resource and retention gates (proposed, not measured in production)

Plan for 1.8 GB RAM, 200–380 MB available and ~8.7 GB disk free. Target owner
RSS ≤32 MiB steady / ≤64 MiB peak under two observers and writer load. Alert
by DB+WAL 384 MiB; budget 512 MiB main + 64 MiB WAL/checkpoint headroom,
maintain ≥2 GiB free including backup space. WAL and free-space thresholds
are **operational gates**, not v1 enforced caps. At 20 providers × one sample
per 30s × ~200 bytes, raw payload is ~11 MiB/day before indexes. Never persist
per-dashboard refresh. Budget event rows and indexes by observed growth, not
payload alone. Owner-only batched maintenance: keep info events 30d, severe
90d, provider raw samples 24h, terminal sessions/dispatches 30d, receipts 90d,
terminal lane tickets 14d, inbox 30d after read / 90d unread, credential audit
per policy (existing prune defaults 90d). Measure DB/WAL size, oldest row,
prune latency, writer errors and owner RSS. Checkpoint away from request
paths; do not vacuum on a poll. Throttle/drop noncritical samples first under
pressure, preserve legacy scheduling, and count mirror failures. Automated
retention, rollups and quota enforcement are not in the pilot.

## Acceptance and settlement

- Linux `TestTwoPassiveDashboardsLeaveStateUntouched`: two collectors, running
  relay owner, cold WAL lane and audit DBs, 720 accelerated refreshes (two ×
  360 hourly opportunities at 10s), 1,440 full/delta `/api/state` GETs plus
  relay, credentials and keeper reads. Inotify found **zero mutations**;
  before/after path, mode, size, mtime and content inventory unchanged. No
  publishers during the observation window. Compare to the reported baseline
  of up to 720 exec-queue writes/hour; this is fixture evidence, not a live
  control-plane measurement. No atime/stdout claim.
- `TestRelayPilotProvenanceAndDelta` checks unpublished/empty/stale/corrupt,
  divergent JSON, owner loss and heartbeat-only deltas. Queue/source tests
  keep initialized empty distinct from missing/invalid. Owner/storage tests
  cover writer fencing, restart, idempotency, validation and transaction rollback.
- Reconcile independent event-registry logical live sessions vs API-only,
  case-normalized unique Codeg IDs. Keep no-data/error/age and a signed count
  delta; equality is not identity proof. Relay presence is a separate check
  (agents are not sessions); never sum these counts. Tests cover 0 vs 0 and
  event 2 vs API 3 (delta -1) even when transcript enrichment displays 3.
### Verification receipt

Code under test: `b1e809bee31fcf38d1efa71f518924d475b5db3a` (feature ref
verified after push). The earlier passive-reader commit is `56863ae`.

| Check | Result |
|---|---|
| `go test -p 3 ./internal/{stateowner,bridgedb,credbroker,credevents,dash,enroll,fslock,lanequeue,relayctl,sched,sessionlog,taskqueue} ./cmd/bridge` | Pass |
| `go test -v ./internal/dash -run 'TestTwoPassiveDashboards\|TestRelayPilot' -count=1` | Pass; zero mutations in the accelerated fixture above |
| `go test -race` on selected owner, relay snapshot, dash acceptance and session reconciliation tests | Pass |
| `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/bridge` | Pass (cross-build; socket owner is Unix-only) |
| `go test -p 4 ./...` | Nonzero: `cmd/acp-remote` `TestDeferredSessionNewFrameIsSingleLineNDJSON`, `TempDir RemoveAll cleanup: directory not empty`. Reproduced with `-count=20` on both the candidate and beta base `96719f0`. |
| Windows vet including `./cmd/bridge` | Nonzero: unchanged `cmd/bridge/relay_rebuild_deploy_test.go:208:25: undefined: syscall.Credential`. |

New issues reported to lane `unified-db-gpt62sol-20261216`: cold `mode=ro`
creates sidecars (seq 6/7); mixed UIDs and incomplete lane shadow/CLI fallback
(seq 9); read-side enrollment/device permission repairs and credential store/
audit initialization (seq 10, removed from passive paths); baseline test/vet
failures (seq 11). Unsupported live lane/credential readers, same-UID socket
access, and unfenced writers remain rollout gates. No production resources
were measured and no service was deployed or restarted. Only the feature ref
is a beta candidate; `main` and `beta` were not pushed.
