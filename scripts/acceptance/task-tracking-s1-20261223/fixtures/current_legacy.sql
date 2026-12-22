-- Minimal reproduction of the current (pre-S1) shape: legacy tasks table plus
-- the lane_queue/outbox/lane_events surfaces that already carry claim,
-- attempts and dedupe semantics. Used by --self-test to prove the S1 checks
-- are fail-first (red on current shape, green on unified_target.sql).
CREATE TABLE tasks (
	trace_id TEXT PRIMARY KEY,
	source TEXT NOT NULL DEFAULT 'bridge',
	lane_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'starting'
		CHECK (state IN ('starting','active','completed','failed','cancelled','unknown')),
	started_at INTEGER NOT NULL,
	ended_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	exit_code INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	prompt_ref TEXT NOT NULL DEFAULT '',
	prompt_sha256 TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE lane_queue (
	ticket_id TEXT PRIMARY KEY,
	dispatch_id TEXT NOT NULL UNIQUE,
	state TEXT NOT NULL DEFAULT 'queued',
	claim_token_hash TEXT NOT NULL DEFAULT '',
	attempts INTEGER NOT NULL DEFAULT 0,
	lease_expires_at INTEGER NOT NULL DEFAULT 0,
	epoch INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE outbox (
	outbox_id INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL DEFAULT 'colab-lab',
	topic TEXT NOT NULL,
	dedupe_key TEXT NOT NULL UNIQUE,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	delivered_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE lane_events (
	event_id INTEGER PRIMARY KEY AUTOINCREMENT,
	lane_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
