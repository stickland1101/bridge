-- Unified S1 target shape (minimal, self-test fixture only). It is the shape
-- the S1 acceptance checks demand: one tasks authority, one task journal with
-- dedupe -> outbox linkage, one attempts counter, one fenced active claim, and
-- a shadow observation diff view. No second tasks/attempts/outbox table.
CREATE TABLE tasks (
	task_id TEXT PRIMARY KEY,
	trace_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'bridge',
	lane_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'queued'
		CHECK (state IN ('queued','claimed','running','settled','merged','deployed','canary','done')),
	claim_token_hash TEXT NOT NULL DEFAULT '',
	claim_owner TEXT NOT NULL DEFAULT '',
	claim_expires_at INTEGER NOT NULL DEFAULT 0,
	epoch INTEGER NOT NULL DEFAULT 0 CHECK (epoch >= 0),
	attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
	max_attempts INTEGER NOT NULL DEFAULT 5 CHECK (max_attempts >= 1),
	sla_deadline_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX idx_tasks_active_claim ON tasks(claim_token_hash)
	WHERE state IN ('claimed','running');
CREATE INDEX idx_tasks_sla_deadline ON tasks(sla_deadline_at) WHERE state <> 'done';
CREATE TRIGGER tasks_running_requires_claim_ins BEFORE INSERT ON tasks
	WHEN NEW.state = 'running' AND NEW.claim_token_hash = ''
BEGIN SELECT RAISE(ABORT, 'running requires claim'); END;
CREATE TRIGGER tasks_running_requires_claim_upd BEFORE UPDATE ON tasks
	WHEN NEW.state = 'running' AND NEW.claim_token_hash = ''
BEGIN SELECT RAISE(ABORT, 'running requires claim'); END;
CREATE TRIGGER tasks_claimed_requires_claim_ins BEFORE INSERT ON tasks
	WHEN NEW.state = 'claimed' AND NEW.claim_token_hash = ''
BEGIN SELECT RAISE(ABORT, 'claimed requires claim'); END;
CREATE TRIGGER tasks_claimed_requires_claim_upd BEFORE UPDATE ON tasks
	WHEN NEW.state = 'claimed' AND NEW.claim_token_hash = ''
BEGIN SELECT RAISE(ABORT, 'claimed requires claim'); END;

CREATE TABLE task_events (
	event_id INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	from_state TEXT NOT NULL DEFAULT '',
	to_state TEXT NOT NULL DEFAULT '',
	epoch INTEGER NOT NULL DEFAULT 0,
	dedupe_key TEXT NOT NULL UNIQUE,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL
);
CREATE INDEX idx_task_events_task ON task_events(task_id, event_id);
CREATE TRIGGER task_events_no_update BEFORE UPDATE ON task_events
BEGIN SELECT RAISE(ABORT, 'task_events is append-only'); END;
CREATE TRIGGER task_events_no_delete BEFORE DELETE ON task_events
BEGIN SELECT RAISE(ABORT, 'task_events is append-only'); END;

CREATE TABLE outbox (
	outbox_id INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL DEFAULT '',
	topic TEXT NOT NULL,
	dedupe_key TEXT NOT NULL UNIQUE,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	next_attempt_at INTEGER NOT NULL DEFAULT 0,
	attempts INTEGER NOT NULL DEFAULT 0,
	delivered_at INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT ''
);
CREATE TRIGGER task_events_outbox AFTER INSERT ON task_events
BEGIN
	INSERT INTO outbox(source, topic, dedupe_key, payload_json, created_at)
	VALUES ('task-tracking', 'task.event', NEW.dedupe_key, NEW.payload_json, NEW.created_at)
	ON CONFLICT(dedupe_key) DO NOTHING;
END;

-- Shadow side: latest executor/lane observation per task. The authority must
-- agree with it (diff = 0) before any cutover.
CREATE TABLE task_observations (
	observation_id INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id TEXT NOT NULL,
	state TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	epoch INTEGER NOT NULL DEFAULT 0,
	observed_at INTEGER NOT NULL
);
CREATE INDEX idx_task_observations_task ON task_observations(task_id, observation_id);

CREATE VIEW task_shadow_diff AS
SELECT * FROM (
	SELECT t.task_id,
		(SELECT o.state FROM task_observations o WHERE o.task_id = t.task_id
			ORDER BY o.observation_id DESC LIMIT 1) AS observed_state,
		t.state AS authority_state,
		(SELECT o.attempts FROM task_observations o WHERE o.task_id = t.task_id
			ORDER BY o.observation_id DESC LIMIT 1) AS observed_attempts,
		t.attempts AS authority_attempts,
		(SELECT o.epoch FROM task_observations o WHERE o.task_id = t.task_id
			ORDER BY o.observation_id DESC LIMIT 1) AS observed_epoch,
		t.epoch AS authority_epoch
	FROM tasks t
)
WHERE observed_state IS NOT authority_state
	OR observed_attempts IS NOT authority_attempts
	OR observed_epoch IS NOT authority_epoch;
