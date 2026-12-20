package bridgedb

// migration is one forward-only schema step. SQLite DDL is transactional, so a
// failed migration leaves the database at the previous version.
type migration struct {
	Version int
	Name    string
	SQL     string
}

// schemaV1 is the complete first schema. Every state/log domain that currently
// lives in ad-hoc JSON/JSONL files has a home here. The schema deliberately
// does not contain credential material: credbroker's keystore (including
// token sha256 values) stays outside this database.
const schemaV1 = `
CREATE TABLE IF NOT EXISTS instances (
	instance_id TEXT PRIMARY KEY,
	source TEXT NOT NULL CHECK (source IN ('bridge','colab-lab','kaggle','modelscope','external')),
	role TEXT NOT NULL,
	hostname TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL DEFAULT '',
	pid INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL,
	state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('starting','active','degraded','stopping','stopped','lost')),
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_instances_source_seen ON instances(source, last_seen_at);
CREATE INDEX IF NOT EXISTS idx_instances_state ON instances(state, last_seen_at);

CREATE TABLE IF NOT EXISTS backends (
	backend_id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	kind TEXT NOT NULL DEFAULT 'unknown' CHECK (kind IN ('resident','leased','local','remote','unknown')),
	url TEXT NOT NULL DEFAULT '',
	priority INTEGER NOT NULL DEFAULT 0,
	session_enabled INTEGER NOT NULL DEFAULT 1,
	exec_enabled INTEGER NOT NULL DEFAULT 0,
	max_sessions INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active','draining','disabled')),
	config_revision TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(url) <= 2048),
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_backends_state ON backends(state, priority DESC);

CREATE TABLE IF NOT EXISTS relay_groups (
	relay_group_id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	listen TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	control_state TEXT NOT NULL DEFAULT 'active' CHECK (control_state IN ('active','draining','disabled')),
	updated_at INTEGER NOT NULL,
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(metadata_json) <= 4096)
);

CREATE TABLE IF NOT EXISTS executors (
	executor_id TEXT PRIMARY KEY,
	instance_id TEXT NOT NULL,
	backend_id TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	relay_group_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'unknown' CHECK (state IN ('starting','online','draining','offline','dead','unknown')),
	version TEXT NOT NULL DEFAULT '',
	capabilities_json TEXT NOT NULL DEFAULT '{}',
	last_seen_at INTEGER NOT NULL DEFAULT 0,
	dead_at INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(capabilities_json) <= 8192),
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_executors_state_seen ON executors(state, last_seen_at);
CREATE INDEX IF NOT EXISTS idx_executors_backend ON executors(backend_id, state);

CREATE TABLE IF NOT EXISTS relay_agents (
	relay_agent_id TEXT PRIMARY KEY,
	relay_group_id TEXT NOT NULL,
	backend_id TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	state TEXT NOT NULL DEFAULT 'unknown' CHECK (state IN ('connecting','online','draining','offline','rejected','unknown')),
	remote_addr TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL DEFAULT '',
	connected_at INTEGER NOT NULL DEFAULT 0,
	last_seen_at INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	UNIQUE (relay_group_id, name),
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_relay_agents_group_state ON relay_agents(relay_group_id, state, last_seen_at);

CREATE TABLE IF NOT EXISTS lanes (
	lane_id TEXT PRIMARY KEY,
	external_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL CHECK (source IN ('bridge','colab-lab','kaggle','modelscope','external')),
	state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active','draining','completed','failed','cancelled','unknown')),
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(metadata_json) <= 8192)
);
CREATE INDEX IF NOT EXISTS idx_lanes_external ON lanes(source, external_id);
CREATE INDEX IF NOT EXISTS idx_lanes_state_updated ON lanes(state, updated_at);

CREATE TABLE IF NOT EXISTS sessions (
	session_id TEXT PRIMARY KEY,
	lane_id TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	external_id TEXT NOT NULL DEFAULT '',
	trace TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'starting' CHECK (state IN ('starting','active','draining','ended','lost','unknown')),
	pid INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER NOT NULL,
	heartbeat_at INTEGER NOT NULL,
	ended_at INTEGER NOT NULL DEFAULT 0,
	exit_code INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(metadata_json) <= 8192)
);
CREATE INDEX IF NOT EXISTS idx_sessions_state_heartbeat ON sessions(state, heartbeat_at);
CREATE INDEX IF NOT EXISTS idx_sessions_trace ON sessions(trace);
CREATE INDEX IF NOT EXISTS idx_sessions_lane ON sessions(lane_id);

CREATE TABLE IF NOT EXISTS lane_queue (
	ticket_id TEXT PRIMARY KEY,
	dispatch_id TEXT NOT NULL UNIQUE,
	queue_kind TEXT NOT NULL DEFAULT 'lane' CHECK (queue_kind IN ('lane','exec')),
	lane_id TEXT NOT NULL DEFAULT '',
	agent_type TEXT NOT NULL DEFAULT '',
	working_dir TEXT NOT NULL DEFAULT '',
	prompt_ref TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	priority INTEGER NOT NULL DEFAULT 0,
	est_mb INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','granted','dispatched','completed','cancelled','expired','failed','unknown')),
	backend TEXT NOT NULL DEFAULT '',
	owner_instance_id TEXT NOT NULL DEFAULT '',
	claim_token_hash TEXT NOT NULL DEFAULT '',
	attempts INTEGER NOT NULL DEFAULT 0,
	max_attempts INTEGER NOT NULL DEFAULT 5,
	enqueued_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	not_before_at INTEGER NOT NULL DEFAULT 0,
	expires_at INTEGER NOT NULL DEFAULT 0,
	granted_at INTEGER NOT NULL DEFAULT 0,
	lease_expires_at INTEGER NOT NULL DEFAULT 0,
	dispatched_at INTEGER NOT NULL DEFAULT 0,
	finished_at INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	CHECK (length(payload_json) <= 1048576),
	CHECK (length(last_error) <= 2048)
);
CREATE INDEX IF NOT EXISTS idx_lane_queue_queued
	ON lane_queue(priority DESC, enqueued_at ASC, ticket_id ASC) WHERE state = 'queued';
CREATE INDEX IF NOT EXISTS idx_lane_queue_state_updated ON lane_queue(state, updated_at);
CREATE INDEX IF NOT EXISTS idx_lane_queue_owner ON lane_queue(owner_instance_id, state);
CREATE INDEX IF NOT EXISTS idx_lane_queue_lane ON lane_queue(lane_id, state);

CREATE TABLE IF NOT EXISTS lease_queue (
	request_id TEXT PRIMARY KEY,
	kind TEXT NOT NULL CHECK (kind IN ('colab','kaggle','modelscope','leased','resident')),
	backend TEXT NOT NULL DEFAULT '',
	account TEXT NOT NULL DEFAULT '',
	priority INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','requested','starting','fulfilled','cancelled','failed','expired')),
	requested_by_instance_id TEXT NOT NULL DEFAULT '',
	requested_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL DEFAULT 0,
	fulfilled_lease_id TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(payload_json) <= 16384),
	CHECK (length(reason) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_lease_queue_queued
	ON lease_queue(priority DESC, requested_at ASC, request_id ASC) WHERE state = 'queued';
CREATE INDEX IF NOT EXISTS idx_lease_queue_kind_state ON lease_queue(kind, state, updated_at);

CREATE TABLE IF NOT EXISTS leases (
	lease_id TEXT PRIMARY KEY,
	request_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL CHECK (kind IN ('colab','kaggle','modelscope','leased','resident')),
	source TEXT NOT NULL CHECK (source IN ('bridge','colab-lab','kaggle','modelscope','external')),
	backend_id TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	account TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	provider TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT 'active' CHECK (role IN ('active','warm','pool')),
	state TEXT NOT NULL DEFAULT 'requested' CHECK (state IN ('requested','starting','active','draining','lost','stopped')),
	generation INTEGER NOT NULL DEFAULT 0,
	requested_at INTEGER NOT NULL,
	starting_at INTEGER NOT NULL DEFAULT 0,
	active_at INTEGER NOT NULL DEFAULT 0,
	draining_at INTEGER NOT NULL DEFAULT 0,
	lost_at INTEGER NOT NULL DEFAULT 0,
	stopped_at INTEGER NOT NULL DEFAULT 0,
	expires_at INTEGER NOT NULL DEFAULT 0,
	heartbeat_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	relay_group TEXT NOT NULL DEFAULT '',
	endpoint TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(endpoint) <= 2048),
	CHECK (length(reason) <= 1024),
	CHECK (length(metadata_json) <= 8192)
);
CREATE INDEX IF NOT EXISTS idx_leases_state_updated ON leases(state, updated_at);
CREATE INDEX IF NOT EXISTS idx_leases_kind_backend_state ON leases(kind, backend, state);
CREATE INDEX IF NOT EXISTS idx_leases_instance ON leases(instance_id, state);
CREATE INDEX IF NOT EXISTS idx_leases_expires ON leases(expires_at) WHERE expires_at > 0;

CREATE TABLE IF NOT EXISTS lease_transitions (
	transition_id INTEGER PRIMARY KEY AUTOINCREMENT,
	lease_id TEXT NOT NULL REFERENCES leases(lease_id),
	from_state TEXT NOT NULL,
	to_state TEXT NOT NULL,
	at INTEGER NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	actor_instance_id TEXT NOT NULL DEFAULT '',
	CHECK (length(reason) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_lease_transitions_lease ON lease_transitions(lease_id, transition_id);
CREATE INDEX IF NOT EXISTS idx_lease_transitions_at ON lease_transitions(at);

CREATE TABLE IF NOT EXISTS affinity (
	affinity_key TEXT PRIMARY KEY,
	agent TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL,
	runtime_id TEXT NOT NULL DEFAULT '',
	cwd TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	revision INTEGER NOT NULL DEFAULT 0,
	-- resume_token is intentionally excluded from the DB; it stays outside
	-- the unified state store until a dedicated secret reference exists.
	CHECK (length(affinity_key) <= 512),
	CHECK (length(cwd) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_affinity_backend ON affinity(backend, updated_at);
CREATE INDEX IF NOT EXISTS idx_affinity_session ON affinity(session_id);

CREATE TABLE IF NOT EXISTS placement_pins (
	pin_key TEXT PRIMARY KEY,
	backend TEXT NOT NULL,
	note TEXT NOT NULL DEFAULT '',
	revision INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	source TEXT NOT NULL DEFAULT 'bridge',
	CHECK (length(pin_key) <= 512),
	CHECK (length(note) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_placement_backend ON placement_pins(backend, updated_at);

CREATE TABLE IF NOT EXISTS tasks (
	trace_id TEXT PRIMARY KEY,
	source TEXT NOT NULL DEFAULT 'bridge',
	lane_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'starting' CHECK (state IN ('starting','active','completed','failed','cancelled','unknown')),
	started_at INTEGER NOT NULL,
	ended_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	exit_code INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	prompt_ref TEXT NOT NULL DEFAULT '',
	prompt_sha256 TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(error) <= 2048),
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_tasks_state_updated ON tasks(state, updated_at);
CREATE INDEX IF NOT EXISTS idx_tasks_instance ON tasks(instance_id, state);

CREATE TABLE IF NOT EXISTS dispatches (
	dispatch_id TEXT PRIMARY KEY,
	ticket_id TEXT NOT NULL DEFAULT '',
	lane_id TEXT NOT NULL DEFAULT '',
	trace TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'started' CHECK (state IN ('started','duplicate','accepted','turn_retry','turn_end','receipt','unknown','abandoned')),
	attempts INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER NOT NULL,
	accepted_at INTEGER NOT NULL DEFAULT 0,
	finished_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	last_error TEXT NOT NULL DEFAULT '',
	receipt_id TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(last_error) <= 2048),
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_dispatches_state_updated ON dispatches(state, updated_at);
CREATE INDEX IF NOT EXISTS idx_dispatches_trace ON dispatches(trace);
CREATE INDEX IF NOT EXISTS idx_dispatches_ticket ON dispatches(ticket_id);

CREATE TABLE IF NOT EXISTS receipts (
	receipt_id TEXT PRIMARY KEY,
	dispatch_id TEXT NOT NULL UNIQUE,
	trace TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	transcript_path TEXT NOT NULL DEFAULT '',
	transcript_sha256 TEXT NOT NULL DEFAULT '',
	accepted INTEGER NOT NULL DEFAULT 1,
	received_at INTEGER NOT NULL,
	archived_at INTEGER NOT NULL DEFAULT 0,
	metadata_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(transcript_path) <= 1024),
	CHECK (length(metadata_json) <= 4096)
);
CREATE INDEX IF NOT EXISTS idx_receipts_received ON receipts(received_at);
CREATE INDEX IF NOT EXISTS idx_receipts_trace ON receipts(trace);

CREATE TABLE IF NOT EXISTS lane_inbox (
	lane_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	event_id TEXT NOT NULL,
	kind TEXT NOT NULL CHECK (kind IN ('start','milestone','done','blocked')),
	external_id TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	trace TEXT NOT NULL DEFAULT '',
	branch TEXT NOT NULL DEFAULT '',
	commit_ref TEXT NOT NULL DEFAULT '',
	marker TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	read_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (lane_id, seq),
	UNIQUE (event_id, seq),
	CHECK (length(summary) <= 4000),
	CHECK (length(marker) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_lane_inbox_unread ON lane_inbox(lane_id, read_at, seq);
CREATE INDEX IF NOT EXISTS idx_lane_inbox_external ON lane_inbox(lane_id, external_id, seq);

CREATE TABLE IF NOT EXISTS agent_ops (
	op_id TEXT PRIMARY KEY,
	kind TEXT NOT NULL CHECK (kind IN ('create','load','unload','purge','resident')),
	registry_id TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL DEFAULT '',
	requested_at INTEGER NOT NULL,
	state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','running','done','failed')),
	args_json TEXT NOT NULL DEFAULT '{}',
	trace TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	result_json TEXT NOT NULL DEFAULT '{}',
	updated_at INTEGER NOT NULL,
	CHECK (length(args_json) <= 8192),
	CHECK (length(result_json) <= 8192),
	CHECK (length(error) <= 2048)
);
CREATE INDEX IF NOT EXISTS idx_agent_ops_state_requested ON agent_ops(state, requested_at, op_id);
CREATE INDEX IF NOT EXISTS idx_agent_ops_registry ON agent_ops(registry_id, state);

CREATE TABLE IF NOT EXISTS runtime_state (
	namespace TEXT NOT NULL,
	state_key TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'bridge',
	instance_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	updated_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (namespace, state_key),
	CHECK (length(payload_json) <= 16384)
);
CREATE INDEX IF NOT EXISTS idx_runtime_state_expires ON runtime_state(expires_at) WHERE expires_at > 0;
CREATE INDEX IF NOT EXISTS idx_runtime_state_namespace ON runtime_state(namespace, updated_at);

CREATE TABLE IF NOT EXISTS events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	event_id TEXT NOT NULL UNIQUE,
	occurred_at INTEGER NOT NULL,
	received_at INTEGER NOT NULL,
	source TEXT NOT NULL CHECK (source IN ('bridge','colab-lab','kaggle','modelscope','external')),
	instance_id TEXT NOT NULL DEFAULT '',
	level TEXT NOT NULL CHECK (level IN ('debug','info','warn','error','critical')),
	kind TEXT NOT NULL,
	trace TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	lane_id TEXT NOT NULL DEFAULT '',
	lease_id TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	dedupe_key TEXT UNIQUE,
	CHECK (length(message) <= 4096),
	CHECK (length(payload_json) <= 16384)
);
CREATE INDEX IF NOT EXISTS idx_events_occurred ON events(occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_source_level ON events(source, level, occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_trace ON events(trace, occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_session ON events(session_id, occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_lease ON events(lease_id, occurred_at);

CREATE TABLE IF NOT EXISTS provider_status (
	source TEXT NOT NULL CHECK (source IN ('bridge','colab-lab','kaggle','modelscope','external')),
	provider TEXT NOT NULL,
	backend TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'unknown' CHECK (kind IN ('resident','leased','unknown')),
	state TEXT NOT NULL DEFAULT 'unknown' CHECK (state IN ('starting','active','degraded','draining','lost','stopped','unknown')),
	health_ok INTEGER NOT NULL DEFAULT 0,
	load REAL NOT NULL DEFAULT 0,
	mem_pct REAL NOT NULL DEFAULT 0,
	sessions_active INTEGER NOT NULL DEFAULT 0,
	sessions_max INTEGER NOT NULL DEFAULT 0,
	lease_id TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	payload_json TEXT NOT NULL DEFAULT '{}',
	PRIMARY KEY (source, provider, backend),
	CHECK (length(payload_json) <= 16384)
);
CREATE INDEX IF NOT EXISTS idx_provider_status_state ON provider_status(state, updated_at);
CREATE INDEX IF NOT EXISTS idx_provider_status_lease ON provider_status(lease_id);

CREATE TABLE IF NOT EXISTS provider_status_history (
	history_id INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL,
	provider TEXT NOT NULL,
	backend TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'unknown',
	state TEXT NOT NULL,
	health_ok INTEGER NOT NULL DEFAULT 0,
	load REAL NOT NULL DEFAULT 0,
	mem_pct REAL NOT NULL DEFAULT 0,
	sessions_active INTEGER NOT NULL DEFAULT 0,
	sessions_max INTEGER NOT NULL DEFAULT 0,
	lease_id TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	observed_at INTEGER NOT NULL,
	payload_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(payload_json) <= 16384)
);
CREATE INDEX IF NOT EXISTS idx_provider_history_key_time
	ON provider_status_history(source, provider, backend, observed_at);

CREATE TABLE IF NOT EXISTS cred_audit (
	audit_id TEXT PRIMARY KEY,
	at INTEGER NOT NULL,
	actor TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL,
	entry TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '',
	capability_id TEXT NOT NULL DEFAULT '',
	trace TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	lane_id TEXT NOT NULL DEFAULT '',
	lease_id TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	repo TEXT NOT NULL DEFAULT '',
	decision TEXT NOT NULL DEFAULT '',
	code TEXT NOT NULL DEFAULT '',
	result TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	-- No token, token hash, password, private key, or ciphertext columns exist here.
	CHECK (length(metadata_json) <= 4096),
	CHECK (length(reason) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_cred_audit_at ON cred_audit(at);
CREATE INDEX IF NOT EXISTS idx_cred_audit_trace ON cred_audit(trace, at);
CREATE INDEX IF NOT EXISTS idx_cred_audit_lane ON cred_audit(lane_id, at);

CREATE TABLE IF NOT EXISTS dash_snapshots (
	snapshot_id TEXT PRIMARY KEY,
	collected_at INTEGER NOT NULL,
	source TEXT NOT NULL DEFAULT 'bridge',
	instance_id TEXT NOT NULL DEFAULT '',
	rev TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	CHECK (length(payload_json) <= 65536)
);
CREATE INDEX IF NOT EXISTS idx_dash_snapshots_collected ON dash_snapshots(collected_at);

CREATE TABLE IF NOT EXISTS metrics_samples (
	sample_id INTEGER PRIMARY KEY AUTOINCREMENT,
	observed_at INTEGER NOT NULL,
	source TEXT NOT NULL DEFAULT 'bridge',
	subject TEXT NOT NULL DEFAULT '',
	metric TEXT NOT NULL,
	value REAL NOT NULL,
	unit TEXT NOT NULL DEFAULT '',
	labels_json TEXT NOT NULL DEFAULT '{}',
	UNIQUE (source, subject, metric, observed_at, labels_json),
	CHECK (length(labels_json) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_metrics_metric_time ON metrics_samples(metric, observed_at);
CREATE INDEX IF NOT EXISTS idx_metrics_subject_time ON metrics_samples(subject, observed_at);
CREATE INDEX IF NOT EXISTS idx_metrics_time ON metrics_samples(observed_at);

CREATE TABLE IF NOT EXISTS outbox (
	outbox_id INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL DEFAULT 'colab-lab',
	topic TEXT NOT NULL,
	dedupe_key TEXT NOT NULL UNIQUE,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	next_attempt_at INTEGER NOT NULL DEFAULT 0,
	attempts INTEGER NOT NULL DEFAULT 0,
	delivered_at INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	CHECK (length(payload_json) <= 65536),
	CHECK (length(last_error) <= 2048)
);
CREATE INDEX IF NOT EXISTS idx_outbox_pending ON outbox(delivered_at, next_attempt_at, outbox_id);

CREATE TABLE IF NOT EXISTS idempotency_keys (
	scope TEXT NOT NULL,
	key TEXT NOT NULL,
	request_hash TEXT NOT NULL,
	response_code INTEGER NOT NULL DEFAULT 0,
	response_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	PRIMARY KEY (scope, key),
	CHECK (length(response_json) <= 65536)
);
CREATE INDEX IF NOT EXISTS idx_idempotency_expires ON idempotency_keys(expires_at);

CREATE TABLE IF NOT EXISTS advisory_locks (
	lock_name TEXT PRIMARY KEY,
	owner_instance_id TEXT NOT NULL,
	acquired_at INTEGER NOT NULL,
	heartbeat_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_advisory_locks_expires ON advisory_locks(expires_at);
`

// schemaV2 adds the cross-executor mailbox (phase 1 storage core) on top of
// the unified DB. It is a separate forward-only migration so databases created
// by the phase-1 unified DB implementation keep their schema v1 checksum and
// upgrade in place. No network/API or point-to-point transport is introduced
// here: the control plane owns these tables and lanes interact only through the
// mailbox store/API in later phases.
const schemaV2 = `
CREATE TABLE IF NOT EXISTS lane_bindings (
	lane_id TEXT PRIMARY KEY,
	lease_id TEXT NOT NULL,
	lease_epoch INTEGER NOT NULL DEFAULT 1 CHECK (lease_epoch >= 1),
	session_id TEXT NOT NULL DEFAULT '',
	trace TEXT NOT NULL DEFAULT '',
	capability_id TEXT NOT NULL DEFAULT '',
	updated_at_ms INTEGER NOT NULL,
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(lease_id) BETWEEN 1 AND 256),
	CHECK (length(session_id) <= 256),
	CHECK (length(trace) <= 256),
	CHECK (length(capability_id) <= 256)
);
CREATE INDEX IF NOT EXISTS idx_lane_bindings_lease ON lane_bindings(lease_id, lease_epoch);

CREATE TABLE IF NOT EXISTS messages (
	id TEXT PRIMARY KEY,
	idempotency_key TEXT NOT NULL,
	from_lane TEXT NOT NULL,
	to_lane TEXT,
	topic TEXT,
	channel_key TEXT NOT NULL,
	kind TEXT NOT NULL CHECK (kind IN ('request','response','event','control','handoff')),
	correlation_id TEXT NOT NULL DEFAULT '',
	reply_to TEXT NOT NULL DEFAULT '',
	payload_ref TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	body_bytes INTEGER NOT NULL DEFAULT 0 CHECK (body_bytes >= 0 AND body_bytes <= 4096),
	seq INTEGER NOT NULL CHECK (seq >= 1),
	created_at_ms INTEGER NOT NULL,
	expires_at_ms INTEGER NOT NULL DEFAULT 0,
	ack_required INTEGER NOT NULL DEFAULT 1 CHECK (ack_required IN (0,1)),
	trace TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	dead_letter INTEGER NOT NULL DEFAULT 0 CHECK (dead_letter IN (0,1)),
	dead_letter_reason TEXT NOT NULL DEFAULT '',
	dead_letter_at_ms INTEGER NOT NULL DEFAULT 0,
	CHECK ((to_lane IS NOT NULL) <> (topic IS NOT NULL)),
	CHECK (length(from_lane) BETWEEN 1 AND 128),
	CHECK (to_lane IS NULL OR length(to_lane) BETWEEN 1 AND 128),
	CHECK (topic IS NULL OR length(topic) BETWEEN 1 AND 128),
	CHECK (length(channel_key) BETWEEN 1 AND 160),
	CHECK (length(idempotency_key) BETWEEN 1 AND 512),
	CHECK (length(kind) BETWEEN 1 AND 32),
	CHECK (length(correlation_id) <= 256),
	CHECK (length(reply_to) <= 256),
	CHECK (length(payload_ref) <= 512),
	CHECK (length(body) <= 4096),
	CHECK (length(trace) <= 256),
	CHECK (length(metadata_json) <= 16384),
	CHECK (length(dead_letter_reason) <= 1024),
	UNIQUE (from_lane, idempotency_key),
	UNIQUE (from_lane, channel_key, seq)
);
CREATE INDEX IF NOT EXISTS idx_messages_due ON messages(expires_at_ms, created_at_ms) WHERE expires_at_ms > 0;
CREATE INDEX IF NOT EXISTS idx_messages_topic ON messages(topic, created_at_ms) WHERE topic IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_messages_rate ON messages(from_lane, created_at_ms);
CREATE INDEX IF NOT EXISTS idx_messages_dead_letter ON messages(dead_letter, dead_letter_at_ms) WHERE dead_letter = 1;

CREATE TABLE IF NOT EXISTS message_deliveries (
	message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
	lane_id TEXT NOT NULL,
	state TEXT NOT NULL CHECK (state IN ('pending','sent','acked','expired','dead')),
	lease_id TEXT NOT NULL DEFAULT '',
	lease_epoch INTEGER NOT NULL DEFAULT 0 CHECK (lease_epoch >= 0),
	attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
	next_attempt_at_ms INTEGER NOT NULL DEFAULT 0,
	first_sent_at_ms INTEGER NOT NULL DEFAULT 0,
	acked_at_ms INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	dead_letter INTEGER NOT NULL DEFAULT 0 CHECK (dead_letter IN (0,1)),
	dead_letter_at_ms INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (message_id, lane_id),
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(lease_id) <= 256),
	CHECK (length(last_error) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_deliveries_due ON message_deliveries(state, next_attempt_at_ms, lane_id);
CREATE INDEX IF NOT EXISTS idx_deliveries_lane_state ON message_deliveries(lane_id, state, message_id);
CREATE INDEX IF NOT EXISTS idx_deliveries_lease_epoch ON message_deliveries(lane_id, lease_epoch, state);

CREATE TABLE IF NOT EXISTS message_acks (
	message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
	lane_id TEXT NOT NULL,
	lease_id TEXT NOT NULL,
	lease_epoch INTEGER NOT NULL CHECK (lease_epoch >= 1),
	acked_at_ms INTEGER NOT NULL,
	result TEXT NOT NULL DEFAULT 'ok'
		CHECK (result IN ('accepted','done','rejected','failed','ok')),
	detail_ref TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (message_id, lane_id),
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(lease_id) BETWEEN 1 AND 256),
	CHECK (length(detail_ref) <= 512)
);
CREATE INDEX IF NOT EXISTS idx_message_acks_lane_time ON message_acks(lane_id, acked_at_ms);

CREATE TABLE IF NOT EXISTS topic_subscriptions (
	lane_id TEXT NOT NULL,
	topic TEXT NOT NULL,
	capability_id TEXT NOT NULL DEFAULT '',
	created_at_ms INTEGER NOT NULL,
	last_seq INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (lane_id, topic),
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(topic) BETWEEN 1 AND 128),
	CHECK (length(capability_id) <= 256)
);
CREATE INDEX IF NOT EXISTS idx_topic_subscriptions_topic ON topic_subscriptions(topic, lane_id);

CREATE TABLE IF NOT EXISTS mailbox_cursors (
	lane_id TEXT NOT NULL,
	channel_key TEXT NOT NULL,
	last_seq_seen INTEGER NOT NULL DEFAULT 0 CHECK (last_seq_seen >= 0),
	last_seq_acked INTEGER NOT NULL DEFAULT 0 CHECK (last_seq_acked >= 0),
	updated_at_ms INTEGER NOT NULL,
	PRIMARY KEY (lane_id, channel_key),
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(channel_key) BETWEEN 1 AND 160)
);
CREATE INDEX IF NOT EXISTS idx_mailbox_cursors_channel ON mailbox_cursors(channel_key, lane_id);
`

// schemaV3 adds the per-ticket fencing epoch used by phase-1 attempt fencing.
// It is version 3 (not 2 as on the original fencing branch) because beta
// already shipped version 2 as the cross-executor mailbox migration above.
// Existing rows default to 0 and receive epoch=1 on their next claim;
// schemaV1/V2 stay byte-identical so deployed databases keep their checksums.
const schemaV3 = `
ALTER TABLE lane_queue ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0;
`

// schemaV4 distinguishes an observed empty set from an unseeded table. An
// observation is current state, committed with the corresponding current rows.
const schemaV4 = `
CREATE TABLE source_observations (
	source TEXT PRIMARY KEY,
	revision INTEGER NOT NULL CHECK (revision > 0),
	observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms > 0),
	row_count INTEGER NOT NULL CHECK (row_count >= 0),
	fingerprint TEXT NOT NULL CHECK (length(fingerprint) = 64)
);
`

// schemaV5 stores one row per completed deploy-canary gate run. JSON columns
// carry only bounded verdict/rollback/alarm metadata (never credentials), and
// current deploy canaries no longer overload generic events rows.
const schemaV5 = `
CREATE TABLE deploy_canary_results (
	run_id TEXT PRIMARY KEY,
	observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms > 0),
	created_at_ms INTEGER NOT NULL,
	tag TEXT NOT NULL CHECK (length(tag) BETWEEN 1 AND 256),
	sha256 TEXT NOT NULL CHECK (length(sha256) = 64),
	image_before TEXT NOT NULL DEFAULT '',
	image_after TEXT NOT NULL DEFAULT '',
	overall TEXT NOT NULL CHECK (overall IN ('pass','fail','unknown')),
	checks_json TEXT NOT NULL CHECK (json_valid(checks_json)),
	rollback_json TEXT NOT NULL CHECK (json_valid(rollback_json)),
	alarm_json TEXT NOT NULL CHECK (json_valid(alarm_json)),
	CHECK (length(run_id) BETWEEN 1 AND 256),
	CHECK (length(image_before) <= 512),
	CHECK (length(image_after) <= 512),
	CHECK (length(checks_json) <= 16384),
	CHECK (length(rollback_json) <= 16384),
	CHECK (length(alarm_json) <= 16384)
);
CREATE INDEX idx_deploy_canary_observed ON deploy_canary_results(observed_at_ms DESC, run_id DESC);
`

// schemaV6 persists executor-reported memory telemetry. Nullable measurement
// columns are intentional: SQL NULL preserves "missing/unknown" and is never
// coerced to a measured zero. Source/synthetic are stored separately so an
// estimate cannot masquerade as a measured value. Staleness is evaluated by
// readers from captured_at_ms (a stored timestamp alone would go stale).
const schemaV6 = `
CREATE TABLE IF NOT EXISTS executor_telemetry_current (
	backend TEXT PRIMARY KEY,
	observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms > 0),
	captured_at_ms INTEGER CHECK (captured_at_ms IS NULL OR captured_at_ms > 0),
	source TEXT NOT NULL CHECK (source IN ('measured','synthetic','legacy','provider_status','missing')),
	synthetic INTEGER NOT NULL DEFAULT 0 CHECK (synthetic IN (0,1)),
	mem_total_mb INTEGER CHECK (mem_total_mb IS NULL OR mem_total_mb >= 0),
	mem_avail_mb INTEGER CHECK (mem_avail_mb IS NULL OR mem_avail_mb >= 0),
	load1 REAL CHECK (load1 IS NULL OR load1 >= 0),
	acp_sessions INTEGER CHECK (acp_sessions IS NULL OR acp_sessions >= 0),
	estimated_mem_mb INTEGER CHECK (estimated_mem_mb IS NULL OR estimated_mem_mb > 0)
);
CREATE TABLE IF NOT EXISTS executor_telemetry_history (
	history_id INTEGER PRIMARY KEY AUTOINCREMENT,
	backend TEXT NOT NULL,
	observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms > 0),
	captured_at_ms INTEGER CHECK (captured_at_ms IS NULL OR captured_at_ms > 0),
	source TEXT NOT NULL CHECK (source IN ('measured','synthetic','legacy','provider_status','missing')),
	synthetic INTEGER NOT NULL DEFAULT 0 CHECK (synthetic IN (0,1)),
	mem_total_mb INTEGER CHECK (mem_total_mb IS NULL OR mem_total_mb >= 0),
	mem_avail_mb INTEGER CHECK (mem_avail_mb IS NULL OR mem_avail_mb >= 0),
	load1 REAL CHECK (load1 IS NULL OR load1 >= 0),
	acp_sessions INTEGER CHECK (acp_sessions IS NULL OR acp_sessions >= 0),
	estimated_mem_mb INTEGER CHECK (estimated_mem_mb IS NULL OR estimated_mem_mb > 0),
	CHECK (length(backend) BETWEEN 1 AND 256)
);
CREATE INDEX IF NOT EXISTS idx_executor_telemetry_history_backend
	ON executor_telemetry_history(backend, history_id DESC);
CREATE INDEX IF NOT EXISTS idx_executor_telemetry_history_observed
	ON executor_telemetry_history(observed_at_ms);
`

// schemaV7 expands lanes into the realtime lane ledger truth source and adds
// the automatic settlement evaluation table. The old lanes state CHECK was too
// narrow for the ledger state machine, so the table is rebuilt in place while
// preserving every legacy column/value. Only additive ledger columns are
// introduced; existing column semantics stay unchanged.
// Renumbered from V5 to V7 during batch-E integration: V5 is deploy canary
// results and V6 is executor memory telemetry.
const schemaV7 = `
DROP INDEX IF EXISTS idx_lanes_external;
DROP INDEX IF EXISTS idx_lanes_state_updated;
ALTER TABLE lanes RENAME TO lanes_v4_legacy;
CREATE TABLE lanes (
	lane_id TEXT PRIMARY KEY,
	state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN (
		'queued','dispatching','running','stalled','blocked','settled','merged','deployed','abandoned',
		'active','draining','completed','failed','cancelled','unknown'
	)),
	external_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL CHECK (source IN ('bridge','colab-lab','kaggle','modelscope','external')),
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	metadata_json TEXT NOT NULL DEFAULT '{}',
	branch TEXT NOT NULL DEFAULT '',
	marker TEXT NOT NULL DEFAULT '',
	repo TEXT NOT NULL DEFAULT '',
	folder TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	task_class TEXT NOT NULL DEFAULT '',
	ticket_id TEXT NOT NULL DEFAULT '',
	dispatch_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	transcript_path TEXT NOT NULL DEFAULT '',
	queued_at INTEGER NOT NULL DEFAULT 0,
	dispatched_at INTEGER NOT NULL DEFAULT 0,
	finished_at INTEGER NOT NULL DEFAULT 0,
	settled_at INTEGER NOT NULL DEFAULT 0,
	evaluated_at INTEGER NOT NULL DEFAULT 0,
	lease_expires_at INTEGER NOT NULL DEFAULT 0,
	heartbeat_bytes INTEGER NOT NULL DEFAULT 0,
	heartbeat_mtime INTEGER NOT NULL DEFAULT 0,
	heartbeat_at INTEGER NOT NULL DEFAULT 0,
	heartbeat_live INTEGER NOT NULL DEFAULT 0,
	last_progress_at INTEGER NOT NULL DEFAULT 0,
	context_peak INTEGER NOT NULL DEFAULT 0,
	checkpoint_count INTEGER NOT NULL DEFAULT 0,
	head_commit TEXT NOT NULL DEFAULT '',
	failure_class TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	evidence_json TEXT NOT NULL DEFAULT '{}',
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(external_id) <= 256),
	CHECK (length(metadata_json) <= 8192),
	CHECK (length(branch) <= 512),
	CHECK (length(marker) <= 1024),
	CHECK (length(repo) <= 2048),
	CHECK (length(folder) <= 2048),
	CHECK (length(model) <= 256),
	CHECK (length(task_class) <= 128),
	CHECK (length(transcript_path) <= 2048),
	CHECK (length(head_commit) <= 128),
	CHECK (length(failure_class) <= 64),
	CHECK (length(last_error) <= 4096),
	CHECK (length(evidence_json) <= 8192)
);
INSERT INTO lanes(lane_id,state,external_id,source,created_at,updated_at,metadata_json)
SELECT lane_id,state,external_id,source,created_at,updated_at,metadata_json FROM lanes_v4_legacy;
DROP TABLE lanes_v4_legacy;
CREATE INDEX idx_lanes_external ON lanes(source, external_id);
CREATE INDEX idx_lanes_state_updated ON lanes(state, updated_at);
CREATE INDEX idx_lanes_updated ON lanes(updated_at);
CREATE INDEX idx_lanes_transcript ON lanes(transcript_path);
CREATE INDEX idx_lanes_dispatch ON lanes(dispatch_id);
CREATE INDEX idx_lanes_ticket ON lanes(ticket_id);

CREATE TABLE lane_evaluations (
	lane_id TEXT PRIMARY KEY,
	branch TEXT NOT NULL DEFAULT '',
	marker TEXT NOT NULL DEFAULT '',
	head_commit TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	task_class TEXT NOT NULL DEFAULT '',
	verdict TEXT NOT NULL DEFAULT 'warn' CHECK (verdict IN ('pass','warn','fail')),
	score INTEGER NOT NULL DEFAULT 0 CHECK (score BETWEEN 0 AND 100),
	duration_ms INTEGER NOT NULL DEFAULT 0,
	transcript_bytes INTEGER NOT NULL DEFAULT 0,
	transcript_mb REAL NOT NULL DEFAULT 0,
	context_peak INTEGER NOT NULL DEFAULT 0,
	checkpoint_count INTEGER NOT NULL DEFAULT 0,
	test_evidence TEXT NOT NULL DEFAULT '[]',
	delivery_json TEXT NOT NULL DEFAULT '{}',
	efficiency_json TEXT NOT NULL DEFAULT '{}',
	quality_json TEXT NOT NULL DEFAULT '{}',
	failure_class TEXT NOT NULL DEFAULT 'none',
	failure_detail TEXT NOT NULL DEFAULT '',
	conclusion TEXT NOT NULL DEFAULT '',
	settle_evidence_json TEXT NOT NULL DEFAULT '{}',
	evaluated_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(conclusion) <= 1024),
	CHECK (length(failure_detail) <= 2048),
	CHECK (length(test_evidence) <= 8192),
	CHECK (length(delivery_json) <= 8192),
	CHECK (length(efficiency_json) <= 8192),
	CHECK (length(quality_json) <= 8192),
	CHECK (length(settle_evidence_json) <= 16384)
);
CREATE INDEX idx_lane_evaluations_verdict ON lane_evaluations(verdict, evaluated_at);
CREATE INDEX idx_lane_evaluations_model ON lane_evaluations(model, task_class);
CREATE INDEX idx_lane_evaluations_failure ON lane_evaluations(failure_class, evaluated_at);
`

const laneAuthoritySchemaVersion = 8

// schemaV8 adds lane provenance after beta's source_observations migration.
// Renumbered from V5 to V8 during batch-E integration: V5 is deploy canary
// results, V6 is executor memory telemetry, and V7 is lane ledger evaluations.
// Old rows remain readable but cannot be claimed or overwritten by a mirror
// until an operator reconciles their authority.
const schemaV8 = `
ALTER TABLE lane_queue ADD COLUMN authority TEXT NOT NULL DEFAULT 'unclassified'
	CHECK (authority IN ('unclassified','native','legacy_mirror'));
`

const spawnVerdictSchemaVersion = 9

// schemaV9 persists one row per spawn attempt so a dead spawn can be audited
// without scraping stderr: which candidates existed, whether an external
// session was actually observed, how long it took, and why it failed. It is
// metadata-only and never stores prompt text or credentials.
const schemaV9 = `
CREATE TABLE IF NOT EXISTS spawn_verdicts (
	verdict_id TEXT PRIMARY KEY,
	trace_id TEXT NOT NULL,
	conversation_id TEXT NOT NULL DEFAULT '',
	dispatch_id TEXT NOT NULL DEFAULT '',
	wave INTEGER NOT NULL CHECK (wave >= 1),
	attempt INTEGER NOT NULL CHECK (attempt >= 1),
	outcome TEXT NOT NULL CHECK (outcome IN ('spawned','failed','unknown')),
	external_present INTEGER NOT NULL CHECK (external_present IN (0,1)),
	external_id TEXT NOT NULL DEFAULT '',
	dur_ms INTEGER NOT NULL CHECK (dur_ms >= 0),
	candidate_backends_json TEXT NOT NULL DEFAULT '[]',
	selected_backend TEXT NOT NULL DEFAULT '',
	failure_type TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	observed_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	CHECK (length(verdict_id) <= 200),
	CHECK (length(trace_id) <= 200),
	CHECK (length(conversation_id) <= 200),
	CHECK (length(dispatch_id) <= 200),
	CHECK (length(external_id) <= 200),
	CHECK (length(candidate_backends_json) <= 32768),
	CHECK (length(selected_backend) <= 200),
	CHECK (length(failure_type) <= 200),
	CHECK (length(detail) <= 2048),
	CHECK ((external_present = 1 AND external_id <> '') OR (external_present = 0 AND external_id = '')),
	CHECK (outcome = 'spawned' OR failure_type <> ''),
	CHECK (outcome <> 'spawned' OR external_present = 1)
);
CREATE INDEX IF NOT EXISTS idx_spawn_verdicts_trace ON spawn_verdicts(trace_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_spawn_verdicts_conversation ON spawn_verdicts(conversation_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_spawn_verdicts_outcome ON spawn_verdicts(outcome, observed_at);
CREATE INDEX IF NOT EXISTS idx_spawn_verdicts_observed ON spawn_verdicts(observed_at);
`

var migrations = []migration{
	{Version: 1, Name: "initial_unified_schema", SQL: schemaV1},
	{Version: 2, Name: "cross_executor_mailbox_v1", SQL: schemaV2},
	{Version: 3, Name: "lane_queue_attempt_epoch", SQL: schemaV3},
	{Version: 4, Name: "source_observations", SQL: schemaV4},
	{Version: 5, Name: "deploy_canary_results", SQL: schemaV5},
	{Version: 6, Name: "executor_memory_telemetry", SQL: schemaV6},
	{Version: 7, Name: "lane_ledger_evaluations", SQL: schemaV7},
	{Version: laneAuthoritySchemaVersion, Name: "lane_queue_authority", SQL: schemaV8},
	{Version: spawnVerdictSchemaVersion, Name: "spawn_verdicts", SQL: schemaV9},
}

const schemaMigrationsSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	checksum TEXT NOT NULL,
	applied_at INTEGER NOT NULL,
	applied_by TEXT NOT NULL DEFAULT ''
);
`
